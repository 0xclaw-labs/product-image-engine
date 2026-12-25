// Package httpapi 提供产品图 Go server 的 HTTP API。
// 鉴权两层:服务间凭据(X-Product-Internal-Token,web BFF 专用)+
// 平台身份(JWT/EdDSA 经 JWKS 校验);租户作用域取自已验证 principal。
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"

	"github.com/bianjiefilm/product-image-engine/server/internal/appregistry"
	"github.com/bianjiefilm/product-image-engine/server/internal/billassemble"
	"github.com/bianjiefilm/product-image-engine/server/internal/buildinfo"
	"github.com/bianjiefilm/product-image-engine/server/internal/config"
	"github.com/bianjiefilm/product-image-engine/server/internal/crossappreturn"
	"github.com/bianjiefilm/product-image-engine/server/internal/imagetmpl"
	"github.com/bianjiefilm/product-image-engine/server/internal/matrixdraftclient"
	"github.com/bianjiefilm/product-image-engine/server/internal/platform"
	"github.com/bianjiefilm/product-image-engine/server/internal/sizeadapt"
	"github.com/bianjiefilm/product-image-engine/server/internal/sourceflow"
	"github.com/bianjiefilm/product-image-engine/server/internal/store"
)

// Server 汇聚依赖;字段全部由 main(或测试)装配。
type Server struct {
	Source  *sourceflow.Service
	Cfg     config.Config
	St      *store.Store
	Ident   *platform.IdentityClient
	Verify  *platform.Verifier
	Tasks   *platform.TaskClient
	Uploads *platform.UploadClient
	Billing *platform.BillingClient
	// Bills 是报价装配端口。nil 且配置齐全表示代码未装上；配置缺失另报。
	Bills billassemble.Port
	// Consume 是权益回退。报价金额以 Bills 为准，不用这里的金额当账本。
	Consume *ConsumeAdvisor
	// Registry 应用登记表(HUI-1745 I1;nil 时回执/返回来源 fail-closed)。
	Registry *appregistry.Manifest
	// CrossApp 跨应用续接与不可变候选回流协调器(HUI-1745;nil 时惰性初始化)。
	CrossApp *crossappreturn.Coordinator
	// MatrixDrafts 是真实矩阵持久草稿服务客户端(HUI-2388 源端动作)。
	// nil 时送矩阵端点 fail-closed 503,不伪造草稿。
	MatrixDrafts *matrixdraftclient.Client
	// Presets 尺寸适配预设集(HUI-1703 FEAT-0204;main 装配,内嵌默认或
	// PRODUCT_SIZE_PRESETS 覆盖)。nil 时尺寸适配端点 fail-closed 503。
	Presets *sizeadapt.PresetSet
	// TplBuiltins 内置模板集(HUI-1705 FEAT-0206;main 装配,代码只读种子)。
	// nil 时模板端点 fail-closed 503。
	TplBuiltins *imagetmpl.BuiltinSet
	// TextPaint 由服务端调用，取得要保存的文生图字节。
	// nil 时用本地测试图。它不是平台状态，缺凭证也不能因此写成模型成功。
	TextPaint TextImagePainter
	// ImageHTTP 只发给已配置的图像端点。nil 时由调用方自建超时客户端。
	// 测试用它替换传输，避免真的拨号。
	ImageHTTP *http.Client
	// ReadOriginal replaces the Upload read of a project input's bytes. Tests set
	// it; production leaves it nil and uses the verified Upload read.
	ReadOriginal func(ctx context.Context, p platform.Principal, tenant, project, input string) ([]byte, error)

	// batchSubmitSem 批量提交进程内信号量(HUI-1704 拍板:并发上限 4,超出排队)。
	// 惰性初始化;semMu 仅保护初始化。
	semMu          sync.Mutex
	batchSubmitSem chan struct{}
	crossAppMu     sync.Mutex
}

