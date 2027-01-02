package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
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
	"testing"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func releaseCommand(t *testing.T, env map[string]string, args ...string) *exec.Cmd {
	t.Helper()
	values := map[string]string{
		"DATABASE_URL": "postgres://dispatch@127.0.0.1:5432/dispatch", "DISPATCH_AGENT_TOKEN": "agent-token",
		"DISPATCH_WEB_DIST": t.TempDir(),
	}
	maps.Copy(values, env)
	return dispatchCommand(t, cmdtest.Build(t, "envoy-dispatch", serverTag), values, args...)
}

func runReleaseCommand(t *testing.T, env map[string]string, args ...string) (int, string, string) {
	t.Helper()
	cmd := releaseCommand(t, env, args...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	return exitCode(t, cmd, err, out.String()+errOut.String()), out.String(), errOut.String()
}

// exitCode ends the test for a command that a signal ended, whose ExitCode is -1: read as a code,
// that is a refusal to a test that wants any code but 0.
func exitCode(t testing.TB, cmd *exec.Cmd, err error, output string) int {
	t.Helper()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		return exit.ExitCode()
	}
	t.Fatalf("%v ended without an exit code: %v\n%s", cmd.Args, err, output)
	return -1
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
		"DISPATCH_MERGE_BOT_RETRY_RECORD":       "secretvalue",
		"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK":  "secretvalue",
		"DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": "secretvalue",
	}
	want := []string{
		"DISPATCH_FOO: unknown", "DISPATCH_PORT_FILE: unknown", "DISPATCH_MERGE_BOT_RETRY_RECORD: unknown",
		"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK: unknown", "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID: unknown",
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
		"ENVOY_STREAM_MAX_BYTES": "no longer a byte count", "DISPATCH_MERGE_BOT_CI": "dispatch", "DISPATCH_REVIEWER_APP_ID": "5341243",
		"DISPATCH_SEARCH_HEDGE_AFTER": "nine",
	}, 0, "OK")
}

type configCheckCase struct {
	value string
	also  map[string]string
}

func withCase(env map[string]string, name, value string) map[string]string {
	if value == "" {
		delete(env, name)
	} else {
		env[name] = value
	}
	return env
}

const configCheckAt = "@"

