package gcptest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	secretmanager "cloud.google.com/go/secretmanager/apiv1"
	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/googleidentity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/shellword"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testgrpc"
	"github.com/cybermonklabs/legion/packages/envoy/testexec"
)

const (
	SettingsProject = "100000000001"
	settingsKMSKey  = "projects/acme-deployment/locations/global/keyRings/agent-secrets/cryptoKeys/agent-secrets"
	SettingsPrefix  = "projects/100000000001/secrets/agent-secrets-"
)

func Settings() secretstore.Settings {
	return secretstore.Settings{
		Store: gcp.Name, Prefix: SettingsPrefix,
		Fields: map[string]string{"gcp_project": SettingsProject, "kms_key_name": settingsKMSKey},
	}
}

func UseFake(t *testing.T, o *gcp.Options, f *FakeSecretManager) {
	t.Helper()
	server := grpc.NewServer(grpc.UnaryInterceptor(f.Intercept))
	secretmanagerpb.RegisterSecretManagerServiceServer(server, f)
	UseDialTo(o, testgrpc.Serve(t, server), grpc.WithTransportCredentials(insecure.NewCredentials()))
}

func UseDialTo(o *gcp.Options, target string, opts ...grpc.DialOption) {
	o.ClientDial = func(ctx context.Context, creds *google.Credentials, interceptor grpc.UnaryClientInterceptor) (*secretmanager.Client, error) {
		dial := append(slices.Clip(opts), grpc.WithChainUnaryInterceptor(interceptor))
		if creds != nil && creds.TokenSource != nil {
			dial = append(dial, grpc.WithPerRPCCredentials(bearerOf{creds.TokenSource}))
		}
		conn, err := grpc.NewClient(target, dial...)
		if err != nil {
			return nil, err
		}
		return secretmanager.NewClient(ctx, option.WithGRPCConn(conn))
	}
}

type bearerOf struct{ source oauth2.TokenSource }

func (b bearerOf) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	token, err := b.source.Token()
	if err != nil {
		return nil, err
	}
	return map[string]string{"authorization": "Bearer " + token.AccessToken}, nil
}

func (bearerOf) RequireTransportSecurity() bool { return false }

func UseIdentity(t *testing.T, o *gcp.Options, kind, email string) {
	t.Helper()
	t.Setenv("CLOUDSDK_AUTH_ACCESS_TOKEN", "")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	t.Setenv("CLOUDSDK_CORE_ACCOUNT", "")
	useEmptyGcloudConfigDir(t)
	token := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "fake"})
	if kind == "" {
		o.Userinfo = UserinfoOf(email)
		o.MetadataToken = func(context.Context) (*google.Credentials, error) {
			return &google.Credentials{TokenSource: token}, nil
		}
		o.MetadataPrincipal = func(context.Context) string { return email }
		return
	}
	var data string
	switch kind {
	case "service_account":
		data = `{"type":"service_account","client_email":"` + email + `"}`
	case "external_account":
		data = `{"type":"external_account","service_account_impersonation_url":"https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/` + email + `:generateAccessToken"}`
	default:
		data = `{"type":"` + kind + `"}`
	}
	path := filepath.Join(t.TempDir(), "credentials.json")
	if kind == "authorized_user" {
		path = gcp.WellKnownCredentialsFile()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if kind != "authorized_user" {
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", path)
	}
	o.Userinfo = UserinfoOf(email)
	o.CredentialsFile = func(_ context.Context, named string) (*google.Credentials, error) {
		if named != path {
			return nil, fmt.Errorf("the test wrote no credentials file at %s", named)
		}
		return &google.Credentials{JSON: []byte(data), TokenSource: token}, nil
	}
}

func useEmptyGcloudConfigDir(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLOUDSDK_CONFIG", filepath.Join(home, ".config", "gcloud"))
	t.Setenv("CLOUDSDK_ACTIVE_CONFIG_NAME", "")
}

func UseNoADC(t *testing.T, o *gcp.Options) {
	t.Helper()
	t.Setenv("CLOUDSDK_AUTH_ACCESS_TOKEN", "")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	useEmptyGcloudConfigDir(t)
	o.MetadataToken = func(context.Context) (*google.Credentials, error) {
		return nil, fmt.Errorf("%w: the test has none", googleidentity.ErrNoMetadataServer)
	}
	o.MetadataPrincipal = func(context.Context) string { return "" }
	o.Userinfo = UserinfoOf("")
}

func UseLentAccessToken(t *testing.T, o *gcp.Options, token, email string) {
	t.Helper()
	o.Userinfo = UserinfoOf(email)
	t.Setenv("CLOUDSDK_AUTH_ACCESS_TOKEN", token)
}