// TextImagePainter 只提供图片字节。调用它不等于平台任务成功。
type TextImagePainter interface {
	Paint(context.Context, string) ([]byte, error)
}

type ctxKey int

const principalKey ctxKey = 1

func principalFrom(ctx context.Context) (platform.Principal, bool) {
	p, ok := ctx.Value(principalKey).(platform.Principal)
	return p, ok
}

// Router 装配全部路由。
func (s *Server) Router() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /readyz", s.handleReadyz)
	mux.Handle("GET /api/v1/capabilities", s.guard(true, s.handleCapabilities))

	// 认证入口:只需服务间凭据(用户尚未登录)。
	mux.Handle("POST /api/v1/auth/login", s.guard(false, s.handleLogin))
	mux.Handle("POST /api/v1/auth/sso/exchange", s.guard(false, s.handleSSOExchange))
	mux.Handle("POST /api/v1/auth/refresh", s.guard(false, s.handleRefresh))
	// 其余一律需要已验证平台身份。
	mux.Handle("POST /api/v1/auth/logout", s.guard(true, s.handleLogout))
	mux.Handle("GET /api/v1/auth/session", s.guard(true, s.handleSession))

	mux.Handle("POST /api/v1/entry/start", s.guard(true, s.handleStartEntry))
	mux.Handle("POST /api/v1/entry/source", s.guard(true, s.handleSourceEntry))
	mux.Handle("GET /api/v1/entry/personal", s.guard(true, s.handleListPersonalEntries))
	mux.Handle("GET /api/v1/projects", s.guard(true, s.handleListProjects))
	mux.Handle("POST /api/v1/projects", s.guard(true, s.handleCreateProject))
	mux.Handle("GET /api/v1/projects/{id}", s.guard(true, s.handleGetProject))
	mux.Handle("PATCH /api/v1/projects/{id}", s.guard(true, s.handleUpdateProject))
	mux.Handle("POST /api/v1/projects/{id}/inputs", s.guard(true, s.handleAddInput))
	mux.Handle("DELETE /api/v1/projects/{id}/inputs/{inputId}", s.guard(true, s.handleDeleteInput))
	mux.Handle("GET /api/v1/projects/{id}/versions", s.guard(true, s.handleListVersions))
	mux.Handle("POST /api/v1/projects/{id}/versions", s.guard(true, s.handleSubmitVersion))
	mux.Handle("POST /api/v1/projects/{id}/first-image", s.guard(true, s.handleSubmitFirstImage))
	mux.Handle("GET /api/v1/projects/{id}/first-image", s.guard(true, s.handleGetFirstImage))
	mux.Handle("POST /api/v1/projects/{id}/first-image/refresh", s.guard(true, s.handleRefreshFirstImage))

	// Source ownership is independent of legacy creation flags.
	for _, path := range []string{"source-image-capabilities", "source-image-runs", "source-image-runs/by-request", "source-image-runs/{runId}", "source-image-runs/{runId}/confirm", "source-image-runs/{runId}/reconcile", "source-image-runs/{runId}/cancel", "source-image-runs/{runId}/select", "source-image-runs/{runId}/adopt", "source-image-runs/{runId}/output", "source-image-runs/{runId}/content", "source-image-runs/{runId}/export", "source-image-runs/{runId}/return"} {
		mux.Handle("/api/v1/projects/{id}/"+path, s.guard(true, s.handleSourceResource))
	}

	// 跨应用续接与成果回流(HUI-1745 I1)。
	mux.Handle("POST /api/v1/handoffs/accept", s.guard(true, s.handleAcceptHandoff))
	mux.Handle("GET /api/v1/bindings", s.guard(true, s.handleListBindings))
	mux.Handle("GET /api/v1/bindings/{id}", s.guard(true, s.handleGetBinding))
	mux.Handle("GET /api/v1/bindings/{id}/return-target", s.guard(true, s.handleBindingReturnTarget))
	mux.Handle("POST /api/v1/bindings/{id}/adopt", s.guard(true, s.handleAdoptSnapshot))
	mux.Handle("POST /api/v1/projects/{id}/outputs", s.guard(true, s.handleRegisterOutput))
	mux.Handle("GET /api/v1/projects/{id}/outputs", s.guard(true, s.handleListOutputs))
	mux.Handle("POST /api/v1/projects/{id}/outputs/{outputId}/receipt", s.guard(true, s.handleSendReceipt))
	// 选定图片进矩阵(HUI-2388 源端动作):显式 POST 创建;GET 纯回查零创建。
	mux.Handle("POST /api/v1/projects/{id}/outputs/{outputId}/matrix-draft", s.guard(true, s.handleCreateMatrixDraft))
	mux.Handle("GET /api/v1/projects/{id}/outputs/{outputId}/matrix-draft", s.guard(true, s.handleGetMatrixDraft))
	mux.Handle("GET /api/v1/projects/{id}/matrix-drafts", s.guard(true, s.handleListMatrixDrafts))
	mux.Handle("GET /api/v1/projects/{id}/campaign-restore", s.guard(true, s.handleGetCampaignRestore))
	mux.Handle("POST /api/v1/projects/{id}/campaign-selection", s.guard(true, s.handleSelectCampaignVersion))
	mux.Handle("GET /api/v1/projects/{id}/receipts", s.guard(true, s.handleListReceipts))
	mux.Handle("POST /api/v1/receipts/{id}/resend", s.guard(true, s.handleResendReceipt))
	// 跨应用原生续接与不可变候选回流/回执增量契约(HUI-1745)。
	mux.Handle("POST /api/v1/crossapp/continue", s.guard(true, s.handleCrossAppContinue))
	mux.Handle("POST /api/v1/projects/{id}/outputs/{outputId}/candidate-return", s.guard(true, s.handleCandidateReturn))
	mux.Handle("POST /api/v1/projects/{id}/outputs/{outputId}/candidate-return/adopt", s.guard(true, s.handleAdoptCandidateReturn))
	mux.Handle("GET /api/v1/projects/{id}/candidate-returns", s.guard(true, s.handleListCandidateReturns))
	mux.Handle("GET /api/v1/candidate-returns/{receiptId}", s.guard(true, s.handleGetCandidateReturn))
	mux.Handle("POST /api/v1/candidate-returns/{receiptId}/retry", s.guard(true, s.handleRetryCandidateReturn))

	mux.Handle("GET /api/v1/billing/balance", s.guard(true, s.handleBillingBalance))
	mux.Handle("POST /api/v1/billing/consume/quote", s.guard(true, s.handleConsumeQuote))
	mux.Handle("POST /api/v1/billing/consume/confirm", s.guard(true, s.handleConsumeConfirm))
	mux.Handle("POST /api/v1/billing/consume/return", s.guard(true, s.handleConsumeReturn))
	mux.Handle("POST /api/v1/billing/consume/recover", s.guard(true, s.handleConsumeRecover))

	// 批量生成批次编排(HUI-1704 / FEAT-0205):创建/提交/收集/重试/取消。
	// 生成门在提交步把关(FEATURE_GENERATION_ENABLED off → 创建成功、提交全 blocked)。
	mux.Handle("POST /api/v1/batches", s.guard(true, s.handleCreateBatch))
	mux.Handle("GET /api/v1/batches", s.guard(true, s.handleListBatches))
	mux.Handle("GET /api/v1/batches/{id}", s.guard(true, s.handleGetBatch))
	mux.Handle("POST /api/v1/batches/{id}/submit", s.guard(true, s.handleSubmitBatch))
	mux.Handle("POST /api/v1/batches/{id}/collect", s.guard(true, s.handleCollectBatch))
	mux.Handle("POST /api/v1/batches/{id}/retry-failed", s.guard(true, s.handleRetryFailedBatch))
	mux.Handle("POST /api/v1/batches/{id}/cancel", s.guard(true, s.handleCancelBatch))

	// 电商尺寸适配(HUI-1703 / FEAT-0204):纯确定性变换,与生成/计费零耦合。
	// 开关 FEATURE_SIZE_ADAPT off → 路由不注册 = 404 不可见(fail-closed)。
	if s.Cfg.SizeAdaptEnabled {
		mux.Handle("GET /api/v1/size-adapt/presets", s.guard(true, s.handleListSizePresets))
		mux.Handle("POST /api/v1/projects/{id}/size-adapt", s.guard(true, s.handleCreateSizeVariant))
		mux.Handle("GET /api/v1/projects/{id}/size-adapt", s.guard(true, s.handleListSizeVariants))
		mux.Handle("GET /api/v1/projects/{id}/size-adapt/{variantId}/download", s.guard(true, s.handleDownloadSizeVariant))
	}

	// 产品照片上传(HUI-1697 / FEAT-0198):登记制开关沿 size_adapt 语义,
	// FEATURE_PHOTO_UPLOAD off → 路由不注册 = 404 不可见(fail-closed)。
	if s.Cfg.PhotoUploadEnabled {
		mux.Handle("POST /api/v1/photos", s.guard(true, s.handlePhotoUpload))
		mux.Handle("GET /api/v1/photos/{id}/content", s.guard(true, s.handlePhotoContent))
		mux.Handle("GET /api/v1/projects/{id}/inputs/{inputId}/content", s.guard(true, s.handleInputContent))
	}

	// AI 背景替换(HUI-1699 / FEAT-0200):开关 off → 路由不注册 = 404。
	// 生成或计费未接通时只返回结构事实,不伪造成功。
	if s.Cfg.BgReplaceEnabled {
		mux.Handle("GET /api/v1/background-replacements/capabilities", s.guard(true, s.handleBgCapabilities))
		mux.Handle("GET /api/v1/background-replacements/acceptance", s.guard(true, s.handleBgAcceptance))
		mux.Handle("POST /api/v1/projects/{id}/background-replacements", s.guard(true, s.handleCreateBgReplace))
		mux.Handle("GET /api/v1/projects/{id}/background-replacements", s.guard(true, s.handleListBgReplace))
		mux.Handle("POST /api/v1/projects/{id}/background-replacements/{jobId}/confirm", s.guard(true, s.handleConfirmBgReplace))
		mux.Handle("POST /api/v1/projects/{id}/background-replacements/{jobId}/submit", s.guard(true, s.handleSubmitBgReplace))
		mux.Handle("POST /api/v1/projects/{id}/background-replacements/{jobId}/lock", s.guard(true, s.handleLockBgReplace))
		mux.Handle("POST /api/v1/projects/{id}/background-replacements/{jobId}/model-plate", s.guard(true, s.handleModelPlate))
		mux.Handle("GET /api/v1/projects/{id}/background-replacements/{jobId}/content", s.guard(true, s.handleBgContent))
		mux.Handle("POST /api/v1/projects/{id}/background-replacements/{jobId}/refresh", s.guard(true, s.handleRefreshBgReplace))
		mux.Handle("POST /api/v1/projects/{id}/background-replacements/{jobId}/quality", s.guard(true, s.handleBgQuality))
		mux.Handle("POST /api/v1/projects/{id}/background-replacements/{jobId}/inspect", s.guard(true, s.handleInspectBgReplace))
		mux.Handle("POST /api/v1/projects/{id}/background-replacements/{jobId}/select", s.guard(true, s.handleSelectBgReplace))
		mux.Handle("POST /api/v1/projects/{id}/background-replacements/{jobId}/export", s.guard(true, s.handleExportBgReplace))
	}

	// 光影场景(HUI-1700 / FEAT-0201):开关 off → 路由不注册 = 404。
	// 不能绕过主体保护。没有供应商回执时结果是失败或待核对。
	if s.Cfg.LightSceneEnabled {
		mux.Handle("GET /api/v1/light-scenes/capabilities", s.guard(true, s.handleLightCapabilities))
		mux.Handle("GET /api/v1/light-scenes/acceptance", s.guard(true, s.handleLightAcceptance))
		mux.Handle("POST /api/v1/projects/{id}/light-scenes", s.guard(true, s.handleCreateLightScene))
		mux.Handle("GET /api/v1/projects/{id}/light-scenes", s.guard(true, s.handleListLightScene))
		mux.Handle("POST /api/v1/projects/{id}/light-scenes/{jobId}/confirm", s.guard(true, s.handleConfirmLightScene))
		mux.Handle("POST /api/v1/projects/{id}/light-scenes/{jobId}/submit", s.guard(true, s.handleSubmitLightScene))
		mux.Handle("POST /api/v1/projects/{id}/light-scenes/{jobId}/refresh", s.guard(true, s.handleRefreshLightScene))
		mux.Handle("POST /api/v1/projects/{id}/light-scenes/{jobId}/quality", s.guard(true, s.handleLightQuality))
		mux.Handle("POST /api/v1/projects/{id}/light-scenes/{jobId}/select", s.guard(true, s.handleSelectLightScene))
		mux.Handle("POST /api/v1/projects/{id}/light-scenes/{jobId}/export", s.guard(true, s.handleExportLightScene))
	}

	// 产品图模板库(HUI-1705 / FEAT-0206):登记制开关沿 size_adapt 语义,
	// FEATURE_TEMPLATES off → 路由不注册 = 404 不可见(fail-closed)。
	// 模板=确定性预设+参数引用集,零触发生成;套用=只写参数引用+留痕,零扣费。
	if s.Cfg.TemplatesEnabled {
		mux.Handle("GET /api/v1/image-templates", s.guard(true, s.handleListTemplates))
		mux.Handle("POST /api/v1/image-templates", s.guard(true, s.handleCreateTemplate))
		mux.Handle("GET /api/v1/image-templates/{id}", s.guard(true, s.handleGetTemplate))
		mux.Handle("PATCH /api/v1/image-templates/{id}", s.guard(true, s.handleUpdateTemplate))
		mux.Handle("DELETE /api/v1/image-templates/{id}", s.guard(true, s.handleDeleteTemplate))
		mux.Handle("POST /api/v1/projects/{id}/image-template/apply", s.guard(true, s.handleApplyTemplate))
		mux.Handle("GET /api/v1/projects/{id}/image-template-applies", s.guard(true, s.handleListTemplateApplies))
	}

	// 文字描述生成(HUI-1701):开关 off → 路由不注册 = 404。
	// 客户端编号和缺资产的任务不出图。服务端持有的完成资产可以打开，但不写成已结算。
	if s.Cfg.TextToImageEnabled {
		mux.Handle("GET /api/v1/text-images/capabilities", s.guard(true, s.handleTextImageCapabilities))
		mux.Handle("POST /api/v1/projects/{id}/text-images", s.guard(true, s.handleCreateTextImage))
		mux.Handle("GET /api/v1/projects/{id}/text-images", s.guard(true, s.handleListTextImage))
		mux.Handle("POST /api/v1/projects/{id}/text-images/{jobId}/confirm", s.guard(true, s.handleConfirmTextImage))
		mux.Handle("POST /api/v1/projects/{id}/text-images/{jobId}/submit", s.guard(true, s.handleSubmitTextImage))
		mux.Handle("POST /api/v1/projects/{id}/text-images/{jobId}/refresh", s.guard(true, s.handleRefreshTextImage))
		mux.Handle("POST /api/v1/projects/{id}/text-images/{jobId}/claim", s.guard(true, s.handleClaimTextImage))
		mux.Handle("POST /api/v1/projects/{id}/text-images/{jobId}/select", s.guard(true, s.handleSelectTextImage))
		mux.Handle("GET /api/v1/projects/{id}/text-images/{jobId}", s.guard(true, s.handleGetTextImage))
		mux.Handle("GET /api/v1/projects/{id}/text-images/{jobId}/download", s.guard(true, s.handleDownloadTextImage))
		if s.Cfg.TextImageFixtureRegister {
			mux.Handle("POST /api/v1/projects/{id}/text-images/{jobId}/fixture", s.guard(true, s.handleRegisterTextImageFixture))
		}
	}

	// 展示视频(HUI-1702 / FEAT-0203):开关 off → 路由不注册 = 404。
	// 没有真实视频供应商时结果是失败或待确认,不播放静图或假视频,不把计费或生产授权标成通过。
	if s.Cfg.ShowcaseVideoEnabled {
		mux.Handle("GET /api/v1/showcase-videos/capabilities", s.guard(true, s.handleShowcaseVideoCapabilities))
		mux.Handle("POST /api/v1/showcase-videos/qualify", s.guard(true, s.handleQualifyShowcaseVideo))
		mux.Handle("POST /api/v1/projects/{id}/showcase-videos", s.guard(true, s.handleCreateShowcaseVideo))
		mux.Handle("GET /api/v1/projects/{id}/showcase-videos", s.guard(true, s.handleListShowcaseVideo))
		mux.Handle("GET /api/v1/projects/{id}/showcase-videos/{jobId}/contract", s.guard(true, s.handleGetShowcaseVideoContract))
		mux.Handle("POST /api/v1/projects/{id}/showcase-videos/{jobId}/confirm", s.guard(true, s.handleConfirmShowcaseVideo))
		mux.Handle("POST /api/v1/projects/{id}/showcase-videos/{jobId}/submit", s.guard(true, s.handleSubmitShowcaseVideo))
		mux.Handle("POST /api/v1/projects/{id}/showcase-videos/{jobId}/refresh", s.guard(true, s.handleRefreshShowcaseVideo))
		mux.Handle("POST /api/v1/projects/{id}/showcase-videos/{jobId}/claim", s.guard(true, s.handleClaimShowcaseVideo))
	}

	// 已采用商品的 Motion 引用(HUI-2746)。关闭时路由不注册。
	// 只形成引用声明。不生成视频，不调用供应商，未核验不能当成动态广告。
	if s.Cfg.MotionProductEnabled {
		mux.Handle("POST /api/v1/projects/{id}/motion-refs", s.guard(true, s.handleCreateMotionRef))
		mux.Handle("GET /api/v1/projects/{id}/motion-refs", s.guard(true, s.handleListMotionRefs))
		mux.Handle("POST /api/v1/projects/{id}/motion-refs/batch-rerun", s.guard(true, s.handleMotionBatchRerun))
		mux.Handle("POST /api/v1/projects/{id}/motion-refs/{refId}/parameters", s.guard(true, s.handleMotionParameter))
	}

	// 版本账本读取/采用/回退：局部修改(HUI-2596)与限定保真换背景的候选采用
	// 共用同一 revision ledger。任一能力开启即可读取版本；不新增版本表。
	if s.Cfg.SelectiveRevisionEnabled || s.Cfg.BgPlateLockEnabled {
		mux.Handle("POST /api/v1/projects/{id}/revisions/rollback", s.guard(true, s.handleRevisionRollback))
		mux.Handle("GET /api/v1/projects/{id}/revisions/compare", s.guard(true, s.handleRevisionCompare))
		mux.Handle("POST /api/v1/projects/{id}/revisions/{label}/adopt", s.guard(true, s.handleRevisionAdopt))
		mux.Handle("POST /api/v1/projects/{id}/revisions/{label}/export", s.guard(true, s.handleRevisionExport))
		mux.Handle("POST /api/v1/projects/{id}/revisions/{label}/downstream", s.guard(true, s.handleRevisionDownstream))
		mux.Handle("GET /api/v1/projects/{id}/revisions/{label}/content", s.guard(true, s.handleRevisionContent))
		mux.Handle("GET /api/v1/projects/{id}/revisions", s.guard(true, s.handleListRevisions))
	}
	// 锁定后的局部修改(HUI-2596)。关闭时创建/计划路由不注册。
	// 没有供应商密钥时不调用模型，只锁回主体像素。
	if s.Cfg.SelectiveRevisionEnabled {
		mux.Handle("POST /api/v1/projects/{id}/revisions/intent", s.guard(true, s.handleRevisionIntent))
		mux.Handle("POST /api/v1/projects/{id}/revisions/plan", s.guard(true, s.handleRevisionPlan))
		mux.Handle("POST /api/v1/projects/{id}/revisions/outcome", s.guard(true, s.handleRevisionOutcome))
		mux.Handle("POST /api/v1/projects/{id}/revisions/briefs", s.guard(true, s.handleRevisionBrief))
		mux.Handle("POST /api/v1/projects/{id}/revisions", s.guard(true, s.handleCreateRevision))
	}

	// 主体保真记录(HUI-1698 / FEAT-0199):不调用生成、不扣费。
	// FEATURE_SUBJECT_FIDELITY off → 路由不注册 = 404 不可见。
	if s.Cfg.SubjectFidelityEnabled {
		mux.Handle("POST /api/v1/projects/{id}/fidelity-reports", s.guard(true, s.handleCreateFidelityReport))
		mux.Handle("GET /api/v1/projects/{id}/fidelity-reports", s.guard(true, s.handleListFidelityReports))
		mux.Handle("GET /api/v1/projects/{id}/fidelity-reports/{reportId}", s.guard(true, s.handleGetFidelityReport))
	}

	return logRequests(sourcePathGuard(mux))
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r) // 不打请求体,不打令牌
		log.Printf("%s %s -> %s", r.Method, r.URL.Path, "done")
	})
}