var configCheckCases = map[string]configCheckCase{
	"DATABASE_URL":                               {"postgres://user:bad" + configCheckAt + "secret" + configCheckAt + "host/db", nil},
	"DISPATCH_CLICKHOUSE_URL":                    {"invalid-secret", map[string]string{"DISPATCH_CLICKHOUSE_SCHEMA_USER": "legion_schema"}},
	"DISPATCH_CLICKHOUSE_SCHEMA_USER":            {"invalid-secret", nil},
	"DISPATCH_CLICKHOUSE_READ_USER":              {"invalid-secret", nil},
	"DISPATCH_POD_VIEW_PROJECT":                  {"invalid_secret", nil},
	"DISPATCH_POD_VIEW_LOCATIONS":                {"invalid_secret", map[string]string{"DISPATCH_POD_VIEW_PROJECT": "example-project"}},
	"DISPATCH_POD_VIEW_EVICTIONS":                {"invalid-secret", map[string]string{"DISPATCH_POD_VIEW_PROJECT": "example-project"}},
	"DISPATCH_POD_VIEW_OOM_KILLS":                {"invalid-secret", map[string]string{"DISPATCH_POD_VIEW_PROJECT": "example-project"}},
	"DISPATCH_POD_VIEW_DISK_VOLUME":              {"invalid_secret", map[string]string{"DISPATCH_POD_VIEW_PROJECT": "example-project"}},
	"DISPATCH_POD_VIEW_GUEST_DISK_USED":          {"invalid-secret", map[string]string{"DISPATCH_POD_VIEW_PROJECT": "example-project", "DISPATCH_POD_VIEW_DISK_VOLUME": "work"}},
	"DISPATCH_POD_VIEW_GUEST_DISK_TOTAL":         {"invalid-secret", map[string]string{"DISPATCH_POD_VIEW_PROJECT": "example-project", "DISPATCH_POD_VIEW_DISK_VOLUME": "work"}},
	"DISPATCH_POD_VIEW_SPEND_TABLE":              {"invalid-secret", map[string]string{"DISPATCH_POD_VIEW_PROJECT": "example-project"}},
	"DISPATCH_POD_VIEW_CALLS_TABLE":              {"invalid-secret", map[string]string{"DISPATCH_POD_VIEW_PROJECT": "example-project"}},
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
	"DISPATCH_MAX_DOC_CONNECTIONS":               {"invalid-secret", nil},
	"DISPATCH_OPEN_DOCUMENTS_LIMIT":              {"invalid-secret", nil},
	"DISPATCH_OUTBOX_LANE_WINDOW":                {"invalid-secret", nil},
	"DISPATCH_CONNECTION_BUDGET":                 {"invalid-secret", nil},
	"DISPATCH_CONNECTION_PROCESSES":              {"invalid-secret", nil},
	"XDG_CONFIG_HOME":                            {"invalid-path", nil},
	"DISPATCH_SERVER_URL":                        {"https://example.com/invalid-secret", nil},
	"DISPATCH_SERVED_ORIGINS":                    {"https://example.com/invalid-secret", nil},
	"DISPATCH_FORMER_ORIGINS":                    {"https://example.com/invalid-secret", nil},
	"DISPATCH_PUSH_ENDPOINT_ORIGINS":             {"http://invalid-secret.example", nil},
	"DISPATCH_PUSH_VAPID_KEY":                    {"invalid-secret", nil},
	"DISPATCH_CONVERSATION_FRAME_ORIGINS":        {"http://invalid-secret.example", nil},
	"DISPATCH_TRUSTED_PROXY_RANGES":              {"invalid-secret", nil},
	"NATS_URLS":                                  {"http://invalid-secret.example", nil},
	"DISPATCH_NATIVE_NATS_URLS":                  {"http://invalid-secret.example", nil},
	"NATS_NKEY_SEED":                             {"invalid-secret", nil},
	"NATS_SERVICE_TOKEN_FILE":                    {"unread-on-purpose", map[string]string{"NATS_SERVICE_GOOGLE_AUDIENCE": "audience"}},
	"NATS_SERVICE_GOOGLE_AUDIENCE":               {"invalid-secret", map[string]string{"NATS_SERVICE_TOKEN_FILE": "unread-on-purpose"}},
	"ENVOY_NATS_SOCKS5_PROXY":                    {"invalid-secret", map[string]string{"ENVOY_ALLOW_REMOTE_NATS": "1"}},
	"ENVOY_MESSAGE_ID_KEY_FILE":                  {"invalid-secret", nil},
	"ENVOY_NATS_REPLICAS":                        {"invalid-secret", nil},
	"ENVOY_MACHINE_ID":                           {`host"1`, nil},
	"ENVOY_STREAMS_OPERATOR_MADE":                {"invalid-secret", nil},
	"DISPATCH_ROLE_DELIVERY":                     {"invalid-secret", nil},
	"DISPATCH_MERGE_WINDOW_REPOS":                {"invalid-secret", nil},
	"DISPATCH_MERGE_WINDOW_WORKER_URL":           {"https://user:secret@worker.example", nil},
	"DISPATCH_MERGE_WINDOW_QUEUE_CAPS":           {"invalid-secret", nil},
	"DISPATCH_MERGE_BOT_MODES":                   {"invalid-secret", nil},
	"DISPATCH_MERGE_BOT_GROUP_SIZES":             {"invalid-secret", nil},
	"DISPATCH_MERGE_BOT_STACKS":                  {"invalid-secret", nil},
	"DISPATCH_MERGE_BOT_MIGRATIONS":              {"invalid-secret", nil},
	"DISPATCH_MERGE_BOT_PROFILES":                {"invalid-secret", nil},
	"DISPATCH_MERGE_WINDOW_CI_GATE":              {"invalid-secret", nil},
	"DISPATCH_BROKER_URL":                        {"invalid-secret", map[string]string{"DISPATCH_BROKER_PROXY_URL": "https://proxy.example", "DISPATCH_BROKER_CA_FILE": "unread-on-purpose"}},
	"DISPATCH_BROKER_PROXY_URL":                  {"https://user:secret@proxy.example", map[string]string{"DISPATCH_BROKER_URL": "https://broker.example", "DISPATCH_BROKER_CA_FILE": "unread-on-purpose"}},
	"DISPATCH_BROKER_CA_FILE":                    {"/nonexistent/invalid-secret.pem", map[string]string{"DISPATCH_BROKER_URL": "https://broker.example", "DISPATCH_BROKER_PROXY_URL": "https://proxy.example"}},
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
	"DISPATCH_NEW_ISSUE_LABEL":                   {strings.Repeat("invalid-secret", 4), nil},
	"DISPATCH_NEW_ISSUE_SESSION":                 {"invalid secret", nil},
	"DISPATCH_SPEC_ROOTS":                        {"invalid-secret", nil},
	"DISPATCH_PARENT_STATUS_RULE_PROJECTS":       {"invalid-secret", nil},
	"DISPATCH_MIGRATE_STEP":                      {"invalid-secret", nil},
	"DISPATCH_RECIPIENTS_AT_COMMIT":              {"invalid-secret", nil},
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
	"DISPATCH_SESSION_MOVE_CONSUMERS":            {"invalid-secret=other", nil},
	"DISPATCH_ACCESS_ACCOUNTS":                   {"invalid-secret=other", nil},
	"DISPATCH_PRIVACY_STORES":                    {"archive/invalid-secret=other", nil},
	"DISPATCH_PRIVATE_SWITCH":                    {"invalid-secret", nil},
	"DISPATCH_ADMINS":                            {"invalid-secret", nil},
	"DISPATCH_EXCLUSION_ROSTER_READERS":          {"invalid-secret", nil},
	"DISPATCH_AGENT_SECRETS_URL":                 {"https://example.com/invalid-secret", nil},
	"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE":  {"", map[string]string{"DISPATCH_AGENT_SECRETS_URL": "https://broker.example"}},
	"DISPATCH_PROOF_ORIGINS":                     {"https://example.com/invalid-secret", nil},
	"DISPATCH_SEARCH_FILL":                       {"invalid-secret", nil},
	"DISPATCH_FILE_SEARCH":                       {"invalid-secret", nil},
	"DISPATCH_ISSUE_STREAM_BOUND":                {"invalid-secret", nil},
	"DISPATCH_SEARCH_ADDED_ISSUES":               {"invalid-secret", nil},
	"DISPATCH_RERANKER":                          {"invalid-secret", nil},
	"DISPATCH_AZURE_RERANK_ENDPOINT":             {"invalid-secret", nil},
	"DISPATCH_AZURE_RERANK_DEPLOYMENT":           {"invalid-secret", nil},
	"DISPATCH_RERANK_TIMEOUT":                    {"invalid-secret", nil},
	"DISPATCH_RERANK_EVERY_SEARCH":               {"invalid-secret", nil},
	"DISPATCH_SEARCH_KEYWORD_LIST":               {"invalid-secret", nil},
	"DISPATCH_SEARCH_KEYWORD_LIST_RESTRICTED":    {"invalid-secret", nil},
	"DISPATCH_SEARCH_INDEX_JOINS":                {"invalid-secret", nil},
	"DISPATCH_SEARCH_KEYWORD_MEAN":               {"invalid-secret", nil},
	"DISPATCH_SEARCH_PAGES_WARM_BYTES":           {"invalid-secret", nil},
	"DISPATCH_TEXT_TREE_FILL":                    {"invalid-secret", nil},
	"DISPATCH_MEANING_VECTOR_ARMS":               {"invalid-secret", nil},
	"DISPATCH_MEANING_SLOTS":                     {"invalid-secret", nil},
	"DISPATCH_VERSION_PASS":                      {"invalid-secret", nil},
	"DISPATCH_TABLE_COPIES":                      {"invalid-secret", nil},
	"DISPATCH_TEXT_FILL_PAUSE_BACKENDS":          {"invalid-secret", nil},
	"DISPATCH_TEXT_FILL_WAL_BYTES_PER_SECOND":    {"invalid-secret", nil},
	"DISPATCH_MEANING_FILL_DUTY":                 {"invalid-secret", nil},
	"DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND": {"invalid-secret", nil},
	"DISPATCH_MEANING_PREWARM_SCOPE":             {"invalid-secret", nil},
	"DISPATCH_MEANING_PREWARM_SESSIONS":          {"invalid-secret", nil},
	"DISPATCH_MEANING_GRAPH_BUILD_MEMORY":        {"invalid-secret", nil},
	"DISPATCH_MEANING_GRAPH_BUILD_CPUS":          {"invalid-secret", nil},
	"DISPATCH_MEANING_GRAPH_BUILD_WORKERS":       {"invalid-secret", nil},
	"DISPATCH_SEARCH_COVERAGE_ITEMS_PER_MINUTE":  {"invalid-secret", nil},
	"DISPATCH_SEARCH_COVERAGE_WINDOW_FLOOR":      {"invalid-secret", nil},
	"DISPATCH_INVOCATIONS":                       {"invalid-secret", nil},
	"DISPATCH_CREATE_HELD_PLAN_FIELDS":           {"invalid-secret", nil},
	"DISPATCH_CONVERSATION_TREE":                 {"invalid-secret", nil},
	"DISPATCH_ISSUE_CREATE_SCOPE":                {"invalid-secret", nil},
	"DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS":      {"invalid-secret", nil},
	"DISPATCH_FORWARD_MERGE_MANUAL_RESULTS":      {"invalid-secret", nil},
	"DISPATCH_EMBEDDER":                          {"invalid-secret", nil},
	"DISPATCH_AZURE_EMBED_ENDPOINT":              {"invalid-secret", map[string]string{"DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "100", "DISPATCH_AZURE_EMBED_KEY": "key"}},
	"DISPATCH_AZURE_EMBED_DEPLOYMENT":            {"invalid-secret", nil},
	"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE":     {"invalid-secret", map[string]string{"DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_ENDPOINT": "https://example.com", "DISPATCH_AZURE_EMBED_KEY": "key"}},
	"DISPATCH_AZURE_EMBED_KEY":                   {"invalid-secret", nil},
	"DISPATCH_AZURE_TENANT_ID":                   {"invalid-secret", nil},
	"DISPATCH_AZURE_CLIENT_ID":                   {"invalid-secret", nil},
	"DISPATCH_AZURE_FEDERATED_TOKEN_FILE":        {"unread-on-purpose", nil},
	"DISPATCH_DEV_SIGNIN":                        {"invalid-secret", nil},
	"DISPATCH_DEV_SIGNIN_SHARED_KEY":             {"invalid-secret", nil},
	"DISPATCH_DEV_EMBEDDER":                      {"invalid-secret", nil},
	"DISPATCH_CLOSE_PULL_REQUESTS":               {"invalid-secret", nil},
	"DISPATCH_SESSION_COPY_FORM":                 {"invalid-secret", nil},

	"DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS": {"invalid-secret", nil},

	"DISPATCH_REVIEWER_RULES":                         {"invalid-secret", nil},
	"DISPATCH_REWRITE_DEFINE_MODEL_KIND":              {"invalid-secret", nil},
	"DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT":          {"http://outside.example", groupWithout(anthropicGroup(rewriteDefineModel, nil), rewriteDefineModel+"ENDPOINT")},
	"DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT":        {"", groupWithout(anthropicGroup(rewriteDefineModel, nil), rewriteDefineModel+"DEPLOYMENT")},
	"DISPATCH_REWRITE_DEFINE_MODEL_API_VERSION":       {"invalid-secret", anthropicGroup(rewriteDefineModel, nil)},
	"DISPATCH_REWRITE_DEFINE_MODEL_SCOPE":             {"invalid-secret", anthropicGroup(rewriteDefineModel, nil)},
	"DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE":          {"invalid-secret", azureGroup(rewriteDefineModel, nil)},
	"DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE": {"invalid-secret", groupWithout(anthropicGroup(rewriteDefineModel, nil), rewriteDefineModel+"TOKENS_PER_MINUTE")},
	"DISPATCH_ASK_COMPARE_MODEL_KIND":                 {"invalid-secret", nil},
	"DISPATCH_ASK_COMPARE_MODEL_ENDPOINT":             {"http://outside.example", groupWithout(anthropicGroup(askCompareModel, nil), askCompareModel+"ENDPOINT")},
	"DISPATCH_ASK_COMPARE_MODEL_DEPLOYMENT":           {"", groupWithout(anthropicGroup(askCompareModel, nil), askCompareModel+"DEPLOYMENT")},
	"DISPATCH_ASK_COMPARE_MODEL_API_VERSION":          {"invalid-secret", anthropicGroup(askCompareModel, nil)},
	"DISPATCH_ASK_COMPARE_MODEL_SCOPE":                {"invalid-secret", anthropicGroup(askCompareModel, nil)},
	"DISPATCH_ASK_COMPARE_MODEL_KEY_FILE":             {"invalid-secret", azureGroup(askCompareModel, nil)},
	"DISPATCH_ASK_COMPARE_MODEL_TOKENS_PER_MINUTE":    {"invalid-secret", groupWithout(anthropicGroup(askCompareModel, nil), askCompareModel+"TOKENS_PER_MINUTE")},
	"DISPATCH_COMMAND_BAR_MODEL_KIND":                 {"invalid-secret", nil},
	"DISPATCH_COMMAND_BAR_MODEL_ENDPOINT":             {"http://outside.example", groupWithout(anthropicGroup(commandBarModel, nil), commandBarModel+"ENDPOINT")},
	"DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT":           {"", groupWithout(anthropicGroup(commandBarModel, nil), commandBarModel+"DEPLOYMENT")},
	"DISPATCH_COMMAND_BAR_MODEL_KEY_FILE":             {"", groupWithout(anthropicGroup(commandBarModel, nil), commandBarModel+"KEY_FILE")},
	"DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE":    {"invalid-secret", groupWithout(anthropicGroup(commandBarModel, nil), commandBarModel+"TOKENS_PER_MINUTE")},
	"DISPATCH_MODEL_DEPLOYMENT_QUOTAS":                {"invalid-secret", nil},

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

func groupWithout(group map[string]string, name string) map[string]string {
	rest := maps.Clone(group)
	delete(rest, name)
	return rest
}

func TestConfigCheckNamesEachInvalidSettingWithoutItsValue(t *testing.T) {
	t.Parallel()
	for name, tc := range configCheckCases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := withCase(map[string]string{}, name, tc.value)
			maps.Copy(env, tc.also)
			out, errOut := requireConfigCheck(t, env, 1, name+":")
			if tc.value != "" && strings.Contains(out+errOut, tc.value) {
				t.Error("config check printed a setting value")
			}
		})
	}
}