const CloudPlatformToken = "lent-cloud-platform-token"

func UseCloudPlatformToken(t *testing.T, o *gcp.Options) {
	t.Helper()
	UseNoADC(t, o)
	UseNoGcloud(t, o)
	t.Setenv("CLOUDSDK_AUTH_ACCESS_TOKEN", CloudPlatformToken)
	inner := o.Userinfo
	o.Userinfo = func(_ context.Context, creds *google.Credentials) (string, error) {
		token, err := creds.TokenSource.Token()
		if err != nil {
			return "", err
		}
		if token.AccessToken == CloudPlatformToken {
			return "", errors.New("read the Google sign-in's email from " + gcp.UserinfoURL + ": the server answered HTTP 401 UNAUTHENTICATED")
		}
		return inner(context.Background(), creds)
	}
}

func UserinfoOf(email string) func(context.Context, *google.Credentials) (string, error) {
	return func(_ context.Context, creds *google.Credentials) (string, error) {
		token, err := creds.TokenSource.Token()
		if err != nil {
			return "", err
		}
		if account, ok := strings.CutPrefix(token.AccessToken, StubTokenPrefix); ok {
			return account, nil
		}
		return email, nil
	}
}

const StubTokenPrefix = "stub-gcloud-token-for-"

var gcloudVariables = []string{
	"CLOUDSDK_AUTH_ACCESS_TOKEN",
	"CLOUDSDK_AUTH_ACCESS_TOKEN_FILE",
	"CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE",
	"CLOUDSDK_AUTH_IMPERSONATE_SERVICE_ACCOUNT",
	"CLOUDSDK_CORE_ACCOUNT",
	"CLOUDSDK_CORE_DISABLE_FILE_LOGGING",
	"CLOUDSDK_CORE_DISABLE_PROMPTS",
	"CLOUDSDK_CORE_LOG_HTTP",
}

type GcloudStub struct{ dir string }

const gcloudCommandsFile = "commands"

func recordGcloudCommand(dir string) string {
	return `printf '%s\n' "$*" >>` + shellword.Word(filepath.Join(dir, gcloudCommandsFile))
}

