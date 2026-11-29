// The GCP writer's gcloud sources, through a stub gcloud alone on PATH: which login gcloud lends
// the token of, what each gcloud run's environment and token command hold, the prefix a command
// printed for running again carries, and the reads of gcloud's logins and settings that fail or
// never answer. The agent-secrets CLI's own tests (cmd/cipher secret_gcp_test.go) check the same
// through its forms; these open the writer as the CLI does and check what it does.

package gcp_test

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2/google"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/sjawhar/envoy/internal/shellword"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

// requireRunUnder fails t unless every Secret Manager call so far, and at least one, carried the
// token the stub gcloud lends account, and gcloud lent tokens for account alone.
func requireRunUnder(t *testing.T, fake *gcptest.FakeSecretManager, gcloud gcptest.GcloudStub, account string) {
	t.Helper()
	if got, calls := fake.CalledUnder(); got != "Bearer "+gcptest.StubTokenPrefix+account || calls == 0 {
		t.Fatalf("Secret Manager calls ran under %q (%d calls), want only %s's gcloud token", got, calls, account)
	}
	lent := gcloud.Lent(t)
	if len(lent) == 0 || slices.ContainsFunc(lent, func(a string) bool { return a != account }) {
		t.Fatalf("gcloud lent tokens for %v, want %s's alone", lent, account)
	}
}

// useGcloudThatAnswers puts a stub gcloud alone on PATH for the rest of t that holds one login,
// account, answers `auth print-access-token` with gcptest.StubTokenPrefix + account, and answers
// `auth list` (account, active) and `config list` (no auth property) as authList and configList
// say: "" answers, "fail" fails as gcloud does, naming the failure on its standard error, and
// "hang" answers nothing for 30 s. It first clears every other source (gcptest.UseNoADC), and o
// finds gcloud on PATH (gcptest.UsePathGcloud).
func useGcloudThatAnswers(t *testing.T, o *gcp.Options, account, authList, configList string) {
	t.Helper()
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	gcptest.UseNoADC(t, o)
	behave := func(command, answer, mode string) string {
		switch mode {
		case "fail":
			return `echo 'ERROR: (gcloud.` + command + `) the test fails it' >&2; exit 1`
		case "hang":
			return "exec " + shellword.Word(sleep) + " 30"
		}
		return "printf '%s\\n' " + shellword.Word(answer)
	}
	script := strings.Join([]string{
		"#!/bin/sh",
		`case "$1 $2" in`,
		`"auth list") ` + behave("auth.list", `[{"account":"`+account+`","status":"ACTIVE"}]`, authList) + ` ;;`,
		`"config list") ` + behave("config.list", `{"auth":{}}`, configList) + ` ;;`,
		`"auth print-access-token") printf '%s\n' ` + shellword.Word(gcptest.StubTokenPrefix+account) + ` ;;`,
		`*) printf 'stub gcloud: unexpected command: %s\n' "$*" >&2; exit 2 ;;`,
		"esac",
		"",
	}, "\n")
	dir := t.TempDir()
	if err := testexec.WriteFile(filepath.Join(dir, "gcloud"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	gcptest.UsePathGcloud(o)
	t.Setenv("CLOUDSDK_CORE_ACCOUNT", "")
}

// TestTheGcloudLoginIsTheOneGcloudUses: with no Application Default Credentials, every call of a
// create runs under the login gcloud itself would use, whatever kind of account it is - a service
// account's, a workload or workforce identity federation login's, or a person's: the one
// CLOUDSDK_CORE_ACCOUNT names, else the active one - and gcloud lends a token for that login alone.
func TestTheGcloudLoginIsTheOneGcloudUses(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.UseNoADC's and gcptest.UseGcloud's t.Setenv, and its own).
	const (
		machine   = "robot@acme-deployment.iam.gserviceaccount.com"
		workload  = "principal://iam.googleapis.com/projects/100000000001/locations/global/workloadIdentityPools/acme-pool/subject/robot"
		workforce = "principal://iam.googleapis.com/locations/global/workforcePools/acme-staff/subject/ada@example.com"
	)
	several := []string{machine, "ada@example.com", "grace@example.com"}
	for _, row := range []struct {
		name, named, want string
		accounts          []string
	}{
		{"a service account's login alone", "", machine, []string{machine}},
		{"a workload identity federation login alone", "", workload, []string{workload}},
		{"a workforce identity federation login alone", "", workforce, []string{workforce}},
		{"the active one of several", "", machine, several},
		{"the one CLOUDSDK_CORE_ACCOUNT names", "grace@example.com", "grace@example.com", several},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := gcptest.NewFakeSecretManager()
			opts := gcptest.Failing(t)
			gcptest.UseFake(t, &opts, fake)
			gcptest.UseNoADC(t, &opts)
			gcloud := gcptest.UseGcloud(t, &opts, row.accounts...)
			t.Setenv("CLOUDSDK_CORE_ACCOUNT", row.named)
			w, err := gcptest.OpenWriter(t, opts)
			if err != nil {
				t.Fatalf("OpenWriter: %v", err)
			}
			gcptest.Create(t, w, gcptest.SettingsPrefix+"scratch-test", "shh", map[string]string{policy.TagOwner: policy.OwnerShared, policy.TagTier: policy.TierHuman})
			requireRunUnder(t, fake, gcloud, row.want)
		})
	}
}