func TestConfigCheckValidatesMessageIDKeyWithoutNATSCredentials(t *testing.T) {
	t.Parallel()
	const setting = "ENVOY_MESSAGE_ID_KEY_FILE"
	valid, malformed := strings.Repeat("a", 64), strings.Repeat("!", 64)
	for mode, nats := range map[string]map[string]string{
		"NATS on":  nil,
		"NATS off": {"DISPATCH_NATS_DISABLED": "1"},
	} {
		for _, row := range []struct {
			name    string
			key     map[string]string
			problem string
		}{
			{"unset", nil, ""},
			{"valid", map[string]string{setting: writeFile(t, "public-message-id-key", valid)}, ""},
			{"empty path", map[string]string{setting: ""}, "empty"},
			{"missing", map[string]string{setting: filepath.Join(t.TempDir(), "never-print-this-key-path")}, "invalid"},
			{"malformed", map[string]string{setting: writeFile(t, "invalid-message-id-key", malformed)}, "invalid"},
		} {
			t.Run(mode+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				code, want := 0, "OK"
				if row.problem != "" {
					code, want = 1, setting+": "+row.problem
				}
				out, errOut := requireConfigCheck(t, withOverrides(nats, row.key), code, want)
				for _, forbidden := range []string{row.key[setting], valid, malformed} {
					if forbidden != "" && strings.Contains(out+errOut, forbidden) {
						t.Error("config check printed the key path or contents")
					}
				}
			})
		}
	}
}

