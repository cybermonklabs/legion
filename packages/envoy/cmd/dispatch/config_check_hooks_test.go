//go:build testhooks

package main

func init() {
	for name, tc := range testSettingConfigCheckCases {
		if _, found := configCheckCases[name]; found {
			panic("duplicate config check case for " + name)
		}
		configCheckCases[name] = tc
	}
	for name, exception := range testSettingTogetherUnnamed {
		if _, found := configCheckTogetherUnnamed[name]; found {
			panic("duplicate config check exception for " + name)
		}
		configCheckTogetherUnnamed[name] = exception
	}
}

var testSettingConfigCheckCases = map[string]configCheckCase{
	"DISPATCH_TEST_BROKER_IAM_URL":                     {"https://user:secret@iam.example", nil},
	"DISPATCH_TEST_SETTLE_DELAY":                       {"invalid-secret", nil},
	"DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD":           {"invalid-secret", nil},
	"DISPATCH_TEST_STREAM_KEEP_PERIOD":                 {"invalid-secret", nil},
	"DISPATCH_TEST_DELIVERY_COMMIT":                    {"invalid-secret", nil},
	"DISPATCH_TEST_ROUTE_DELAY":                        {"invalid-secret", nil},
	"DISPATCH_TEST_PLANT_ITEM":                         {"invalid-secret", nil},
	"DISPATCH_TEST_MARK_WAIT":                          {"invalid-secret", nil},
	"DISPATCH_TEST_UNRECORDED_MARK_TTL":                {"invalid-secret", nil},
	"DISPATCH_TEST_ROUTE_ROSTER_TTL":                   {"invalid-secret", nil},
	"DISPATCH_TEST_CREDENTIAL_CHECK":                   {"invalid-secret", nil},
	"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW":           {"invalid-secret", nil},
	"DISPATCH_TEST_DEFINE_BOUND":                       {"151s", nil},
	"DISPATCH_TEST_HORIZON_STALL_AFTER":                {"invalid-secret", nil},
	"DISPATCH_TEST_HORIZON_WARN_EVERY":                 {"invalid-secret", nil},
	"DISPATCH_TEST_EDIT_NOTICE_QUIET":                  {"invalid-secret", nil},
	"DISPATCH_TEST_CI_RECONCILE_INTERVAL":              {"invalid-secret", nil},
	"DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE":         {"invalid-secret", nil},
	"DISPATCH_TEST_DB_SIZE_RETRY":                      {"61s", nil},
	"DISPATCH_TEST_ROOM_QUERY_DEADLINE":                {"invalid-secret", nil},
	"DISPATCH_TEST_ROOM_REREAD":                        {"invalid-secret", nil},
	"DISPATCH_TEST_ROOM_OUTAGE_RENEWAL":                {"invalid-secret", nil},
	"DISPATCH_TEST_ROOM_OUTAGE_RENEWAL_PERIOD":         {"invalid-secret", nil},
	"DISPATCH_TEST_ROOM_DROP_LEGACY":                   {"invalid-secret", nil},
	"DISPATCH_TEST_STORE_DELIVERY_LIMIT":               {"invalid-secret", nil},
	"DISPATCH_TEST_INTAKE_TAKE_DEADLINE":               {"invalid-secret", nil},
	"DISPATCH_TEST_ENVOY_CALL_DEADLINE":                {"invalid-secret", nil},
	"DISPATCH_TEST_VERSION_PASS_INTERVAL":              {"invalid-secret", nil},
	"DISPATCH_TEST_TABLE_COPY_INTERVAL":                {"invalid-secret", nil},
	"DISPATCH_TEST_REDELIVERY_INTERVAL":                {"invalid-secret", nil},
	"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL":        {"invalid-secret", nil},
	"DISPATCH_TEST_CI_OVERDUE_AFTER":                   {"invalid-secret", nil},
	"DISPATCH_TEST_CI_REPAIR_PASS_LIMIT":               {"invalid-secret", nil},
	"DISPATCH_TEST_LEASE_INTERVAL":                     {"invalid-secret", nil},
	"DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY":     {"invalid-secret", nil},
	"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL":         {"invalid-secret", nil},
	"DISPATCH_TEST_SUGGESTION_OUTCOME_PERIOD":          {"invalid-secret", nil},
	"DISPATCH_TEST_PROCESS_HEARTBEAT":                  {"invalid-secret", nil},
	"DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT":         {"invalid-secret", nil},
	"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT":           {"123us", nil},
	"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT":           {"321ms", nil},
	"DISPATCH_TEST_BOOT_REPAIR_RETRY":                  {"not-a-duration", nil},
	"DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY":          {"11s", nil},
	"DISPATCH_TEST_SEARCH_INDEX_RETRY":                 {"62s", nil},
	"DISPATCH_TEST_LARGE_TABLE_BYTES":                  {"invalid-secret", nil},
	"DISPATCH_TEST_SMALL_INDEX_BUILD_BUDGET":           {"31s", nil},
	"DISPATCH_TEST_MIGRATIONS":                         {"invalid-secret", nil},
	"DISPATCH_TEST_INDEX_BUILD_RETRY":                  {"61s", nil},
	"DISPATCH_TEST_INDEX_BUILD_OVERDUE":                {"6h1s", nil},
	"DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY":          {"1h1s", nil},
	"DISPATCH_TEST_RETIRED_INDEXES":                    {"invalid-secret", nil},
	"DISPATCH_TEST_HTTP_DRAIN":                         {"543s", nil},
	"DISPATCH_TEST_HTTP_WHOLE_ANSWER_BOUND":            {"26s", nil},
	"DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT":             {"2345ms", nil},
	"DISPATCH_TEST_BOOT_PROBE_TIMEOUT":                 {"31s", nil},
	"DISPATCH_TEST_STOP_GRACE":                         {"31s", nil},
	"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT":        {"5678ms", nil},
	"DISPATCH_TEST_RATE_READING_BEFORE_RESET":          {"61s", nil},
	"DISPATCH_TEST_OIDC_DISCOVERY_RETRY":               {"2s", nil},
	"DISPATCH_TEST_OIDC_GIVE_UP":                       {"invalid-secret", nil},
	"DISPATCH_TEST_BROKER_TOKEN_GIVE_UP":               {"invalid-secret", nil},
	"DISPATCH_TEST_POOL_IDLE":                          {"invalid-secret", nil},
	"DISPATCH_TEST_HNSW_FREEZE_INTERVAL":               {"1h1ns", nil},
	"DISPATCH_TEST_HNSW_FREEZE_LOCK_TIMEOUT":           {"30001ms", nil},
	"DISPATCH_TEST_HNSW_FREEZE_THRESHOLD":              {"invalid-secret", nil},
	"DISPATCH_TEST_GOING_FROZEN_SEARCH_FILE":           {"invalid-secret", nil},
	"DISPATCH_TEST_RUM_INTAKE_ORIGIN":                  {"http://invalid-secret.example", nil},
	"DISPATCH_TEST_POOL_BUDGET":                        {"invalid-secret", nil},
	"DISPATCH_TEST_MODEL_URL":                          {"invalid-secret", nil},
	"DISPATCH_TEST_MODELS":                             {"invalid-secret", nil},
	"DISPATCH_TEST_MODELS_AZURE_ENDPOINT":              {"invalid-secret", withOverrides(azureFederated, map[string]string{"DISPATCH_TEST_MODELS": "grok-4.7=azure", "DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE": "60000"})},
	"DISPATCH_TEST_MODELS_AZURE_API_VERSION":           {"invalid-secret", nil},
	"DISPATCH_TEST_MODELS_AZURE_SCOPE":                 {"invalid-secret", nil},
	"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE":     {"invalid-secret", withOverrides(azureFederated, map[string]string{"DISPATCH_TEST_MODELS": "grok-4.7=azure", "DISPATCH_TEST_MODELS_AZURE_ENDPOINT": "https://models.example/models"})},
	"DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT":          {"http://outside.example", map[string]string{"DISPATCH_TEST_MODELS": "claude-haiku-5-5=anthropic", "DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE": "/var/run/model-gateway-key/key", "DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE": "40000"}},
	"DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE":          {"", map[string]string{"DISPATCH_TEST_MODELS": "claude-haiku-5-5=anthropic", "DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT": gatewayEndpoint, "DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE": "40000"}},
	"DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE": {"invalid-secret", map[string]string{"DISPATCH_TEST_MODELS": "claude-haiku-5-5=anthropic", "DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT": gatewayEndpoint, "DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE": "/var/run/model-gateway-key/key"}},
}

