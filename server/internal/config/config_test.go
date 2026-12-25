package config

import (
	"strings"
	"testing"
)

func setEnvs(t *testing.T, kv map[string]string) {
	t.Helper()
	for _, k := range []string{
		"PRODUCT_SERVER_ADDR", "PRODUCT_DB_PATH", "PRODUCT_INTERNAL_TOKEN", "PRODUCT_ORDER_INTERNAL_TOKEN",
		"PLATFORM_IDENTITY_BASE_URL", "PLATFORM_IDENTITY_APP_ID", "PLATFORM_IDENTITY_TOKEN", "PLATFORM_IDENTITY_ISSUER",
		"PLATFORM_IDENTITY_APP_HOST", "PLATFORM_IDENTITY_SSO_RETURN_TARGET",
		"PLATFORM_UPLOAD_BASE_URL", "PLATFORM_UPLOAD_TOKEN",
		"PLATFORM_TASK_BASE_URL", "PLATFORM_TASK_TOKEN",
		"PLATFORM_BILLING_BASE_URL", "PLATFORM_BILLING_TOKEN",
		"ECO_BILLING_ENABLED", "FEATURE_GENERATION_ENABLED",
		"FEATURE_PHOTO_UPLOAD", "PRODUCT_PHOTO_MAX_BYTES",
		"FEATURE_SIZE_ADAPT", "FEATURE_TEMPLATES", "FEATURE_SUBJECT_FIDELITY",
		"FEATURE_BG_REPLACE", "FEATURE_BG_CREATIVE", "PRODUCT_BG_MODEL_CREDENTIAL", "PRODUCT_BG_MODEL_URL", "PRODUCT_BG_MODEL",
		"TEXT_IMAGE_FIXTURE_REGISTER", "PRODUCT_TEXT_IMAGE_MODEL_CREDENTIAL", "PRODUCT_TEXT_IMAGE_MODEL_URL", "PRODUCT_TEXT_IMAGE_MODEL",
		"FEATURE_LIGHT_SCENE", "FEATURE_LIGHT_CREATIVE", "PRODUCT_LIGHT_MODEL_CREDENTIAL", "PRODUCT_LIGHT_MODEL_URL",
		"FEATURE_BG_PLATE_LOCK", "PRODUCT_FIDELITY_SAMPLES_DIR",
		"FEATURE_SELECTIVE_REVISION", "FEATURE_MOTION_PRODUCT",
		"PRODUCT_BILLING_CENTER_URL",
	} {
		t.Setenv(k, "")
	}
	for k, v := range kv {
		t.Setenv(k, v)
	}
}

func fullEnv() map[string]string {
	return map[string]string{
		"PRODUCT_INTERNAL_TOKEN":     "it-test",
		"PLATFORM_IDENTITY_BASE_URL": "http://127.0.0.1:18101",
		"PLATFORM_IDENTITY_APP_ID":   "product-image",
		"PLATFORM_IDENTITY_TOKEN":    "idtok",
		"PLATFORM_UPLOAD_BASE_URL":   "http://127.0.0.1:18104",
		"PLATFORM_UPLOAD_TOKEN":      "uptok",
		"PLATFORM_TASK_BASE_URL":     "http://127.0.0.1:18103",
		"PLATFORM_TASK_TOKEN":        "tasktok",
		"PLATFORM_BILLING_BASE_URL":  "http://127.0.0.1:18102",
		"PLATFORM_BILLING_TOKEN":     "billtok",
	}
}