// writeJSON 统一 JSON 应答。
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeErr 统一错误应答:{"error":{"code","message"}}。
func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": msg}})
}

// guard 服务间凭据校验(必须),平台身份校验(可选)。
func (s *Server) guard(needsAuth bool, next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.Cfg.InternalToken == "" || r.Header.Get("X-Product-Internal-Token") != s.Cfg.InternalToken {
			writeErr(w, http.StatusUnauthorized, "internal_unauthorized", "产品内部凭据缺失或不正确")
			return
		}
		// 致命配置问题:显式 503,绝不带病服务。
		if fatal := s.Cfg.FatalProblems(); len(fatal) > 0 {
			writeErr(w, http.StatusServiceUnavailable, "config_incomplete", "配置缺失:"+strings.Join(fatal, ";"))
			return
		}
		ctx := r.Context()
		if needsAuth {
			p, err := s.authenticate(ctx, r)
			if err != nil {
				s.writeAuthError(w, err)
				return
			}
			ctx = context.WithValue(ctx, principalKey, p)
		}
		next(w, r.WithContext(ctx))
	})
}

func (s *Server) authenticate(ctx context.Context, r *http.Request) (platform.Principal, error) {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if !strings.HasPrefix(h, prefix) || strings.TrimSpace(h[len(prefix):]) == "" {
		return platform.Principal{}, platform.ErrUnauthenticated
	}
	return s.Verify.Verify(ctx, strings.TrimSpace(h[len(prefix):]))
}