// TestACoreAccountGcloudHoldsNoLoginForIsRefused: where CLOUDSDK_CORE_ACCOUNT names a login gcloud
// does not hold, the sign-in is refused, naming each login gcloud holds and never the account the
// variable names, with no token lent and no Secret Manager call - never run as another login,
// though gcloud holds only one.
func TestACoreAccountGcloudHoldsNoLoginForIsRefused(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.UseNoADC's and gcptest.UseGcloud's t.Setenv, and its own).
	const machine = "robot@acme-deployment.iam.gserviceaccount.com"
	for _, accounts := range [][]string{{machine}, {machine, "ada@example.com", "grace@example.com"}} {
		t.Run(fmt.Sprintf("beside %d logins", len(accounts)), func(t *testing.T) {
			fake := gcptest.NewFakeSecretManager()
			opts := gcptest.Failing(t)
			gcptest.UseFake(t, &opts, fake)
			gcptest.UseNoADC(t, &opts)
			gcloud := gcptest.UseGcloud(t, &opts, accounts...)
			t.Setenv("CLOUDSDK_CORE_ACCOUNT", "linus@example.com")
			_, err := gcptest.OpenWriter(t, opts)
			if err == nil || !strings.Contains(err.Error(), "CLOUDSDK_CORE_ACCOUNT names an account gcloud holds no login for (not printed;") || strings.Contains(err.Error(), "linus@example.com") {
				t.Fatalf("OpenWriter = %v; want a refusal naming CLOUDSDK_CORE_ACCOUNT, never the account it names", err)
			}
			for _, account := range accounts {
				if !strings.Contains(err.Error(), account) {
					t.Fatalf("the refusal %q does not name the login %s gcloud holds", err, account)
				}
			}
			if _, calls := fake.CalledUnder(); calls != 0 {
				t.Fatalf("Secret Manager got %d calls, want none", calls)
			}
			if lent := gcloud.Lent(t); len(lent) != 0 {
				t.Fatalf("gcloud lent tokens for %v, want none", lent)
			}
		})
	}
}