func TestDefaultsAreSafe(t *testing.T) {
	setEnvs(t, nil)
	c := Load()
	if c.Addr != "127.0.0.1:18220" {
		t.Fatalf("Addr 默认应为 127.0.0.1:18220, got %q", c.Addr)
	}
	if c.DBPath != "./data/product-image.db" {
		t.Fatalf("DBPath 默认错误: %q", c.DBPath)
	}
	if c.IdentityAppHost != "product-image.modelxing.com" {
		t.Fatalf("IdentityAppHost 默认应为 product-image.modelxing.com, got %q", c.IdentityAppHost)
	}
	if c.IdentitySSOReturnTarget != "ti-product-image-web" {
		t.Fatalf("IdentitySSOReturnTarget 默认应为 ti-product-image-web, got %q", c.IdentitySSOReturnTarget)
	}
	if c.BillingEnabled || c.GenerationEnabled || c.SizeAdaptEnabled ||
		c.PhotoUploadEnabled || c.TemplatesEnabled || c.SubjectFidelityEnabled ||
		c.BgReplaceEnabled || c.BgCreativeEnabled || c.BgRealModelConfigured() || c.BgModelName != "" || c.BgModelReady() ||
		c.TextImageFixtureRegister || c.TextImageModelConfigured() || c.TextImageModelName != "" ||
		c.LightSceneEnabled || c.LightCreativeEnabled || c.LightRealModelConfigured() ||
		c.SelectiveRevisionEnabled || c.MotionProductEnabled {
		t.Fatal("全部登记制/能力开关默认必须全 off")
	}
	if len(c.FatalProblems()) == 0 {
		t.Fatal("空配置必须有致命问题")
	}
}

func TestBoolParsing(t *testing.T) {
	setEnvs(t, map[string]string{"ECO_BILLING_ENABLED": "1", "FEATURE_GENERATION_ENABLED": "true",
		"FEATURE_TEMPLATES": "1"})
	c := Load()
	if !c.BillingEnabled || !c.GenerationEnabled || !c.TemplatesEnabled {
		t.Fatal("1/true 应解析为 on")
	}
	setEnvs(t, map[string]string{"ECO_BILLING_ENABLED": "garbage"})
	if Load().BillingEnabled {
		t.Fatal("非法布尔应回退默认 off")
	}
}

func TestFatalProblemsNameEachMissingKey(t *testing.T) {
	setEnvs(t, nil)
	for _, k := range []string{"PRODUCT_INTERNAL_TOKEN", "PLATFORM_IDENTITY_BASE_URL", "PLATFORM_IDENTITY_APP_ID", "PLATFORM_IDENTITY_TOKEN"} {
		c := Load()
		found := false
		for _, p := range c.FatalProblems() {
			if strings.Contains(p, k) {
				found = true
			}
		}
		if !found {
			t.Fatalf("缺少 %s 时致命问题未点名该键: %v", k, c.FatalProblems())
		}
		t.Setenv(k, "x")
	}
}

func TestGenerationGateMatrix(t *testing.T) {
	// off → 明确中文原因
	setEnvs(t, fullEnv())
	c := Load()
	if st, msg := c.GenerationUsable(); st != 503 || !strings.Contains(msg, "FEATURE_GENERATION_ENABLED") {
		t.Fatalf("开关 off 应 503 且点名开关, got %d %q", st, msg)
	}
	// on 但缺 task 配置 → 点名缺失键
	t.Setenv("FEATURE_GENERATION_ENABLED", "1")
	t.Setenv("PLATFORM_TASK_BASE_URL", "")
	c = Load()
	if st, msg := c.GenerationUsable(); st != 503 || !strings.Contains(msg, "PLATFORM_TASK_BASE_URL") {
		t.Fatalf("缺 task 配置应 503 点名键, got %d %q", st, msg)
	}
	// on 且配置齐 → 放行
	t.Setenv("PLATFORM_TASK_BASE_URL", "http://127.0.0.1:18103")
	c = Load()
	if st, msg := c.GenerationUsable(); st != 0 {
		t.Fatalf("配置齐应放行, got %d %q", st, msg)
	}
}