// UseGcloud puts a stub gcloud that holds accounts on the test's PATH for o. Unless o already has a
// clock, o's gcloud settings read ends at the test's give-up rather than at its own settings
// deadline, so a loaded machine does not cut it short.
func UseGcloud(t *testing.T, o *gcp.Options, accounts ...string) GcloudStub {
	t.Helper()
	dir := t.TempDir()
	words := make([]string, len(accounts))
	for i, account := range accounts {
		words[i] = shellword.Word(account)
	}
	first := ""
	if len(accounts) > 0 {
		first = shellword.Word(accounts[0])
	}
	environments := shellword.Word(filepath.Join(dir, "environments"))
	script := strings.Join([]string{
		"#!/bin/sh",
		recordGcloudCommand(dir),
		`for name in ` + strings.Join(gcloudVariables, " ") + `; do eval "value=\${$name-unset}"; printf '%s=%s\n' "$name" "$value"; done >>` + environments,
		`printf '%s\n' -- >>` + environments,
		`case "$1 $2" in`,
		`"auth list") active=${CLOUDSDK_CORE_ACCOUNT:-` + first + `}; sep=; printf '['; for account in ` + strings.Join(words, " ") + `; do status=; [ "$account" = "$active" ] && status=ACTIVE; printf '%s{"account":"%s","status":"%s"}' "$sep" "$account" "$status"; sep=,; done; printf ']\n' ;;`,
		`"config list") printf '{"auth":{"impersonate_service_account":"%s","access_token_file":"%s","credential_file_override":"%s"},"core":{"account":"%s"}}\n' "$CLOUDSDK_AUTH_IMPERSONATE_SERVICE_ACCOUNT" "$CLOUDSDK_AUTH_ACCESS_TOKEN_FILE" "$CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE" "${CLOUDSDK_CORE_ACCOUNT:-` + first + `}" ;;`,
		`"auth print-access-token") for word; do case "$word" in --*) ;; *) account=$word ;; esac; done; printf '` + StubTokenPrefix + `%s\n' "$account" ;;`,
		`*) printf 'stub gcloud: unexpected command: %s\n' "$*" >&2; exit 2 ;;`,
		"esac",
		"",
	}, "\n")
	if err := testexec.WriteFile(filepath.Join(dir, "gcloud"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	t.Setenv("CLOUDSDK_CORE_ACCOUNT", "")
	t.Setenv("CLOUDSDK_AUTH_ACCESS_TOKEN", "")
	useEmptyGcloudConfigDir(t)
	if o.Clock == nil {
		o.Clock = clocktest.TimeoutsAtGiveUp(t, clock.Real())
	}
	UsePathGcloud(o)
	return GcloudStub{dir}
}

func (g GcloudStub) Environments(t *testing.T) []map[string]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(g.dir, "environments"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var runs []map[string]string
	run := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if line == "--" {
			runs, run = append(runs, run), map[string]string{}
			continue
		}
		name, value, _ := strings.Cut(line, "=")
		run[name] = value
	}
	return runs
}

func UseNoGcloud(t *testing.T, o *gcp.Options) {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	t.Setenv("CLOUDSDK_CORE_ACCOUNT", "")
	t.Setenv("CLOUDSDK_AUTH_ACCESS_TOKEN", "")
	UsePathGcloud(o)
}

func UsePathGcloud(o *gcp.Options) {
	o.FindGcloud = gcp.Options{}.WithDefaults().FindGcloud
}

func Failing(tb testing.TB) gcp.Options {
	fail := func(what string) error {
		tb.Errorf("a GCP writer used %s from options the test did not arm (gcptest.Failing): no fake arrived", what)
		return errUnarmed
	}
	return gcp.Options{
		CredentialsFile:   func(context.Context, string) (*google.Credentials, error) { return nil, fail("CredentialsFile") },
		MetadataToken:     func(context.Context) (*google.Credentials, error) { return nil, fail("MetadataToken") },
		MetadataPrincipal: func(context.Context) string { _ = fail("MetadataPrincipal"); return "" },
		Userinfo:          func(context.Context, *google.Credentials) (string, error) { return "", fail("Userinfo") },
		ClientDial: func(context.Context, *google.Credentials, grpc.UnaryClientInterceptor) (*secretmanager.Client, error) {
			return nil, fail("ClientDial")
		},
		FindGcloud: func() (string, error) { return "", fail("FindGcloud") },
	}
}

func UseCredentialsFileLoading(o *gcp.Options) {
	o.CredentialsFile = gcp.Options{}.WithDefaults().CredentialsFile
}

func UseMetadataServer(o *gcp.Options) {
	defaults := gcp.Options{}.WithDefaults()
	o.MetadataToken = defaults.MetadataToken
	o.MetadataPrincipal = defaults.MetadataPrincipal
}

func UseMetadataServerOn(o *gcp.Options, clk clock.Clock) {
	o.MetadataToken = gcp.MetadataTokenOn(clk)
	o.MetadataPrincipal = gcp.MetadataPrincipalOn(clk)
}

var errUnarmed = errors.New("the test armed no fake for this GCP collaborator")

func (g GcloudStub) Commands(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(g.dir, gcloudCommandsFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func (g GcloudStub) Lent(t *testing.T) []string {
	t.Helper()
	var accounts []string
	for _, command := range g.Commands(t) {
		words := strings.Fields(command)
		if len(words) <= 2 || words[0] != "auth" || words[1] != "print-access-token" {
			continue
		}
		words = slices.DeleteFunc(words, func(word string) bool { return strings.HasPrefix(word, "--") })
		accounts = append(accounts, words[len(words)-1])
	}
	return accounts
}

func (g GcloudStub) Dir() string { return g.dir }

func UseGcloudThatAnswers(t *testing.T, o *gcp.Options, account, authList, configList string) GcloudStub {
	t.Helper()
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	UseNoADC(t, o)
	behave := func(command, answer, mode string) string {
		switch mode {
		case "fail":
			return `echo 'ERROR: (gcloud.` + command + `) the test fails it' >&2; exit 1`
		case "hang":
			return "exec " + shellword.Word(sleep) + " 30"
		}
		return "printf '%s\\n' " + shellword.Word(answer)
	}
	dir := t.TempDir()
	script := strings.Join([]string{
		"#!/bin/sh",
		recordGcloudCommand(dir),
		`case "$1 $2" in`,
		`"auth list") ` + behave("auth.list", `[{"account":"`+account+`","status":"ACTIVE"}]`, authList) + ` ;;`,
		`"config list") ` + behave("config.list", `{"auth":{}}`, configList) + ` ;;`,
		`"auth print-access-token") printf '%s\n' ` + shellword.Word(StubTokenPrefix+account) + ` ;;`,
		`*) printf 'stub gcloud: unexpected command: %s\n' "$*" >&2; exit 2 ;;`,
		"esac",
		"",
	}, "\n")
	if err := testexec.WriteFile(filepath.Join(dir, "gcloud"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	UsePathGcloud(o)
	t.Setenv("CLOUDSDK_CORE_ACCOUNT", "")
	return GcloudStub{dir}
}
