package main

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func releaseCommand(t *testing.T, env map[string]string, args ...string) *exec.Cmd {
	t.Helper()
	ctx := testwait.Context(t)
	home := t.TempDir()
	values := map[string]string{
		"HOME": home, "XDG_CONFIG_HOME": home, "XDG_DATA_HOME": home,
		"DATABASE_URL": "postgres://dispatch@127.0.0.1:5432/dispatch", "DISPATCH_AGENT_TOKEN": "agent-token",
		"DISPATCH_WEB_DIST": home,
	}
	maps.Copy(values, env)
	cmd := exec.CommandContext(ctx, cmdtest.Build(t, "envoy-dispatch", serverTag), args...)
	cmd.Dir = home
	for name, value := range values {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	return cmd
}

func runReleaseCommand(t *testing.T, env map[string]string, args ...string) (int, string, string) {
	t.Helper()
	cmd := releaseCommand(t, env, args...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, out.String(), errOut.String()
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		return exit.ExitCode(), out.String(), errOut.String()
	default:
		t.Fatalf("%v: %v\n%s%s", args, err, &out, &errOut)
		return -1, "", ""
	}
}

func requireConfigCheck(t *testing.T, env map[string]string, code int, want ...string) (string, string) {
	t.Helper()
	got, out, errOut := runReleaseCommand(t, env, "config", "check")
	if got != code {
		t.Errorf("config check: exit %d, want %d\n%s%s", got, code, out, errOut)
	}
	for _, text := range want {
		if !strings.Contains(out+errOut, text) {
			t.Errorf("config check did not print %q:\n%s%s", text, out, errOut)
		}
	}
	return out, errOut
}

func TestConfigCheckNamesEveryUnknownAndRemovedDispatchVariableInOneRun(t *testing.T) {
	t.Parallel()
	env := map[string]string{
		"DISPATCH_FOO": "secretvalue", "DISPATCH_PORT_FILE": "secretvalue",
		"DISPATCH_MERGE_BOT_RETRY_RECORD": "secretvalue",
	}
	want := []string{
		"DISPATCH_FOO: unknown", "DISPATCH_PORT_FILE: unknown", "DISPATCH_MERGE_BOT_RETRY_RECORD: unknown",
	}
	for _, row := range removedSettings {
		env[row.Name] = "secretvalue"
		want = append(want, row.Name+": removed", row.Replacement)
	}
	out, errOut := requireConfigCheck(t, env, 1, want...)
	if strings.Contains(out+errOut, "secretvalue") {
		t.Fatal("config check printed a setting value")
	}
	requireConfigCheck(t, map[string]string{"DISPATCH_FOO": "secretvalue"}, 1, "DISPATCH_FOO: unknown")
}

func TestConfigCheckIgnoresVariablesOutsideTheTable(t *testing.T) {
	t.Parallel()
	requireConfigCheck(t, map[string]string{
		"PATH": "unrelated-path", "KUBERNETES_SERVICE_HOST": "service", "PGPORT": "free",
		"AWS_REGION": "free", "GOMAXPROCS": "2", "TZ": "free", "ENVOY_UNRELATED": "free",
		"ENVOY_STREAM_MAX_BYTES": "no longer a byte count", "DISPATCH_MERGE_BOT_CI": "dispatch",
	}, 0, "OK")
}

type configCheckCase struct {
	value string
	also  map[string]string
}

// The DATABASE_URL case splits out "@" because the pre-push leak check refuses a whole
// Postgres URL with a user name and password.
const configCheckAt = "@"

var configCheckCases = map[string]configCheckCase{
	"DATABASE_URL":                               {"postgres://user:bad" + configCheckAt + "secret" + configCheckAt + "host/db", nil},
	"DISPATCH_CLICKHOUSE_URL":                    {"invalid-secret", map[string]string{"DISPATCH_CLICKHOUSE_SCHEMA_USER": "legion_schema"}},
	"DISPATCH_CLICKHOUSE_SCHEMA_USER":            {"invalid-secret", nil},
	"DISPATCH_CLICKHOUSE_READ_USER":              {"invalid-secret", nil},
	"DISPATCH_LARGE_FILE_STORAGE":                {"invalid-secret \x1b[2J", nil},
	"DISPATCH_FILE_STORE_BUCKET":                 {"gs://bucket/hidden-path", nil},
	"DISPATCH_DECISION_MODEL_ENDPOINT":           {"invalid-secret", map[string]string{"DISPATCH_DECISION_MODEL_TOKEN_FILE": "/fixture/decision"}},
	"DISPATCH_DECISION_MODEL_TOKEN_FILE":         {"", map[string]string{"DISPATCH_DECISION_MODEL_ENDPOINT": "https://decide.example"}},
	"DISPATCH_AGENT_TOKEN":                       {"duplicate duplicate", nil},
	"DISPATCH_IDENTITY":                          {"invalid-secret", nil},
	"DISPATCH_IAP_AUDIENCE":                      {"invalid-secret", map[string]string{"DISPATCH_IDENTITY": "iap", "DISPATCH_SIGNIN_DOMAIN": "example.com"}},
	"DISPATCH_SIGNIN_ISSUER":                     {"https://user:secret@issuer.example", nil},
	"DISPATCH_SIGNIN_CLIENT_ID":                  {"invalid-secret", map[string]string{"DISPATCH_IDENTITY": "iap", "DISPATCH_IAP_AUDIENCE": testIAPAudience, "DISPATCH_SIGNIN_DOMAIN": "example.com"}},
	"DISPATCH_SIGNIN_CLIENT_SECRET":              {"invalid-secret", map[string]string{"DISPATCH_IDENTITY": "iap", "DISPATCH_IAP_AUDIENCE": testIAPAudience, "DISPATCH_SIGNIN_DOMAIN": "example.com"}},
	"DISPATCH_SIGNIN_GROUP":                      {"invalid-secret", map[string]string{"DISPATCH_SIGNIN_ISSUER": googleIssuer, "DISPATCH_SIGNIN_CLIENT_ID": "app", "DISPATCH_SIGNIN_CLIENT_SECRET": "secret"}},
	"DISPATCH_SIGNIN_DOMAIN":                     {"INVALID-SECRET.example", map[string]string{"DISPATCH_IDENTITY": "iap", "DISPATCH_IAP_AUDIENCE": testIAPAudience}},
	"DISPATCH_IDENTITY_HEADER_TRUSTED":           {"invalid-secret", map[string]string{"DISPATCH_IDENTITY": "header:X-Dispatch-User"}},
	"DISPATCH_LISTEN_HOST":                       {"invalid-secret", map[string]string{"DISPATCH_DEV_SIGNIN": "1", "DISPATCH_SERVER_URL": "http://localhost"}},
	"DISPATCH_PORT":                              {"invalid-secret", nil},
	"DISPATCH_LISTEN_FD":                         {"invalid-secret", nil},
	"DISPATCH_PPROF_PORT":                        {"invalid-secret", nil},
	"DISPATCH_MAX_LIVE_ROOMS":                    {"invalid-secret", nil},
	"DISPATCH_MAX_DOC_CONNECTIONS":               {"invalid-secret", nil},
	"XDG_CONFIG_HOME":                            {"invalid-path", nil},
	"DISPATCH_SERVER_URL":                        {"https://example.com/invalid-secret", nil},
	"DISPATCH_SERVED_ORIGINS":                    {"https://example.com/invalid-secret", nil},
	"DISPATCH_FORMER_ORIGINS":                    {"https://example.com/invalid-secret", nil},
	"DISPATCH_CONVERSATION_FRAME_ORIGINS":        {"http://invalid-secret.example", nil},
	"DISPATCH_TRUSTED_PROXY_RANGES":              {"invalid-secret", nil},
	"NATS_URLS":                                  {"http://invalid-secret.example", nil},
	"NATS_NKEY_SEED":                             {"invalid-secret", nil},
	"NATS_SERVICE_TOKEN_FILE":                    {"unread-on-purpose", map[string]string{"NATS_SERVICE_GOOGLE_AUDIENCE": "audience"}},
	"NATS_SERVICE_GOOGLE_AUDIENCE":               {"\t", nil},
	"ENVOY_NATS_SOCKS5_PROXY":                    {"invalid-secret", map[string]string{"ENVOY_ALLOW_REMOTE_NATS": "1"}},
	"ENVOY_NATS_REPLICAS":                        {"invalid-secret", nil},
	"DISPATCH_MERGE_WINDOW_REPOS":                {"invalid-secret", nil},
	"DISPATCH_MERGE_WINDOW_WORKER_URL":           {"https://user:secret@worker.example", nil},
	"DISPATCH_MERGE_WINDOW_QUEUE_CAPS":           {"invalid-secret", nil},
	"DISPATCH_MERGE_BOT_MODES":                   {"invalid-secret", nil},
	"DISPATCH_MERGE_BOT_GROUP_SIZES":             {"invalid-secret", nil},
	"DISPATCH_MERGE_BOT_STACKS":                  {"invalid-secret", nil},
	"DISPATCH_BROKER_URL":                        {"invalid-secret", map[string]string{"DISPATCH_BROKER_PROXY_URL": "https://proxy.example", "DISPATCH_BROKER_CA_FILE": "unread-on-purpose"}},
	"DISPATCH_BROKER_PROXY_URL":                  {"https://user:secret@proxy.example", map[string]string{"DISPATCH_BROKER_URL": "https://broker.example", "DISPATCH_BROKER_CA_FILE": "unread-on-purpose"}},
	"DISPATCH_BROKER_CA_FILE":                    {"/nonexistent/invalid-secret.pem", map[string]string{"DISPATCH_BROKER_URL": "https://broker.example", "DISPATCH_BROKER_PROXY_URL": "https://proxy.example"}},
	"DISPATCH_TEST_BROKER_IAM_URL":               {"https://user:secret@iam.example", nil},
	"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK":       {"invalid-secret", nil},
	"DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID":      {"invalid-secret", map[string]string{"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK": "dispatch-approval"}},
	"DISPATCH_MERGE_GROUP_CANCELS":               {"invalid-secret", nil},
	"DISPATCH_CANCEL_APP_CLIENT_ID":              {"", map[string]string{"DISPATCH_CANCEL_APP_ID": "4242", "DISPATCH_CANCEL_APP_PEM_B64": "invalid-secret"}},
	"DISPATCH_CANCEL_APP_ID":                     {"invalid-secret", map[string]string{"DISPATCH_CANCEL_APP_CLIENT_ID": "client", "DISPATCH_CANCEL_APP_PEM_B64": "invalid-secret"}},
	"DISPATCH_CANCEL_APP_PEM_B64":                {"invalid-secret", map[string]string{"DISPATCH_CANCEL_APP_CLIENT_ID": "client", "DISPATCH_CANCEL_APP_ID": "4242"}},
	"ENVOY_URL":                                  {"https://user:secret@issuer.example", nil},
	"ENVOY_ACCOUNT_TOKEN_FILE":                   {"unread-on-purpose", map[string]string{"ENVOY_ACCOUNT_GOOGLE_AUDIENCE": "audience"}},
	"ENVOY_ACCOUNT_GOOGLE_AUDIENCE":              {"invalid-secret", map[string]string{"ENVOY_ACCOUNT_TOKEN_FILE": "unread-on-purpose"}},
	"ENVOY_SESSION_LIVE_WINDOW":                  {"-6572ms", nil},
	"ENVOY_SESSION_GONE_HORIZON":                 {"-6572ms", nil},
	"DISPATCH_PROJECT_OWNER_FALLBACK":            {"invalid-secret", nil},
	"DISPATCH_SPEC_ROOTS":                        {"invalid-secret", nil},
	"DISPATCH_PARENT_STATUS_RULE_PROJECTS":       {"invalid-secret", nil},
	"DISPATCH_MIGRATE_STEP":                      {"invalid-secret", nil},
	"DISPATCH_APP_PEM_B64":                       {"invalid-secret", map[string]string{"DISPATCH_APP_CLIENT_ID": "client"}},
	"DISPATCH_APP_ID":                            {"invalid-secret", map[string]string{"DISPATCH_APP_CLIENT_ID": "client"}},
	"DISPATCH_VERDICT_APP_ID":                    {"invalid-secret", nil},
	"DISPATCH_GITHUB_API_BASE":                   {"https://user:secret@github.example", nil},
	"DISPATCH_GITHUB_WEB_ORIGIN":                 {"https://example.com/invalid-secret", nil},
	"DISPATCH_GITHUB_LINK_CALLBACK_URL":          {"https://user:secret@callback.example/auth/github/callback", nil},
	"DISPATCH_REDELIVERY_HOOK":                   {"invalid.secret", nil},
	"DISPATCH_LEGION_STATE_TOKEN_URLS":           {"invalid-secret", nil},
	"DISPATCH_SIGNING_KEY":                       {"duplicate duplicate", nil},
	"DISPATCH_OIDC_ISSUER":                       {"https://user:secret@issuer.example", map[string]string{"DISPATCH_OIDC_AUDIENCE": "agents"}},
	"DISPATCH_OIDC_AUDIENCE":                     {"", map[string]string{"DISPATCH_OIDC_ISSUER": "https://issuer.example"}},
	"DISPATCH_PROJECT_REPOSITORY_READERS":        {"invalid-secret=other", nil},
	"DISPATCH_ACCESS_ACCOUNTS":                   {"invalid-secret=other", nil},
	"DISPATCH_ADMINS":                            {"invalid-secret", nil},
	"DISPATCH_EXCLUSION_ROSTER_READERS":          {"invalid-secret", nil},
	"DISPATCH_AGENT_SECRETS_URL":                 {"https://example.com/invalid-secret", nil},
	"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE":  {"", map[string]string{"DISPATCH_AGENT_SECRETS_URL": "https://broker.example"}},
	"DISPATCH_PROOF_ORIGINS":                     {"https://example.com/invalid-secret", nil},
	"DISPATCH_SEARCH_FILL":                       {"invalid-secret", nil},
	"DISPATCH_SEARCH_HEDGE_AFTER":                {"invalid-secret", nil},
	"DISPATCH_TEXT_TREE_FILL":                    {"invalid-secret", nil},
	"DISPATCH_MEANING_FILL_DUTY":                 {"invalid-secret", nil},
	"DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND": {"invalid-secret", nil},
	"DISPATCH_ISSUE_CREATE_SCOPE":                {"invalid-secret", nil},
	"DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS":      {"invalid-secret", nil},
	"DISPATCH_EMBEDDER":                          {"invalid-secret", nil},
	"DISPATCH_AZURE_EMBED_ENDPOINT":              {"invalid-secret", map[string]string{"DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "100", "DISPATCH_AZURE_EMBED_KEY": "key"}},
	"DISPATCH_AZURE_EMBED_DEPLOYMENT":            {"invalid-secret", nil},
	"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE":     {"invalid-secret", map[string]string{"DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_ENDPOINT": "https://example.com", "DISPATCH_AZURE_EMBED_KEY": "key"}},
	"DISPATCH_AZURE_EMBED_KEY":                   {"invalid-secret", nil},
	"DISPATCH_AZURE_TENANT_ID":                   {"invalid-secret", nil},
	"DISPATCH_AZURE_CLIENT_ID":                   {"invalid-secret", nil},
	"DISPATCH_AZURE_FEDERATED_TOKEN_FILE":        {"unread-on-purpose", nil},
	"DISPATCH_API_V1_END":                        {"invalid-secret", nil},
	"DISPATCH_DEV_SIGNIN":                        {"invalid-secret", nil},
	"DISPATCH_DEV_SIGNIN_SHARED_KEY":             {"invalid-secret", nil},
	"DISPATCH_DEV_EMBEDDER":                      {"invalid-secret", nil},
	"DISPATCH_TEST_SETTLE_DELAY":                 {"invalid-secret", nil},
	"DISPATCH_TEST_MARK_WAIT":                    {"invalid-secret", nil},
	"DISPATCH_TEST_UNRECORDED_MARK_TTL":          {"invalid-secret", nil},
	"DISPATCH_TEST_ROUTE_ROSTER_TTL":             {"invalid-secret", nil},
	"DISPATCH_TEST_CREDENTIAL_CHECK":             {"invalid-secret", nil},
	"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW":     {"invalid-secret", nil},
	"DISPATCH_TEST_DEFINE_BOUND":                 {"151s", nil},
	"DISPATCH_TEST_HORIZON_STALL_AFTER":          {"invalid-secret", nil},
	"DISPATCH_TEST_HORIZON_WARN_EVERY":           {"invalid-secret", nil},
	"DISPATCH_TEST_EDIT_NOTICE_QUIET":            {"invalid-secret", nil},
	"DISPATCH_TEST_ROSTER_UNCACHED":              {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
	"DISPATCH_TEST_EMBEDDER_OFF":                 {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
	"DISPATCH_TEST_CREATE_STAGED":                {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
	"DISPATCH_TEST_RECONCILE_AT_START":           {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
	"DISPATCH_TEST_HOLD_DECISIONS_STEP":          {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
	"DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START": {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
	"DISPATCH_TEST_CI_RECONCILE_AT_START":        {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
	"DISPATCH_TEST_MERGE_BOT_FAST":               {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
	"DISPATCH_TEST_SEARCH_INDEX_BACKGROUND":      {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
	"DISPATCH_TEST_CI_RECONCILE_INTERVAL":        {"invalid-secret", nil},
	"DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE":   {"invalid-secret", nil},
	"DISPATCH_TEST_ROOM_QUERY_DEADLINE":          {"invalid-secret", nil},
	"DISPATCH_TEST_INTAKE_TAKE_DEADLINE":         {"invalid-secret", nil},
	"DISPATCH_TEST_ENVOY_CALL_DEADLINE":          {"invalid-secret", nil},
	"DISPATCH_TEST_DECISIONS_STEP_INTERVAL":      {"invalid-secret", nil},
	"DISPATCH_TEST_REDELIVERY_INTERVAL":          {"invalid-secret", nil},
	"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL":  {"invalid-secret", nil},
	"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL":   {"invalid-secret", nil},
	"DISPATCH_TEST_PROCESS_HEARTBEAT":            {"invalid-secret", nil},
	"DISPATCH_TEST_COVERAGE_FILL_TIMEOUT":        {"invalid-secret", nil},
	"DISPATCH_TEST_COVERAGE_FILL_BACKOFF":        {"invalid-secret", nil},
	"DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT":   {"invalid-secret", nil},
	"DISPATCH_TEST_COVERAGE_FILL_FAILURES":       {"invalid-secret", nil},
	"DISPATCH_TEST_DELIVERY_COMMIT":              {"invalid-secret", nil},
	"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT":     {"123us", nil},
	"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT":     {"321ms", nil},
	"DISPATCH_TEST_BOOT_REPAIR_RETRY":            {"not-a-duration", nil},
	"DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY":    {"11s", nil},
	"DISPATCH_TEST_SEARCH_INDEX_RETRY":           {"62s", nil},
	"DISPATCH_TEST_HTTP_DRAIN":                   {"543s", nil},
	"DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT":       {"2345ms", nil},
	"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT":  {"5678ms", nil},
	"DISPATCH_TEST_RATE_READING_BEFORE_RESET":    {"61s", nil},
	"DISPATCH_TEST_OIDC_DISCOVERY_RETRY":         {"2s", nil},
	"DISPATCH_TEST_POOL_IDLE":                    {"invalid-secret", nil},
	"DISPATCH_TEST_HNSW_FREEZE_INTERVAL":         {"1h1ns", nil},
	"DISPATCH_TEST_HNSW_FREEZE_THRESHOLD":        {"invalid-secret", nil},
	"DISPATCH_TEST_GOING_FROZEN_SEARCH":          {"invalid-secret", nil},
	"DISPATCH_TEST_RUM_INTAKE_ORIGIN":            {"http://invalid-secret.example", nil},
	"DISPATCH_CLOSE_PULL_REQUESTS":               {"invalid-secret", nil},

	"DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY": {"invalid-secret", nil},

	// The rows of settings_writing.go and settings_command_bar.go and the test pool budget. Each
	// case sets the group its row belongs to whole, except for the row it refuses.
	"DISPATCH_TEST_POOL_BUDGET":                        {"invalid-secret", nil},
	"DISPATCH_REVIEWER_RULES":                          {"invalid-secret", nil},
	"DISPATCH_REWRITE_DEFINE_MODEL_KIND":               {"invalid-secret", nil},
	"DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT":           {"http://outside.example", groupWithout(anthropicGroup(rewriteDefineModel, nil), rewriteDefineModel+"ENDPOINT")},
	"DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT":         {"", groupWithout(anthropicGroup(rewriteDefineModel, nil), rewriteDefineModel+"DEPLOYMENT")},
	"DISPATCH_REWRITE_DEFINE_MODEL_API_VERSION":        {"invalid-secret", anthropicGroup(rewriteDefineModel, nil)},
	"DISPATCH_REWRITE_DEFINE_MODEL_SCOPE":              {"invalid-secret", anthropicGroup(rewriteDefineModel, nil)},
	"DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE":           {"invalid-secret", azureGroup(rewriteDefineModel, nil)},
	"DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE":  {"invalid-secret", groupWithout(anthropicGroup(rewriteDefineModel, nil), rewriteDefineModel+"TOKENS_PER_MINUTE")},
	"DISPATCH_COMMAND_BAR_MODEL_KIND":                  {"invalid-secret", nil},
	"DISPATCH_COMMAND_BAR_MODEL_ENDPOINT":              {"http://outside.example", groupWithout(anthropicGroup(commandBarModel, nil), commandBarModel+"ENDPOINT")},
	"DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT":            {"", groupWithout(anthropicGroup(commandBarModel, nil), commandBarModel+"DEPLOYMENT")},
	"DISPATCH_COMMAND_BAR_MODEL_KEY_FILE":              {"", groupWithout(anthropicGroup(commandBarModel, nil), commandBarModel+"KEY_FILE")},
	"DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE":     {"invalid-secret", groupWithout(anthropicGroup(commandBarModel, nil), commandBarModel+"TOKENS_PER_MINUTE")},
	"DISPATCH_MODEL_DEPLOYMENT_QUOTAS":                 {"invalid-secret", nil},
	"DISPATCH_TEST_MODEL_URL":                          {"invalid-secret", nil},
	"DISPATCH_TEST_MODELS":                             {"invalid-secret", nil},
	"DISPATCH_TEST_MODELS_AZURE_ENDPOINT":              {"invalid-secret", withOverrides(azureFederated, map[string]string{"DISPATCH_TEST_MODELS": "grok-4.7=azure", "DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE": "60000"})},
	"DISPATCH_TEST_MODELS_AZURE_API_VERSION":           {"invalid-secret", nil},
	"DISPATCH_TEST_MODELS_AZURE_SCOPE":                 {"invalid-secret", nil},
	"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE":     {"invalid-secret", withOverrides(azureFederated, map[string]string{"DISPATCH_TEST_MODELS": "grok-4.7=azure", "DISPATCH_TEST_MODELS_AZURE_ENDPOINT": "https://models.example/models"})},
	"DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT":          {"http://outside.example", map[string]string{"DISPATCH_TEST_MODELS": "claude-haiku-5-5=anthropic", "DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE": "/var/run/model-gateway-key/key", "DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE": "40000"}},
	"DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE":          {"", map[string]string{"DISPATCH_TEST_MODELS": "claude-haiku-5-5=anthropic", "DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT": gatewayEndpoint, "DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE": "40000"}},
	"DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE": {"invalid-secret", map[string]string{"DISPATCH_TEST_MODELS": "claude-haiku-5-5=anthropic", "DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT": gatewayEndpoint, "DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE": "/var/run/model-gateway-key/key"}},

	"DISPATCH_GITHUB_READ_BROKER_PROFILE": {"", map[string]string{
		"DISPATCH_GITHUB_READ_REPOSITORY": comparisonTestRepo, "DISPATCH_GITHUB_READ_BROKER_SERVICE": comparisonTestService,
		"DISPATCH_AGENT_SECRETS_URL": "https://broker.example", "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": "unused-projection",
	}},
	"DISPATCH_GITHUB_READ_REPOSITORY": {"invalid-secret", map[string]string{
		"DISPATCH_GITHUB_READ_BROKER_PROFILE": comparisonTestProfile, "DISPATCH_GITHUB_READ_BROKER_SERVICE": comparisonTestService,
		"DISPATCH_AGENT_SECRETS_URL": "https://broker.example", "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": "unused-projection",
	}},
	"DISPATCH_GITHUB_READ_BROKER_SERVICE": {"invalid-secret/service", map[string]string{
		"DISPATCH_GITHUB_READ_BROKER_PROFILE": comparisonTestProfile, "DISPATCH_GITHUB_READ_REPOSITORY": comparisonTestRepo,
		"DISPATCH_AGENT_SECRETS_URL": "https://broker.example", "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": "unused-projection",
	}},
}

// groupWithout is group with the setting name left out, for a case that sets that setting itself.
func groupWithout(group map[string]string, name string) map[string]string {
	rest := maps.Clone(group)
	delete(rest, name)
	return rest
}

// These rows do not refuse a value in their boot reader. Some are flags whose
// reader only tests equality; others are paths the caller reads at use time, or
// a secret taken as written. The browser RUM rows turn RUM
// off with a warning when their set is incomplete. DISPATCH_SIGNIN_WORKSPACE_DOMAINS,
// DISPATCH_NATIVE_REMOVAL_STEP and DISPATCH_PUSH_VAPID_KEY have no reader.
var configCheckFreeText = strings.Fields(`
ENVOY_ALLOW_REMOTE_NATS
DISPATCH_NATS_DISABLED ENVOY_TOKEN DISPATCH_NEW_ISSUE_LABEL DISPATCH_NEW_ISSUE_SESSION
DISPATCH_APP_CLIENT_ID DISPATCH_REVIEWER_APP_ID DISPATCH_APP_SLUG DISPATCH_APP_NAME
DISPATCH_INSECURE_COOKIE DISPATCH_WEB_DIST DISPATCH_TEST_HOOKS
DISPATCH_RUM_APPLICATION_ID DISPATCH_RUM_CLIENT_TOKEN DISPATCH_RUM_SITE DISPATCH_RUM_ENV
DISPATCH_DECISION_MODEL
DISPATCH_GITHUB_LINK_CLIENT_SECRET DISPATCH_LEGION_STATE_TOKEN_DIR DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD
DISPATCH_CLICKHOUSE_READ_PASSWORD
DISPATCH_SIGNIN_WORKSPACE_DOMAINS DISPATCH_NATIVE_REMOVAL_STEP DISPATCH_PUSH_VAPID_KEY
`)

func TestEverySettingRowHasAConfigCheckCase(t *testing.T) {
	t.Parallel()
	rows := make(map[string]int)
	for name := range configCheckCases {
		rows[name]++
	}
	for _, name := range configCheckFreeText {
		rows[name]++
	}
	for _, s := range settings() {
		if rows[s.Name] != 1 {
			t.Errorf("%s: %d config check cases or free-text marks, want exactly one", s.Name, rows[s.Name])
		}
		delete(rows, s.Name)
	}
	for name := range rows {
		t.Errorf("%s: config check case names no settings row", name)
	}
}

func TestConfigCheckNamesEachInvalidSettingWithoutItsValue(t *testing.T) {
	t.Parallel()
	for name, tc := range configCheckCases {
		t.Run(name, func(t *testing.T) {
			env := map[string]string{"DISPATCH_TEST_HOOKS": "1", name: tc.value}
			maps.Copy(env, tc.also)
			out, errOut := requireConfigCheck(t, env, 1, name+":")
			if tc.value != "" && strings.Contains(out+errOut, tc.value) {
				t.Error("config check printed a setting value")
			}
		})
	}
}

// configCheckException is a case TestConfigCheckNamesEveryCaseInOneRun does not require named,
// since whether its value is refused depends on its governing settings. fix holds values of some of
// them under which the case's value is taken, a value of "" unsetting the setting, and why says
// how they decide it.
type configCheckException struct {
	governing []string
	fix       map[string]string
	why       string
}

// configCheckTogetherUnnamed are the cases neither all-at-once run requires named. Each is refused
// in its own case only by what its governing settings say there, and in the all-at-once runs they
// say otherwise: most hold another case's refused value, which a fix may change so that this
// case's value is taken, as fix does; ENVOY_ALLOW_REMOTE_NATS and DISPATCH_CLICKHOUSE_URL hold a
// value the run sets for another case, under which this case's value is taken in the run. The test
// proves each: with fix applied to the run's settings config check still refuses, but names neither
// the case nor any setting fix sets, and its own case, which names it, names none of its governing
// settings.
var configCheckTogetherUnnamed = map[string]configCheckException{
	"DISPATCH_AZURE_EMBED_DEPLOYMENT": {[]string{"DISPATCH_DEV_EMBEDDER", "DISPATCH_EMBEDDER"}, map[string]string{"DISPATCH_DEV_EMBEDDER": "", "DISPATCH_EMBEDDER": "azure"},
		"read under the azure place alone, which takes any deployment name, and refused as set under the others"},
	"DISPATCH_AZURE_TENANT_ID": {configCheckSignInGoverning, map[string]string{"DISPATCH_REWRITE_DEFINE_MODEL_KIND": "azure"},
		"taken as any value by Rewrite and Define's group and the test models where one of them reads the shared Azure sign-in, and by the azure embedder beside no Azure embedding key, and refused as set where none of them reads it"},
	"DISPATCH_AZURE_CLIENT_ID": {configCheckSignInGoverning, map[string]string{"DISPATCH_REWRITE_DEFINE_MODEL_KIND": "azure"},
		"taken as any value by Rewrite and Define's group and the test models where one of them reads the shared Azure sign-in, and by the azure embedder beside no Azure embedding key, and refused as set where none of them reads it"},
	"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": {configCheckSignInGoverning, map[string]string{"DISPATCH_REWRITE_DEFINE_MODEL_KIND": "azure"},
		"read at each sign-in only by Rewrite and Define's group and the test models where one of them reads the shared Azure sign-in, and by the azure embedder beside no Azure embedding key, and refused as set where none of them reads it"},
	"DISPATCH_REWRITE_DEFINE_MODEL_API_VERSION": {[]string{"DISPATCH_REWRITE_DEFINE_MODEL_KIND"}, map[string]string{"DISPATCH_REWRITE_DEFINE_MODEL_KIND": "azure"},
		"read by an azure group, which takes any api-version, and refused as set by an anthropic one"},
	"DISPATCH_REWRITE_DEFINE_MODEL_SCOPE": {[]string{"DISPATCH_REWRITE_DEFINE_MODEL_KIND", "DISPATCH_TEST_MODEL_URL"}, map[string]string{"DISPATCH_REWRITE_DEFINE_MODEL_KIND": "azure", "DISPATCH_TEST_MODEL_URL": ""},
		"read by an azure group beside no stand-in model, which takes any scope, and refused as set by an anthropic group or beside a stand-in"},
	"DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE": {[]string{"DISPATCH_REWRITE_DEFINE_MODEL_KIND", "DISPATCH_TEST_MODEL_URL"}, map[string]string{"DISPATCH_REWRITE_DEFINE_MODEL_KIND": "anthropic", "DISPATCH_TEST_MODEL_URL": ""},
		"read by an anthropic group beside no stand-in model, which reads the file at each call only, and refused as set by an azure group or beside a stand-in"},
	"DISPATCH_SIGNIN_CLIENT_ID": {[]string{"DISPATCH_IDENTITY", "DISPATCH_DEV_SIGNIN"}, map[string]string{"DISPATCH_IDENTITY": "cookie"},
		"taken by cookie identity without dev sign-in, and refused as set by iap and header identity, and by dev sign-in beside a sign-in issuer"},
	"DISPATCH_SIGNIN_CLIENT_SECRET": {[]string{"DISPATCH_IDENTITY", "DISPATCH_DEV_SIGNIN"}, map[string]string{"DISPATCH_IDENTITY": "cookie"},
		"taken by cookie identity without dev sign-in, and refused as set by iap and header identity, and by dev sign-in beside a sign-in issuer"},
	"DISPATCH_SIGNIN_GROUP": {[]string{"DISPATCH_IDENTITY", "DISPATCH_SIGNIN_DOMAIN", "DISPATCH_SIGNIN_ISSUER", "DISPATCH_DEV_SIGNIN"},
		map[string]string{"DISPATCH_IDENTITY": "cookie", "DISPATCH_SIGNIN_DOMAIN": "", "DISPATCH_SIGNIN_ISSUER": "https://issuer.example"},
		"taken by cookie identity beside no domain and an issuer other than Google's, and refused by it beside a domain of its shape or Google's issuer, as set by iap and header identity, and by dev sign-in beside an issuer"},
	"DISPATCH_IDENTITY_HEADER_TRUSTED": {[]string{"DISPATCH_IDENTITY"}, map[string]string{"DISPATCH_IDENTITY": "cookie"},
		"read by header identity alone, which refuses any value but 1, and left unread by the others"},
	"DISPATCH_LISTEN_HOST": {[]string{"DISPATCH_DEV_SIGNIN", "DISPATCH_LISTEN_FD"}, map[string]string{"DISPATCH_DEV_SIGNIN": "", "DISPATCH_LISTEN_FD": ""},
		"refused only by dev sign-in, which takes a loopback host alone, and beside an inherited socket, which takes the socket's own IP alone; with neither, any host is taken"},
	"DISPATCH_DEV_SIGNIN_SHARED_KEY": {[]string{"DISPATCH_DEV_SIGNIN"}, map[string]string{"DISPATCH_DEV_SIGNIN": "1"},
		"taken as any key by dev sign-in, and refused as set without it"},
	"DISPATCH_PROJECT_REPOSITORY_READERS": {[]string{"DISPATCH_OIDC_ISSUER"}, map[string]string{"DISPATCH_OIDC_ISSUER": "other=https://issuer.example"},
		"the issuer its entry names is judged against DISPATCH_OIDC_ISSUER's issuers alone, so a list naming that issuer takes it"},
	"DISPATCH_ACCESS_ACCOUNTS": {[]string{"DISPATCH_OIDC_ISSUER"}, map[string]string{"DISPATCH_OIDC_ISSUER": "other=https://issuer.example"},
		"the issuer its entry names is judged against DISPATCH_OIDC_ISSUER's issuers alone, so a list naming that issuer takes it"},
	"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": {[]string{"DISPATCH_AGENT_SECRETS_URL"}, map[string]string{"DISPATCH_AGENT_SECRETS_URL": ""},
		"unset, it is needed only beside a broker URL"},
	"DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE": {[]string{"DISPATCH_TEST_MODELS", "DISPATCH_TEST_MODEL_URL"}, map[string]string{"DISPATCH_TEST_MODELS": ""},
		"unset, it is needed only by an anthropic model the list names beside no stand-in model"},
	"DISPATCH_CLICKHOUSE_SCHEMA_USER": {[]string{"DISPATCH_CLICKHOUSE_URL"}, map[string]string{"DISPATCH_CLICKHOUSE_URL": "https://clickhouse.example"},
		"refused only without a URL, which the URL's own case sets in the run, and taken as any user beside one"},
	"DISPATCH_CLICKHOUSE_READ_USER": {[]string{"DISPATCH_CLICKHOUSE_URL"}, map[string]string{"DISPATCH_CLICKHOUSE_URL": "https://clickhouse.example"},
		"refused only without a URL, which the URL's own case sets in the run, and taken as any user beside one"},
	"NATS_URLS": {[]string{"ENVOY_ALLOW_REMOTE_NATS"}, map[string]string{"ENVOY_ALLOW_REMOTE_NATS": "1"},
		"a remote server is refused only without ENVOY_ALLOW_REMOTE_NATS=1, which the run holds as a companion of ENVOY_NATS_SOCKS5_PROXY's case"},
	"DISPATCH_CANCEL_APP_CLIENT_ID": {[]string{"DISPATCH_CANCEL_APP_ID"}, map[string]string{"DISPATCH_CANCEL_APP_ID": ""},
		"unset, it is needed only beside a set setting of the cancel App whose own value is taken, as its own case's ID is, and the run's ID and key are both refused"},
	"DISPATCH_OIDC_AUDIENCE": {[]string{"DISPATCH_OIDC_ISSUER"}, map[string]string{"DISPATCH_OIDC_ISSUER": ""},
		"unset, it is needed only beside an issuer whose own value is taken, as in its own case, and the run's issuer is refused"},
	"DISPATCH_DECISION_MODEL_TOKEN_FILE": {[]string{"DISPATCH_DECISION_MODEL_ENDPOINT"}, map[string]string{"DISPATCH_DECISION_MODEL_ENDPOINT": ""},
		"unset, it is needed only beside an endpoint whose own value is taken, as in its own case, and the run's endpoint is refused"},
	"DISPATCH_GITHUB_READ_BROKER_PROFILE": {[]string{"DISPATCH_GITHUB_READ_REPOSITORY", "DISPATCH_GITHUB_READ_BROKER_SERVICE"},
		map[string]string{"DISPATCH_GITHUB_READ_REPOSITORY": "", "DISPATCH_GITHUB_READ_BROKER_SERVICE": ""},
		"unset, it is needed only beside a set setting of the reader whose own value is taken, as in its own case, and the run's repository and service are both refused"},
	"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK": {[]string{"DISPATCH_MERGE_WINDOW_REPOS", "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID"},
		map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "acme/widgets", "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": "123456"},
		"refused set alone only where the window serves no repository, as in its own case; beside the run's refused repository list it is judged on its own value, which it takes"},
	"DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT": {[]string{"DISPATCH_COMMAND_BAR_MODEL_KIND", "DISPATCH_COMMAND_BAR_MODEL_ENDPOINT", "DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE"},
		map[string]string{"DISPATCH_COMMAND_BAR_MODEL_KIND": "", "DISPATCH_COMMAND_BAR_MODEL_ENDPOINT": "", "DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE": ""},
		"unset, it is needed only beside a set setting of the group whose own value is taken, as in its own case, and the run sets only refused ones"},
	"DISPATCH_COMMAND_BAR_MODEL_KEY_FILE": {[]string{"DISPATCH_COMMAND_BAR_MODEL_KIND", "DISPATCH_COMMAND_BAR_MODEL_ENDPOINT", "DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE"},
		map[string]string{"DISPATCH_COMMAND_BAR_MODEL_KIND": "", "DISPATCH_COMMAND_BAR_MODEL_ENDPOINT": "", "DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE": ""},
		"unset, it is needed only beside a set setting of the group whose own value is taken, as in its own case, and the run sets only refused ones"},
}

// configCheckSignInGoverning are the settings that decide whether the rows of the shared Azure
// sign-in are taken: the embedder's place, Rewrite and Define's kind and the test models' list
// choose whether anything reads them, and the Azure embedding key, in either form, is the azure
// embedder's other credential, beside which it refuses them.
var configCheckSignInGoverning = []string{
	"DISPATCH_DEV_EMBEDDER", "DISPATCH_EMBEDDER", "DISPATCH_REWRITE_DEFINE_MODEL_KIND", "DISPATCH_TEST_MODELS",
	"DISPATCH_AZURE_EMBED_KEY", "DISPATCH_AZURE_EMBED_KEY_FILE",
}

// configCheckTogetherWithHooksUnnamed are the cases only the all-at-once run with the test hooks
// does not require named, proved as configCheckTogetherUnnamed's are. Without the hooks each is
// named for want of them.
var configCheckTogetherWithHooksUnnamed = map[string]configCheckException{
	"DISPATCH_TEST_MODELS_AZURE_API_VERSION": {[]string{"DISPATCH_TEST_MODELS"}, map[string]string{"DISPATCH_TEST_MODELS": "grok-4.7=azure"},
		"read by a listed azure kind, which takes any api-version, and refused as set by a list that leaves the kind out"},
	"DISPATCH_TEST_MODELS_AZURE_SCOPE": {[]string{"DISPATCH_TEST_MODELS", "DISPATCH_TEST_MODEL_URL"}, map[string]string{"DISPATCH_TEST_MODELS": "grok-4.7=azure", "DISPATCH_TEST_MODEL_URL": ""},
		"read by a listed azure kind beside no stand-in model, which takes any scope, and refused as set by a list that leaves the kind out or beside a stand-in"},
	"DISPATCH_COMMAND_BAR_MODEL_KEY_FILE": {[]string{"DISPATCH_TEST_MODEL_URL"}, map[string]string{"DISPATCH_TEST_MODEL_URL": "http://127.0.0.1:9040"},
		"unset, it is needed only beside no stand-in model, which a fix of a stand-in URL refused under the test hooks may set"},
}

// configCheckNames are the settings config check names in env, by their names alone. Every env
// it is given holds a setting config check refuses, so it requires exit 1: a run that crashes, or
// that refuses nothing, names nothing.
func configCheckNames(t *testing.T, env map[string]string) map[string]bool {
	t.Helper()
	code, out, errOut := runReleaseCommand(t, env, "config", "check")
	if code != 1 {
		t.Errorf("config check: exit %d, want 1\n%s%s", code, out, errOut)
	}
	named := map[string]bool{}
	for _, line := range strings.Split(errOut, "\n") {
		if name, _, found := strings.Cut(line, ": "); found {
			named[name] = true
		}
	}
	return named
}

// In each of two runs of config check, every case of configCheckCases is set at once, each to the
// value its own case refuses, and every case but the exceptions is named, by its name and in
// whatever class, and no value is printed. The runs do not show that each case is refused for its
// own value, since beside the other cases one may be named in another class or for another
// reason. A companion a case sets beside its value is set too where it is no case of its own; one
// that is a case keeps that case's value. Without the test hooks, which the hook switches'
// companion turns off, each test-only case is named for want of them. With the hooks, the hook
// switches, whose values the hooks take, are left out, and each test-only case is judged by its
// value. Each exception is proved: its own case names it and none of its governing settings, and
// in each run its fix leaves it and each setting the fix sets unnamed.
func TestConfigCheckNamesEveryCaseInOneRun(t *testing.T) {
	t.Parallel()
	withHooks := maps.Clone(configCheckTogetherUnnamed)
	maps.Copy(withHooks, configCheckTogetherWithHooksUnnamed)
	for name, exception := range withHooks {
		t.Run("the own case of "+name, func(t *testing.T) {
			t.Parallel()
			tc, isCase := configCheckCases[name]
			if !isCase {
				t.Fatalf("%s is excepted, but it is no case", name)
			}
			for setting := range exception.fix {
				if !slices.Contains(exception.governing, setting) {
					t.Errorf("%s's fix sets %s, which is none of its governing settings", name, setting)
				}
			}
			own := map[string]string{"DISPATCH_TEST_HOOKS": "1", name: tc.value}
			maps.Copy(own, tc.also)
			named := configCheckNames(t, own)
			if !named[name] {
				t.Errorf("%s's own case does not name it", name)
			}
			for _, governing := range exception.governing {
				if named[governing] {
					t.Errorf("%s's own case names %s, which governs it, so it does not show the case refused with that setting taken", name, governing)
				}
			}
		})
	}
	for _, run := range []struct {
		name    string
		hooks   string // DISPATCH_TEST_HOOKS in the run
		unnamed map[string]configCheckException
	}{
		{"without the test hooks", "", configCheckTogetherUnnamed},
		{"with the test hooks", "1", withHooks},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			env := map[string]string{"DISPATCH_TEST_HOOKS": "1"}
			companions := map[string]string{}
			for name, tc := range configCheckCases {
				if _, hookSwitch := tc.also["DISPATCH_TEST_HOOKS"]; hookSwitch && run.hooks == "1" {
					continue
				}
				env[name] = tc.value
				for companion, value := range tc.also {
					if _, isCase := configCheckCases[companion]; isCase {
						continue
					}
					if prior, set := companions[companion]; set && prior != value {
						t.Fatalf("two cases set %s beside them, to %q and to %q", companion, prior, value)
					}
					companions[companion] = value
				}
			}
			maps.Copy(env, companions)
			if env["DISPATCH_TEST_HOOKS"] != run.hooks {
				t.Fatalf("DISPATCH_TEST_HOOKS is %q in the run, want %q", env["DISPATCH_TEST_HOOKS"], run.hooks)
			}
			out, errOut := requireConfigCheck(t, env, 1)
			named := map[string]bool{}
			for _, line := range strings.Split(errOut, "\n") {
				if name, _, found := strings.Cut(line, ": "); found {
					named[name] = true
				}
			}
			for name := range env {
				tc, isCase := configCheckCases[name]
				if !isCase {
					continue
				}
				switch exception, excepted := run.unnamed[name]; {
				case excepted && named[name]:
					t.Errorf("%s is named beside every other case, so it is no exception (%s)", name, exception.why)
				case !excepted && !named[name]:
					t.Errorf("%s is not named beside every other case, where its own case names it", name)
				}
				if tc.value != "" && strings.Contains(out+errOut, tc.value) {
					t.Errorf("config check printed %s's value", name)
				}
			}
			if t.Failed() {
				t.Logf("config check printed:\n%s%s", out, errOut)
			}
			for name, exception := range run.unnamed {
				t.Run("the fix of "+name, func(t *testing.T) {
					t.Parallel()
					fixed := maps.Clone(env)
					for setting, value := range exception.fix {
						if value == "" {
							delete(fixed, setting)
						} else {
							fixed[setting] = value
						}
					}
					named := configCheckNames(t, fixed)
					if named[name] {
						t.Errorf("%s is named under its fix %v, so the fix does not show its value taken (%s)", name, exception.fix, exception.why)
					}
					for setting := range exception.fix {
						if named[setting] {
							t.Errorf("%s's fix %v leaves %s named, so it is no fix of that setting (%s)", name, exception.fix, setting, exception.why)
						}
					}
				})
			}
		})
	}
}

func TestConfigCheckCollectsWritingAndPoolBudgetProblems(t *testing.T) {
	t.Parallel()
	env := anthropicGroup(rewriteDefineModel, map[string]string{
		"DISPATCH_TEST_HOOKS":                    "1",
		"DISPATCH_TEST_POOL_BUDGET":              "not-a-budget",
		"DISPATCH_REVIEWER_RULES":                "not-a-rule",
		"DISPATCH_MODEL_DEPLOYMENT_QUOTAS":       "not-a-quota",
		rewriteDefineModel + "ENDPOINT":          "http://outside.example",
		rewriteDefineModel + "TOKENS_PER_MINUTE": "not-a-number",
	})
	want := []string{
		"DISPATCH_TEST_POOL_BUDGET:", "DISPATCH_REVIEWER_RULES:",
		"DISPATCH_MODEL_DEPLOYMENT_QUOTAS:", rewriteDefineModel + "ENDPOINT:",
		rewriteDefineModel + "TOKENS_PER_MINUTE:",
	}
	out, errOut := requireConfigCheck(t, env, 1, want...)
	for _, value := range []string{"not-a-budget", "not-a-rule", "not-a-quota", "http://outside.example", "not-a-number"} {
		if strings.Contains(out+errOut, value) {
			t.Errorf("config check printed a setting value %q", value)
		}
	}
}

func requireReleaseCommandRefusal(t *testing.T, env map[string]string, want string) {
	t.Helper()
	for _, args := range [][]string{{"config", "check"}, {"migrate"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			code, out, errOut := runReleaseCommand(t, env, args...)
			if code != 1 || out != "" || errOut != want {
				t.Errorf("%s: exit %d, stdout %q, stderr %q; want exit 1, no stdout and the stderr %q", strings.Join(args, " "), code, out, errOut, want)
			}
		})
	}
}

// A group's own ceiling is weighed beside a refused quota list, which names no quota for it, and
// beside refused reviewer rules, against the least its calls are charged under any rule sets: a
// ceiling of 100 is not more than that whatever either list is fixed to.
func TestConfigCheckWeighsAGroupsCeilingBesideRefusedQuotasOrRules(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, true)
	host := strings.TrimPrefix(peer.URL, "https://")
	for _, row := range []struct {
		name, value, want string
	}{
		{"DISPATCH_MODEL_DEPLOYMENT_QUOTAS", "not-a-quota", "DISPATCH_MODEL_DEPLOYMENT_QUOTAS: invalid\n" + rewriteDefineModel + "TOKENS_PER_MINUTE: invalid\n"},
		{"DISPATCH_REVIEWER_RULES", "not-a-rule", "DISPATCH_REVIEWER_RULES: invalid\n" + rewriteDefineModel + "TOKENS_PER_MINUTE: invalid\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			env := anthropicGroup(rewriteDefineModel, map[string]string{
				"DATABASE_URL":                           "postgres://" + host + "/dispatch",
				rewriteDefineModel + "ENDPOINT":          peer.URL,
				rewriteDefineModel + "TOKENS_PER_MINUTE": "100",
				row.name:                                 row.value,
			})
			requireReleaseCommandRefusal(t, env, row.want)
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("commands with a refused list and a model group's ceiling made %d connections, want none", n)
	}
}

// A refused setting withholds only the checks its fix could change: beside a group's refused
// endpoint its ceiling and its deployment's quota are still weighed. A setting outside the table
// withholds nothing of a group, and beside a kind refused or missing, an endpoint every kind
// refuses is named.
func TestConfigCheckWeighsBesideARefusedSettingWhatItsFixCannotChange(t *testing.T) {
	t.Parallel()
	// A quota of 100 is not more than the least a call of the group is charged, so each ceiling and
	// quota of 100 below is refused.
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, true)
	host := strings.TrimPrefix(peer.URL, "https://")
	database := "postgres://" + host + "/dispatch"
	// refused is the peer over plain HTTP, which an azure group refuses.
	refused := "http://" + host
	// outside is plain HTTP to a host outside the cluster, which a group of either kind refuses.
	const outside = "http://outside.example"
	const azureTestModels = "DISPATCH_TEST_MODELS_AZURE_"
	group := func(overrides map[string]string) map[string]string {
		return azureGroup(rewriteDefineModel, withOverrides(map[string]string{
			"DATABASE_URL":                  database,
			rewriteDefineModel + "ENDPOINT": refused,
		}, overrides))
	}
	for _, row := range []struct {
		name string
		env  map[string]string
		want []string // the lines config check prints, in its order
	}{
		{"the group's refused endpoint beside its ceiling", group(map[string]string{rewriteDefineModel + "TOKENS_PER_MINUTE": "100"}),
			[]string{rewriteDefineModel + "ENDPOINT: invalid", rewriteDefineModel + "TOKENS_PER_MINUTE: invalid"}},
		{"the group's refused endpoint beside its deployment's quota", group(map[string]string{"DISPATCH_MODEL_DEPLOYMENT_QUOTAS": "grok-4.7=100"}),
			[]string{"DISPATCH_MODEL_DEPLOYMENT_QUOTAS: invalid", rewriteDefineModel + "ENDPOINT: invalid"}},
		{"an unknown kind beside the group's ceiling", group(map[string]string{
			rewriteDefineModel + "KIND": "openai", rewriteDefineModel + "ENDPOINT": peer.URL, rewriteDefineModel + "TOKENS_PER_MINUTE": "100",
		}), []string{rewriteDefineModel + "KIND: invalid", rewriteDefineModel + "TOKENS_PER_MINUTE: invalid"}},
		{"an unknown kind beside an endpoint every kind refuses", group(map[string]string{
			rewriteDefineModel + "KIND": "openai", rewriteDefineModel + "ENDPOINT": outside,
		}), []string{rewriteDefineModel + "ENDPOINT: invalid", rewriteDefineModel + "KIND: invalid"}},
		{"a missing kind beside an endpoint every kind refuses",
			groupWithout(group(map[string]string{rewriteDefineModel + "ENDPOINT": outside}), rewriteDefineModel+"KIND"),
			[]string{rewriteDefineModel + "ENDPOINT: invalid", rewriteDefineModel + "KIND: required"}},
		{"a refused test model group beside a setting outside the table", withOverrides(azureFederated, map[string]string{
			"DATABASE_URL":                        database,
			"DISPATCH_TEST_HOOKS":                 "1",
			"DISPATCH_TEST_MODELS":                "grok-4.7=azure",
			azureTestModels + "ENDPOINT":          outside,
			azureTestModels + "KIND":              "azure",
			azureTestModels + "TOKENS_PER_MINUTE": "100",
		}), []string{azureTestModels + "ENDPOINT: invalid", azureTestModels + "KIND: unknown", azureTestModels + "TOKENS_PER_MINUTE: invalid"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireReleaseCommandRefusal(t, row.env, strings.Join(row.want, "\n")+"\n")
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("commands with a refused setting made %d connections, want none", n)
	}
}

// Without the test hooks no DISPATCH_TEST_MODELS is valid, so its one fix is unset, and beside its
// refusal config check and migrate read on as if it were unset: a set setting of a kind is one no
// listed model reads, nothing a listed kind would need is named, and no entry reads the shared
// Azure sign-in, so a sign-in nothing else reads is named too.
func TestConfigCheckReadsTestModelsWithoutTheHooksAsUnset(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, true)
	database := "postgres://" + strings.TrimPrefix(peer.URL, "https://") + "/dispatch"
	for _, row := range []struct {
		name string
		env  map[string]string
		want []string // the lines config check prints, in its order
	}{
		{"beside a ceiling of the kind it lists", map[string]string{
			"DATABASE_URL":         database,
			"DISPATCH_TEST_MODELS": "planted-model=azure",
			"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE": "60000",
		}, []string{"DISPATCH_TEST_MODELS: invalid", "DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE: conflict"}},
		{"beside a sign-in neither the embedder nor a group reads", anthropicGroup(rewriteDefineModel, map[string]string{
			"DATABASE_URL":                  database,
			rewriteDefineModel + "ENDPOINT": peer.URL,
			"DISPATCH_AZURE_TENANT_ID":      "tenant-id",
			"DISPATCH_TEST_MODELS":          "planted-model=azure",
		}), []string{"DISPATCH_AZURE_TENANT_ID: conflict", "DISPATCH_TEST_MODELS: invalid"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireReleaseCommandRefusal(t, row.env, strings.Join(row.want, "\n")+"\n")
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("commands with test models refused without the hooks made %d connections, want none", n)
	}
}

// Under the test hooks a refused DISPATCH_TEST_MODELS may be fixed to any list, which may list a
// kind or a model or leave it out. Beside it config check and migrate weigh each kind's ceiling
// alone, since a list that names the kind weighs it against the least a call of the kind is
// charged, whatever model it names: a ceiling at that least is named, and one a token over it is
// not. They name a kind's set setting where the kind's listed reading refuses it, since a list
// that leaves the kind out refuses each of its set settings: an endpoint the kind refuses, a
// malformed ceiling, and an endpoint, a key file or a scope set beside the stand-in model. A
// setting the listed kind takes, here an api-version, is not named, nor a quota for one of its
// models, which a list naming no such model leaves unweighed. A fix may list an azure model, so
// the list counts as a reader of the shared Azure sign-in.
func TestConfigCheckNamesBesideRefusedTestModelsOnlyWhatEveryListRefuses(t *testing.T) {
	t.Parallel()
	least, _ := leastCharged(t)
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, true)
	host := strings.TrimPrefix(peer.URL, "https://")
	hooks := map[string]string{"DATABASE_URL": "postgres://" + host + "/dispatch", "DISPATCH_TEST_HOOKS": "1"}
	listed := func(ceiling int) map[string]string {
		return withOverrides(azureFederated, withOverrides(hooks, map[string]string{
			"DISPATCH_TEST_MODELS":                         "grok-4.7=azure,planted",
			"DISPATCH_TEST_MODELS_AZURE_ENDPOINT":          peer.URL,
			"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE": strconv.Itoa(ceiling),
		}))
	}
	for _, row := range []struct {
		name string
		env  map[string]string
		want []string // the lines config check prints, in its order
	}{
		{"each kind's settings beside the stand-in", withOverrides(hooks, map[string]string{
			"DISPATCH_TEST_MODEL_URL":                          "http://" + host,
			"DISPATCH_TEST_MODELS":                             "planted-models",
			"DISPATCH_TEST_MODELS_AZURE_ENDPOINT":              peer.URL,
			"DISPATCH_TEST_MODELS_AZURE_SCOPE":                 "planted-scope",
			"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE":     "60000",
			"DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT":          peer.URL,
			"DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE":          "/var/run/model-gateway-key/key",
			"DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE": "40000",
		}), []string{
			"DISPATCH_TEST_MODELS: invalid",
			"DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT: conflict",
			"DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE: conflict",
			"DISPATCH_TEST_MODELS_AZURE_ENDPOINT: conflict",
			"DISPATCH_TEST_MODELS_AZURE_SCOPE: conflict",
		}},
		{"a listed kind's malformed ceiling and a quota for its model", withOverrides(azureFederated, withOverrides(hooks, map[string]string{
			"DISPATCH_TEST_MODELS":                         "grok-4.7=azure,planted",
			"DISPATCH_TEST_MODELS_AZURE_ENDPOINT":          peer.URL,
			"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE": "not-a-number",
			"DISPATCH_MODEL_DEPLOYMENT_QUOTAS":             "grok-4.7=100",
		})), []string{"DISPATCH_TEST_MODELS: invalid", "DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE: invalid"}},
		{"an endpoint the listed kind refuses and an api-version it takes", withOverrides(azureFederated, withOverrides(hooks, map[string]string{
			"DISPATCH_TEST_MODELS":                         "grok-4.7=azure,planted",
			"DISPATCH_TEST_MODELS_AZURE_ENDPOINT":          "http://" + host,
			"DISPATCH_TEST_MODELS_AZURE_API_VERSION":       "2024-10-21",
			"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE": "60000",
		})), []string{"DISPATCH_TEST_MODELS: invalid", "DISPATCH_TEST_MODELS_AZURE_ENDPOINT: invalid"}},
		{"the shared sign-in, which nothing else reads", withOverrides(azureFederated, withOverrides(hooks, map[string]string{
			"DISPATCH_TEST_MODELS": "planted-models",
		})), []string{"DISPATCH_TEST_MODELS: invalid"}},
		{"a listed kind's ceiling at the least a call of the kind is charged", listed(least),
			[]string{"DISPATCH_TEST_MODELS: invalid", "DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE: invalid"}},
		{"a listed kind's ceiling a token over the least a call of the kind is charged", listed(least + 1),
			[]string{"DISPATCH_TEST_MODELS: invalid"}},
		{"a ceiling alone of a kind the list leaves out, at the least a call of the kind is charged", withOverrides(hooks, map[string]string{
			"DISPATCH_TEST_MODELS":                             "planted-models",
			"DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE": strconv.Itoa(least),
		}), []string{"DISPATCH_TEST_MODELS: invalid", "DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE: invalid"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireReleaseCommandRefusal(t, row.env, strings.Join(row.want, "\n")+"\n")
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("commands with refused test models made %d connections, want none", n)
	}
}

// Under the test hooks a refused DISPATCH_TEST_MODEL_URL may be fixed to unset, where each group
// needs its own endpoint, key file and sign-in, or to a stand-in, which takes their place and
// beside which each is refused. Beside it config check and migrate name none of them as missing or
// as set beside the stand-in and read no sign-in, and still name what both fixes refuse: an
// endpoint the group's kind refuses, here http to a host outside the cluster beside an azure
// group, and a key file no azure group reads. An endpoint the kind takes is not named.
func TestConfigCheckNamesBesideARefusedStandInURLOnlyWhatBothFixesRefuse(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, true)
	host := strings.TrimPrefix(peer.URL, "https://")
	standIn := func(overrides map[string]string) map[string]string {
		return standInGroup(rewriteDefineModel, "azure", withOverrides(map[string]string{
			"DATABASE_URL":                                     "postgres://" + host + "/dispatch",
			"DISPATCH_TEST_MODEL_URL":                          "ftp://" + host,
			"DISPATCH_TEST_MODELS":                             "grok-4.7=azure,claude-haiku-5-5=anthropic",
			"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE":     "40000",
			"DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE": "40000",
		}, overrides))
	}
	for _, row := range []struct {
		name string
		env  map[string]string
		want []string // the lines config check prints, in its order
	}{
		{"groups set as beside the stand-in", standIn(nil), []string{"DISPATCH_TEST_MODEL_URL: invalid"}},
		{"an endpoint the kind refuses and one it takes", standIn(map[string]string{
			rewriteDefineModel + "ENDPOINT":       "http://outside.example",
			"DISPATCH_TEST_MODELS_AZURE_ENDPOINT": peer.URL,
		}), []string{rewriteDefineModel + "ENDPOINT: invalid", "DISPATCH_TEST_MODEL_URL: invalid"}},
		{"a key file no azure group reads", standIn(map[string]string{rewriteDefineModel + "KEY_FILE": "/var/run/model-gateway-key/key"}),
			[]string{rewriteDefineModel + "KEY_FILE: conflict", "DISPATCH_TEST_MODEL_URL: invalid"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireReleaseCommandRefusal(t, row.env, strings.Join(row.want, "\n")+"\n")
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("commands with a refused stand-in URL made %d connections, want none", n)
	}
}

// Beside refused DISPATCH_REVIEWER_RULES the least a group's call is charged is the least under
// any rule sets, since a fix may name any of them. A quota no larger is refused whatever the rules
// are fixed to, so it is named: a quota of 100 the list names for the group's deployment. A
// ceiling at the least a call is charged under the default rule sets, which a shorter list of rule
// sets makes room for, is not.
func TestConfigCheckWeighsBesideRefusedRulesAgainstTheLeastChargeUnderAnyRuleSets(t *testing.T) {
	t.Parallel()
	least, _ := leastCharged(t)
	if shorter := leastChargedUnder(t, []reviewer.RuleSet{reviewer.RulePhrases}); shorter >= least {
		t.Fatalf("the least a call is charged under the phrases rule set alone, %d, is not less than under the default ones, %d: the row tells the two apart only if it is", shorter, least)
	}
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, true)
	env := anthropicGroup(rewriteDefineModel, map[string]string{
		"DATABASE_URL":                           "postgres://" + strings.TrimPrefix(peer.URL, "https://") + "/dispatch",
		"DISPATCH_REVIEWER_RULES":                "not-a-rule",
		"DISPATCH_MODEL_DEPLOYMENT_QUOTAS":       "claude-haiku-4-5-20251001=100",
		rewriteDefineModel + "ENDPOINT":          peer.URL,
		rewriteDefineModel + "TOKENS_PER_MINUTE": strconv.Itoa(least),
	})
	requireReleaseCommandRefusal(t, env, "DISPATCH_MODEL_DEPLOYMENT_QUOTAS: invalid\nDISPATCH_REVIEWER_RULES: invalid\n")
	if n := calls.Load(); n != 0 {
		t.Errorf("commands with refused rules made %d connections, want none", n)
	}
}

// A partial set of the broker settings names each unset one as required beside a set one whose own
// value is taken and, in the same run, each set one that is wrong, and a refused
// DISPATCH_TEST_BROKER_IAM_URL beside them, so one run of config check finds every setting to fix.
// Beside set ones that are all refused it names those alone: unsetting them leaves no broker, which
// needs none of the others. The commands refuse it before they connect to anything.
func TestConfigCheckNamesAWrongBrokerSettingBesideTheUnsetOnes(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	empty := filepath.Join(t.TempDir(), "empty.crt")
	if err := os.WriteFile(empty, []byte("no certificate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const proxy = "http://secrets.internal.example:3128"
	for _, row := range []struct {
		name string
		set  map[string]string
		want []string // the lines config check prints, in its order
	}{
		{"a plain-http broker on the network beside two unset", map[string]string{"DISPATCH_BROKER_URL": "http://secrets.example"},
			[]string{"DISPATCH_BROKER_URL: invalid"}},
		{"a plain-http broker on the network beside a proxy and no certificate file",
			map[string]string{"DISPATCH_BROKER_URL": "http://secrets.example", "DISPATCH_BROKER_PROXY_URL": proxy},
			[]string{"DISPATCH_BROKER_CA_FILE: required", "DISPATCH_BROKER_URL: invalid"}},
		{"a proxy that is no http(s) URL beside two unset", map[string]string{"DISPATCH_BROKER_PROXY_URL": "socks5://secrets.internal.example:1080"},
			[]string{"DISPATCH_BROKER_PROXY_URL: invalid"}},
		{"a certificate file that is not there beside two unset", map[string]string{"DISPATCH_BROKER_CA_FILE": "/nonexistent/ca.pem"},
			[]string{"DISPATCH_BROKER_CA_FILE: invalid"}},
		{"a certificate file with no certificate beside a proxy and no broker",
			map[string]string{"DISPATCH_BROKER_PROXY_URL": proxy, "DISPATCH_BROKER_CA_FILE": empty},
			[]string{"DISPATCH_BROKER_CA_FILE: invalid", "DISPATCH_BROKER_URL: required"}},
		{"a stand-in IAM without the test hooks beside a broker alone",
			map[string]string{"DISPATCH_BROKER_URL": "https://secrets.internal.example", "DISPATCH_TEST_BROKER_IAM_URL": "http://127.0.0.1:4242"},
			[]string{"DISPATCH_BROKER_CA_FILE: required", "DISPATCH_BROKER_PROXY_URL: required", "DISPATCH_TEST_BROKER_IAM_URL: invalid"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			env := map[string]string{"DATABASE_URL": "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch"}
			maps.Copy(env, row.set)
			requireReleaseCommandRefusal(t, env, strings.Join(row.want, "\n")+"\n")
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("commands refusing a partial broker set made %d connections, want none", n)
	}
}

// A NATS credential whose own value is refused is named alone, since unsetting it may leave one
// credential; two credentials whose own values are taken, one of them a service's, are each named
// as a conflict. Beside a refused seed file, whose fix to unset leaves NATS_NKEY_SEED, the seed's
// own value is a credential of its own where it is taken; a seed of no form is not named, since a
// seed file that is fixed wins over it. The commands refuse each before they connect to anything.
func TestConfigCheckNamesANATSCredentialConflictOnlyBetweenTakenCredentials(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	dir := t.TempDir()
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("a.b.c\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing")
	seed, _ := testnats.User(t)
	for _, row := range []struct {
		name string
		set  map[string]string
		want []string // the lines config check prints, in its order
	}{
		{"a token file that is not there beside an audience",
			map[string]string{"NATS_SERVICE_TOKEN_FILE": missing, "NATS_SERVICE_GOOGLE_AUDIENCE": "audience"},
			[]string{"NATS_SERVICE_TOKEN_FILE: invalid"}},
		{"a seed file that is not there beside an audience",
			map[string]string{"NATS_NKEY_SEED_FILE": missing, "NATS_SERVICE_GOOGLE_AUDIENCE": "audience"},
			[]string{"NATS_NKEY_SEED_FILE: it does not exist"}},
		{"a seed file that is not there beside a seed and an audience",
			map[string]string{"NATS_NKEY_SEED_FILE": missing, "NATS_NKEY_SEED": seed, "NATS_SERVICE_GOOGLE_AUDIENCE": "audience"},
			[]string{"NATS_NKEY_SEED: conflict", "NATS_NKEY_SEED_FILE: it does not exist", "NATS_SERVICE_GOOGLE_AUDIENCE: conflict"}},
		{"a seed file that is not there beside a seed of no form",
			map[string]string{"NATS_NKEY_SEED_FILE": missing, "NATS_NKEY_SEED": "not-a-seed"},
			[]string{"NATS_NKEY_SEED_FILE: it does not exist"}},
		{"a blank audience beside a token file",
			map[string]string{"NATS_SERVICE_TOKEN_FILE": token, "NATS_SERVICE_GOOGLE_AUDIENCE": " "},
			[]string{"NATS_SERVICE_GOOGLE_AUDIENCE: invalid"}},
		{"a token file beside an audience",
			map[string]string{"NATS_SERVICE_TOKEN_FILE": token, "NATS_SERVICE_GOOGLE_AUDIENCE": "audience"},
			[]string{"NATS_SERVICE_GOOGLE_AUDIENCE: conflict", "NATS_SERVICE_TOKEN_FILE: conflict"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			env := map[string]string{"DATABASE_URL": "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch"}
			maps.Copy(env, row.set)
			requireReleaseCommandRefusal(t, env, strings.Join(row.want, "\n")+"\n")
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("commands refusing a NATS credential made %d connections, want none", n)
	}
}

// Each judgment of a credential file in one run of config check answers from one read of it: the
// Azure embedding key's beside a refused place and under the azure place alike, and the NATS seed
// file's beside a service credential. So a file that changes between reads cannot give one run two
// answers. The file is a FIFO the test writes once: a second open finds no writer and blocks, so
// config check would not finish.
func TestConfigCheckReadsEachCredentialFileOnce(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	for _, row := range []struct {
		name, variable, contents string
		set                      map[string]string
	}{
		{"an Azure key file beside a place of no form and a row of the keyless sign-in", "DISPATCH_AZURE_EMBED_KEY_FILE", "embed-key\n",
			map[string]string{"DISPATCH_EMBEDDER": "cohere", "DISPATCH_AZURE_TENANT_ID": "tenant-id"}},
		{"an Azure key file that is empty under the azure place", "DISPATCH_AZURE_EMBED_KEY_FILE", "", map[string]string{
			"DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_ENDPOINT": "https://embed.example/models",
			"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "100", "DISPATCH_AZURE_TENANT_ID": "tenant-id",
		}},
		{"a NATS seed file beside an audience", "NATS_NKEY_SEED_FILE", "not a seed\n",
			map[string]string{"NATS_SERVICE_GOOGLE_AUDIENCE": "audience"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			fifo := filepath.Join(t.TempDir(), "credential")
			if err := syscall.Mkfifo(fifo, 0o600); err != nil {
				t.Fatal(err)
			}
			writeOnce(t, fifo, row.contents)
			env := map[string]string{
				"DATABASE_URL": "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch",
				row.variable:   fifo,
			}
			maps.Copy(env, row.set)
			cmd := releaseCommand(t, env, "config", "check")
			exited := make(chan error, 1)
			go func() { exited <- cmd.Run() }()
			err, finished := testwait.Within(exited, time.Minute)
			if !finished {
				_ = cmd.Process.Kill()
				t.Fatalf("config check did not finish within a minute: it opened %s again, and no writer serves a second open (killed: %v)", row.variable, <-exited)
			}
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Errorf("config check: %v, want exit 1", err)
			}
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("config check made %d connections, want none", n)
	}
}

// writeOnce writes contents to the FIFO at path for the first reader that opens it, and serves no
// other open.
func writeOnce(t *testing.T, path, contents string) {
	t.Helper()
	served := make(chan struct{})
	go func() {
		defer close(served)
		writer, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			return
		}
		defer func() { _ = writer.Close() }()
		_, _ = writer.WriteString(contents)
	}()
	t.Cleanup(func() {
		// A writer that no reader opened yet waits in its open: a reader of the test's own ends it.
		if reader, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
			defer func() { _ = reader.Close() }()
		}
		<-served
	})
}

// A refused setting that says which other settings are read leaves open, until it is fixed,
// whether each of them is read or needed: the embedder's dev flag and place, the inherited socket,
// the identity, dev sign-in and the search fill's lock timeout. Beside it config check and migrate
// name none of them as missing or as set where it is not read unless every fix makes it so, and
// still name each one that every fix refuses: a set one whose own value is wrong, an Azure
// embedding key beside a row of the keyless sign-in, and that row where nothing else reads the
// sign-in; beside a dev flag under bedrock, whose two fixes, the dev embedder and bedrock, read
// neither, each Azure embedding setting and each row of the sign-in nothing else reads; a read
// timeout no longer than any lock timeout's statement timeout; a sign-in group beside a
// domain or under Google's issuer, which every identity refuses; and a RUM intake origin that no
// local fixture takes, and any origin where no fix makes the fixture local: beside a refused
// identity or port on a listener of every interface. Beside an Azure embedding key file that
// cannot be read, which a fix may unset, the rows of the keyless sign-in are not named for it,
// unless DISPATCH_AZURE_EMBED_KEY is set too, which the file's fix to unset leaves, so that the
// azure place names each set row beside a key whatever the file is fixed to; and beside a domain
// that is no lowercase DNS name, which a fix may unset, a sign-in group is not named for the
// domain, under a refused identity and under cookie identity alike. A loopback
// origin, which dev sign-in or header identity on a loopback listener takes, is not named beside a
// refused flag, nor beside a refused identity on a loopback listener, nor beside header identity
// and a refused descriptor, whose fix may name a socket on a loopback address whatever host is
// set, or a refused port on a loopback host. A cancel App, a Google sign-in or a model group set in
// part names each setting left unset beside a set one whose own value is taken, and none beside set
// ones that are all refused, whose fix to unset leaves the group unset, but for a test model kind
// DISPATCH_TEST_MODELS lists, which the list needs whatever its settings hold; in the same run it
// names each set one that is wrong, as does a whole cancel App. Each command names those settings
// alone and connects to nothing.
func TestConfigCheckJudgesEachSetValueBesideARefusedChoice(t *testing.T) {
	t.Parallel()
	keyFile := filepath.Join(t.TempDir(), "embed-key")
	if err := os.WriteFile(keyFile, []byte("embed-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// rum is the browser RUM settings set whole beside overrides, so an intake origin taken as a
	// local fixture's turns RUM on, rather than leaving it off with a warning on stderr.
	rum := func(overrides map[string]string) map[string]string {
		return withOverrides(rumFixtureSettings(), overrides)
	}
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	for _, row := range []struct {
		name string
		set  map[string]string
		want []string // the lines config check prints, in its order
	}{
		{"a cancel App set in part, with an ID and a key of no form",
			map[string]string{"DISPATCH_CANCEL_APP_ID": "the-cancel-app", "DISPATCH_CANCEL_APP_PEM_B64": "not base64!"},
			[]string{"DISPATCH_CANCEL_APP_ID: invalid", "DISPATCH_CANCEL_APP_PEM_B64: invalid"}},
		{"a cancel App set in part, with its ID and a key of no form",
			map[string]string{"DISPATCH_CANCEL_APP_ID": "12345", "DISPATCH_CANCEL_APP_PEM_B64": "not base64!"},
			[]string{"DISPATCH_CANCEL_APP_CLIENT_ID: required", "DISPATCH_CANCEL_APP_PEM_B64: invalid"}},
		{"a cancel App's ID alone", map[string]string{"DISPATCH_CANCEL_APP_ID": "12345"},
			[]string{"DISPATCH_CANCEL_APP_CLIENT_ID: required", "DISPATCH_CANCEL_APP_PEM_B64: required"}},
		{"a whole cancel App with an ID and a key of no form",
			map[string]string{"DISPATCH_CANCEL_APP_CLIENT_ID": "Iv1.cancel", "DISPATCH_CANCEL_APP_ID": "0", "DISPATCH_CANCEL_APP_PEM_B64": "not base64!"},
			[]string{"DISPATCH_CANCEL_APP_ID: invalid", "DISPATCH_CANCEL_APP_PEM_B64: invalid"}},
		{"a sign-in issuer of no form alone",
			map[string]string{"DISPATCH_SIGNIN_ISSUER": "https://issuer.example/?tenant=dispatch"},
			[]string{"DISPATCH_SIGNIN_ISSUER: invalid"}},
		{"a sign-in issuer of no form beside a client ID",
			map[string]string{"DISPATCH_SIGNIN_ISSUER": "https://issuer.example/?tenant=dispatch", "DISPATCH_SIGNIN_CLIENT_ID": "client"}, []string{
				"DISPATCH_SIGNIN_CLIENT_SECRET: required", "DISPATCH_SIGNIN_DOMAIN: required", "DISPATCH_SIGNIN_GROUP: required", "DISPATCH_SIGNIN_ISSUER: invalid",
			}},
		{"a model group's endpoint outside the cluster alone",
			map[string]string{rewriteDefineModel + "ENDPOINT": "http://outside.example"},
			[]string{rewriteDefineModel + "ENDPOINT: invalid"}},
		{"a model group's kind beside an endpoint outside the cluster",
			map[string]string{rewriteDefineModel + "KIND": modelKindAnthropic, rewriteDefineModel + "ENDPOINT": "http://outside.example"}, []string{
				rewriteDefineModel + "DEPLOYMENT: required", rewriteDefineModel + "ENDPOINT: invalid", rewriteDefineModel + "KEY_FILE: required",
				rewriteDefineModel + "TOKENS_PER_MINUTE: required",
			}},
		// The list needs the kind it names whatever the kind's settings hold, so beside a refused
		// one each setting the kind needs and leaves unset is still named.
		{"a listed test model kind's endpoint outside the cluster with no ceiling",
			withOverrides(azureFederated, map[string]string{
				"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_MODELS": "gm-1=azure",
				"DISPATCH_TEST_MODELS_AZURE_ENDPOINT": "http://outside.example/openai/v1",
			}), []string{"DISPATCH_TEST_MODELS_AZURE_ENDPOINT: invalid", "DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE: required"}},
		{"a listed test model kind's ceiling of no form with no endpoint",
			withOverrides(azureFederated, map[string]string{
				"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_MODELS": "gm-1=azure", "DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE": "abc",
			}), []string{"DISPATCH_TEST_MODELS_AZURE_ENDPOINT: required", "DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE: invalid"}},
		{"a listed test model kind's endpoint beside the stand-in model with no ceiling", map[string]string{
			"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_MODEL_URL": "http://127.0.0.1:9040", "DISPATCH_TEST_MODELS": "gm-1=azure",
			"DISPATCH_TEST_MODELS_AZURE_ENDPOINT": "https://models.example/openai/v1",
		}, []string{"DISPATCH_TEST_MODELS_AZURE_ENDPOINT: conflict", "DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE: required"}},
		{"a dev embedder flag and a place of no form beside the Azure embedder's settings", map[string]string{
			"DISPATCH_DEV_EMBEDDER": "yes", "DISPATCH_EMBEDDER": "cohere", "DISPATCH_AZURE_EMBED_ENDPOINT": "http://embed.example/models",
			"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "many", "DISPATCH_AZURE_EMBED_DEPLOYMENT": "embed-v-4-0",
		}, []string{"DISPATCH_AZURE_EMBED_ENDPOINT: invalid", "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE: invalid", "DISPATCH_DEV_EMBEDDER: invalid", "DISPATCH_EMBEDDER: invalid"}},
		{"a dev embedder flag of no form beside an Azure embedder with no credential", map[string]string{
			"DISPATCH_DEV_EMBEDDER": "yes", "DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_ENDPOINT": "https://embed.example/models",
			"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "0",
		}, []string{"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE: invalid", "DISPATCH_DEV_EMBEDDER: invalid"}},
		{"a place of no form beside an Azure key and a row of the keyless sign-in",
			map[string]string{"DISPATCH_EMBEDDER": "cohere", "DISPATCH_AZURE_EMBED_KEY": "embed-key", "DISPATCH_AZURE_TENANT_ID": "tenant-id"},
			[]string{"DISPATCH_AZURE_EMBED_KEY: conflict", "DISPATCH_AZURE_TENANT_ID: conflict", "DISPATCH_EMBEDDER: invalid"}},
		{"a dev embedder flag of no form beside an Azure key file and the keyless sign-in",
			withOverrides(azureFederated, map[string]string{"DISPATCH_DEV_EMBEDDER": "yes", "DISPATCH_AZURE_EMBED_KEY_FILE": keyFile}), []string{
				"DISPATCH_AZURE_CLIENT_ID: conflict", "DISPATCH_AZURE_EMBED_KEY_FILE: conflict", "DISPATCH_AZURE_FEDERATED_TOKEN_FILE: conflict",
				"DISPATCH_AZURE_TENANT_ID: conflict", "DISPATCH_DEV_EMBEDDER: invalid",
			}},
		{"a dev embedder flag of no form beside an Azure embedding deployment",
			map[string]string{"DISPATCH_DEV_EMBEDDER": "yes", "DISPATCH_AZURE_EMBED_DEPLOYMENT": "embed-v-4-0"},
			[]string{"DISPATCH_AZURE_EMBED_DEPLOYMENT: conflict", "DISPATCH_DEV_EMBEDDER: invalid"}},
		{"a dev embedder flag of no form beside a row of the keyless sign-in nothing else reads",
			map[string]string{"DISPATCH_DEV_EMBEDDER": "yes", "DISPATCH_AZURE_TENANT_ID": "tenant-id"},
			[]string{"DISPATCH_AZURE_TENANT_ID: conflict", "DISPATCH_DEV_EMBEDDER: invalid"}},
		{"a dev embedder flag of no form beside the azure place's deployment",
			map[string]string{"DISPATCH_DEV_EMBEDDER": "yes", "DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_DEPLOYMENT": "embed-v-4-0"},
			[]string{"DISPATCH_DEV_EMBEDDER: invalid"}},
		{"a place of no form beside an Azure key and the keyless sign-in an azure group reads",
			azureGroup(rewriteDefineModel, map[string]string{"DISPATCH_EMBEDDER": "cohere", "DISPATCH_AZURE_EMBED_KEY": "embed-key"}),
			[]string{"DISPATCH_AZURE_EMBED_KEY: conflict", "DISPATCH_EMBEDDER: invalid"}},
		{"a place of no form beside an Azure key file that cannot be read and the keyless sign-in",
			withOverrides(azureFederated, map[string]string{"DISPATCH_EMBEDDER": "cohere", "DISPATCH_AZURE_EMBED_KEY_FILE": filepath.Join(t.TempDir(), "no-such-key")}),
			[]string{"DISPATCH_AZURE_EMBED_KEY_FILE: it does not exist", "DISPATCH_EMBEDDER: invalid"}},
		{"a place of no form beside an Azure key file and the keyless sign-in",
			withOverrides(azureFederated, map[string]string{"DISPATCH_EMBEDDER": "cohere", "DISPATCH_AZURE_EMBED_KEY_FILE": keyFile}), []string{
				"DISPATCH_AZURE_CLIENT_ID: conflict", "DISPATCH_AZURE_EMBED_KEY_FILE: conflict", "DISPATCH_AZURE_FEDERATED_TOKEN_FILE: conflict",
				"DISPATCH_AZURE_TENANT_ID: conflict", "DISPATCH_EMBEDDER: invalid",
			}},
		{"the azure place beside an Azure key, a key file that cannot be read and a row of the keyless sign-in", map[string]string{
			"DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_ENDPOINT": "https://embed.example/models", "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "100",
			"DISPATCH_AZURE_EMBED_KEY": "embed-key", "DISPATCH_AZURE_EMBED_KEY_FILE": filepath.Join(t.TempDir(), "no-such-key"), "DISPATCH_AZURE_TENANT_ID": "tenant-id",
		}, []string{"DISPATCH_AZURE_EMBED_KEY_FILE: it does not exist", "DISPATCH_AZURE_TENANT_ID: conflict"}},
		{"the azure place beside a key file that cannot be read and a row of the keyless sign-in", map[string]string{
			"DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_ENDPOINT": "https://embed.example/models", "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "100",
			"DISPATCH_AZURE_EMBED_KEY_FILE": filepath.Join(t.TempDir(), "no-such-key"), "DISPATCH_AZURE_TENANT_ID": "tenant-id",
		}, []string{"DISPATCH_AZURE_EMBED_KEY_FILE: it does not exist"}},
		{"a place of no form beside an Azure key alone",
			map[string]string{"DISPATCH_EMBEDDER": "cohere", "DISPATCH_AZURE_EMBED_KEY": "embed-key"},
			[]string{"DISPATCH_EMBEDDER: invalid"}},
		{"a lock timeout below the floor beside a read timeout no lock timeout's statement timeout is under",
			map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "123us", "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": "321ms"},
			[]string{"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT: invalid", "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT: invalid"}},
		{"a lock timeout below the floor beside a read timeout past the floor's statement timeout",
			map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "123us", "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": "2s"},
			[]string{"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT: invalid"}},
		{"a descriptor that is no socket beside a port of no form",
			map[string]string{"DISPATCH_LISTEN_FD": "not-a-descriptor", "DISPATCH_PORT": "http", "DISPATCH_LISTEN_HOST": "0.0.0.0"},
			[]string{"DISPATCH_LISTEN_FD: invalid", "DISPATCH_PORT: invalid"}},
		{"an identity of no form beside an IAP audience of another shape",
			map[string]string{"DISPATCH_IDENTITY": "oauth", "DISPATCH_IAP_AUDIENCE": "backend-service"},
			[]string{"DISPATCH_IAP_AUDIENCE: invalid", "DISPATCH_IDENTITY: invalid"}},
		{"an identity of no form beside an IAP audience of its shape",
			map[string]string{"DISPATCH_IDENTITY": "oauth", "DISPATCH_IAP_AUDIENCE": testIAPAudience},
			[]string{"DISPATCH_IDENTITY: invalid"}},
		{"an identity of no form beside a sign-in domain alone",
			map[string]string{"DISPATCH_IDENTITY": "oauth", "DISPATCH_SIGNIN_DOMAIN": "example.com"},
			[]string{"DISPATCH_IDENTITY: invalid"}},
		{"a header identity of another header beside a sign-in domain alone",
			map[string]string{"DISPATCH_IDENTITY": "header:Authorization", "DISPATCH_SIGNIN_DOMAIN": "example.com"},
			[]string{"DISPATCH_IDENTITY: invalid"}},
		{"an identity of no form beside sign-in settings of which two are of no form", map[string]string{
			"DISPATCH_IDENTITY": "oauth", "DISPATCH_SIGNIN_ISSUER": "https://issuer.example/?tenant=dispatch",
			"DISPATCH_SIGNIN_CLIENT_ID": "client", "DISPATCH_SIGNIN_DOMAIN": "Example.COM",
		}, []string{"DISPATCH_IDENTITY: invalid", "DISPATCH_SIGNIN_DOMAIN: invalid", "DISPATCH_SIGNIN_ISSUER: invalid"}},
		{"an identity of no form beside a sign-in group under Google's issuer",
			map[string]string{"DISPATCH_IDENTITY": "oauth", "DISPATCH_SIGNIN_ISSUER": googleIssuer, "DISPATCH_SIGNIN_GROUP": "admins"},
			[]string{"DISPATCH_IDENTITY: invalid", "DISPATCH_SIGNIN_GROUP: conflict"}},
		{"an identity of no form beside a sign-in group and a domain of another shape",
			map[string]string{"DISPATCH_IDENTITY": "oauth", "DISPATCH_SIGNIN_GROUP": "admins", "DISPATCH_SIGNIN_DOMAIN": "Example.COM"},
			[]string{"DISPATCH_IDENTITY: invalid", "DISPATCH_SIGNIN_DOMAIN: invalid"}},
		{"an identity of no form beside a sign-in group and a domain of its shape",
			map[string]string{"DISPATCH_IDENTITY": "oauth", "DISPATCH_SIGNIN_GROUP": "admins", "DISPATCH_SIGNIN_DOMAIN": "example.com"},
			[]string{"DISPATCH_IDENTITY: invalid", "DISPATCH_SIGNIN_GROUP: conflict"}},
		{"a cookie sign-in's group beside a domain of another shape", map[string]string{
			"DISPATCH_SIGNIN_ISSUER": "https://issuer.example", "DISPATCH_SIGNIN_CLIENT_ID": "client", "DISPATCH_SIGNIN_CLIENT_SECRET": "secret",
			"DISPATCH_SIGNIN_GROUP": "admins", "DISPATCH_SIGNIN_DOMAIN": "Example.COM",
		}, []string{"DISPATCH_SIGNIN_DOMAIN: invalid"}},
		{"a cookie sign-in's group beside a domain of its shape", map[string]string{
			"DISPATCH_SIGNIN_ISSUER": "https://issuer.example", "DISPATCH_SIGNIN_CLIENT_ID": "client", "DISPATCH_SIGNIN_CLIENT_SECRET": "secret",
			"DISPATCH_SIGNIN_GROUP": "admins", "DISPATCH_SIGNIN_DOMAIN": "example.com",
		}, []string{"DISPATCH_SIGNIN_DOMAIN: conflict", "DISPATCH_SIGNIN_GROUP: conflict"}},
		{"a dev sign-in flag of no form beside a loopback RUM intake origin",
			rum(map[string]string{"DISPATCH_DEV_SIGNIN": "yes", "DISPATCH_TEST_RUM_INTAKE_ORIGIN": "http://127.0.0.1:9"}),
			[]string{"DISPATCH_DEV_SIGNIN: invalid"}},
		{"a dev sign-in flag of no form beside a RUM intake origin that is no loopback origin",
			rum(map[string]string{"DISPATCH_DEV_SIGNIN": "yes", "DISPATCH_TEST_RUM_INTAKE_ORIGIN": "http://intake.example"}),
			[]string{"DISPATCH_DEV_SIGNIN: invalid", "DISPATCH_TEST_RUM_INTAKE_ORIGIN: invalid"}},
		{"an identity of no form on a loopback listener beside a loopback RUM intake origin",
			rum(map[string]string{"DISPATCH_IDENTITY": "oauth", "DISPATCH_LISTEN_HOST": "127.0.0.1", "DISPATCH_TEST_RUM_INTAKE_ORIGIN": "http://127.0.0.1:9"}),
			[]string{"DISPATCH_IDENTITY: invalid"}},
		{"an identity of no form on a listener of every interface beside a loopback RUM intake origin",
			rum(map[string]string{"DISPATCH_IDENTITY": "oauth", "DISPATCH_TEST_RUM_INTAKE_ORIGIN": "http://127.0.0.1:9"}),
			[]string{"DISPATCH_IDENTITY: invalid", "DISPATCH_TEST_RUM_INTAKE_ORIGIN: conflict"}},
		{"a descriptor that is no socket beside header identity and a loopback RUM intake origin", rum(map[string]string{
			"DISPATCH_LISTEN_FD": "not-a-descriptor", "DISPATCH_IDENTITY": "header:X-Dispatch-User", "DISPATCH_IDENTITY_HEADER_TRUSTED": "1",
			"DISPATCH_TEST_RUM_INTAKE_ORIGIN": "http://127.0.0.1:9",
		}), []string{"DISPATCH_LISTEN_FD: invalid"}},
		{"a descriptor that is no socket on a host that is no loopback address beside header identity and a loopback RUM intake origin", rum(map[string]string{
			"DISPATCH_LISTEN_FD": "not-a-descriptor", "DISPATCH_LISTEN_HOST": "10.0.0.1", "DISPATCH_IDENTITY": "header:X-Dispatch-User",
			"DISPATCH_IDENTITY_HEADER_TRUSTED": "1", "DISPATCH_TEST_RUM_INTAKE_ORIGIN": "http://127.0.0.1:9",
		}), []string{"DISPATCH_LISTEN_FD: invalid"}},
		{"a port of no form on a loopback host beside header identity and a loopback RUM intake origin", rum(map[string]string{
			"DISPATCH_PORT": "http", "DISPATCH_LISTEN_HOST": "127.0.0.1", "DISPATCH_IDENTITY": "header:X-Dispatch-User", "DISPATCH_IDENTITY_HEADER_TRUSTED": "1",
			"DISPATCH_TEST_RUM_INTAKE_ORIGIN": "http://127.0.0.1:9",
		}), []string{"DISPATCH_PORT: invalid"}},
		{"a port of no form on every interface beside header identity and a loopback RUM intake origin", rum(map[string]string{
			"DISPATCH_PORT": "http", "DISPATCH_IDENTITY": "header:X-Dispatch-User", "DISPATCH_IDENTITY_HEADER_TRUSTED": "1",
			"DISPATCH_TEST_RUM_INTAKE_ORIGIN": "http://127.0.0.1:9",
		}), []string{"DISPATCH_PORT: invalid", "DISPATCH_TEST_RUM_INTAKE_ORIGIN: conflict"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			env := map[string]string{"DATABASE_URL": "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch"}
			maps.Copy(env, row.set)
			requireReleaseCommandRefusal(t, env, strings.Join(row.want, "\n")+"\n")
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("commands beside a refused choice made %d connections, want none", n)
	}
}

// A ClickHouse URL with no schema user beside it is a missing setting, classed required as the
// other missing settings are; beside a URL the boot refuses, whose fix to unset reads no user, the
// URL alone is named. The commands refuse both before they connect to anything.
func TestConfigCheckClassesAMissingClickHouseSchemaUserAsRequired(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	for _, row := range []struct{ name, url, want string }{
		{"a URL", peer.URL, "DISPATCH_CLICKHOUSE_SCHEMA_USER: required\n"},
		{"a URL of no form", "not-a-url", "DISPATCH_CLICKHOUSE_URL: invalid\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireReleaseCommandRefusal(t, map[string]string{
				"DATABASE_URL":            "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch",
				"DISPATCH_CLICKHOUSE_URL": row.url,
			}, row.want)
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("commands refusing a missing ClickHouse schema user made %d connections, want none", n)
	}
}

// A merge setting that another set one needs, left unset, is classed required as other missing
// settings are: the conflict worker beside the window's repositories, the group sizes beside a
// repository whose bot records, the other half of the approval check beside one whose own value
// is taken, each cancel App setting beside a cancels list, and each broker setting beside a merge
// bot whose mode writes, even beside a refused member of the group, since the setting that needs
// it is taken. A set value the rule refuses stays invalid, and so does one half of the approval
// check set alone where every fix of it leaves the other unread: a value of no form, or a window
// that serves no repository. The commands refuse each before they connect to anything.
func TestConfigCheckClassesAMissingMergeSettingAsRequired(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	window := map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "acme/widgets", "DISPATCH_MERGE_WINDOW_WORKER_URL": "https://worker.example"}
	for _, row := range []struct {
		name string
		set  map[string]string
		want string
	}{
		{"the window's repositories alone", map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "acme/widgets"},
			"DISPATCH_MERGE_WINDOW_WORKER_URL: required\n"},
		{"a repository in print mode with no group sizes", withOverrides(window, map[string]string{"DISPATCH_MERGE_BOT_MODES": "acme/widgets=print"}),
			"DISPATCH_MERGE_BOT_GROUP_SIZES: required\n"},
		{"a repository in print mode with a group size of no form", withOverrides(window, map[string]string{
			"DISPATCH_MERGE_BOT_MODES": "acme/widgets=print", "DISPATCH_MERGE_BOT_GROUP_SIZES": "acme/widgets=0",
		}), "DISPATCH_MERGE_BOT_GROUP_SIZES: invalid\n"},
		{"an approval check's name alone", withOverrides(window, map[string]string{"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK": "dispatch-approval"}),
			"DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID: required\n"},
		{"an approval check's App id alone", withOverrides(window, map[string]string{"DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": "123456"}),
			"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK: required\n"},
		{"an approval check's App id of no form alone", withOverrides(window, map[string]string{"DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": "the-app"}),
			"DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID: invalid\n"},
		{"an approval check's name alone where the window serves no repository", map[string]string{"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK": "dispatch-approval"},
			"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK: invalid\n"},
		{"a cancels list with no cancel App", map[string]string{"DISPATCH_MERGE_GROUP_CANCELS": "acme/widgets/ci.yaml"},
			"DISPATCH_CANCEL_APP_CLIENT_ID: required\nDISPATCH_CANCEL_APP_ID: required\nDISPATCH_CANCEL_APP_PEM_B64: required\n"},
		{"a cancels list beside a cancel App's key of no form", map[string]string{
			"DISPATCH_MERGE_GROUP_CANCELS": "acme/widgets/ci.yaml", "DISPATCH_CANCEL_APP_PEM_B64": "not base64!",
		}, "DISPATCH_CANCEL_APP_CLIENT_ID: required\nDISPATCH_CANCEL_APP_ID: required\nDISPATCH_CANCEL_APP_PEM_B64: invalid\n"},
		{"a cancels list beside a cancel App ID of no form", map[string]string{
			"DISPATCH_MERGE_GROUP_CANCELS": "acme/widgets/ci.yaml", "DISPATCH_CANCEL_APP_ID": "0",
		}, "DISPATCH_CANCEL_APP_CLIENT_ID: required\nDISPATCH_CANCEL_APP_ID: invalid\nDISPATCH_CANCEL_APP_PEM_B64: required\n"},
		{"a merge bot in stage mode with no broker", withOverrides(window, map[string]string{
			"DISPATCH_MERGE_BOT_MODES": "acme/widgets=stage", "DISPATCH_MERGE_BOT_GROUP_SIZES": "acme/widgets=4",
		}), "DISPATCH_BROKER_CA_FILE: required\nDISPATCH_BROKER_PROXY_URL: required\nDISPATCH_BROKER_URL: required\n"},
		{"a merge bot in stage mode beside a certificate file that is not there", withOverrides(window, map[string]string{
			"DISPATCH_MERGE_BOT_MODES": "acme/widgets=stage", "DISPATCH_MERGE_BOT_GROUP_SIZES": "acme/widgets=4", "DISPATCH_BROKER_CA_FILE": "/nonexistent/ca.pem",
		}), "DISPATCH_BROKER_CA_FILE: invalid\nDISPATCH_BROKER_PROXY_URL: required\nDISPATCH_BROKER_URL: required\n"},
		{"a merge bot in print mode beside a certificate file that is not there", withOverrides(window, map[string]string{
			"DISPATCH_MERGE_BOT_MODES": "acme/widgets=print", "DISPATCH_MERGE_BOT_GROUP_SIZES": "acme/widgets=4", "DISPATCH_BROKER_CA_FILE": "/nonexistent/ca.pem",
		}), "DISPATCH_BROKER_CA_FILE: invalid\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			env := map[string]string{"DATABASE_URL": "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch"}
			maps.Copy(env, row.set)
			requireReleaseCommandRefusal(t, env, row.want)
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("commands refusing a missing merge setting made %d connections, want none", n)
	}
}

// A setting set together with another, whose own value is refused, needs none of the others,
// since its fix to unset may leave the group unset; beside one whose own value is taken, each left
// unset is required: the service-account issuer and audience, the decision model's endpoint and
// token file, and the GitHub comparison reader's profile, repository and service. The commands
// refuse each before they connect to anything.
func TestConfigCheckNamesACompanionOnlyBesideATakenSetting(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	for _, row := range []struct {
		name string
		set  map[string]string
		want string
	}{
		{"a service-account issuer of no form alone", map[string]string{"DISPATCH_OIDC_ISSUER": "https://issuer.example/?tenant=dispatch"},
			"DISPATCH_OIDC_ISSUER: invalid\n"},
		{"a service-account issuer alone", map[string]string{"DISPATCH_OIDC_ISSUER": "https://issuer.example"},
			"DISPATCH_OIDC_AUDIENCE: required\n"},
		{"a decision endpoint of no form alone", map[string]string{"DISPATCH_DECISION_MODEL_ENDPOINT": "http://decide.example"},
			"DISPATCH_DECISION_MODEL_ENDPOINT: invalid\n"},
		{"a decision endpoint alone", map[string]string{"DISPATCH_DECISION_MODEL_ENDPOINT": "https://decide.example"},
			"DISPATCH_DECISION_MODEL_TOKEN_FILE: required\n"},
		{"a comparison repository of no form alone", map[string]string{"DISPATCH_GITHUB_READ_REPOSITORY": "not-a-repository"},
			"DISPATCH_GITHUB_READ_REPOSITORY: invalid\n"},
		{"a comparison repository alone", map[string]string{"DISPATCH_GITHUB_READ_REPOSITORY": comparisonTestRepo},
			"DISPATCH_GITHUB_READ_BROKER_PROFILE: required\nDISPATCH_GITHUB_READ_BROKER_SERVICE: required\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			env := map[string]string{"DATABASE_URL": "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch"}
			maps.Copy(env, row.set)
			requireReleaseCommandRefusal(t, env, row.want)
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("commands refusing a companion setting made %d connections, want none", n)
	}
}

// A model group's ceiling counts toward its partial set only where it is more than the least the
// group's calls are charged, since the same run refuses a ceiling at or under it. Beside a
// stand-in model the run refuses, which a fix may set, the group's endpoint and key file count
// toward none, since a set stand-in refuses each. The commands refuse each before they connect to
// anything.
func TestConfigCheckTakesAModelSettingOnlyWhereTheRunTakesIt(t *testing.T) {
	t.Parallel()
	keyFile := filepath.Join(t.TempDir(), "model-key")
	if err := os.WriteFile(keyFile, []byte("model-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	type modelRow struct {
		name string
		set  map[string]string
		want string
	}
	refusedStandIn := map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_MODEL_URL": "ftp://outside.example"}
	var rows []modelRow
	for _, spec := range []modelGroupSpec{rewriteDefineModelSpec, commandBarModelSpec} {
		least, err := spec.leastCharge(reviewer.DefaultRules)
		if err != nil {
			t.Fatal(err)
		}
		missing := spec.prefix + "DEPLOYMENT: required\n" + spec.prefix + "ENDPOINT: required\n"
		if spec.soleKind == modelKindAnthropic {
			missing += spec.prefix + "KEY_FILE: required\n"
		}
		missing += spec.prefix + "KIND: required\n"
		rows = append(rows,
			modelRow{spec.whose + " ceiling at the least its calls are charged", map[string]string{spec.prefix + "TOKENS_PER_MINUTE": strconv.Itoa(least)},
				spec.prefix + "TOKENS_PER_MINUTE: invalid\n"},
			modelRow{spec.whose + " ceiling one token above it", map[string]string{spec.prefix + "TOKENS_PER_MINUTE": strconv.Itoa(least + 1)}, missing},
			modelRow{spec.whose + " endpoint beside a refused stand-in", withOverrides(refusedStandIn, map[string]string{spec.prefix + "ENDPOINT": "https://models.example"}),
				"DISPATCH_TEST_MODEL_URL: invalid\n"},
		)
	}
	rows = append(rows, modelRow{"the command bar's key file beside a refused stand-in",
		withOverrides(refusedStandIn, map[string]string{commandBarModelSpec.prefix + "KEY_FILE": keyFile}), "DISPATCH_TEST_MODEL_URL: invalid\n"})
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			env := map[string]string{"DATABASE_URL": "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch"}
			maps.Copy(env, row.set)
			requireReleaseCommandRefusal(t, env, row.want)
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("commands refusing a model setting made %d connections, want none", n)
	}
}

// The command bar's model group takes anthropic alone, so a group set in part with no kind needs,
// beside its kind, what every fix of that kind needs: an anthropic group's key file. Config check
// and migrate name both as required in one run. Beside the stand-in model, which takes the place of
// the key file, they name the kind and not the key file.
func TestConfigCheckNamesTheCommandBarsKeyFileBesideItsMissingKind(t *testing.T) {
	t.Parallel()
	classes := func(t *testing.T, env map[string]string, args ...string) map[string]string {
		t.Helper()
		code, out, errOut := runReleaseCommand(t, env, args...)
		if code != 1 || out != "" {
			t.Errorf("%s: exit %d, stdout %q, want exit 1 and no stdout\n%s", strings.Join(args, " "), code, out, errOut)
		}
		named := map[string]string{}
		for _, line := range strings.Split(errOut, "\n") {
			if name, class, found := strings.Cut(line, ": "); found {
				named[name] = class
			}
		}
		return named
	}
	group := map[string]string{
		commandBarModel + "ENDPOINT":          gatewayEndpoint,
		commandBarModel + "DEPLOYMENT":        "claude-haiku-4-5-20251001",
		commandBarModel + "TOKENS_PER_MINUTE": "40000",
	}
	standIn := map[string]string{
		"DISPATCH_TEST_HOOKS":                 "1",
		"DISPATCH_TEST_MODEL_URL":             "http://127.0.0.1:9040",
		commandBarModel + "DEPLOYMENT":        "claude-haiku-4-5-20251001",
		commandBarModel + "TOKENS_PER_MINUTE": "40000",
	}
	for _, args := range [][]string{{"config", "check"}, {"migrate"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			named := classes(t, group, args...)
			for _, name := range []string{commandBarModel + "KIND", commandBarModel + "KEY_FILE"} {
				if named[name] != "required" {
					t.Errorf("a command bar group set in part with no kind: %s is named %q, want required (named: %v)", name, named[name], named)
				}
			}
			named = classes(t, standIn, args...)
			if named[commandBarModel+"KIND"] != "required" || named[commandBarModel+"KEY_FILE"] != "" {
				t.Errorf("a command bar group with no kind beside the stand-in: named %v, want its KIND required and its KEY_FILE unnamed", named)
			}
		})
	}
}

func TestConfigCheckNamesOnlyTheInvalidMergeWindowSetting(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	for _, name := range []string{"DISPATCH_MERGE_WINDOW_REPOS", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS", "DISPATCH_MERGE_BOT_MODES", "DISPATCH_MERGE_BOT_GROUP_SIZES", "DISPATCH_MERGE_BOT_STACKS"} {
		t.Run(name, func(t *testing.T) {
			env := map[string]string{
				"DATABASE_URL":                          "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch",
				"DISPATCH_MERGE_WINDOW_REPOS":           "acme/widgets",
				"DISPATCH_MERGE_WINDOW_WORKER_URL":      peer.URL,
				"DISPATCH_MERGE_WINDOW_QUEUE_CAPS":      "acme/widgets=3",
				"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK":  "dispatch-approval",
				"DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": "123456",
				"DISPATCH_MERGE_BOT_MODES":              "acme/widgets=print",
				"DISPATCH_MERGE_BOT_GROUP_SIZES":        "acme/widgets=4",
				"DISPATCH_MERGE_BOT_STACKS":             "acme/widgets",
			}
			env[name] = configCheckCases[name].value
			requireReleaseCommandRefusal(t, env, name+": invalid\n")
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("commands with invalid merge-window settings made %d connections, want none", n)
	}
}

// While DISPATCH_MERGE_WINDOW_REPOS is refused, config check and migrate still judge the queue
// caps, the approval pair and the merge bot's modes, group sizes and stacks by the rules that need no
// repository list: an entry's shape, its cap, mode or size, a repository that is no GitHub
// owner/name and a repository named twice, wherever the entry stands in the list, an App id that
// is no number, and the other half of a pair with one half set, as required. A print mode with no
// size names only the list,
// since which repositories need a size is judged against it. Each command names the repository
// list and each setting so refused, by its name alone, names no valid setting beside them, and
// connects to nothing.
func TestConfigCheckReportsIndependentMergeWindowErrors(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	const (
		repos = "DISPATCH_MERGE_WINDOW_REPOS"
		caps  = "DISPATCH_MERGE_WINDOW_QUEUE_CAPS"
		check = "DISPATCH_MERGE_WINDOW_APPROVAL_CHECK"
		appID = "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID"
		modes = "DISPATCH_MERGE_BOT_MODES"
		sizes = "DISPATCH_MERGE_BOT_GROUP_SIZES"
		stack = "DISPATCH_MERGE_BOT_STACKS"
	)
	for _, row := range []struct {
		name string
		env  map[string]string
		want []string // the lines config check prints, in its order
	}{
		{"an approval check alone", map[string]string{caps: "acme/widgets=3", check: "dispatch-approval"}, []string{appID + ": required", repos + ": invalid"}},
		{"an approval App id that is no number", map[string]string{caps: "acme/widgets=3", check: "dispatch-approval", appID: "app-1"}, []string{appID + ": invalid", repos + ": invalid"}},
		{"a malformed queue cap", map[string]string{caps: configCheckCases[caps].value, check: "dispatch-approval", appID: "123456"}, []string{caps + ": invalid", repos + ": invalid"}},
		{"an entry with no cap after a valid one", map[string]string{caps: "acme/widgets=3,acme/gadgets", check: "dispatch-approval", appID: "123456"}, []string{caps + ": invalid", repos + ": invalid"}},
		{"a cap of zero after a valid one", map[string]string{caps: "acme/widgets=3,acme/gadgets=0", check: "dispatch-approval", appID: "123456"}, []string{caps + ": invalid", repos + ": invalid"}},
		{"a repository capped twice", map[string]string{caps: "acme/widgets=3,ACME/Widgets=4", check: "dispatch-approval", appID: "123456"}, []string{caps + ": invalid", repos + ": invalid"}},
		{"a repository that is no owner/name", map[string]string{caps: "widgets=3", check: "dispatch-approval", appID: "123456"}, []string{caps + ": invalid", repos + ": invalid"}},
		{"a repository of three parts after a valid one", map[string]string{caps: "acme/widgets=3,a/b/c=3", check: "dispatch-approval", appID: "123456"}, []string{caps + ": invalid", repos + ": invalid"}},
		{"an approval check alone beside a list refused for NATS", map[string]string{repos: "acme/widgets", "DISPATCH_NATS_DISABLED": "1", caps: "acme/widgets=3", check: "dispatch-approval"}, []string{appID + ": required", repos + ": invalid"}},
		{"a merge bot mode the bot does not have", map[string]string{modes: "acme/widgets=act"}, []string{modes + ": invalid", repos + ": invalid"}},
		{"a merge bot group size of zero", map[string]string{sizes: "acme/widgets=0"}, []string{sizes + ": invalid", repos + ": invalid"}},
		{"a print mode with no group size", map[string]string{modes: "acme/widgets=print", sizes: ""}, []string{repos + ": invalid"}},
		{"a merge bot stack named twice", map[string]string{stack: "acme/widgets,ACME/Widgets"}, []string{stack + ": invalid", repos + ": invalid"}},
		{"a merge bot stack that is no owner/name", map[string]string{stack: "widgets"}, []string{stack + ": invalid", repos + ": invalid"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			env := map[string]string{
				"DATABASE_URL":                     "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch",
				repos:                              configCheckCases[repos].value,
				"DISPATCH_MERGE_WINDOW_WORKER_URL": peer.URL,
			}
			maps.Copy(env, row.env)
			requireReleaseCommandRefusal(t, env, strings.Join(row.want, "\n")+"\n")
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("commands with invalid merge-window settings made %d connections, want none", n)
	}
}

// A reader of two settings names each one it refuses by that setting's own name: the meaning
// vector fill's duty and WAL rate (meaningVectorsFillPacing), and the GitHub account link's web
// origin and callback (readGitHubLink). The second of each pair is named when it alone is wrong,
// and beside the first when both are. Beside a refused DISPATCH_OIDC_ISSUER, a service-account
// reader with no subject is named too, and one that names an issuer is not judged, since a fix of
// the issuers could make it right. Config check and migrate each print those names alone and
// connect to nothing.
func TestConfigCheckNamesEachRefusedSettingOfAPair(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	const (
		duty     = "DISPATCH_MEANING_FILL_DUTY"
		walRate  = "DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND"
		origin   = "DISPATCH_GITHUB_WEB_ORIGIN"
		callback = "DISPATCH_GITHUB_LINK_CALLBACK_URL"
		issuer   = "DISPATCH_OIDC_ISSUER"
		audience = "DISPATCH_OIDC_AUDIENCE"
		readers  = "DISPATCH_PROJECT_REPOSITORY_READERS"
		broker   = "DISPATCH_BROKER_URL"
		proxy    = "DISPATCH_BROKER_PROXY_URL"
		caFile   = "DISPATCH_BROKER_CA_FILE"
		iam      = "DISPATCH_TEST_BROKER_IAM_URL"
	)
	ca := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(ca, testAuthorityPEM(t), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name string
		env  map[string]string
		want []string // the names config check prints, in its order
	}{
		{"a WAL rate beside a valid duty", map[string]string{duty: "0.5", walRate: configCheckCases[walRate].value}, []string{walRate}},
		{"a duty and a WAL rate", map[string]string{duty: configCheckCases[duty].value, walRate: configCheckCases[walRate].value}, []string{duty, walRate}},
		{"a callback beside a valid origin", map[string]string{origin: "https://github.example", callback: configCheckCases[callback].value}, []string{callback}},
		{"an origin and a callback", map[string]string{origin: configCheckCases[origin].value, callback: configCheckCases[callback].value}, []string{callback, origin}},
		{"a reader with no subject beside a refused issuer", map[string]string{issuer: configCheckCases[issuer].value, audience: "agents", readers: "=cipher"}, []string{issuer, readers}},
		{"a reader naming an issuer beside a refused issuer", map[string]string{issuer: configCheckCases[issuer].value, audience: "agents", readers: "reader=cipher"}, []string{issuer}},
		{"a broker URL, a proxy URL and a CA file", map[string]string{broker: configCheckCases[broker].value, proxy: configCheckCases[proxy].value, caFile: configCheckCases[caFile].value}, []string{caFile, proxy, broker}},
		{"a broker URL beside a stand-in IAM without the test hooks", map[string]string{broker: configCheckCases[broker].value, proxy: "https://proxy.example", caFile: ca, iam: "http://127.0.0.1:4242"}, []string{broker, iam}},
	} {
		t.Run(row.name, func(t *testing.T) {
			env := map[string]string{"DATABASE_URL": "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch"}
			maps.Copy(env, row.env)
			want := ""
			for _, name := range row.want {
				want += name + ": invalid\n"
			}
			requireReleaseCommandRefusal(t, env, want)
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("commands with refused pacing or GitHub link settings made %d connections, want none", n)
	}
}

func TestConfigCheckMakesNoNetworkCall(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, true)
	proxy := releaseNetworkRecorder(t, &calls, false)
	host := strings.TrimPrefix(peer.URL, "https://")
	_, port, err := net.SplitHostPort(host)
	if err != nil {
		t.Fatal(err)
	}
	alias := "http://" + net.JoinHostPort("localhost", port)
	env := map[string]string{
		"DATABASE_URL": "postgres://" + host + "/dispatch", "NATS_URLS": "wss://" + host,
		"DISPATCH_SIGNIN_ISSUER": peer.URL, "DISPATCH_SIGNIN_CLIENT_ID": "client",
		"DISPATCH_SIGNIN_CLIENT_SECRET": "secret", "DISPATCH_SIGNIN_GROUP": "group",
		"DISPATCH_SERVER_URL": peer.URL, "DISPATCH_PROOF_ORIGINS": peer.URL,
		"DISPATCH_SERVED_ORIGINS":  alias,
		"DISPATCH_GITHUB_API_BASE": peer.URL, "ENVOY_URL": peer.URL,
		"DISPATCH_OIDC_ISSUER": peer.URL, "DISPATCH_OIDC_AUDIENCE": "audience",
		"DISPATCH_AGENT_SECRETS_URL": peer.URL, "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": "read-on-use",
		"ENVOY_ACCOUNT_GOOGLE_AUDIENCE": "metadata-server-must-not-be-called",
		"DISPATCH_EMBEDDER":             "azure", "DISPATCH_AZURE_EMBED_ENDPOINT": peer.URL,
		"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "100", "DISPATCH_AZURE_TENANT_ID": "tenant",
		"DISPATCH_AZURE_CLIENT_ID": "client", "DISPATCH_AZURE_FEDERATED_TOKEN_FILE": "read-on-use",
		"HTTP_PROXY": proxy.URL, "HTTPS_PROXY": proxy.URL,
		"GCE_METADATA_HOST": proxy.Listener.Addr().String(),
	}
	_, cancelPEM := githubtest.Key(t)
	maps.Copy(env, cancelEnvironment(cancelPEM, map[string]string{"DISPATCH_MERGE_GROUP_CANCELS": "acme/widgets/ci.yaml"}))
	maps.Copy(env, anthropicGroup(commandBarModel, map[string]string{commandBarModel + "ENDPOINT": peer.URL}))
	requireConfigCheck(t, env, 0, "OK")
	delete(env, "DISPATCH_SERVED_ORIGINS")
	env["DISPATCH_FORMER_ORIGINS"] = alias
	requireConfigCheck(t, env, 0, "OK")
	if n := calls.Load(); n != 0 {
		t.Errorf("network peers accepted %d connections, want none", n)
	}
}

// releaseNetworkRecorder counts accepted connections even when the client sends no HTTP request.
func releaseNetworkRecorder(t *testing.T, calls *atomic.Int64, tls bool) *httptest.Server {
	t.Helper()
	server := httptest.NewUnstartedServer(http.NotFoundHandler())
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			calls.Add(1)
		}
	}
	if tls {
		server.StartTLS()
	} else {
		server.Start()
	}
	t.Cleanup(server.Close)
	return server
}

func TestConfigCheckPrintsNoValueAndNoPathOnEitherStream(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "never-print-this-path")
	out, errOut := requireConfigCheck(t, map[string]string{
		"DISPATCH_FOO": "secretvalue", "DISPATCH_PARENT_STATUS_RULE_PROJECTS": "maybe",
		"DISPATCH_MAX_LIVE_ROOMS": "fiftysecretrooms", "DISPATCH_AZURE_EMBED_KEY_FILE": path,
		"NATS_NKEY_SEED_FILE": path, "NATS_URLS": "not-a-nats-url://hidden",
		"DISPATCH_SERVER_URL": "https://example.com/secret-path", "DATABASE_URL": "",
		"DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_ENDPOINT": "hidden-embed-url",
		"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "hidden-embed-quota",
		"ENVOY_SESSION_LIVE_WINDOW":              "hidden-warning-duration", "DISPATCH_REVIEWER_APP_ID": "hidden-warning-id",
		"DISPATCH_MERGE_WINDOW_QUEUE_CAPS": "hidden-window-cap", "DISPATCH_MERGE_GROUP_CANCELS": "hidden-cancel-list",
		"DISPATCH_CANCEL_APP_CLIENT_ID": "Iv1.cancel", "DISPATCH_CANCEL_APP_ID": "hidden-cancel-id", "DISPATCH_CANCEL_APP_PEM_B64": "hidden-cancel-key",
	}, 1, "DISPATCH_FOO: unknown", "DISPATCH_PARENT_STATUS_RULE_PROJECTS: invalid", "DISPATCH_MAX_LIVE_ROOMS: invalid",
		"DISPATCH_AZURE_EMBED_KEY_FILE: it does not exist", "NATS_NKEY_SEED_FILE: it does not exist", "NATS_URLS:", "DISPATCH_SERVER_URL:", "DATABASE_URL: required",
		"DISPATCH_AZURE_EMBED_ENDPOINT: invalid", "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE: invalid",
		"DISPATCH_MERGE_WINDOW_QUEUE_CAPS: invalid", "DISPATCH_MERGE_GROUP_CANCELS: invalid", "DISPATCH_CANCEL_APP_ID: invalid")
	for _, forbidden := range []string{"secretvalue", "maybe", "fiftysecretrooms", "never-print-this-path", path, "hidden", "secret-path"} {
		if strings.Contains(out, forbidden) || strings.Contains(errOut, forbidden) {
			t.Errorf("config check printed a forbidden value on stdout or stderr: %q", forbidden)
		}
	}
}

func TestConfigCheckPassesAValidEnvironment(t *testing.T) {
	t.Parallel()
	out, errOut := requireConfigCheck(t, map[string]string{"DISPATCH_PARENT_STATUS_RULE_PROJECTS": "ACME"}, 0, "OK")
	if strings.Count(out, "\n") != 1 || errOut != "" {
		t.Errorf("config check: want one OK line and no stderr, got %q, %q", out, errOut)
	}
	if code, out, errOut := runReleaseCommand(t, nil, "config", "typo"); code != 2 || !strings.Contains(out+errOut, "Usage:") {
		t.Errorf("config typo: %d, %q, %q; want usage, exit 2", code, out, errOut)
	}
}

func TestConfigCheckIgnoresAnEmptyRemovedSetting(t *testing.T) {
	t.Parallel()
	out, errOut := requireConfigCheck(t, map[string]string{
		"DISPATCH_PARENT_STATUS_RULE_PROJECTS": "ACME", "DISPATCH_DEFAULT_PROJECT": "",
	}, 0, "OK")
	if strings.Contains(out, "DISPATCH_DEFAULT_PROJECT") || errOut != "" {
		t.Errorf("config check reported an empty removed setting: stdout %q, stderr %q", out, errOut)
	}
}

func TestConfigCheckReportsCancelAndPrimaryAppConflictsIndependently(t *testing.T) {
	t.Parallel()
	_, pem := githubtest.Key(t)
	for primary, credentials := range map[string]map[string]string{
		"without primary": {},
		"with primary":    {"DISPATCH_APP_CLIENT_ID": "Iv1.primary", "DISPATCH_APP_PEM_B64": pem},
	} {
		for mode, base := range map[string]string{"remote": "https://api.github.com", "loopback": "http://localhost:9022"} {
			t.Run(primary+"/"+mode, func(t *testing.T) {
				t.Parallel()
				env := cancelEnvironment(pem, map[string]string{
					"DISPATCH_MERGE_GROUP_CANCELS": "acme/widgets/ci.yaml",
					"DISPATCH_DEV_SIGNIN":          "1", "DISPATCH_LISTEN_HOST": "127.0.0.1",
					"DISPATCH_SERVER_URL": devSignInOrigin, "DISPATCH_GITHUB_API_BASE": base,
				})
				maps.Copy(env, credentials)
				if mode == "loopback" {
					out, errOut := requireConfigCheck(t, env, 0, "config check: OK\n")
					if out != "config check: OK\n" || errOut != "" {
						t.Errorf("loopback config check: stdout %q, stderr %q", out, errOut)
					}
					return
				}
				want := []string{"DISPATCH_CANCEL_APP_PEM_B64: conflict"}
				if len(credentials) > 0 {
					want = append(want, "DISPATCH_GITHUB_API_BASE: conflict")
				}
				out, errOut := requireConfigCheck(t, env, 1, want...)
				for _, value := range []string{pem, strings.Split(pem, "\n")[1], base, "Iv1.cancel", "Iv1.primary"} {
					if strings.Contains(out+errOut, value) {
						t.Error("config check printed an App credential or API-base value")
					}
				}
			})
		}
	}
}

// A cancel App setting refused stops migrate before it connects to anything, and migrate names it
// beside each other cancel App setting it refuses in the same run: the key beside the client ID's
// and the ID's cases is no key.
func TestConfigCheckCancelRefusalsStopMigrateBeforeAnyConnection(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	for name, want := range map[string]string{
		"DISPATCH_MERGE_GROUP_CANCELS":  "DISPATCH_MERGE_GROUP_CANCELS: invalid\n",
		"DISPATCH_CANCEL_APP_CLIENT_ID": "DISPATCH_CANCEL_APP_CLIENT_ID: required\nDISPATCH_CANCEL_APP_PEM_B64: invalid\n",
		"DISPATCH_CANCEL_APP_ID":        "DISPATCH_CANCEL_APP_ID: invalid\nDISPATCH_CANCEL_APP_PEM_B64: invalid\n",
		"DISPATCH_CANCEL_APP_PEM_B64":   "DISPATCH_CANCEL_APP_PEM_B64: invalid\n",
	} {
		t.Run(name, func(t *testing.T) {
			tc := configCheckCases[name]
			env := map[string]string{"DATABASE_URL": "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch", name: tc.value}
			maps.Copy(env, tc.also)
			code, out, errOut := runReleaseCommand(t, env, "migrate")
			if code != 1 || out != "" || errOut != want {
				t.Errorf("migrate: exit %d, stdout %q, stderr %q; want exit 1, no stdout and the stderr %q", code, out, errOut, want)
			}
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("migrate with invalid cancel settings made %d connections, want none", n)
	}
}

type failedCommandWriter struct{}

func (failedCommandWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestConfigCheckAndMigrateHelpFailWhenStdoutCannotBeWritten(t *testing.T) {
	t.Parallel()
	if printConfigCheck(nil, failedCommandWriter{}, io.Discard) {
		t.Error("config check reported success after its stdout write failed")
	}
	if code := migrateCommand(t.Context(), []string{"--help"}, nil, failedCommandWriter{}, io.Discard); code != 1 {
		t.Errorf("migrate --help with a failed stdout write: exit %d, want 1", code)
	}
}