func TestBillingGateMatrix(t *testing.T) {
	setEnvs(t, fullEnv())
	c := Load()
	if st, msg := c.BillingUsable(); st != 503 || !strings.Contains(msg, "ECO_BILLING_ENABLED") {
		t.Fatalf("计费开关 off 应 503 且点名开关, got %d %q", st, msg)
	}
	t.Setenv("ECO_BILLING_ENABLED", "1")
	t.Setenv("PLATFORM_BILLING_TOKEN", "")
	c = Load()
	if st, msg := c.BillingUsable(); st != 503 || !strings.Contains(msg, "PLATFORM_BILLING_TOKEN") {
		t.Fatalf("缺 billing 配置应 503 点名键, got %d %q", st, msg)
	}
	t.Setenv("PLATFORM_BILLING_TOKEN", "billtok")
	c = Load()
	if st, _ := c.BillingUsable(); st != 0 {
		t.Fatal("配置齐应放行")
	}
}

func TestFullConfigHasNoFatalProblems(t *testing.T) {
	setEnvs(t, fullEnv())
	if p := Load().FatalProblems(); len(p) != 0 {
		t.Fatalf("全配置不应有致命问题: %v", p)
	}
}

// D-A1:对端内部令牌只进回执投递头;缺省必须为空(空=不发 Authorization)。
func TestOrderInternalTokenEnv(t *testing.T) {
	setEnvs(t, nil)
	if tok := Load().OrderInternalToken; tok != "" {
		t.Fatalf("缺省必须为空(不发认证头), got %q", tok)
	}
	setEnvs(t, map[string]string{"PRODUCT_ORDER_INTERNAL_TOKEN": "peer-tok"})
	if tok := Load().OrderInternalToken; tok != "peer-tok" {
		t.Fatalf("PRODUCT_ORDER_INTERNAL_TOKEN 应读入, got %q", tok)
	}
}

// HUI-1697 FEAT-0198:照片上传登记制开关与大小上限(配置化)。
func TestPhotoUploadGateMatrix(t *testing.T) {
	setEnvs(t, fullEnv())
	c := Load()
	if c.PhotoUploadEnabled {
		t.Fatal("FEATURE_PHOTO_UPLOAD 默认必须 off")
	}
	if c.PhotoMaxBytes != 20<<20 {
		t.Fatalf("上传大小上限默认 20MB, got %d", c.PhotoMaxBytes)
	}
	if st, msg := c.PhotoUploadUsable(); st != 503 || !strings.Contains(msg, "FEATURE_PHOTO_UPLOAD") {
		t.Fatalf("开关 off 必须 503+原因, got %d %q", st, msg)
	}
	t.Setenv("FEATURE_PHOTO_UPLOAD", "1")
	c = Load()
	if st, msg := c.PhotoUploadUsable(); st != 0 {
		t.Fatalf("开关 on+上传服务齐备必须放行, got %d %q", st, msg)
	}
	t.Setenv("PLATFORM_UPLOAD_BASE_URL", "")
	t.Setenv("PLATFORM_UPLOAD_TOKEN", "")
	c = Load()
	if st, msg := c.PhotoUploadUsable(); st != 503 || !strings.Contains(msg, "PLATFORM_UPLOAD") {
		t.Fatalf("上传服务未配置必须 503+原因, got %d %q", st, msg)
	}
	t.Setenv("PLATFORM_UPLOAD_BASE_URL", "http://127.0.0.1:18104")
	t.Setenv("PRODUCT_PHOTO_MAX_BYTES", "1024")
	c = Load()
	if c.PhotoMaxBytes != 1024 {
		t.Fatalf("PRODUCT_PHOTO_MAX_BYTES 应可配置, got %d", c.PhotoMaxBytes)
	}
}