// TestGcloudRunsWithTheCallersSettingsAndNoLogs: gcloud runs with the caller's own gcloud settings
// - here impersonation, which the token it lends then acts as, and which Identity names - and
// always with file logging, HTTP logging and prompts off, though the caller's environment turns
// file logging and HTTP logging on and their token redaction off; its token command prints the
// token in the private format, which bypasses gcloud's log file, clears none of gcloud's own auth
// properties, and ends with the account.
func TestGcloudRunsWithTheCallersSettingsAndNoLogs(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.UseNoADC's and gcptest.UseGcloud's t.Setenv, and its own).
	fake := gcptest.NewFakeSecretManager()
	opts := gcptest.Failing(t)
	gcptest.UseFake(t, &opts, fake)
	gcptest.UseNoADC(t, &opts)
	gcloud := gcptest.UseGcloud(t, &opts, "ada@example.com")
	t.Setenv("CLOUDSDK_AUTH_IMPERSONATE_SERVICE_ACCOUNT", "robot@example.iam.gserviceaccount.com")
	t.Setenv("CLOUDSDK_CORE_DISABLE_FILE_LOGGING", "false")
	t.Setenv("CLOUDSDK_CORE_LOG_HTTP", "true")
	t.Setenv("CLOUDSDK_CORE_LOG_HTTP_REDACT_TOKEN", "false")
	w, err := gcptest.OpenWriter(t, opts)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	if got, want := w.Identity(), "the active gcloud account (gcloud configuration default): ada@example.com impersonating robot@example.iam.gserviceaccount.com"; got != want {
		t.Fatalf("Identity() = %q, want %q", got, want)
	}
	gcptest.Create(t, w, gcptest.SettingsPrefix+"scratch-test", "shh", map[string]string{policy.TagOwner: policy.OwnerShared, policy.TagTier: policy.TierAgent})
	runs, commands := gcloud.Environments(t), gcloud.Commands(t)
	if len(runs) == 0 || len(runs) != len(commands) {
		t.Fatalf("gcloud ran %q with %d environments recorded; want at least one run, each recorded", commands, len(runs))
	}
	want := map[string]string{
		"CLOUDSDK_AUTH_IMPERSONATE_SERVICE_ACCOUNT": "robot@example.iam.gserviceaccount.com",
		"CLOUDSDK_CORE_DISABLE_FILE_LOGGING":        "1",
		"CLOUDSDK_CORE_DISABLE_PROMPTS":             "1",
		"CLOUDSDK_CORE_LOG_HTTP":                    "false",
	}
	for i, run := range runs {
		for name, value := range want {
			if run[name] != value {
				t.Errorf("gcloud run %d (%s): %s=%q, want %q", i, commands[i], name, run[name], value)
			}
		}
	}
	var token []string
	for _, command := range commands {
		if words := strings.Fields(command); len(words) > 1 && words[1] == "print-access-token" {
			token = words
		}
	}
	if !slices.Contains(token, "--format=value[private](token)") {
		t.Errorf("gcloud's token command %q lacks --format=value[private](token)", token)
	}
	for _, word := range token {
		for _, cleared := range []string{"--impersonate-service-account=", "--access-token-file=", "--credential-file-override="} {
			if strings.HasPrefix(word, cleared) {
				t.Errorf("gcloud's token command %q carries %s, which overrides gcloud's own setting", token, word)
			}
		}
	}
	if len(token) == 0 || token[len(token)-1] != "ada@example.com" {
		t.Errorf("gcloud's token command %q does not end with the account", token)
	}
}

