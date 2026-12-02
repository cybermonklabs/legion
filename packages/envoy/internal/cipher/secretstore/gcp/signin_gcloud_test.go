// The GCP writer's gcloud sources, through a stub gcloud alone on PATH: which login gcloud lends
// the token of, what each gcloud run's environment and token command hold, the prefix a command
// printed for running again carries, and the reads of gcloud's logins and settings that fail or
// never answer. The agent-secrets CLI's tests (cmd/cipher secret_gcp_test.go) check only what the
// CLI adds to these: its exit codes and the lines it prints; these open the writer as the CLI does
// and check what it does.

package gcp_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2/google"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
			w, err := openWriter(t, opts)
			if err != nil {
				t.Fatalf("OpenWriter: %v", err)
			}
			create(t, w, gcptest.SettingsPrefix+"scratch-test", "shh", map[string]string{policy.TagOwner: policy.OwnerShared, policy.TagTier: policy.TierHuman})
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
			_, err := openWriter(t, opts)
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
	w, err := openWriter(t, opts)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	if got, want := w.Identity(), "the active gcloud account (gcloud configuration default): ada@example.com impersonating robot@example.iam.gserviceaccount.com"; got != want {
		t.Fatalf("Identity() = %q, want %q", got, want)
	}
	create(t, w, gcptest.SettingsPrefix+"scratch-test", "shh", map[string]string{policy.TagOwner: policy.OwnerShared, policy.TagTier: policy.TierAgent})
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
			w, err := openWriter(t, opts)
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
// login's token, and Identity names the login with the principal unknown. The read's bound runs on
// a fake clock (gcp.Options.Clock): a read that fails lets the sign-in return with the clock
// unmoved, and a read that hangs ends at the one bound the code arms for it, which the row moves
// the clock to only once the stub's `gcloud config list` runs, the bound is armed and the sign-in
// has not returned. In `hang` mode the row, which runs gcloud through a runner that keeps how each
// run ended, requires that the bound killed `config list` and that the run did not end by itself.
// The `hang` stub's `exec sleep 30` ends by itself when the read's bound does not reach the gcloud
// run, so an armed deadline alone cannot tell that read from a correct one.
// Nothing is left armed once the sign-in has returned.
func TestGcloudSettingsReadIsBestEffort(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.UseGcloudThatAnswers' t.Setenv).
	// settingsDeadline is the bound of the settings read, written here and never read from the code
	// under test, so a changed bound fails the row.
	const settingsDeadline = time.Second
	start := time.Date(2026, time.November, 29, 9, 0, 0, 0, time.UTC)
	for _, mode := range []string{"fail", "hang"} {
		t.Run(mode, func(t *testing.T) {
			fake := gcptest.NewFakeSecretManager()
			opts := gcptest.Failing(t)
			gcptest.UseFake(t, &opts, fake)
			gcloud := gcptest.UseGcloudThatAnswers(t, &opts, "ada@example.com", "", mode)
			opts.GcloudSettingsDeadline = settingsDeadline
			clk := clocktest.New(start)
			opts.Clock = clk
			// runs holds, for each gcloud run, its arguments and how it ended: a nil State where it
			// never started. Its fields are exported so that %+v prints State through its String
			// method.
			var mu sync.Mutex
			type run struct {
				Args  string
				State *os.ProcessState
			}
			var runs []run
			runner := func(cmd *exec.Cmd) error {
				err := gcptest.Run(cmd)
				mu.Lock()
				runs = append(runs, run{Args: strings.Join(cmd.Args[1:], " "), State: cmd.ProcessState})
				mu.Unlock()
				return err
			}
			var w secretstore.Writer
			var err error
			done := make(chan struct{})
			go func() {
				w, err = gcp.Backend{}.OpenWriter(context.Background(), gcptest.Settings(), secretstore.WriterOptions{Run: runner, Stores: []secretstore.StoreOptions{opts}})
				close(done)
			}()
			// A row that ends before the sign-in returned moves the clock to every bound armed on
			// it, which kills the held gcloud, so the sign-in returns before the stub and the
			// settings it reads are taken back.
			t.Cleanup(func() {
				clk.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
					if len(armed) == 0 {
						return now, false
					}
					return armed[len(armed)-1], true
				})
				testwait.Receive(t, "the sign-in to return once its clock passed every bound armed on it", done)
				if w != nil {
					_ = w.Close()
				}
			})
			if mode == "hang" {
				testwait.Until(t, "the stub's `gcloud config list` to run", func() ([]string, bool) {
					commands := gcloud.Commands(t)
					return commands, slices.Contains(commands, "config list --format=json")
				})
				// The code arms the read's bound before it starts gcloud, so the bound is armed now.
				if armed, want := clk.Armed(), start.Add(settingsDeadline); len(armed) != 1 || !armed[0].Equal(want) {
					t.Fatalf("while `gcloud config list` hangs the settings read has armed %v on its clock, want only %s (%s after %s)", armed, want, settingsDeadline, start)
				}
				select {
				case <-done:
					t.Fatalf("the sign-in returned (error %v) while `gcloud config list` hung, before its clock reached the read's bound", err)
				default:
				}
				clk.Advance(settingsDeadline)
			}
			testwait.Receive(t, "the sign-in whose gcloud settings read "+mode+"s to return", done)
			if mode == "hang" {
				const configList = "config list --format=json"
				mu.Lock()
				recorded := slices.Clone(runs)
				mu.Unlock()
				i := slices.IndexFunc(recorded, func(r run) bool { return r.Args == configList })
				switch {
				case i < 0:
					t.Fatalf("no `gcloud %s` run ended through the writer's runner after the row moved the clock to the read's %s bound; runs: %+v", configList, settingsDeadline, recorded)
				case recorded[i].State == nil:
					t.Fatalf("`gcloud %s` has no process state after the row moved the clock to the read's %s bound: it never started; want it started and killed by that bound (every run: %+v)", configList, settingsDeadline, recorded)
				case recorded[i].State.Exited():
					t.Fatalf("`gcloud %s` ended by itself (%s) after the row moved the clock to the read's %s bound; want it killed by that bound (every run: %+v)", configList, recorded[i].State, settingsDeadline, recorded)
				}
			}
			if armed := clk.Armed(); len(armed) != 0 {
				t.Fatalf("the settings read left %v armed on its clock after the sign-in returned, want none", armed)
			}
			if err != nil {
				t.Fatalf("OpenWriter: %v", err)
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
	// Not parallel: it sets environment variables of the whole process (gcptest.UseGcloudThatAnswers' t.Setenv); it holds code to an upper bound on a measured time, which the load of the package's parallel tests could push past (testwait.OnTimeWithin).
	fake := gcptest.NewFakeSecretManager()
	opts := gcptest.Failing(t)
	gcptest.UseFake(t, &opts, fake)
	gcptest.UseGcloudThatAnswers(t, &opts, "ada@example.com", "hang", "")
	meter := testwait.StartStallMeter(t)
	started := time.Now()
	_, err := openWriterWithin(t, opts, secretstore.CallDeadline(300*time.Millisecond))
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
	w, err := openWriter(t, opts)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	if _, err := w.List(context.Background(), gcptest.SettingsPrefix, secretstore.ReadOptions{IncludeDeleted: true}); err != nil {
		t.Fatalf("List: %v", err)
	}
	requireRunUnder(t, fake, gcloud, "ada@example.com")
	create(t, w, gcptest.SettingsPrefix+"scratch-test", "shh", map[string]string{policy.TagOwner: "ada@example.com", policy.TagTier: policy.TierAgent})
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
	w, err := openWriter(t, opts)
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

// requireRunUnder fails t unless every Secret Manager call fake took so far, and at least one,
// carried the token the stub gcloud lends account, and gcloud lent tokens for account alone.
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
