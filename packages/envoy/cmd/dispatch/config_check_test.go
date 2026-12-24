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
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/githubtest"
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
		"ENVOY_STREAM_MAX_BYTES": "no longer a byte count", "DISPATCH_MERGE_BOT_CI": "dispatch", "DISPATCH_REVIEWER_APP_ID": "5341243",
	}, 0, "OK")
}

type configCheckCase struct {
	value string
	also  map[string]string
}

const configCheckAt = "@"

var configCheckCases = map[string]configCheckCase{
<<<<<<< ours
	"DATABASE_URL":                               {"postgres://user:bad" + configCheckAt + "secret" + configCheckAt + "host/db", nil},
	"DISPATCH_CLICKHOUSE_URL":                    {"invalid-secret", map[string]string{"DISPATCH_CLICKHOUSE_SCHEMA_USER": "legion_schema"}},
	"DISPATCH_CLICKHOUSE_SCHEMA_USER":            {"invalid-secret", nil},
	"DISPATCH_CLICKHOUSE_READ_USER":              {"invalid-secret", nil},
	"DISPATCH_LARGE_FILE_STORAGE":                {"invalid-secret \x1b[2J", nil},
	"DISPATCH_FILE_STORE_BUCKET":                 {"gs://bucket/hidden-path", nil},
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
	"NATS_SERVICE_GOOGLE_AUDIENCE":               {"invalid-secret", map[string]string{"NATS_SERVICE_TOKEN_FILE": "unread-on-purpose"}},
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
	"DISPATCH_MERGE_BOT_RETRY_RECORD":            {"invalid-secret", nil},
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
	"DISPATCH_CLOSE_PULL_REQUESTS":               {"invalid-secret", nil},
||||||| base
	"DATABASE_URL":                                 {"postgres://user:bad" + configCheckAt + "secret" + configCheckAt + "host/db", nil},
	"DISPATCH_CLICKHOUSE_URL":                      {"invalid-secret", map[string]string{"DISPATCH_CLICKHOUSE_SCHEMA_USER": "legion_schema"}},
	"DISPATCH_CLICKHOUSE_SCHEMA_USER":              {"invalid-secret", nil},
	"DISPATCH_CLICKHOUSE_READ_USER":                {"invalid-secret", nil},
	"DISPATCH_LARGE_FILE_STORAGE":                  {"invalid-secret \x1b[2J", nil},
	"DISPATCH_FILE_STORE_BUCKET":                   {"gs://bucket/hidden-path", nil},
	"DISPATCH_AGENT_TOKEN":                         {"duplicate duplicate", nil},
	"DISPATCH_IDENTITY":                            {"invalid-secret", nil},
	"DISPATCH_IAP_AUDIENCE":                        {"invalid-secret", map[string]string{"DISPATCH_IDENTITY": "iap", "DISPATCH_SIGNIN_DOMAIN": "example.com"}},
	"DISPATCH_SIGNIN_ISSUER":                       {"https://user:secret@issuer.example", nil},
	"DISPATCH_SIGNIN_CLIENT_ID":                    {"invalid-secret", map[string]string{"DISPATCH_IDENTITY": "iap", "DISPATCH_IAP_AUDIENCE": testIAPAudience, "DISPATCH_SIGNIN_DOMAIN": "example.com"}},
	"DISPATCH_SIGNIN_CLIENT_SECRET":                {"invalid-secret", map[string]string{"DISPATCH_IDENTITY": "iap", "DISPATCH_IAP_AUDIENCE": testIAPAudience, "DISPATCH_SIGNIN_DOMAIN": "example.com"}},
	"DISPATCH_SIGNIN_GROUP":                        {"invalid-secret", map[string]string{"DISPATCH_SIGNIN_ISSUER": googleIssuer, "DISPATCH_SIGNIN_CLIENT_ID": "app", "DISPATCH_SIGNIN_CLIENT_SECRET": "secret"}},
	"DISPATCH_SIGNIN_DOMAIN":                       {"INVALID-SECRET.example", map[string]string{"DISPATCH_IDENTITY": "iap", "DISPATCH_IAP_AUDIENCE": testIAPAudience}},
	"DISPATCH_IDENTITY_HEADER_TRUSTED":             {"invalid-secret", map[string]string{"DISPATCH_IDENTITY": "header:X-Dispatch-User"}},
	"DISPATCH_LISTEN_HOST":                         {"invalid-secret", map[string]string{"DISPATCH_DEV_SIGNIN": "1", "DISPATCH_SERVER_URL": "http://localhost"}},
	"DISPATCH_PORT":                                {"invalid-secret", nil},
	"DISPATCH_LISTEN_FD":                           {"invalid-secret", nil},
	"DISPATCH_PPROF_PORT":                          {"invalid-secret", nil},
	"DISPATCH_MAX_LIVE_ROOMS":                      {"invalid-secret", nil},
	"DISPATCH_MAX_DOC_CONNECTIONS":                 {"invalid-secret", nil},
	"XDG_CONFIG_HOME":                              {"invalid-path", nil},
	"DISPATCH_SERVER_URL":                          {"https://example.com/invalid-secret", nil},
	"DISPATCH_SERVED_ORIGINS":                      {"https://example.com/invalid-secret", nil},
	"DISPATCH_FORMER_ORIGINS":                      {"https://example.com/invalid-secret", nil},
	"DISPATCH_CONVERSATION_FRAME_ORIGINS":          {"http://invalid-secret.example", nil},
	"DISPATCH_TRUSTED_PROXY_RANGES":                {"invalid-secret", nil},
	"NATS_URLS":                                    {"http://invalid-secret.example", nil},
	"NATS_NKEY_SEED":                               {"invalid-secret", nil},
	"NATS_SERVICE_TOKEN_FILE":                      {"unread-on-purpose", map[string]string{"NATS_SERVICE_GOOGLE_AUDIENCE": "audience"}},
	"NATS_SERVICE_GOOGLE_AUDIENCE":                 {"invalid-secret", map[string]string{"NATS_SERVICE_TOKEN_FILE": "unread-on-purpose"}},
	"ENVOY_NATS_SOCKS5_PROXY":                      {"invalid-secret", map[string]string{"ENVOY_ALLOW_REMOTE_NATS": "1"}},
	"ENVOY_NATS_REPLICAS":                          {"invalid-secret", nil},
	"DISPATCH_MERGE_WINDOW_REPOS":                  {"invalid-secret", nil},
	"DISPATCH_MERGE_WINDOW_WORKER_URL":             {"https://user:secret@worker.example", nil},
	"DISPATCH_MERGE_WINDOW_QUEUE_CAPS":             {"invalid-secret", nil},
	"DISPATCH_MERGE_BOT_MODES":                     {"invalid-secret", nil},
	"DISPATCH_MERGE_BOT_GROUP_SIZES":               {"invalid-secret", nil},
	"DISPATCH_MERGE_BOT_STACKS":                    {"invalid-secret", nil},
	"DISPATCH_BROKER_URL":                          {"invalid-secret", map[string]string{"DISPATCH_BROKER_PROXY_URL": "https://proxy.example", "DISPATCH_BROKER_CA_FILE": "unread-on-purpose"}},
	"DISPATCH_BROKER_PROXY_URL":                    {"https://user:secret@proxy.example", map[string]string{"DISPATCH_BROKER_URL": "https://broker.example", "DISPATCH_BROKER_CA_FILE": "unread-on-purpose"}},
	"DISPATCH_BROKER_CA_FILE":                      {"/nonexistent/invalid-secret.pem", map[string]string{"DISPATCH_BROKER_URL": "https://broker.example", "DISPATCH_BROKER_PROXY_URL": "https://proxy.example"}},
	"DISPATCH_TEST_BROKER_IAM_URL":                 {"https://user:secret@iam.example", nil},
	"DISPATCH_MERGE_BOT_RETRY_RECORD":              {"invalid-secret", nil},
	"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK":         {"invalid-secret", nil},
	"DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID":        {"invalid-secret", map[string]string{"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK": "dispatch-approval"}},
	"DISPATCH_MERGE_GROUP_CANCELS":                 {"invalid-secret", nil},
	"DISPATCH_CANCEL_APP_CLIENT_ID":                {"", map[string]string{"DISPATCH_CANCEL_APP_ID": "4242", "DISPATCH_CANCEL_APP_PEM_B64": "invalid-secret"}},
	"DISPATCH_CANCEL_APP_ID":                       {"invalid-secret", map[string]string{"DISPATCH_CANCEL_APP_CLIENT_ID": "client", "DISPATCH_CANCEL_APP_PEM_B64": "invalid-secret"}},
	"DISPATCH_CANCEL_APP_PEM_B64":                  {"invalid-secret", map[string]string{"DISPATCH_CANCEL_APP_CLIENT_ID": "client", "DISPATCH_CANCEL_APP_ID": "4242"}},
	"ENVOY_URL":                                    {"https://user:secret@issuer.example", nil},
	"ENVOY_ACCOUNT_TOKEN_FILE":                     {"unread-on-purpose", map[string]string{"ENVOY_ACCOUNT_GOOGLE_AUDIENCE": "audience"}},
	"ENVOY_ACCOUNT_GOOGLE_AUDIENCE":                {"invalid-secret", map[string]string{"ENVOY_ACCOUNT_TOKEN_FILE": "unread-on-purpose"}},
	"ENVOY_SESSION_LIVE_WINDOW":                    {"-6572ms", nil},
	"ENVOY_SESSION_GONE_HORIZON":                   {"-6572ms", nil},
	"DISPATCH_PROJECT_OWNER_FALLBACK":              {"invalid-secret", nil},
	"DISPATCH_SPEC_ROOTS":                          {"invalid-secret", nil},
	"DISPATCH_PARENT_STATUS_RULE_PROJECTS":         {"invalid-secret", nil},
	"DISPATCH_MIGRATE_STEP":                        {"invalid-secret", nil},
	"DISPATCH_APP_PEM_B64":                         {"invalid-secret", map[string]string{"DISPATCH_APP_CLIENT_ID": "client"}},
	"DISPATCH_APP_ID":                              {"invalid-secret", map[string]string{"DISPATCH_APP_CLIENT_ID": "client"}},
	"DISPATCH_VERDICT_APP_ID":                      {"invalid-secret", nil},
	"DISPATCH_GITHUB_API_BASE":                     {"https://user:secret@github.example", nil},
	"DISPATCH_GITHUB_WEB_ORIGIN":                   {"https://example.com/invalid-secret", nil},
	"DISPATCH_GITHUB_LINK_CALLBACK_URL":            {"https://user:secret@callback.example/auth/github/callback", nil},
	"DISPATCH_REDELIVERY_HOOK":                     {"invalid.secret", nil},
	"DISPATCH_LEGION_STATE_TOKEN_URLS":             {"invalid-secret", nil},
	"DISPATCH_SIGNING_KEY":                         {"duplicate duplicate", nil},
	"DISPATCH_OIDC_ISSUER":                         {"https://user:secret@issuer.example", map[string]string{"DISPATCH_OIDC_AUDIENCE": "agents"}},
	"DISPATCH_OIDC_AUDIENCE":                       {"", map[string]string{"DISPATCH_OIDC_ISSUER": "https://issuer.example"}},
	"DISPATCH_PROJECT_REPOSITORY_READERS":          {"invalid-secret=other", nil},
	"DISPATCH_ACCESS_ACCOUNTS":                     {"invalid-secret=other", nil},
	"DISPATCH_ADMINS":                              {"invalid-secret", nil},
	"DISPATCH_EXCLUSION_ROSTER_READERS":            {"invalid-secret", nil},
	"DISPATCH_AGENT_SECRETS_URL":                   {"https://example.com/invalid-secret", nil},
	"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE":    {"", map[string]string{"DISPATCH_AGENT_SECRETS_URL": "https://broker.example"}},
	"DISPATCH_PROOF_ORIGINS":                       {"https://example.com/invalid-secret", nil},
	"DISPATCH_SEARCH_FILL":                         {"invalid-secret", nil},
	"DISPATCH_SEARCH_HEDGE_AFTER":                  {"invalid-secret", nil},
	"DISPATCH_TEXT_TREE_FILL":                      {"invalid-secret", nil},
	"DISPATCH_MEANING_FILL_DUTY":                   {"invalid-secret", nil},
	"DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND":   {"invalid-secret", nil},
	"DISPATCH_ISSUE_CREATE_SCOPE":                  {"invalid-secret", nil},
	"DISPATCH_EMBEDDER":                            {"invalid-secret", nil},
	"DISPATCH_AZURE_EMBED_ENDPOINT":                {"invalid-secret", map[string]string{"DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "100", "DISPATCH_AZURE_EMBED_KEY": "key"}},
	"DISPATCH_AZURE_EMBED_DEPLOYMENT":              {"invalid-secret", nil},
	"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE":       {"invalid-secret", map[string]string{"DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_ENDPOINT": "https://example.com", "DISPATCH_AZURE_EMBED_KEY": "key"}},
	"DISPATCH_AZURE_EMBED_KEY":                     {"invalid-secret", nil},
	"DISPATCH_AZURE_TENANT_ID":                     {"invalid-secret", nil},
	"DISPATCH_AZURE_CLIENT_ID":                     {"invalid-secret", nil},
	"DISPATCH_AZURE_FEDERATED_TOKEN_FILE":          {"unread-on-purpose", nil},
	"DISPATCH_API_V1_END":                          {"invalid-secret", nil},
	"DISPATCH_DEV_SIGNIN":                          {"invalid-secret", nil},
	"DISPATCH_DEV_SIGNIN_SHARED_KEY":               {"invalid-secret", nil},
	"DISPATCH_DEV_EMBEDDER":                        {"invalid-secret", nil},
	"DISPATCH_TEST_SETTLE_DELAY":                   {"invalid-secret", nil},
	"DISPATCH_TEST_MARK_WAIT":                      {"invalid-secret", nil},
	"DISPATCH_TEST_UNRECORDED_MARK_TTL":            {"invalid-secret", nil},
	"DISPATCH_TEST_ROUTE_ROSTER_TTL":               {"invalid-secret", nil},
	"DISPATCH_TEST_CREDENTIAL_CHECK":               {"invalid-secret", nil},
	"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW":       {"invalid-secret", nil},
	"DISPATCH_TEST_DEFINE_BOUND":                   {"151s", nil},
	"DISPATCH_TEST_HORIZON_STALL_AFTER":            {"invalid-secret", nil},
	"DISPATCH_TEST_HORIZON_WARN_EVERY":             {"invalid-secret", nil},
	"DISPATCH_TEST_EDIT_NOTICE_QUIET":              {"invalid-secret", nil},
	"DISPATCH_TEST_ROSTER_UNCACHED":                {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
	"DISPATCH_TEST_EMBEDDER_OFF":                   {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
	"DISPATCH_TEST_CREATE_STAGED":                  {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
	"DISPATCH_TEST_RECONCILE_AT_START":             {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
	"DISPATCH_TEST_HOLD_DECISIONS_STEP":            {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
	"DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START":   {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
	"DISPATCH_TEST_CI_RECONCILE_AT_START":          {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
	"DISPATCH_TEST_MERGE_BOT_FAST":                 {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
	"DISPATCH_TEST_SEARCH_INDEX_BACKGROUND":        {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
	"DISPATCH_TEST_CI_RECONCILE_INTERVAL":          {"invalid-secret", nil},
	"DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE":     {"invalid-secret", nil},
	"DISPATCH_TEST_ROOM_QUERY_DEADLINE":            {"invalid-secret", nil},
	"DISPATCH_TEST_INTAKE_TAKE_DEADLINE":           {"invalid-secret", nil},
	"DISPATCH_TEST_ENVOY_CALL_DEADLINE":            {"invalid-secret", nil},
	"DISPATCH_TEST_DECISIONS_STEP_INTERVAL":        {"invalid-secret", nil},
	"DISPATCH_TEST_REDELIVERY_INTERVAL":            {"invalid-secret", nil},
	"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL":    {"invalid-secret", nil},
	"DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY": {"invalid-secret", nil},
	"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL":     {"invalid-secret", nil},
	"DISPATCH_TEST_PROCESS_HEARTBEAT":              {"invalid-secret", nil},
	"DISPATCH_TEST_COVERAGE_FILL_TIMEOUT":          {"invalid-secret", nil},
	"DISPATCH_TEST_COVERAGE_FILL_BACKOFF":          {"invalid-secret", nil},
	"DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT":     {"invalid-secret", nil},
	"DISPATCH_TEST_COVERAGE_FILL_FAILURES":         {"invalid-secret", nil},
	"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT":       {"123us", nil},
	"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT":       {"321ms", nil},
	"DISPATCH_TEST_BOOT_REPAIR_RETRY":              {"not-a-duration", nil},
	"DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY":      {"11s", nil},
	"DISPATCH_TEST_SEARCH_INDEX_RETRY":             {"62s", nil},
	"DISPATCH_TEST_HTTP_DRAIN":                     {"543s", nil},
	"DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT":         {"2345ms", nil},
	"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT":    {"5678ms", nil},
	"DISPATCH_TEST_RATE_READING_BEFORE_RESET":      {"61s", nil},
	"DISPATCH_TEST_OIDC_DISCOVERY_RETRY":           {"2s", nil},
	"DISPATCH_TEST_POOL_IDLE":                      {"invalid-secret", nil},
	"DISPATCH_TEST_HNSW_FREEZE_INTERVAL":           {"1h1ns", nil},
	"DISPATCH_TEST_HNSW_FREEZE_THRESHOLD":          {"invalid-secret", nil},
	"DISPATCH_TEST_GOING_FROZEN_SEARCH":            {"invalid-secret", nil},
	"DISPATCH_TEST_RUM_INTAKE_ORIGIN":              {"http://invalid-secret.example", nil},
	"DISPATCH_CLOSE_PULL_REQUESTS":                 {"invalid-secret", nil},
=======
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
	"NATS_SERVICE_GOOGLE_AUDIENCE":               {"invalid-secret", map[string]string{"NATS_SERVICE_TOKEN_FILE": "unread-on-purpose"}},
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
	"DISPATCH_SESSION_MOVE_CONSUMERS":            {"invalid-secret=other", nil},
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
	"DISPATCH_TEST_CUTOVER_HOLD_DIR":             {"invalid-secret", nil},
	"DISPATCH_TEST_SETTLE_DELAY":                 {"invalid-secret", nil},
	"DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD":     {"invalid-secret", nil},
	"DISPATCH_TEST_STREAM_KEEP_PERIOD":           {"invalid-secret", nil},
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
	"DISPATCH_TEST_MIGRATE_WAIT_ONCE":            {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
	"DISPATCH_TEST_HOLD_DECISIONS_STEP":          {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
	"DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START": {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
	"DISPATCH_TEST_CI_RECONCILE_AT_START":        {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
	"DISPATCH_TEST_MERGE_BOT_FAST":               {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
	"DISPATCH_TEST_SEARCH_INDEX_BACKGROUND":      {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
	"DISPATCH_TEST_DELIVERY_SHORT_HOLDS":         {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
	"DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD":       {"hidden-hook-value", map[string]string{"DISPATCH_TEST_HOOKS": ""}},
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
>>>>>>> theirs

<<<<<<< ours
	"DISPATCH_REVIEWER_RULES":                         {"invalid-secret", nil},
	"DISPATCH_REWRITE_DEFINE_MODEL_KIND":              {"invalid-secret", nil},
	"DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT":          {"http://outside.example", groupWithout(anthropicGroup(rewriteDefineModel, nil), rewriteDefineModel+"ENDPOINT")},
	"DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT":        {"", groupWithout(anthropicGroup(rewriteDefineModel, nil), rewriteDefineModel+"DEPLOYMENT")},
	"DISPATCH_REWRITE_DEFINE_MODEL_API_VERSION":       {"invalid-secret", anthropicGroup(rewriteDefineModel, nil)},
	"DISPATCH_REWRITE_DEFINE_MODEL_SCOPE":             {"invalid-secret", anthropicGroup(rewriteDefineModel, nil)},
	"DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE":          {"invalid-secret", azureGroup(rewriteDefineModel, nil)},
	"DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE": {"invalid-secret", groupWithout(anthropicGroup(rewriteDefineModel, nil), rewriteDefineModel+"TOKENS_PER_MINUTE")},
	"DISPATCH_COMMAND_BAR_MODEL_KIND":                 {"invalid-secret", nil},
	"DISPATCH_COMMAND_BAR_MODEL_ENDPOINT":             {"http://outside.example", groupWithout(anthropicGroup(commandBarModel, nil), commandBarModel+"ENDPOINT")},
	"DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT":           {"", groupWithout(anthropicGroup(commandBarModel, nil), commandBarModel+"DEPLOYMENT")},
	"DISPATCH_COMMAND_BAR_MODEL_KEY_FILE":             {"", groupWithout(anthropicGroup(commandBarModel, nil), commandBarModel+"KEY_FILE")},
	"DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE":    {"invalid-secret", groupWithout(anthropicGroup(commandBarModel, nil), commandBarModel+"TOKENS_PER_MINUTE")},
	"DISPATCH_MODEL_DEPLOYMENT_QUOTAS":                {"invalid-secret", nil},
||||||| base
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
=======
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

	"DISPATCH_TEST_DELIVERY_RECONCILE_PASS_DEADLINE": {"invalid-secret", nil},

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
>>>>>>> theirs
}

func groupWithout(group map[string]string, name string) map[string]string {
	rest := maps.Clone(group)
	delete(rest, name)
	return rest
}

<<<<<<< ours
var configCheckFreeText = strings.Fields(`
ENVOY_ALLOW_REMOTE_NATS
DISPATCH_NATS_DISABLED ENVOY_TOKEN DISPATCH_NEW_ISSUE_LABEL DISPATCH_NEW_ISSUE_SESSION
DISPATCH_APP_CLIENT_ID DISPATCH_REVIEWER_APP_ID DISPATCH_APP_SLUG DISPATCH_APP_NAME
DISPATCH_INSECURE_COOKIE DISPATCH_WEB_DIST
DISPATCH_RUM_APPLICATION_ID DISPATCH_RUM_CLIENT_TOKEN DISPATCH_RUM_SITE DISPATCH_RUM_ENV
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

||||||| base
var configCheckFreeText = strings.Fields(`
ENVOY_ALLOW_REMOTE_NATS
DISPATCH_NATS_DISABLED ENVOY_TOKEN DISPATCH_NEW_ISSUE_LABEL DISPATCH_NEW_ISSUE_SESSION
DISPATCH_APP_CLIENT_ID DISPATCH_REVIEWER_APP_ID DISPATCH_APP_SLUG DISPATCH_APP_NAME
DISPATCH_INSECURE_COOKIE DISPATCH_WEB_DIST DISPATCH_TEST_HOOKS
DISPATCH_RUM_APPLICATION_ID DISPATCH_RUM_CLIENT_TOKEN DISPATCH_RUM_SITE DISPATCH_RUM_ENV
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

=======
>>>>>>> theirs
func TestConfigCheckNamesEachInvalidSettingWithoutItsValue(t *testing.T) {
	t.Parallel()
	for name, tc := range configCheckCases {
		t.Run(name, func(t *testing.T) {
			env := map[string]string{name: tc.value}
			maps.Copy(env, tc.also)
			out, errOut := requireConfigCheck(t, env, 1, name+":")
			if tc.value != "" && strings.Contains(out+errOut, tc.value) {
				t.Error("config check printed a setting value")
			}
		})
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
	"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": {[]string{"DISPATCH_AGENT_SECRETS_URL"}, map[string]string{"DISPATCH_AGENT_SECRETS_URL": ""},
		"unset, it is needed only beside a broker URL"},
	"DISPATCH_CLICKHOUSE_SCHEMA_USER": {[]string{"DISPATCH_CLICKHOUSE_URL"}, map[string]string{"DISPATCH_CLICKHOUSE_URL": "https://clickhouse.example"},
		"refused only without a URL, which the URL's own case sets in the run, and taken as any user beside one"},
	"DISPATCH_CLICKHOUSE_READ_USER": {[]string{"DISPATCH_CLICKHOUSE_URL"}, map[string]string{"DISPATCH_CLICKHOUSE_URL": "https://clickhouse.example"},
		"refused only without a URL, which the URL's own case sets in the run, and taken as any user beside one"},
	"NATS_URLS": {[]string{"ENVOY_ALLOW_REMOTE_NATS"}, map[string]string{"ENVOY_ALLOW_REMOTE_NATS": "1"},
		"a remote server is refused only without ENVOY_ALLOW_REMOTE_NATS=1, which the run holds as a companion of ENVOY_NATS_SOCKS5_PROXY's case"},
}

var configCheckSignInGoverning = []string{
	"DISPATCH_DEV_EMBEDDER", "DISPATCH_EMBEDDER", "DISPATCH_REWRITE_DEFINE_MODEL_KIND", "DISPATCH_TEST_MODELS",
	"DISPATCH_AZURE_EMBED_KEY", "DISPATCH_AZURE_EMBED_KEY_FILE",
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

<<<<<<< ours
// In one run of config check, every case of configCheckCases is set at once, each to the value its
// own case refuses, and every case but the exceptions is named, by its name and in whatever class,
// and no value is printed. The run does not show that each case is refused for its own value, since
// beside the other cases one may be named in another class or for another reason. A companion a
// case sets beside its value is set too where it is no case of its own; one that is a case keeps
// that case's value. Each exception is proved: its own case names it and none of its governing
// settings, and in the run its fix leaves it and each setting the fix sets unnamed.
||||||| base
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
=======
>>>>>>> theirs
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
			own := map[string]string{name: tc.value}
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
			if code != 1 || out != "" || errOut != want {
				t.Errorf("%s: exit %d, stdout %q, stderr %q; want exit 1, no stdout and the stderr %q", strings.Join(args, " "), code, out, errOut, want)
			}
		})
	}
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

<<<<<<< ours
// In dispatchd-test a refused DISPATCH_TEST_MODELS may be fixed to any list, which may list a
// kind or a model or leave it out. Beside it config check and migrate weigh each kind's ceiling
// alone, since a list that names the kind weighs it against the least a call of the kind is
// charged, whatever model it names: a ceiling at that least is named, and one a token over it is
// not. They name a kind's set setting where the kind's listed reading refuses it, since a list
// that leaves the kind out refuses each of its set settings: an endpoint the kind refuses, a
// malformed ceiling, and an endpoint, a key file or a scope set beside the stand-in model. A
// setting the listed kind takes, here an api-version, is not named, nor a quota for one of its
// models, which a list naming no such model leaves unweighed. A fix may list an azure model, so
// the list counts as a reader of the shared Azure sign-in.
||||||| base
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
		want []string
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
=======
func TestConfigCheckReadsTestModelsWithoutTheHooksAsUnset(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, true)
	database := "postgres://" + strings.TrimPrefix(peer.URL, "https://") + "/dispatch"
	for _, row := range []struct {
		name string
		env  map[string]string
		want []string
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

>>>>>>> theirs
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

<<<<<<< ours
// In dispatchd-test a refused DISPATCH_TEST_MODEL_URL may be fixed to unset, where each group
// needs its own endpoint, key file and sign-in, or to a stand-in, which takes their place and
// beside which each is refused. Beside it config check and migrate name none of them as missing or
// as set beside the stand-in and read no sign-in, and still name what both fixes refuse: an
// endpoint the group's kind refuses, here http to a host outside the cluster beside an azure
// group, and a key file no azure group reads. An endpoint the kind takes is not named.
||||||| base
// Under the test hooks a refused DISPATCH_TEST_MODEL_URL may be fixed to unset, where each group
// needs its own endpoint, key file and sign-in, or to a stand-in, which takes their place and
// beside which each is refused. Beside it config check and migrate name none of them as missing or
// as set beside the stand-in and read no sign-in, and still name what both fixes refuse: an
// endpoint the group's kind refuses, here http to a host outside the cluster beside an azure
// group, and a key file no azure group reads. An endpoint the kind takes is not named.
=======
>>>>>>> theirs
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

<<<<<<< ours
// A partial set of the broker settings names each unset one and, in the same run, each set one
// that is wrong, so one run of config check finds every setting to fix; the commands refuse it before they connect to anything.
||||||| base
// A partial set of the broker settings names each unset one and, in the same run, each set one
// that is wrong, and a refused DISPATCH_TEST_BROKER_IAM_URL beside them, so one run of config check
// finds every setting to fix; the commands refuse it before they connect to anything.
=======
>>>>>>> theirs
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

func TestConfigCheckClassesAMissingClickHouseSchemaUserAsRequired(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	requireReleaseCommandRefusal(t, map[string]string{
		"DATABASE_URL":            "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch",
		"DISPATCH_CLICKHOUSE_URL": peer.URL,
	}, "DISPATCH_CLICKHOUSE_SCHEMA_USER: required\n")
	if n := calls.Load(); n != 0 {
		t.Errorf("commands refusing a missing ClickHouse schema user made %d connections, want none", n)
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
		want []string
	}{
		{"an approval check alone", map[string]string{caps: "acme/widgets=3", check: "dispatch-approval"}, []string{appID, check, repos}},
		{"an approval App id that is no number", map[string]string{caps: "acme/widgets=3", check: "dispatch-approval", appID: "app-1"}, []string{appID, check, repos}},
		{"a malformed queue cap", map[string]string{caps: configCheckCases[caps].value, check: "dispatch-approval", appID: "123456"}, []string{caps, repos}},
		{"an entry with no cap after a valid one", map[string]string{caps: "acme/widgets=3,acme/gadgets", check: "dispatch-approval", appID: "123456"}, []string{caps, repos}},
		{"a cap of zero after a valid one", map[string]string{caps: "acme/widgets=3,acme/gadgets=0", check: "dispatch-approval", appID: "123456"}, []string{caps, repos}},
		{"a repository capped twice", map[string]string{caps: "acme/widgets=3,ACME/Widgets=4", check: "dispatch-approval", appID: "123456"}, []string{caps, repos}},
		{"a repository that is no owner/name", map[string]string{caps: "widgets=3", check: "dispatch-approval", appID: "123456"}, []string{caps, repos}},
		{"a repository of three parts after a valid one", map[string]string{caps: "acme/widgets=3,a/b/c=3", check: "dispatch-approval", appID: "123456"}, []string{caps, repos}},
		{"an approval check alone beside a list refused for NATS", map[string]string{repos: "acme/widgets", "DISPATCH_NATS_DISABLED": "1", caps: "acme/widgets=3", check: "dispatch-approval"}, []string{appID, check, repos}},
		{"a merge bot mode the bot does not have", map[string]string{modes: "acme/widgets=act"}, []string{modes, repos}},
		{"a merge bot group size of zero", map[string]string{sizes: "acme/widgets=0"}, []string{sizes, repos}},
		{"a print mode with no group size", map[string]string{modes: "acme/widgets=print", sizes: ""}, []string{repos}},
		{"a merge bot stack named twice", map[string]string{stack: "acme/widgets,ACME/Widgets"}, []string{stack, repos}},
		{"a merge bot stack that is no owner/name", map[string]string{stack: "widgets"}, []string{stack, repos}},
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