func TestBgModelNameEmptyCannotGenerate(t *testing.T) {
	const secret = "secret-bg-key"
	setEnvs(t, fullEnv())
	t.Setenv("PRODUCT_BG_MODEL_CREDENTIAL", secret)
	t.Setenv("PRODUCT_BG_MODEL_URL", "https://images.example/v1")
	t.Setenv("PRODUCT_BG_MODEL", "")
	c := Load()
	if c.BgModelName != "" || c.BgModelReady() {
		t.Fatal("空模型名不能出图")
	}
	for _, problem := range c.FatalProblems() {
		if strings.Contains(problem, secret) {
			t.Fatal("致命问题不能带上凭证")
		}
	}
	if _, msg := c.GenerationUsable(); strings.Contains(msg, secret) {
		t.Fatal("生成门不能带上凭证")
	}
	t.Setenv("PRODUCT_BG_MODEL", "qwen-image-2.0-pro")
	c = Load()
	if c.BgModelName != "qwen-image-2.0-pro" || !c.BgModelReady() {
		t.Fatal("凭证、地址和模型名都有才可调用背景模型")
	}
	t.Setenv("PRODUCT_BG_MODEL_URL", "")
	if Load().BgModelReady() {
		t.Fatal("缺地址不能出图")
	}
}
func TestSourceConfigDefaultsAndExplicitFlags(t *testing.T) {
	setEnvs(t, nil)
	for _, k := range []string{"FEATURE_SOURCE_IMAGES", "FEATURE_SOURCE_ORG_IMAGES", "PRODUCT_SOURCE_PRICING_VERSION", "PRODUCT_SOURCE_DOWNLOAD_HOSTS"} {
		t.Setenv(k, "")
	}
	c := Load()
	if c.SourceImagesEnabled || c.SourceOrgImagesEnabled || c.SourcePricingVersion != "" || c.SourceDownloadHosts != "" {
		t.Fatal("source default must be closed")
	}
	t.Setenv("FEATURE_SOURCE_IMAGES", "1")
	t.Setenv("FEATURE_SOURCE_ORG_IMAGES", "true")
	t.Setenv("PRODUCT_SOURCE_PRICING_VERSION", "explicit-price-v1")
	t.Setenv("PRODUCT_SOURCE_DOWNLOAD_HOSTS", "sample.oss-cn-hangzhou.aliyuncs.com")
	c = Load()
	if !c.SourceImagesEnabled || !c.SourceOrgImagesEnabled || c.SourcePricingVersion != "explicit-price-v1" || c.SourceDownloadHosts == "" {
		t.Fatal("explicit source config lost")
	}
	t.Setenv("FEATURE_SOURCE_IMAGES", "garbage")
	if Load().SourceImagesEnabled {
		t.Fatal("invalid source flag must remain closed")
	}
}

func TestPlateLockDefaultsOffAndReadsItsOwnEnv(t *testing.T) {
	setEnvs(t, nil)
	if c := Load(); c.BgPlateLockEnabled || c.FidelitySamplesDir != "" {
		t.Fatalf("plate lock must default off and unconfigured: %+v", c)
	}
	setEnvs(t, map[string]string{"FEATURE_BG_PLATE_LOCK": "1", "PRODUCT_FIDELITY_SAMPLES_DIR": "/opt/samples"})
	if c := Load(); !c.BgPlateLockEnabled || c.FidelitySamplesDir != "/opt/samples" {
		t.Fatalf("%+v", c)
	}
}

func TestBillingCenterEntryOnlyAcceptsPublicHTTPS(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"", ""},
		{"https://billing.example.com/center", "https://billing.example.com/center"},
		{"https://billing.example.com", ""},
		{"http://billing.example.com/center", ""},
		{"https://user:pass@billing.example.com/center", ""},
		{"https://billing.example.com:8443/center", ""},
		{"https://billing.example.com/center?next=x", ""},
		{"https://billing.example.com/center#x", ""},
		{"https://127.0.0.1/center", ""},
		{"https://localhost/center", ""},
		{"https://billing.invalid/center", ""},
		{"not a url", ""},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			c := Config{BillingCenterURL: tc.raw}
			if got := c.BillingCenterEntry(); got != tc.want {
				t.Fatalf("BillingCenterEntry(%q)=%q want %q", tc.raw, got, tc.want)
			}
		})
	}
}