func TestTheServerRefusesABrokenMessageIDKeyWithNATSOffBeforeAnyConnection(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	malformed := strings.Repeat("!", 64)
	for name, path := range map[string]string{
		"missing":   filepath.Join(t.TempDir(), "never-print-this-key-path"),
		"malformed": writeFile(t, "invalid-message-id-key", malformed),
	} {
		t.Run(name, func(t *testing.T) {
			code, out, errOut := runReleaseCommand(t, map[string]string{
				"DATABASE_URL":              "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch",
				"DISPATCH_NATS_DISABLED":    "1",
				"ENVOY_MESSAGE_ID_KEY_FILE": path,
			})
			if code != 1 || !strings.Contains(errOut, "ENVOY_MESSAGE_ID_KEY_FILE") {
				t.Errorf("the server exited %d, want 1 with a refusal naming ENVOY_MESSAGE_ID_KEY_FILE:\n%s%s", code, out, errOut)
			}
			if strings.Contains(out+errOut, path) || strings.Contains(out+errOut, malformed) {
				t.Error("the server printed the key path or contents")
			}
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("the refused server made %d connections, want none", n)
	}
}

func TestConfigCheckRefusesABlankInheritedDescriptor(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"", " ", "\t\n"} {
		out, errOut := requireConfigCheck(t, map[string]string{"DISPATCH_LISTEN_FD": value}, 1, "DISPATCH_LISTEN_FD: invalid")
		if out != "" || errOut != "DISPATCH_LISTEN_FD: invalid\n" {
			t.Errorf("DISPATCH_LISTEN_FD=%q: stdout = %q, stderr = %q; want only the invalid descriptor problem", value, out, errOut)
		}
	}
}

type configCheckException struct {
	governing []string
	fix       map[string]string
	why       string
}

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
	"DISPATCH_ASK_COMPARE_MODEL_API_VERSION": {[]string{"DISPATCH_ASK_COMPARE_MODEL_KIND"}, map[string]string{"DISPATCH_ASK_COMPARE_MODEL_KIND": "azure"},
		"read by an azure group, which takes any api-version, and refused as set by an anthropic one"},
	"DISPATCH_ASK_COMPARE_MODEL_SCOPE": {[]string{"DISPATCH_ASK_COMPARE_MODEL_KIND", "DISPATCH_TEST_MODEL_URL"}, map[string]string{"DISPATCH_ASK_COMPARE_MODEL_KIND": "azure", "DISPATCH_TEST_MODEL_URL": ""},
		"read by an azure group beside no stand-in model, which takes any scope, and refused as set by an anthropic group or beside a stand-in"},
	"DISPATCH_ASK_COMPARE_MODEL_KEY_FILE": {[]string{"DISPATCH_ASK_COMPARE_MODEL_KIND", "DISPATCH_TEST_MODEL_URL"}, map[string]string{"DISPATCH_ASK_COMPARE_MODEL_KIND": "anthropic", "DISPATCH_TEST_MODEL_URL": ""},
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
	"DISPATCH_SESSION_MOVE_CONSUMERS": {[]string{"DISPATCH_OIDC_ISSUER"}, map[string]string{"DISPATCH_OIDC_ISSUER": "other=https://issuer.example"},
		"the issuer its entry names is judged against DISPATCH_OIDC_ISSUER's issuers alone, so a list naming that issuer takes it"},
	"DISPATCH_ACCESS_ACCOUNTS": {[]string{"DISPATCH_OIDC_ISSUER"}, map[string]string{"DISPATCH_OIDC_ISSUER": "other=https://issuer.example"},
		"the issuer its entry names is judged against DISPATCH_OIDC_ISSUER's issuers alone, so a list naming that issuer takes it"},
	"DISPATCH_PRIVACY_STORES": {[]string{"DISPATCH_OIDC_ISSUER"}, map[string]string{"DISPATCH_OIDC_ISSUER": "other=https://issuer.example"},
		"the entry's issuer is judged against DISPATCH_OIDC_ISSUER, so naming that issuer takes it"},
	"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": {[]string{"DISPATCH_AGENT_SECRETS_URL", gitHubReadProfileSetting, gitHubReadRepositorySetting, gitHubReadServiceSetting},
		map[string]string{"DISPATCH_AGENT_SECRETS_URL": "", gitHubReadProfileSetting: "", gitHubReadRepositorySetting: "", gitHubReadServiceSetting: ""},
		"unset, it is needed only beside a broker URL"},
	"DISPATCH_CLICKHOUSE_SCHEMA_USER": {[]string{"DISPATCH_CLICKHOUSE_URL"}, map[string]string{"DISPATCH_CLICKHOUSE_URL": "https://clickhouse.example"},
		"refused only without a URL, which the URL's own case sets in the run, and taken as any user beside one"},
	"DISPATCH_CLICKHOUSE_READ_USER": {[]string{"DISPATCH_CLICKHOUSE_URL"}, map[string]string{"DISPATCH_CLICKHOUSE_URL": "https://clickhouse.example"},
		"refused only without a URL, which the URL's own case sets in the run, and taken as any user beside one"},
	"NATS_URLS": {[]string{"ENVOY_ALLOW_REMOTE_NATS"}, map[string]string{"ENVOY_ALLOW_REMOTE_NATS": "1"},
		"a remote server is refused only without ENVOY_ALLOW_REMOTE_NATS=1, which the run holds as a companion of ENVOY_NATS_SOCKS5_PROXY's case"},
	"DISPATCH_NATIVE_NATS_URLS": {[]string{"ENVOY_ALLOW_REMOTE_NATS"}, map[string]string{"ENVOY_ALLOW_REMOTE_NATS": "1"},
		"a remote server is refused only without ENVOY_ALLOW_REMOTE_NATS=1, as in NATS_URLS"},
}

var configCheckSignInGoverning = []string{
	"DISPATCH_DEV_EMBEDDER", "DISPATCH_EMBEDDER", "DISPATCH_REWRITE_DEFINE_MODEL_KIND", "DISPATCH_ASK_COMPARE_MODEL_KIND",
	"DISPATCH_TEST_MODELS", "DISPATCH_AZURE_EMBED_KEY", "DISPATCH_AZURE_EMBED_KEY_FILE",
}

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

func TestConfigCheckNamesEveryCaseInOneRun(t *testing.T) {
	t.Parallel()
	for name, exception := range configCheckTogetherUnnamed {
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
			own := withCase(map[string]string{}, name, tc.value)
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
	t.Run("every case at once", func(t *testing.T) {
		t.Parallel()
		env := map[string]string{}
		companions := map[string]string{}
		for name, tc := range configCheckCases {
			withCase(env, name, tc.value)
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
		out, errOut := requireConfigCheck(t, env, 1)
		named := map[string]bool{}
		for _, line := range strings.Split(errOut, "\n") {
			if name, _, found := strings.Cut(line, ": "); found {
				named[name] = true
			}
		}
		for name, tc := range configCheckCases {
			switch exception, excepted := configCheckTogetherUnnamed[name]; {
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
		for name, exception := range configCheckTogetherUnnamed {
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

func TestConfigCheckCollectsWritingAndPoolBudgetProblems(t *testing.T) {
	t.Parallel()
	env := anthropicGroup(rewriteDefineModel, map[string]string{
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
			refused := want
			if args[0] == "migrate" {
				refused, errOut = migrateRefusal(t, want, errOut)
			}
			if code != 1 || out != "" || errOut != refused {
				t.Errorf("%s: exit %d, stdout %q, stderr %q; want exit 1, no stdout and the stderr %q", strings.Join(args, " "), code, out, errOut, refused)
			}
		})
	}
}

var migrateGoesOnPast = logLine("dispatch: migrate goes on past a setting this build does not know").at("WARNING")

func migrateRefusal(t *testing.T, want, errOut string) (string, string) {
	t.Helper()
	var refused, rest strings.Builder
	warned := map[string]bool{}
	for line := range strings.Lines(errOut) {
		if !migrateGoesOnPast.in(line) {
			rest.WriteString(line)
			continue
		}
		name, _ := dispatchlog.ServerLines(line)[0].Field("setting")
		warned[name] = true
	}
	for line := range strings.Lines(want) {
		name, class, _ := strings.Cut(strings.TrimSuffix(line, "\n"), ": ")
		if class != "unknown" {
			refused.WriteString(line)
		} else if !warned[name] {
			t.Errorf("migrate named no unknown setting %s at WARN:\n%s", name, errOut)
		}
	}
	return refused.String(), rest.String()
}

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

func TestConfigCheckWeighsBesideARefusedSettingWhatItsFixCannotChange(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, true)
	host := strings.TrimPrefix(peer.URL, "https://")
	database := "postgres://" + host + "/dispatch"
	refused := "http://" + host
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
		want []string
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

func TestConfigCheckNamesBesideRefusedTestModelsOnlyWhatEveryListRefuses(t *testing.T) {
	t.Parallel()
	least, _ := leastCharged(t)
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, true)
	host := strings.TrimPrefix(peer.URL, "https://")
	database := map[string]string{"DATABASE_URL": "postgres://" + host + "/dispatch"}
	listed := func(ceiling int) map[string]string {
		return withOverrides(azureFederated, withOverrides(database, map[string]string{
			"DISPATCH_TEST_MODELS":                         "grok-4.7=azure,planted",
			"DISPATCH_TEST_MODELS_AZURE_ENDPOINT":          peer.URL,
			"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE": strconv.Itoa(ceiling),
		}))
	}
	for _, row := range []struct {
		name string
		env  map[string]string
		want []string
	}{
		{"each kind's settings beside the stand-in", withOverrides(database, map[string]string{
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
		{"a listed kind's malformed ceiling and a quota for its model", withOverrides(azureFederated, withOverrides(database, map[string]string{
			"DISPATCH_TEST_MODELS":                         "grok-4.7=azure,planted",
			"DISPATCH_TEST_MODELS_AZURE_ENDPOINT":          peer.URL,
			"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE": "not-a-number",
			"DISPATCH_MODEL_DEPLOYMENT_QUOTAS":             "grok-4.7=100",
		})), []string{"DISPATCH_TEST_MODELS: invalid", "DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE: invalid"}},
		{"an endpoint the listed kind refuses and an api-version it takes", withOverrides(azureFederated, withOverrides(database, map[string]string{
			"DISPATCH_TEST_MODELS":                         "grok-4.7=azure,planted",
			"DISPATCH_TEST_MODELS_AZURE_ENDPOINT":          "http://" + host,
			"DISPATCH_TEST_MODELS_AZURE_API_VERSION":       "2024-10-21",
			"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE": "60000",
		})), []string{"DISPATCH_TEST_MODELS: invalid", "DISPATCH_TEST_MODELS_AZURE_ENDPOINT: invalid"}},
		{"the shared sign-in, which nothing else reads", withOverrides(azureFederated, withOverrides(database, map[string]string{
			"DISPATCH_TEST_MODELS": "planted-models",
		})), []string{"DISPATCH_TEST_MODELS: invalid"}},
		{"a listed kind's ceiling at the least a call of the kind is charged", listed(least),
			[]string{"DISPATCH_TEST_MODELS: invalid", "DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE: invalid"}},
		{"a listed kind's ceiling a token over the least a call of the kind is charged", listed(least + 1),
			[]string{"DISPATCH_TEST_MODELS: invalid"}},
		{"a ceiling alone of a kind the list leaves out, at the least a call of the kind is charged", withOverrides(database, map[string]string{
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
		want []string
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
		want []string
	}{
		{"a plain-http broker on the network beside two unset", map[string]string{"DISPATCH_BROKER_URL": "http://secrets.example"},
			[]string{"DISPATCH_BROKER_CA_FILE: invalid", "DISPATCH_BROKER_PROXY_URL: invalid", "DISPATCH_BROKER_URL: invalid"}},
		{"a plain-http broker on the network beside a proxy and no certificate file",
			map[string]string{"DISPATCH_BROKER_URL": "http://secrets.example", "DISPATCH_BROKER_PROXY_URL": proxy},
			[]string{"DISPATCH_BROKER_CA_FILE: invalid", "DISPATCH_BROKER_URL: invalid"}},
		{"a proxy that is no http(s) URL beside two unset", map[string]string{"DISPATCH_BROKER_PROXY_URL": "socks5://secrets.internal.example:1080"},
			[]string{"DISPATCH_BROKER_CA_FILE: invalid", "DISPATCH_BROKER_PROXY_URL: invalid", "DISPATCH_BROKER_URL: invalid"}},
		{"a certificate file with no certificate beside a proxy and no broker",
			map[string]string{"DISPATCH_BROKER_PROXY_URL": proxy, "DISPATCH_BROKER_CA_FILE": empty},
			[]string{"DISPATCH_BROKER_CA_FILE: invalid", "DISPATCH_BROKER_URL: invalid"}},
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

func TestConfigCheckJudgesEachSetValueBesideARefusedChoice(t *testing.T) {
	t.Parallel()
	keyFile := filepath.Join(t.TempDir(), "embed-key")
	if err := os.WriteFile(keyFile, []byte("embed-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rum := func(overrides map[string]string) map[string]string {
		return withOverrides(rumFixtureSettings(), overrides)
	}
	devSignIn := func(overrides map[string]string) map[string]string {
		return withOverrides(map[string]string{
			"DISPATCH_DEV_SIGNIN": "1", "DISPATCH_LISTEN_HOST": "127.0.0.1", "DISPATCH_SERVER_URL": devSignInOrigin,
		}, overrides)
	}
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	for _, row := range []struct {
		name string
		set  map[string]string
		want []string
	}{
		{"a cancel App set in part, with an ID and a key of no form",
			map[string]string{"DISPATCH_CANCEL_APP_ID": "the-cancel-app", "DISPATCH_CANCEL_APP_PEM_B64": "not base64!"},
			[]string{"DISPATCH_CANCEL_APP_CLIENT_ID: invalid", "DISPATCH_CANCEL_APP_ID: invalid", "DISPATCH_CANCEL_APP_PEM_B64: invalid"}},
		{"a whole cancel App with an ID and a key of no form",
			map[string]string{"DISPATCH_CANCEL_APP_CLIENT_ID": "Iv1.cancel", "DISPATCH_CANCEL_APP_ID": "0", "DISPATCH_CANCEL_APP_PEM_B64": "not base64!"},
			[]string{"DISPATCH_CANCEL_APP_ID: invalid", "DISPATCH_CANCEL_APP_PEM_B64: invalid"}},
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
			map[string]string{"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "123us", "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": "321ms"},
			[]string{"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT: invalid", "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT: invalid"}},
		{"a lock timeout below the floor beside a read timeout past the floor's statement timeout",
			map[string]string{"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "123us", "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": "2s"},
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
		{"dev sign-in on a loopback address beside a port of no form", devSignIn(map[string]string{"DISPATCH_PORT": "http"}),
			[]string{"DISPATCH_PORT: invalid"}},
		{"dev sign-in on an address that is no loopback one", devSignIn(map[string]string{"DISPATCH_LISTEN_HOST": "0.0.0.0", "DISPATCH_PORT": "8080"}),
			[]string{"DISPATCH_LISTEN_HOST: invalid"}},
		{"dev sign-in under IAP identity", devSignIn(map[string]string{"DISPATCH_IDENTITY": "iap", "DISPATCH_IAP_AUDIENCE": testIAPAudience}),
			[]string{"DISPATCH_IDENTITY: conflict", "DISPATCH_SIGNIN_DOMAIN: required"}},
		{"dev sign-in beside an IAP audience", devSignIn(map[string]string{"DISPATCH_IAP_AUDIENCE": testIAPAudience}),
			[]string{"DISPATCH_IAP_AUDIENCE: conflict"}},
		{"dev sign-in beside a sign-in client alone", devSignIn(map[string]string{"DISPATCH_SIGNIN_CLIENT_ID": "client"}),
			[]string{"DISPATCH_SIGNIN_CLIENT_SECRET: required", "DISPATCH_SIGNIN_DOMAIN: required", "DISPATCH_SIGNIN_GROUP: required", "DISPATCH_SIGNIN_ISSUER: required"}},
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

func TestConfigCheckNamesBesideARefusedSettingWhatItsRepairLeavesRefused(t *testing.T) {
	t.Parallel()
	const (
		processRoles = "DISPATCH_ROLES"
		poolSize     = "DISPATCH_POOL_SIZE_"
		server       = "DISPATCH_SERVER_URL"
		served       = "DISPATCH_SERVED_ORIGINS"
		former       = "DISPATCH_FORMER_ORIGINS"
		userConfig   = "XDG_CONFIG_HOME"
		issuer       = "DISPATCH_OIDC_ISSUER"
		audience     = "DISPATCH_OIDC_AUDIENCE"
		stores       = "DISPATCH_PRIVACY_STORES"
		accounts     = "DISPATCH_ACCESS_ACCOUNTS"
		readers      = "DISPATCH_PROJECT_REPOSITORY_READERS"
		consumers    = "DISPATCH_SESSION_MOVE_CONSUMERS"
		overTheMost  = "2147483648"
	)
	refusedServer, refusedIssuer := configCheckCases[server].value, configCheckCases[issuer].value
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	for _, row := range []struct {
		name        string
		set, repair map[string]string
		hiding      string
		still       []string
	}{
		{
			name: "pool sizes below the floor of every role beside an unknown role",
			set: map[string]string{
				processRoles: "web", poolSize + "COMPACTION": "0", poolSize + "SHARED": "1", poolSize + "OUTBOX": "1", poolSize + "ROOMS": "0",
				poolSize + "ROOM_APPENDS": "0", poolSize + "EVENT_HORIZON": "0", poolSize + "TEXT_TREES": "0",
			},
			repair: map[string]string{processRoles: "all"},
			hiding: processRoles + ": invalid",
			still: []string{
				poolSize + "COMPACTION: invalid", poolSize + "SHARED: invalid", poolSize + "OUTBOX: invalid", poolSize + "ROOMS: invalid",
				poolSize + "ROOM_APPENDS: invalid", poolSize + "EVENT_HORIZON: invalid", poolSize + "TEXT_TREES: invalid",
			},
		},
		{
			name: "pool sizes over the most a pool holds beside an unknown role",
			set: map[string]string{
				processRoles: "web", poolSize + "COMPACTION": overTheMost, poolSize + "SHARED": overTheMost, poolSize + "OUTBOX": overTheMost, poolSize + "ROOMS": overTheMost,
				poolSize + "ROOM_APPENDS": overTheMost, poolSize + "EVENT_HORIZON": overTheMost, poolSize + "TEXT_TREES": overTheMost, poolSize + "LEASES": overTheMost,
			},
			repair: map[string]string{processRoles: "worker"},
			hiding: processRoles + ": invalid",
			still: []string{
				poolSize + "COMPACTION: invalid", poolSize + "SHARED: invalid", poolSize + "OUTBOX: invalid", poolSize + "ROOMS: invalid",
				poolSize + "ROOM_APPENDS: invalid", poolSize + "EVENT_HORIZON: invalid", poolSize + "TEXT_TREES: invalid", poolSize + "LEASES: invalid",
			},
		},
		{
			name:   "a pool size only one role takes beside an unknown role",
			set:    map[string]string{processRoles: "web", poolSize + "LEASES": "0"},
			repair: map[string]string{processRoles: "rooms"},
			hiding: processRoles + ": invalid",
		},
		{
			name:   "a served host given twice beside a refused server URL",
			set:    map[string]string{server: refusedServer, served: "https://a.example,https://a.example:8443"},
			repair: map[string]string{server: "https://dispatch.example"},
			hiding: server + ": invalid",
			still:  []string{served + ": conflict"},
		},
		{
			name:   "a former host given twice beside a broken envoy.json",
			set:    map[string]string{userConfig: userEnvoyJSON(t, "{"), former: "https://a.example,https://a.example:8443"},
			repair: map[string]string{userConfig: userEnvoyJSON(t, `{"dispatch":{"serverUrl":"https://dispatch.example"}}`)},
			hiding: userConfig + ": invalid",
			still:  []string{former + ": conflict"},
		},
		{
			name:   "a server URL and a NATS address that are none beside a broken envoy.json",
			set:    map[string]string{userConfig: userEnvoyJSON(t, "{"), server: refusedServer, "NATS_URLS": " "},
			repair: map[string]string{userConfig: userEnvoyJSON(t, "{}")},
			hiding: userConfig + ": invalid",
			still:  []string{server + ": invalid", "NATS_URLS: invalid"},
		},
		{
			name:   "a former host that is a served one beside a refused server URL",
			set:    map[string]string{server: refusedServer, served: "https://a.example", former: "https://a.example:8443"},
			repair: map[string]string{server: "https://dispatch.example"},
			hiding: server + ": invalid",
			still:  []string{former + ": conflict"},
		},
		{
			name:   "hosts of their own beside a refused server URL",
			set:    map[string]string{server: refusedServer, served: "https://a.example,https://b.example", former: "https://c.example"},
			repair: map[string]string{server: "https://dispatch.example"},
			hiding: server + ": invalid",
		},
		{
			name:   "one account of two stores beside a missing issuer",
			set:    map[string]string{audience: "agents", stores: "archive/agent,mirror/agent"},
			repair: map[string]string{issuer: "https://issuer.example"},
			hiding: issuer + ": required",
			still:  []string{stores + ": invalid"},
		},
		{
			name:   "one named issuer's account of two stores beside a refused issuer",
			set:    map[string]string{issuer: refusedIssuer, audience: "agents", stores: "archive/agent=cipher,mirror/agent=cipher"},
			repair: map[string]string{issuer: "cipher=https://issuer.example"},
			hiding: issuer + ": invalid",
			still:  []string{stores + ": invalid"},
		},
		{
			name: "lists of which only some entries name an issuer beside a refused issuer",
			set: map[string]string{
				issuer: refusedIssuer, audience: "agents", accounts: "agent,reader=cipher", readers: "agent reader=cipher",
				consumers: "reader=cipher agent", stores: "archive/agent,mirror/reader=cipher",
			},
			repair: map[string]string{issuer: "cipher=https://issuer.example"},
			hiding: issuer + ": invalid",
			still:  []string{accounts + ": invalid", readers + ": invalid", consumers + ": invalid", stores + ": invalid"},
		},
		{
			name:   "an issuer name no issuer can have beside a missing issuer",
			set:    map[string]string{audience: "agents", accounts: "reader=Cipher"},
			repair: map[string]string{issuer: "cipher=https://issuer.example"},
			hiding: issuer + ": required",
			still:  []string{accounts + ": invalid"},
		},
		{
			name: "lists that named issuers take beside a refused issuer",
			set: map[string]string{
				issuer: refusedIssuer, audience: "agents", accounts: "agent=cipher,reader=mirror", readers: "agent=cipher",
				consumers: "reader=mirror", stores: "archive/agent=cipher,mirror/agent=mirror",
			},
			repair: map[string]string{issuer: "cipher=https://a.example,mirror=https://b.example"},
			hiding: issuer + ": invalid",
		},
		{
			name:   "lists that one bare issuer takes beside a refused issuer",
			set:    map[string]string{issuer: refusedIssuer, audience: "agents", accounts: "agent,reader", stores: "archive/agent,mirror/reader"},
			repair: map[string]string{issuer: "https://issuer.example"},
			hiding: issuer + ": invalid",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			env := map[string]string{"DATABASE_URL": "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch"}
			maps.Copy(env, row.set)
			still := slices.Sorted(slices.Values(row.still))
			requireReleaseCommandRefusal(t, env, strings.Join(slices.Sorted(slices.Values(append(still, row.hiding))), "\n")+"\n")
			maps.Copy(env, row.repair)
			if len(still) == 0 {
				requireConfigCheck(t, env, 0, "OK")
				return
			}
			requireReleaseCommandRefusal(t, env, strings.Join(still, "\n")+"\n")
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("commands beside a refused setting and its repair made %d connections, want none", n)
	}
}

func userEnvoyJSON(t *testing.T, content string) string {
	t.Helper()
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "legion"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "legion", "envoy.json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestConfigCheckNamesWhatABootRefusesOnceItsDatabaseIsOpen(t *testing.T) {
	t.Parallel()
	const (
		repo         = "acme/widgets"
		modes        = "DISPATCH_MERGE_BOT_MODES"
		gate         = "DISPATCH_MERGE_WINDOW_CI_GATE"
		processRoles = "DISPATCH_ROLES"
		clientID     = "DISPATCH_APP_CLIENT_ID"
		key          = "DISPATCH_APP_PEM_B64"
		server       = "DISPATCH_SERVER_URL"
	)
	ca := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(ca, testAuthorityPEM(t), 0o600); err != nil {
		t.Fatal(err)
	}
	_, pem := githubtest.Key(t)
	fileOf := func(key string) map[string]string {
		t.Helper()
		home := t.TempDir()
		dataDir := filepath.Join(home, ".local", "share", "dispatch")
		if err := os.MkdirAll(dataDir, 0o700); err != nil {
			t.Fatal(err)
		}
		content, err := json.Marshal(map[string]string{"clientId": "Iv1.file", "pem": key})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dataDir, "app.json"), content, 0o600); err != nil {
			t.Fatal(err)
		}
		return map[string]string{"HOME": home}
	}
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	app := map[string]string{clientID: "Iv1.primary", key: pem}
	broker := map[string]string{
		"DISPATCH_BROKER_URL": "https://broker.example", "DISPATCH_BROKER_PROXY_URL": "http://secrets.internal.example:3128", "DISPATCH_BROKER_CA_FILE": ca,
	}
	account := map[string]string{"DISPATCH_BROKER_SERVICE_ACCOUNT": "dispatch@example.iam.gserviceaccount.com"}
	accessTokens := map[string]string{"DISPATCH_AGENT_SECRETS_URL": "https://broker.example", "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": "read-on-use"}
	printing := map[string]string{modes: repo + "=print"}
	together := func(parts ...map[string]string) map[string]string {
		env := map[string]string{}
		for _, part := range parts {
			maps.Copy(env, part)
		}
		return env
	}
	stagingWith := func(parts ...map[string]string) map[string]string {
		return together(append([]map[string]string{{
			"DISPATCH_MERGE_WINDOW_REPOS": repo, "DISPATCH_MERGE_WINDOW_WORKER_URL": peer.URL,
			modes: repo + "=stage", "DISPATCH_MERGE_BOT_GROUP_SIZES": repo + "=4",
		}}, parts...)...)
	}
	noApp := []string{clientID + ": required", key + ": required"}
	noBroker := []string{"DISPATCH_BROKER_CA_FILE: required", "DISPATCH_BROKER_PROXY_URL: required", "DISPATCH_BROKER_URL: required"}
	type row struct {
		name string
		set  map[string]string
		want []string
	}
	rows := []row{
		{"a merge bot that writes, with an App and no key", stagingWith(broker, map[string]string{clientID: "Iv1.primary"}), []string{key + ": required"}},
		{"a merge bot that writes, with neither", stagingWith(), slices.Concat(noApp, noBroker)},
		{"a merge bot that writes, with a key of no form and no broker", stagingWith(app, map[string]string{key: "not a key"}), slices.Concat([]string{key + ": invalid"}, noBroker)},
		{"a merge bot of an unknown mode, with neither", stagingWith(map[string]string{modes: repo + "=act"}), []string{modes + ": invalid"}},
		{"a merge bot that writes, with no broker beside an unknown role", stagingWith(app, map[string]string{processRoles: "web"}), slices.Concat(noBroker, []string{processRoles + ": invalid"})},
		{"a merge bot that writes, with no broker in the rooms role", stagingWith(app, map[string]string{processRoles: "rooms"}), noBroker},
		{"a merge bot that prints, with neither", stagingWith(printing), nil},
		{"a CI gate with no broker", stagingWith(app, printing, map[string]string{gate: repo}), noBroker},
		{"a CI gate with no broker in the api role", stagingWith(app, printing, map[string]string{gate: repo, processRoles: "api"}), noBroker},
		{"a CI gate with no broker in the rooms role", stagingWith(app, printing, map[string]string{gate: repo, processRoles: "rooms"}), noBroker},
		{"a CI gate with neither, whose window is off", stagingWith(printing, map[string]string{gate: repo}), nil},
		{"a CI gate with the broker and no App, whose window is off", stagingWith(printing, broker, map[string]string{gate: repo}), nil},
		{"an app.json with a key of no form", fileOf("not a key"), []string{clientID + ": invalid"}},
		{"a NATS list of two transports", map[string]string{"NATS_URLS": "nats://127.0.0.1:4222,ws://127.0.0.1:8080"}, []string{"NATS_URLS: invalid"}},
		{"a broker of access tokens with no server URL", accessTokens, []string{server + ": required"}},
		{"a broker of access tokens with an envoy.json server URL that has a path",
			together(accessTokens, map[string]string{"XDG_CONFIG_HOME": userEnvoyJSON(t, `{"dispatch":{"serverUrl":"https://dispatch.example/path"}}`)}),
			[]string{server + ": invalid"}},
		{"a broker of access tokens with a server URL", together(accessTokens, map[string]string{server: "https://dispatch.example"}), nil},
	}
	for _, mode := range []string{mergebot.ModeStage, mergebot.ModeLand, mergebot.ModeDrain + ":rollback-1"} {
		for _, roles := range []string{"", "api"} {
			writing := map[string]string{modes: repo + "=" + mode, processRoles: roles}
			name := fmt.Sprintf("a merge bot in %s mode in the roles %q, ", mode, roles)
			rows = append(rows,
				row{name + "with the App key, the broker and its service account", stagingWith(writing, app, broker, account), nil},
				row{name + "with the App key, the broker and no service account", stagingWith(writing, app, broker), nil},
				row{name + "with the App key in app.json and the broker", stagingWith(writing, fileOf(pem), broker), nil},
				row{name + "with no App", stagingWith(writing, broker), noApp},
				row{name + "with no broker", stagingWith(writing, app), noBroker},
			)
		}
	}
	t.Cleanup(func() {
		if n := calls.Load(); n != 0 {
			t.Errorf("commands judging what a boot refuses once its database is open made %d connections, want none", n)
		}
	})
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			env := map[string]string{"DATABASE_URL": "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch"}
			maps.Copy(env, row.set)
			if len(row.want) == 0 {
				requireConfigCheck(t, env, 0, "OK")
				return
			}
			requireReleaseCommandRefusal(t, env, strings.Join(row.want, "\n")+"\n")
			env["DISPATCH_FOO"] = "secretvalue"
			requireReleaseCommandRefusal(t, env, strings.Join(slices.Sorted(slices.Values(append(slices.Clone(row.want), "DISPATCH_FOO: unknown"))), "\n")+"\n")
		})
	}
}

func TestConfigCheckClassesAMissingClickHouseSchemaUserAsRequired(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	for _, row := range []struct {
		name, roles string
		required    bool
	}{
		{"api", "api", false},
		{"rooms", "rooms", false},
		{"worker", "worker", true},
		{"all", "all", true},
		{"unset", "", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			env := map[string]string{
				"DATABASE_URL":            "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch",
				"DISPATCH_CLICKHOUSE_URL": peer.URL,
			}
			if row.roles != "" {
				env["DISPATCH_ROLES"] = row.roles
			}
			if row.required {
				requireReleaseCommandRefusal(t, env, "DISPATCH_CLICKHOUSE_SCHEMA_USER: required\n")
				env["DISPATCH_CLICKHOUSE_READ_USER"] = "legion_dispatch"
				requireReleaseCommandRefusal(t, env, "DISPATCH_CLICKHOUSE_SCHEMA_USER: required\n")
			} else {
				requireConfigCheck(t, env, 0, "OK")
				env["DISPATCH_CLICKHOUSE_READ_USER"] = "legion_dispatch"
				requireConfigCheck(t, env, 0, "OK")
			}
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("ClickHouse configuration checks made %d connections, want none", n)
	}
}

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
	for _, name := range []string{"DISPATCH_MERGE_WINDOW_REPOS", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS", "DISPATCH_MERGE_BOT_MODES", "DISPATCH_MERGE_BOT_GROUP_SIZES", "DISPATCH_MERGE_BOT_STACKS", "DISPATCH_MERGE_BOT_MIGRATIONS"} {
		t.Run(name, func(t *testing.T) {
			env := map[string]string{
				"DATABASE_URL":                     "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch",
				"DISPATCH_MERGE_WINDOW_REPOS":      "acme/widgets",
				"DISPATCH_MERGE_WINDOW_WORKER_URL": peer.URL,
				"DISPATCH_MERGE_WINDOW_QUEUE_CAPS": "acme/widgets=3",
				"DISPATCH_MERGE_BOT_MODES":         "acme/widgets=print",
				"DISPATCH_MERGE_BOT_GROUP_SIZES":   "acme/widgets=4",
				"DISPATCH_MERGE_BOT_STACKS":        "acme/widgets",
				"DISPATCH_MERGE_BOT_MIGRATIONS":    `{"acme/widgets": {"dir": "db/migrations", "number": "^\\d{14}_"}}`,
			}
			env[name] = configCheckCases[name].value
			requireReleaseCommandRefusal(t, env, name+": invalid\n")
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("commands with invalid merge-window settings made %d connections, want none", n)
	}
}

func TestConfigCheckReportsIndependentMergeWindowErrors(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	const (
		repos   = "DISPATCH_MERGE_WINDOW_REPOS"
		caps    = "DISPATCH_MERGE_WINDOW_QUEUE_CAPS"
		modes   = "DISPATCH_MERGE_BOT_MODES"
		sizes   = "DISPATCH_MERGE_BOT_GROUP_SIZES"
		stack   = "DISPATCH_MERGE_BOT_STACKS"
		numbers = "DISPATCH_MERGE_BOT_MIGRATIONS"
	)
	for _, row := range []struct {
		name string
		env  map[string]string
		want []string
	}{
		{"a malformed queue cap", map[string]string{caps: configCheckCases[caps].value}, []string{caps, repos}},
		{"an entry with no cap after a valid one", map[string]string{caps: "acme/widgets=3,acme/gadgets"}, []string{caps, repos}},
		{"a cap of zero after a valid one", map[string]string{caps: "acme/widgets=3,acme/gadgets=0"}, []string{caps, repos}},
		{"a repository capped twice", map[string]string{caps: "acme/widgets=3,ACME/Widgets=4"}, []string{caps, repos}},
		{"a repository that is no owner/name", map[string]string{caps: "widgets=3"}, []string{caps, repos}},
		{"a repository of three parts after a valid one", map[string]string{caps: "acme/widgets=3,a/b/c=3"}, []string{caps, repos}},
		{"a queue cap beside a list refused for NATS", map[string]string{repos: "acme/widgets", "DISPATCH_NATS_DISABLED": "1", caps: "acme/widgets=3"}, []string{caps, repos}},
		{"a merge bot mode the bot does not have", map[string]string{modes: "acme/widgets=act"}, []string{modes, repos}},
		{"a merge bot group size of zero", map[string]string{sizes: "acme/widgets=0"}, []string{sizes, repos}},
		{"a print mode with no group size", map[string]string{modes: "acme/widgets=print", sizes: ""}, []string{repos}},
		{"a merge bot stack named twice", map[string]string{stack: "acme/widgets,ACME/Widgets"}, []string{stack, repos}},
		{"a merge bot stack that is no owner/name", map[string]string{stack: "widgets"}, []string{stack, repos}},
		{"a migration setting that names a repository twice", map[string]string{numbers: `{"acme/widgets": {"dir": "db", "number": "^\\d+_"}, "ACME/Widgets": {"dir": "db", "number": "^\\d+_"}}`}, []string{numbers, repos}},
		{"a migration setting whose pattern matches an empty name", map[string]string{numbers: `{"acme/widgets": {"dir": "db", "number": "\\d*"}}`}, []string{numbers, repos}},
		{"a migration setting that names no owner/name", map[string]string{numbers: `{"widgets": {"dir": "db", "number": "^\\d+_"}}`}, []string{numbers, repos}},
	} {
		t.Run(row.name, func(t *testing.T) {
			env := map[string]string{
				"DATABASE_URL":                     "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch",
				repos:                              configCheckCases[repos].value,
				"DISPATCH_MERGE_WINDOW_WORKER_URL": peer.URL,
			}
			maps.Copy(env, row.env)
			want := ""
			for _, name := range row.want {
				want += name + ": invalid\n"
			}
			requireReleaseCommandRefusal(t, env, want)
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("commands with invalid merge-window settings made %d connections, want none", n)
	}
}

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
	)
	ca := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(ca, testAuthorityPEM(t), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name string
		env  map[string]string
		want []string
	}{
		{"a WAL rate beside a valid duty", map[string]string{duty: "0.5", walRate: configCheckCases[walRate].value}, []string{walRate}},
		{"a duty and a WAL rate", map[string]string{duty: configCheckCases[duty].value, walRate: configCheckCases[walRate].value}, []string{duty, walRate}},
		{"a callback beside a valid origin", map[string]string{origin: "https://github.example", callback: configCheckCases[callback].value}, []string{callback}},
		{"an origin and a callback", map[string]string{origin: configCheckCases[origin].value, callback: configCheckCases[callback].value}, []string{callback, origin}},
		{"a reader with no subject beside a refused issuer", map[string]string{issuer: configCheckCases[issuer].value, audience: "agents", readers: "=cipher"}, []string{issuer, readers}},
		{"a reader naming an issuer beside a refused issuer", map[string]string{issuer: configCheckCases[issuer].value, audience: "agents", readers: "reader=cipher"}, []string{issuer}},
		{"a broker URL, a proxy URL and a CA file", map[string]string{broker: configCheckCases[broker].value, proxy: configCheckCases[proxy].value, caFile: configCheckCases[caFile].value}, []string{caFile, proxy, broker}},
		{"an unknown role beside a connection budget", map[string]string{"DISPATCH_ROLES": "web", "DISPATCH_CONNECTION_BUDGET": "1000", "DISPATCH_CONNECTION_PROCESSES": "1"}, []string{"DISPATCH_ROLES"}},
		{"a pool size below its floor for the roles, with no connection budget", map[string]string{"DISPATCH_ROLES": "worker", "DISPATCH_POOL_SIZE_COMPACTION": "0"}, []string{"DISPATCH_POOL_SIZE_COMPACTION"}},
		{"a pool size for a pool the roles do not open, with no connection budget", map[string]string{"DISPATCH_ROLES": "api", "DISPATCH_POOL_SIZE_OUTBOX": "2"}, []string{"DISPATCH_POOL_SIZE_OUTBOX"}},
		{"two pool sizes, one below its floor and one for a pool the roles do not open", map[string]string{"DISPATCH_ROLES": "api", "DISPATCH_POOL_SIZE_COMPACTION": "0", "DISPATCH_POOL_SIZE_OUTBOX": "2"}, []string{"DISPATCH_POOL_SIZE_COMPACTION", "DISPATCH_POOL_SIZE_OUTBOX"}},
		{"the role service with NATS off", map[string]string{roleDeliverySetting: roleDeliveryService, machineIDSetting: "dispatch", "DISPATCH_NATS_DISABLED": "1"}, []string{roleDeliverySetting}},
		{"the role service with a dot in the id", map[string]string{roleDeliverySetting: roleDeliveryService, machineIDSetting: "example.dispatch"}, []string{machineIDSetting}},
		{"a pool size that is no number beside one below its floor", map[string]string{"DISPATCH_ROLES": "worker", "DISPATCH_POOL_SIZE_COMPACTION": "0", "DISPATCH_POOL_SIZE_SHARED": "many"}, []string{"DISPATCH_POOL_SIZE_COMPACTION", "DISPATCH_POOL_SIZE_SHARED"}},
		{"more meaning slots than the default shared pool serves", map[string]string{"DISPATCH_MEANING_SLOTS": "1000"}, []string{"DISPATCH_MEANING_SLOTS"}},
		{"more meaning slots than the shared pool's size serves", map[string]string{"DISPATCH_MEANING_SLOTS": "4", "DISPATCH_POOL_SIZE_SHARED": "19"}, []string{"DISPATCH_MEANING_SLOTS", "DISPATCH_POOL_SIZE_SHARED"}},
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
		t.Errorf("commands with a refused setting of a pair made %d connections, want none", n)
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
		"DISPATCH_MAX_DOC_CONNECTIONS": "fiftysecretrooms", "DISPATCH_AZURE_EMBED_KEY_FILE": path,
		"NATS_NKEY_SEED_FILE": path, "NATS_NKEY_SEED": "", "NATS_URLS": "not-a-nats-url://hidden",
		"ENVOY_MESSAGE_ID_KEY_FILE": path,
		"DISPATCH_SERVER_URL":       "https://example.com/secret-path", "DATABASE_URL": "",
		"DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_ENDPOINT": "hidden-embed-url",
		"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "hidden-embed-quota",
		"ENVOY_SESSION_LIVE_WINDOW":              "hidden-warning-duration", "DISPATCH_REVIEWER_APP_ID": "hidden-warning-id",
		"DISPATCH_MERGE_WINDOW_QUEUE_CAPS": "hidden-window-cap", "DISPATCH_MERGE_GROUP_CANCELS": "hidden-cancel-list",
		"DISPATCH_CANCEL_APP_CLIENT_ID": "Iv1.cancel", "DISPATCH_CANCEL_APP_ID": "hidden-cancel-id", "DISPATCH_CANCEL_APP_PEM_B64": "hidden-cancel-key",
	}, 1, "DISPATCH_FOO: unknown", "DISPATCH_PARENT_STATUS_RULE_PROJECTS: invalid", "DISPATCH_MAX_DOC_CONNECTIONS: invalid",
		"DISPATCH_AZURE_EMBED_KEY_FILE: it does not exist", "NATS_NKEY_SEED_FILE: it does not exist", "NATS_NKEY_SEED: empty", "NATS_URLS:", "DISPATCH_SERVER_URL:", "DATABASE_URL: required",
		"DISPATCH_AZURE_EMBED_ENDPOINT: invalid", "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE: invalid", "ENVOY_MESSAGE_ID_KEY_FILE: invalid",
		"DISPATCH_MERGE_WINDOW_QUEUE_CAPS: invalid", "DISPATCH_MERGE_GROUP_CANCELS: invalid", "DISPATCH_CANCEL_APP_ID: invalid")
	for _, forbidden := range []string{"secretvalue", "maybe", "fiftysecretrooms", "never-print-this-path", path, "hidden", "secret-path"} {
		if strings.Contains(out, forbidden) || strings.Contains(errOut, forbidden) {
			t.Errorf("config check printed a forbidden value on stdout or stderr: %q", forbidden)
		}
	}
}

// Config check and migrate judge NATS_NKEY_SEED_FILE by the one read the boot makes of it, as the
// server does: given a FIFO written once with a seed, each names only the unset DATABASE_URL, which
// stops migrate before it connects, and returns. A command that opened the file a second time
// would wait on the FIFO for a writer that never comes.
func TestConfigCheckAndMigrateReadTheSeedFileOnce(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	for _, args := range [][]string{{"config", "check"}, {"migrate"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			fifo, written := fifoWrittenOnce(t, seed+"\n")
			code, out, errOut := runReleaseCommand(t, map[string]string{"DATABASE_URL": "", "NATS_NKEY_SEED_FILE": fifo}, args...)
			written()
			if want := "DATABASE_URL: required\n"; code != 1 || out != "" || errOut != want {
				t.Errorf("%s: exit %d, stdout %q, stderr %q; want exit 1, no stdout and the stderr %q", strings.Join(args, " "), code, out, errOut, want)
			}
		})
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

func requireDatabaseURLRefusals(t *testing.T, args ...string) {
	t.Helper()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	address := "postgres://dispatch:hidden-password@" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch"
	for _, row := range []struct{ parameter, value, want string }{
		{"default_query_exec_mode", "cache_describe", "DATABASE_URL: invalid; remove default_query_exec_mode from it\n"},
		{"default_query_exec_mode", "describe_exec", "DATABASE_URL: invalid; remove default_query_exec_mode from it\n"},
		{"default_query_exec_mode", "exec", "DATABASE_URL: invalid; remove default_query_exec_mode from it\n"},
		{"default_query_exec_mode", "simple_protocol", "DATABASE_URL: invalid; remove default_query_exec_mode from it\n"},
		{"default_query_exec_mode", "hidden-mode", "DATABASE_URL: invalid\n"},
		{"connect_timeout", "hidden-timeout", "DATABASE_URL: invalid\n"},
	} {
		t.Run(row.parameter+"="+row.value, func(t *testing.T) {
			env := map[string]string{"DATABASE_URL": releaseDSN(t, address, row.parameter, row.value)}
			code, out, errOut := runReleaseCommand(t, env, args...)
			if code != 1 || out != "" || errOut != row.want {
				t.Errorf("%v: exit %d, stdout %q, stderr %q; want exit 1, no stdout and the stderr %q", args, code, out, errOut, row.want)
			}
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("%v with a refused DATABASE_URL made %d connections, want none", args, n)
	}
}

func TestConfigCheckNamesTheQueryModeToRemoveFromTheDatabaseURL(t *testing.T) {
	t.Parallel()
	requireDatabaseURLRefusals(t, "config", "check")
	address := "postgres://dispatch:hidden-password@127.0.0.1:5432/dispatch"
	for _, accepted := range []string{address, releaseDSN(t, address, "default_query_exec_mode", "cache_statement")} {
		code, out, errOut := runReleaseCommand(t, map[string]string{"DATABASE_URL": accepted}, "config", "check")
		if code != 0 || out != "config check: OK\n" || errOut != "" {
			t.Errorf("config check of %s: exit %d, stdout %q, stderr %q; want OK alone", accepted, code, out, errOut)
		}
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

func TestConfigCheckCancelRefusalsStopMigrateBeforeAnyConnection(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	for name, want := range map[string]string{
		"DISPATCH_MERGE_GROUP_CANCELS":  "DISPATCH_MERGE_GROUP_CANCELS: invalid\n",
		"DISPATCH_CANCEL_APP_CLIENT_ID": "DISPATCH_CANCEL_APP_CLIENT_ID: invalid\nDISPATCH_CANCEL_APP_PEM_B64: invalid\n",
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