// TestRerunPrefixKeepsTheGcloudAccountChoice: the prefix a command printed for running again
// carries starts with the CLOUDSDK_CORE_ACCOUNT that chose the gcloud login, shell-quoted, so
// running it picks the same login among several; with a single login none chose it, and the prefix
// is empty.
func TestRerunPrefixKeepsTheGcloudAccountChoice(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.UseNoADC's and gcptest.UseGcloud's t.Setenv, and its own).
	for _, row := range []struct {
		name, named, want string
		accounts          []string
	}{
		{"several logins, one named", "grace@example.com", "CLOUDSDK_CORE_ACCOUNT=grace@example.com ",
			[]string{"robot@acme-deployment.iam.gserviceaccount.com", "ada@example.com", "grace@example.com"}},
		{"a named login that needs quoting", "grace+ops@example.com", "CLOUDSDK_CORE_ACCOUNT='grace+ops@example.com' ",
			[]string{"ada@example.com", "grace+ops@example.com"}},
		{"one login, none named", "", "", []string{"ada@example.com"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			opts := gcptest.Failing(t)
			gcptest.UseFake(t, &opts, gcptest.NewFakeSecretManager())
			gcptest.UseNoADC(t, &opts)
			gcptest.UseGcloud(t, &opts, row.accounts...)
			t.Setenv("CLOUDSDK_CORE_ACCOUNT", row.named)
			w, err := gcptest.OpenWriter(t, opts)
			if err != nil {
				t.Fatalf("OpenWriter: %v", err)
			}
			if got := w.RerunPrefix(); got != row.want {
				t.Fatalf("RerunPrefix() = %q, want %q", got, row.want)
			}
		})
	}
}