var testSettingTogetherUnnamed = map[string]configCheckException{
	"DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE": {[]string{"DISPATCH_TEST_MODELS", "DISPATCH_TEST_MODEL_URL"}, map[string]string{"DISPATCH_TEST_MODELS": ""},
		"unset, it is needed only by an anthropic model the list names beside no stand-in model"},
	"DISPATCH_TEST_MODELS_AZURE_API_VERSION": {[]string{"DISPATCH_TEST_MODELS"}, map[string]string{"DISPATCH_TEST_MODELS": "grok-4.7=azure"},
		"read by a listed azure kind, which takes any api-version, and refused as set by a list that leaves the kind out"},
	"DISPATCH_TEST_MODELS_AZURE_SCOPE": {[]string{"DISPATCH_TEST_MODELS", "DISPATCH_TEST_MODEL_URL"}, map[string]string{"DISPATCH_TEST_MODELS": "grok-4.7=azure", "DISPATCH_TEST_MODEL_URL": ""},
		"read by a listed azure kind beside no stand-in model, which takes any scope, and refused as set by a list that leaves the kind out or beside a stand-in"},
	"DISPATCH_COMMAND_BAR_MODEL_KEY_FILE": {[]string{"DISPATCH_TEST_MODEL_URL"}, map[string]string{"DISPATCH_TEST_MODEL_URL": "http://127.0.0.1:9040"},
		"unset, it is needed only beside no stand-in model, which a fix of a refused stand-in URL may set"},
}