// writeAuthError 把身份错误映射为 401/503,中文原因区分用户态与平台态。
func (s *Server) writeAuthError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, platform.ErrUnavailable):
		writeErr(w, http.StatusServiceUnavailable, "identity_unavailable",
			"平台身份服务不可达,暂时无法校验登录状态,请稍后重试")
	case errors.Is(err, platform.ErrUnauthenticated):
		writeErr(w, http.StatusUnauthorized, "unauthenticated", "登录状态无效或已过期,请重新登录")
	default:
		writeErr(w, http.StatusUnauthorized, "unauthenticated", "登录状态无效或已过期,请重新登录")
	}
}

// mapPlatformErr 平台调用错误 → 上游状态码+中文消息。
func (s *Server) mapPlatformErr(w http.ResponseWriter, svc string, err error) {
	if errors.Is(err, platform.ErrUnavailable) {
		writeErr(w, http.StatusServiceUnavailable, "upstream_unavailable",
			svc+"服务不可达或暂时故障,已拒绝本次请求(不伪造成功)")
		return
	}
	writeErr(w, http.StatusBadGateway, "upstream_rejected", svc+"服务拒绝了本次请求:"+err.Error())
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "service": "product-image-server"})
}

// handleReadyz 配置门报告:致命问题 → 503;开关/可选服务状态一目了然。
func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	fatal := s.Cfg.FatalProblems()
	genSt, genMsg := s.Cfg.GenerationUsable()
	billSt, billMsg := s.Cfg.BillingUsable()
	photoSt, photoMsg := s.Cfg.PhotoUploadUsable()
	sizePresets := 0
	if s.Presets != nil {
		sizePresets = len(s.Presets.List())
	}
	tplBuiltins := 0
	if s.TplBuiltins != nil {
		tplBuiltins = len(s.TplBuiltins.List())
	}
	bi := buildinfo.Read()
	plateReady, plateReason := false, "plate_lock_disabled"
	if s.Source != nil {
		plateReady, plateReason = s.Source.PlateReady("personal")
	}
	body := map[string]any{
		"ok":    len(fatal) == 0,
		"fatal": fatal,
		// The code identity behind this response, recorded in acceptance evidence.
		"build": map[string]any{"vcs_revision": bi.VCSRevision, "vcs_modified": bi.VCSModified},
		"gates": map[string]any{
			"plate_lock": map[string]any{
				"enabled": s.Cfg.BgPlateLockEnabled, "usable": plateReady, "reason": plateReason,
				"samples_loaded": s.Source != nil && s.Source.Samples != nil,
			},
			"identity":   map[string]any{"configured": true, "base_url_configured": s.Cfg.IdentityBaseURL != ""},
			"generation": map[string]any{"enabled": s.Cfg.GenerationEnabled, "usable": genSt == 0, "reason": genMsg},
			"billing":    map[string]any{"enabled": s.Cfg.BillingEnabled, "usable": billSt == 0, "reason": billMsg},
			"size_adapt": map[string]any{"enabled": s.Cfg.SizeAdaptEnabled, "presets_loaded": sizePresets},
			"photo_upload": map[string]any{
				"enabled": s.Cfg.PhotoUploadEnabled, "usable": photoSt == 0, "reason": photoMsg,
				"max_bytes": s.Cfg.PhotoMaxBytes,
			},
			"templates": map[string]any{"enabled": s.Cfg.TemplatesEnabled, "builtins_loaded": tplBuiltins},
			"bg_replace": map[string]any{
				"enabled": s.Cfg.BgReplaceEnabled, "creative_available": s.Cfg.CreativePathAvailable(),
				"real_model_configured":     s.Cfg.BgRealModelConfigured(),
				"real_generation_completed": false,
			},
			"light_scene": map[string]any{
				"enabled": s.Cfg.LightSceneEnabled, "creative_available": s.Cfg.LightCreativePathAvailable(),
				"production_generation_passed": false, "billing_passed": false,
			},
			"subject_fidelity": map[string]any{
				"enabled":         s.Cfg.SubjectFidelityEnabled,
				"real_generation": "unknown",
			},
			"text_to_image": map[string]any{
				"enabled": s.Cfg.TextToImageEnabled, "photo_required": false,
				"billing_passed": false, "production_authorized": false, "show_image": false,
			},
			"showcase_video": map[string]any{
				"enabled": s.Cfg.ShowcaseVideoEnabled, "image_required": true,
				"camera_moves":   []string{"360", "scene"},
				"billing_passed": false, "production_authorized": false,
				"show_video": false, "play_still": false,
			},
		},
	}
	status := http.StatusOK
	if len(fatal) > 0 {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, body)
}