// TestGcloudSettingsReadIsBestEffort: the gcloud source reads gcloud's auth settings only to name
// whom its token acts as, so a `gcloud config list` that fails, or that does not answer within
// its options' GcloudSettingsDeadline, here 1s, never stops the sign-in: every call runs under the
// login's token, and Identity names the login with the principal unknown. The sign-in is timed
// against that deadline where the read hangs, and against no deadline where it fails, less
// the time this process was held up (testwait.OnTimeWithin).
func TestGcloudSettingsReadIsBestEffort(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (useGcloudThatAnswers' t.Setenv); it holds code to an upper bound on a measured time, which the load of the package's parallel tests could push past (testwait.OnTimeWithin).
	const settingsDeadline = time.Second
	for _, mode := range []string{"fail", "hang"} {
		t.Run(mode, func(t *testing.T) {
			fake := gcptest.NewFakeSecretManager()
			opts := gcptest.Failing(t)
			gcptest.UseFake(t, &opts, fake)
			useGcloudThatAnswers(t, &opts, "ada@example.com", "", mode)
			opts.GcloudSettingsDeadline = settingsDeadline
			waits := time.Duration(0)
			if mode == "hang" {
				waits = settingsDeadline
			}
			meter := testwait.StartStallMeter(t)
			started := time.Now()
			w, err := gcptest.OpenWriter(t, opts)
			took := testwait.OnTimeWithin(t, meter, "the sign-in whose gcloud settings read "+mode+"s", started, waits, testwait.LateSlack)
			if err != nil {
				t.Fatalf("OpenWriter after %s: %v", took, err)
			}
			if got, want := w.Identity(), "the active gcloud account (gcloud configuration default): ada@example.com (principal unknown: gcloud's auth settings could not be read)"; got != want {
				t.Fatalf("Identity() = %q, want %q", got, want)
			}
			if _, err := w.List(context.Background(), gcptest.SettingsPrefix, secretstore.ReadOptions{IncludeDeleted: true}); err != nil {
				t.Fatalf("List: %v", err)
			}
			if got, calls := fake.CalledUnder(); got != "Bearer "+gcptest.StubTokenPrefix+"ada@example.com" || calls == 0 {
				t.Fatalf("Secret Manager calls ran under %q (%d calls), want only ada@example.com's gcloud token", got, calls)
			}
		})
	}
}

// TestGcloudLoginListThatNeverAnswersEndsAtTheCallDeadline: `gcloud auth list`, which decides
// whether the gcloud source is present, runs under the writer's call deadline, so a gcloud that never
// answers stops the sign-in at that deadline, naming it, before any Secret Manager call, timed
// against that deadline less the time this process was held up (testwait.OnTimeWithin).
func TestGcloudLoginListThatNeverAnswersEndsAtTheCallDeadline(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (useGcloudThatAnswers' t.Setenv); it holds code to an upper bound on a measured time, which the load of the package's parallel tests could push past (testwait.OnTimeWithin).
	fake := gcptest.NewFakeSecretManager()
	opts := gcptest.Failing(t)
	gcptest.UseFake(t, &opts, fake)
	useGcloudThatAnswers(t, &opts, "ada@example.com", "hang", "")
	meter := testwait.StartStallMeter(t)
	started := time.Now()
	_, err := gcptest.OpenWriterWithin(t, opts, secretstore.CallDeadline(300*time.Millisecond))
	took := testwait.OnTimeWithin(t, meter, "the sign-in whose `gcloud auth list` never answers", started, 300*time.Millisecond, testwait.LateSlack)
	if err == nil || !strings.Contains(err.Error(), "`gcloud auth list` did not answer within 300ms") {
		t.Fatalf("OpenWriter after %s = %v; want a refusal naming the 300ms deadline", took, err)
	}
	if _, calls := fake.CalledUnder(); calls != 0 {
		t.Fatalf("Secret Manager saw %d calls, want none", calls)
	}
}

// TestWithNoApplicationDefaultCredentialsEveryCallRunsUnderTheGcloudLogin: with no Application
// Default Credentials and no GOOGLE_APPLICATION_CREDENTIALS, a list and a create each run every
// call under the active gcloud login, and gcloud lends that login's token alone.
func TestWithNoApplicationDefaultCredentialsEveryCallRunsUnderTheGcloudLogin(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.UseNoADC's and gcptest.UseGcloud's t.Setenv).
	fake := gcptest.NewFake(map[string]gcptest.Stored{
		gcptest.SettingsPrefix + "demo-deploy-token": {Annotations: map[string]string{policy.TagOwner: "grace@example.com", policy.TagTier: policy.TierAgent}},
	})
	opts := gcptest.Failing(t)
	gcptest.UseFake(t, &opts, fake)
	gcptest.UseNoADC(t, &opts)
	gcloud := gcptest.UseGcloud(t, &opts, "ada@example.com", "robot@acme-deployment.iam.gserviceaccount.com")
	w, err := gcptest.OpenWriter(t, opts)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	if _, err := w.List(context.Background(), gcptest.SettingsPrefix, secretstore.ReadOptions{IncludeDeleted: true}); err != nil {
		t.Fatalf("List: %v", err)
	}
	requireRunUnder(t, fake, gcloud, "ada@example.com")
	gcptest.Create(t, w, gcptest.SettingsPrefix+"scratch-test", "shh", map[string]string{policy.TagOwner: "ada@example.com", policy.TagTier: policy.TierAgent})
	requireRunUnder(t, fake, gcloud, "ada@example.com")
}

// TestAReadUnderTheGcloudLoginMakesNoUserinfoCall: a sign-in and a list make no userinfo call, so a
// read succeeds under a token that lacks the scope that call needs; on a machine whose gcloud holds
// a login beside the machine's own identity, it runs under that login, the active gcloud account,
// which comes before the metadata server.
func TestAReadUnderTheGcloudLoginMakesNoUserinfoCall(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.UseGcloud's and gcptest.UseIdentity's t.Setenv).
	fake := gcptest.NewFakeSecretManager()
	opts := gcptest.Failing(t)
	gcptest.UseFake(t, &opts, fake)
	gcloud := gcptest.UseGcloud(t, &opts, "ada@example.com")
	gcptest.UseIdentity(t, &opts, "", "robot@acme-deployment.iam.gserviceaccount.com")
	var userinfoCalls int
	opts.Userinfo = func(context.Context, *google.Credentials) (string, error) {
		userinfoCalls++
		return "", errors.New("insufficient authentication scopes")
	}
	w, err := gcptest.OpenWriter(t, opts)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	if _, err := w.List(context.Background(), gcptest.SettingsPrefix, secretstore.ReadOptions{IncludeDeleted: true}); err != nil {
		t.Fatalf("List: %v", err)
	}
	requireRunUnder(t, fake, gcloud, "ada@example.com")
	if userinfoCalls != 0 {
		t.Fatalf("the sign-in and the list made %d userinfo calls, want none", userinfoCalls)
	}
}
