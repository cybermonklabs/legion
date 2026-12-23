//go:build testhooks

package main

// The config check cases of the rows dispatchd-test's table alone holds (settings_testhooks.go),
// and the exceptions they make in the all-at-once run, added to configCheckCases,
// configCheckFreeText and configCheckTogetherUnnamed as settings_writing_testhooks_test.go adds its
// reader cases. The cases and free-text marks build only with the tag because
// TestEverySettingRowHasAConfigCheckCase requires exactly one of them for each row of the settings
// table and none for a name the table lacks, and these rows are in the table only in the tagged
// build. Config check runs dispatchd-test in both builds of the tests (releaseCommand); the
// production build's refusal of each of these settings is
// TestTheProductionBuildRefusesEachTestSetting's.
func init() {
	addEachOnce(configCheckCases, testSettingConfigCheckCases, "case")
	configCheckFreeText = append(configCheckFreeText, testSettingFreeText...)
	addEachOnce(configCheckTogetherUnnamed, testSettingTogetherUnnamed, "exception")
}

// addEachOnce adds each entry of from to into, and panics naming the entry where into holds its
// name already.
func addEachOnce[V any](into, from map[string]V, entry string) {
	for name, value := range from {
		if _, found := into[name]; found {
			panic("duplicate config check " + entry + " for " + name)
		}
		into[name] = value
	}
}

var testSettingConfigCheckCases = map[string]configCheckCase{
	"DISPATCH_TEST_BROKER_IAM_URL":                     {"https://user:secret@iam.example", nil},
	"DISPATCH_TEST_SETTLE_DELAY":                       {"invalid-secret", nil},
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
	"DISPATCH_TEST_ROOM_QUERY_DEADLINE":                {"invalid-secret", nil},
	"DISPATCH_TEST_INTAKE_TAKE_DEADLINE":               {"invalid-secret", nil},
	"DISPATCH_TEST_ENVOY_CALL_DEADLINE":                {"invalid-secret", nil},
	"DISPATCH_TEST_DECISIONS_STEP_INTERVAL":            {"invalid-secret", nil},
	"DISPATCH_TEST_REDELIVERY_INTERVAL":                {"invalid-secret", nil},
	"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL":        {"invalid-secret", nil},
	"DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY":     {"invalid-secret", nil},
	"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL":         {"invalid-secret", nil},
	"DISPATCH_TEST_PROCESS_HEARTBEAT":                  {"invalid-secret", nil},
	"DISPATCH_TEST_COVERAGE_FILL_TIMEOUT":              {"invalid-secret", nil},
	"DISPATCH_TEST_COVERAGE_FILL_BACKOFF":              {"invalid-secret", nil},
	"DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT":         {"invalid-secret", nil},
	"DISPATCH_TEST_COVERAGE_FILL_FAILURES":             {"invalid-secret", nil},
	"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT":           {"123us", nil},
	"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT":           {"321ms", nil},
	"DISPATCH_TEST_BOOT_REPAIR_RETRY":                  {"not-a-duration", nil},
	"DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY":          {"11s", nil},
	"DISPATCH_TEST_SEARCH_INDEX_RETRY":                 {"62s", nil},
	"DISPATCH_TEST_HTTP_DRAIN":                         {"543s", nil},
	"DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT":             {"2345ms", nil},
	"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT":        {"5678ms", nil},
	"DISPATCH_TEST_RATE_READING_BEFORE_RESET":          {"61s", nil},
	"DISPATCH_TEST_OIDC_DISCOVERY_RETRY":               {"2s", nil},
	"DISPATCH_TEST_POOL_IDLE":                          {"invalid-secret", nil},
	"DISPATCH_TEST_HNSW_FREEZE_INTERVAL":               {"1h1ns", nil},
	"DISPATCH_TEST_HNSW_FREEZE_THRESHOLD":              {"invalid-secret", nil},
	"DISPATCH_TEST_GOING_FROZEN_SEARCH":                {"invalid-secret", nil},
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

// testSettingFreeText are dispatchd-test's rows whose reader refuses no value: DISPATCH_TEST_HOOKS,
// which it takes and ignores, and the flags whose reader only tests equality with 1.
var testSettingFreeText = []string{
	"DISPATCH_TEST_HOOKS",
	"DISPATCH_TEST_ROSTER_UNCACHED",
	"DISPATCH_TEST_EMBEDDER_OFF",
	"DISPATCH_TEST_CREATE_STAGED",
	"DISPATCH_TEST_RECONCILE_AT_START",
	"DISPATCH_TEST_HOLD_DECISIONS_STEP",
	"DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START",
	"DISPATCH_TEST_CI_RECONCILE_AT_START",
	"DISPATCH_TEST_MERGE_BOT_FAST",
	"DISPATCH_TEST_SEARCH_INDEX_BACKGROUND",
}

// testSettingTogetherUnnamed are the cases the all-at-once run does not require named once
// dispatchd-test's cases are set in it, proved as configCheckTogetherUnnamed's are.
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
