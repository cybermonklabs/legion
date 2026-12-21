package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
)

// linger_hours and production_check_hours reach the workflow engine as the durations they name, a
// decimal included: an hour count truncated to zero would reach the engine as no linger at all,
// closing a finished tree the moment it ends, or as no check bound, which the engine's default
// would then stand in for.
func TestLingerHoursReachesTheEngineAsItsDuration(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "legion.yaml")
	body := "project: DEMO\nstate_dir: /var/lib/legion\npostgres_dsn: postgres://legion@127.0.0.1:5432/legion\nlinger_hours: 0.3\nproduction_check_hours: 0.1\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadForValidation(path, func(string) string { return "" })
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}

	engine := engineConfig(cfg, "legion-reviewer[bot]", nil)
	if engine.Linger != 18*time.Minute {
		t.Errorf("the engine's linger = %s, want 18m0s", engine.Linger)
	}
	if engine.ProductionCheckBound != 6*time.Minute {
		t.Errorf("the engine's production check bound = %s, want 6m0s", engine.ProductionCheckBound)
	}
}

// The engine runs the default steps of its own project (`projects.<KEY>.default_steps`, read
// through config.Project.RunsByDefault): the steps an issue whose owner gives no plan stores at its
// first step. A project that names none runs today's line up to the owner's acceptance, the tester
// before the reviewer.
func TestTheProjectsDefaultStepsReachTheEngine(t *testing.T) {
	t.Parallel()
	steps := []planwords.Step{{Role: "implementer"}, {Role: "reviewer"}}
	cfg := config.Config{Project: "DEMO", Projects: map[string]config.Project{"DEMO": {DefaultSteps: steps}, "ACME": {}}}
	if got := engineConfig(cfg, "legion-reviewer[bot]", nil).DefaultSteps; !reflect.DeepEqual(got, steps) {
		t.Fatalf("the engine's default steps = %+v, want DEMO's %+v", got, steps)
	}
	cfg.Project = "ACME"
	want := []planwords.Step{{Role: "planner"}, {Role: "implementer"}, {Role: "tester"}, {Role: "reviewer"}, {Role: "acceptance", Key: "owner"}}
	if got := engineConfig(cfg, "legion-reviewer[bot]", nil).DefaultSteps; !reflect.DeepEqual(got, want) {
		t.Fatalf("the engine's default steps for ACME, which names none = %+v, want the five serial steps %+v", got, want)
	}
}

// The project's `review_on_github` reaches both of its readers: the engine, where under `comment`
// no review of the review App decides a round, and the role prompts boot composes (prepare), whose
// reviewer's and merger's texts are that review's composition (prompts.NewForReview). A project
// that leaves it at `approve` gives neither.
func TestTheProjectsReviewOnGitHubReachesTheEngineAndThePrompts(t *testing.T) {
	t.Parallel()
	for _, review := range []prompts.Review{prompts.ReviewComment, prompts.ReviewApprove} {
		t.Run(string(review), func(t *testing.T) {
			t.Parallel()
			comment := review == prompts.ReviewComment
			cfg := kubernetesConfig(t, "https://127.0.0.1:1")
			cfg.EnvoyTokenFile = writeSecret(t, "envoy-token", "envoy-bearer")
			cfg.NatsNkeySeedFile = testnkeys.SeedFile(t, testnkeys.UserSeed(t))
			cfg.Projects = map[string]config.Project{cfg.Project: {CommentReviews: comment}}
			if got := engineConfig(cfg, "legion-reviewer[bot]", nil).CommentReviews; got != comment {
				t.Errorf("the engine has comment reviews %t, want %t", got, comment)
			}
			p, err := prepare(cfg, quietLogger(), overrides{environ: []string{}})
			if err != nil {
				t.Fatalf("prepare: %v", err)
			}
			composers := make(map[prompts.Review]*prompts.Composer, 2)
			for _, each := range []prompts.Review{prompts.ReviewApprove, prompts.ReviewComment} {
				if composers[each], err = prompts.NewForReview(t.TempDir(), each); err != nil {
					t.Fatalf("compose the prompts for %q: %v", each, err)
				}
			}
			for _, role := range []claim.Role{claim.RoleReviewer, claim.RoleMerger} {
				texts := make(map[prompts.Review]string, len(composers))
				for each, composer := range composers {
					texts[each] = composedText(t, composer, role)
				}
				if texts[prompts.ReviewApprove] == texts[prompts.ReviewComment] {
					t.Fatalf("the %s's compositions for approve and comment are the same, so this test cannot tell which one boot composed", role)
				}
				booted, matched := composedText(t, p.prompts, role), "neither review"
				for each, text := range texts {
					if booted == text {
						matched = string(each)
					}
				}
				if matched != string(review) {
					t.Errorf("the %s's prompt boot composed is the composition for %s, want %q", role, matched, review)
				}
			}
		})
	}
}

func composedText(t *testing.T, composer *prompts.Composer, role claim.Role) string {
	t.Helper()
	parts, err := composer.Compose(role, false)
	if err != nil {
		t.Fatalf("compose the %s's prompt: %v", role, err)
	}
	var text strings.Builder
	for _, path := range parts.RolePromptPaths {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read the %s's prompt part: %v", role, err)
		}
		text.Write(body)
	}
	return text.String()
}

// The engine's deployment is the file's (config.Config.Deployment): Legion's own roles of a step
// and each role of `roles`, each with its type, which a step of that role is stored with where the
// plan defines no role of its name (the deployment also carries each role's model and harness and
// the listed models, which this test does not read). The package names its resolved configuration
// plan, so the types are written as their words.
func TestTheDeploymentReachesTheEngine(t *testing.T) {
	t.Parallel()
	cfg := config.Config{Project: "DEMO", Projects: map[string]config.Project{"DEMO": {}},
		Roles: []config.Role{{Name: "checker", Type: "testing"}}}
	deployment := engineConfig(cfg, "legion-reviewer[bot]", nil).Deployment
	if got := deployment.Roles["checker"].Type; got != "testing" {
		t.Fatalf("the engine's type of checker = %q, want testing", got)
	}
	if got := deployment.Roles["implementer"].Type; got != "implementation" {
		t.Fatalf("the engine's type of implementer = %q, want implementation", got)
	}
}

// loginTokens answers each App role's lease, and its login, with the bot login named for it.
type loginTokens map[appauth.AppRole]string

func (t loginTokens) Token(_ context.Context, role appauth.AppRole, _ string) (appauth.Lease, error) {
	return appauth.Lease{Token: "token", ExpiresAt: time.Now().Add(time.Hour), Identity: appauth.GitIdentity{Name: t[role]}}, nil
}

func (t loginTokens) AppLogin(_ context.Context, role appauth.AppRole) (string, error) {
	return t[role], nil
}

func (loginTokens) InstalledOn(context.Context, appauth.AppRole, ghrepo.Repository) (bool, error) {
	return true, nil
}

func (loginTokens) InstalledUnder(context.Context, appauth.AppRole, ghrepo.Repository) (bool, error) {
	return true, nil
}

// InstalledOwners answers each App installed on no account, which the boot's proof of each App's
// key takes (proveAppKeys): opening the workflow builds no gh bundle, and a test that builds one
// names its owners itself.
func (loginTokens) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	return nil, nil
}

// Forget drops nothing: every lease is minted afresh.
func (loginTokens) Forget(appauth.AppRole, string) {}

func (t loginTokens) ReadToken(ctx context.Context, role appauth.AppRole, _ string) (appauth.Lease, error) {
	lease, err := t.Token(ctx, role, "")
	lease.Token += "-read"
	return lease, err
}

// errKeyProofStops is how a test that opens the workflow with no store ends its boot: the key
// proof, the step after the logins read (openWorkflow), refuses with it, so a boot that got past
// the logins read fails here, by name, and never reaches the records it has no store for.
var errKeyProofStops = errors.New("the test's key proof stops the boot here, after the logins read")

// keyProofStops is loginTokens whose key proof (proveAppKeys) refuses with errKeyProofStops.
type keyProofStops struct{ loginTokens }

func (keyProofStops) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	return nil, errKeyProofStops
}

// openWorkflowOnLogins opens a Dispatch project's workflow, its github_apps block apps, on Apps
// whose logins are tokens and whose key proof stops the boot (keyProofStops), with no store, and
// returns openWorkflow's refusal: the logins read's, or errKeyProofStops for a boot past it.
func openWorkflowOnLogins(t *testing.T, apps config.GitHubApps, tokens loginTokens) error {
	t.Helper()
	return openWorkflowLoggedOnLogins(t, apps, tokens, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// openWorkflowLoggedOnLogins is openWorkflowOnLogins with the boot logging to log.
func openWorkflowLoggedOnLogins(t *testing.T, apps config.GitHubApps, tokens loginTokens, log *slog.Logger) error {
	t.Helper()
	dispatchServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !servedBootCall(t, w, r, "demo") {
			t.Errorf("Dispatch request = %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(dispatchServer.Close)
	cfg := config.Config{
		Project: "demo", DispatchURL: dispatchServer.URL,
		Projects:   map[string]config.Project{"demo": {}},
		GitHubApps: apps,
	}
	_, err := openWorkflow(context.Background(), cfg, nil, "project-id", dispatch.BearerTransport("dispatch-token", nil), nil, newRepositories(cfg.Project, cfg.RepositoryRenames), appauth.NewInstalled(), log, keyProofStops{tokens}, repositoriesGitHub(t), nil, "", time.Now, nil, nil, ownActs{})
	return err
}

// The engine reads every push and review against the review App's login (workflow's
// byReviewApp): a review by it decides a round only when its Legion footer names the reviewer's
// session and the pull request's current head, the daemon reads its whole body and never asks
// GitHub for its author's write access (reviewBody, reviewerCanWrite), and a push by it is recorded
// as the review App's (record.ClassifiedPush.ByReviewApp, which nothing outside internal/record and
// classify's tests reads). Two Apps keep a review from coming from the account that wrote the
// change, so where the file leaves github_apps.one_app_for_both_roles unset, boot refuses a
// configuration whose two roles resolve to one App, and a review App with no login, before
// anything else opens. A boot that took either would end at the key proof instead
// (errKeyProofStops), which fails the row.
func TestOpenWorkflowRefusesAReviewLoginItCannotTellFromTheImplementers(t *testing.T) {
	t.Parallel()
	for name, tokens := range map[string]loginTokens{
		"one App for both roles": {appauth.Implement: "legion-bot[bot]", appauth.Review: "legion-bot[bot]"},
		"no review login":        {appauth.Implement: "legion-implementer[bot]"},
	} {
		t.Run(name, func(t *testing.T) {
			err := openWorkflowOnLogins(t, config.GitHubApps{}, tokens)
			if err == nil || !strings.Contains(err.Error(), "the workflow needs two different Apps") {
				t.Fatalf("openWorkflow = %v, want the two-Apps refusal", err)
			}
		})
	}
}

// github_apps.one_app_for_both_roles runs one App in both roles, so the boot reads that App's login
// alone, as the implement App's, and the engine tells the reviewer's reviews by it: the review
// role names that App too, and a read of it as the review App would read the one App again. With
// the setting off the boot reads two Apps' logins and refuses one login for both, as it always
// has. A row past the logins read ends at the key proof, the next step (openWorkflow), where the
// test stops it (errKeyProofStops), and by then the boot has said in one line which Apps the
// project's roles work as: the project, the setting, each role's App id and the reviewer's login.
// An App that names no login is refused, since an empty login is no one's. The whole boot of each
// file shape, through the key proof and a mint of the review role's lease, is
// bootAndMintTheReviewSet's.
func TestOpenWorkflowTakesOneAppForBothRolesUnderTheSetting(t *testing.T) {
	t.Parallel()
	twoApps := config.GitHubApps{Implement: config.GitHubApp{AppID: "1"}, Review: config.GitHubApp{AppID: "2"}}
	oneApp := config.GitHubApps{Implement: config.GitHubApp{AppID: "1"}, Review: config.GitHubApp{AppID: "1"}, OneAppForBothRoles: true}
	for name, tc := range map[string]struct {
		apps   config.GitHubApps
		tokens loginTokens
		// refusal is the logins read's words; "" is a boot past the logins read, whose boot line
		// holds fields.
		refusal string
		fields  map[string]any
	}{
		"the setting off, two Apps": {apps: twoApps, tokens: loginTokens{appauth.Implement: "legion-implementer[bot]", appauth.Review: "legion-reviewer[bot]"},
			fields: map[string]any{"project": "demo", "one_app_for_both_roles": false, "implement_app_id": "1", "review_app_id": "2", "review_login": "legion-reviewer[bot]"}},
		"the setting off, one login for both roles": {apps: twoApps, tokens: loginTokens{appauth.Implement: "legion-bot[bot]", appauth.Review: "legion-bot[bot]"},
			refusal: "the workflow needs two different Apps"},
		"the setting on, the one App's login": {apps: oneApp, tokens: loginTokens{appauth.Implement: "legion-bot[bot]"},
			fields: map[string]any{"project": "demo", "one_app_for_both_roles": true, "implement_app_id": "1", "review_app_id": "1", "review_login": "legion-bot[bot]"}},
		"the setting on, an App that names no login": {apps: oneApp, tokens: loginTokens{},
			refusal: `the implement App names no bot login: github_apps.one_app_for_both_roles runs it in both roles`},
	} {
		t.Run(name, func(t *testing.T) {
			var logged strings.Builder
			err := openWorkflowLoggedOnLogins(t, tc.apps, tc.tokens, slog.New(slog.NewJSONHandler(&logged, nil)))
			switch {
			case tc.refusal == "" && !errors.Is(err, errKeyProofStops):
				t.Fatalf("openWorkflow = %v, want the boot past the logins read, ended at the key proof: %v", err, errKeyProofStops)
			case tc.refusal != "" && (err == nil || errors.Is(err, errKeyProofStops) || !strings.Contains(err.Error(), tc.refusal)):
				t.Fatalf("openWorkflow = %v, want the logins read's refusal %q", err, tc.refusal)
			case tc.apps.OneAppForBothRoles && strings.Contains(err.Error(), "the workflow needs two different Apps"):
				t.Fatalf("openWorkflow = %v, which says the workflow needs two different Apps under the setting that runs one", err)
			}
			if tc.refusal != "" {
				return
			}
			record := bootLine(t, logged.String())
			for field, want := range tc.fields {
				if record[field] != want {
					t.Errorf("the boot line's %s = %v, want %v (the line: %v)", field, record[field], want, record)
				}
			}
		})
	}
	t.Run("a whole boot of each file and a mint of the review role's lease", bootAndMintTheReviewSet)
}

// bootLine is the fields of the `legion daemon: github apps` record in logged, which a slog JSON
// handler wrote, or nil where the boot logged none.
func bootLine(t *testing.T, logged string) map[string]any {
	t.Helper()
	for line := range strings.Lines(logged) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("a log line is no JSON record: %q: %v", line, err)
		}
		if record["msg"] == "legion daemon: github apps" {
			return record
		}
	}
	return nil
}

// The boot reads the review App's bot login, the login the engine reads every push and review
// against, under the App's own JWT, with no owner to mint for: the review App's own, or, under
// github_apps.one_app_for_both_roles, the one App's, read once as the implement App's and never
// again as the review App's.
func TestAppLoginsAtBootReturnsTheReviewAppLogin(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		oneAppForBothRoles bool
		want               string
		reads              map[appauth.AppRole]int
	}{
		"two Apps":               {false, "legion-review[bot]", map[appauth.AppRole]int{appauth.Implement: 1, appauth.Review: 1}},
		"one App for both roles": {true, "legion-implement[bot]", map[appauth.AppRole]int{appauth.Implement: 1}},
	} {
		t.Run(name, func(t *testing.T) {
			reads := readLogins{}
			login, err := appLoginsAtBoot(context.Background(), reads, tc.oneAppForBothRoles, newStartWaits(productionAppCalls()), slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				t.Fatalf("appLoginsAtBoot: %v", err)
			}
			if login != tc.want {
				t.Fatalf("appLoginsAtBoot = %q, want the review App's login %q", login, tc.want)
			}
			if !maps.Equal(reads, tc.reads) {
				t.Errorf("the logins read read the Apps %v times, want %v", reads, tc.reads)
			}
		})
	}
}

// readLogins answers each App's login with the bot login named for its role and counts each App's
// reads.
type readLogins map[appauth.AppRole]int

func (r readLogins) AppLogin(_ context.Context, role appauth.AppRole) (string, error) {
	r[role]++
	return "legion-" + string(role) + "[bot]", nil
}

// countedLogins answers each App's login with the bot login named for it and counts each App's
// reads; the review App's first read fails as GitHub's own trouble, as a viewer read GitHub
// answered 502 does.
type countedLogins map[appauth.AppRole]int

func (c countedLogins) AppLogin(_ context.Context, role appauth.AppRole) (string, error) {
	c[role]++
	if role == appauth.Review && c[role] == 1 {
		return "", &appauth.TransientError{Err: errors.New("read the review App's bot login (GraphQL viewer) failed (502)")}
	}
	return "legion-" + string(role) + "[bot]", nil
}

// An attempt of the logins read after one that failed on the review App reads the review App
// alone, as the key proof skips an App it proved: the implement App's login was read, and in
// token mode each read of an App runs its token_command, whose grant may wait on a person's
// approval.
func TestTheLoginsReadReadsNoAppAgainOnceItReadItsLogin(t *testing.T) {
	t.Parallel()
	reads := countedLogins{}
	login, err := appLoginsAtBoot(context.Background(), reads, false, newStartWaits(*quickAppMints()), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if want := "legion-" + string(appauth.Review) + "[bot]"; err != nil || login != want {
		t.Fatalf("appLoginsAtBoot = %q, %v; want %q, the review App's login, after one transient failure", login, err, want)
	}
	if reads[appauth.Implement] != 1 || reads[appauth.Review] != 2 {
		t.Errorf("the logins read read the implement App %d times and the review App %d times, want 1 and 2: an attempt read an App whose login an attempt before it had read", reads[appauth.Implement], reads[appauth.Review])
	}
}

// Each wait the start decides for GitHub's rate limit on an App call (startWaits.wait), one row for
// each App call's row of the plan's table "One rate-limit refusal of a start's call", on the
// production policy and a clock of the test's own, so no row waits: GitHub's time with at most the
// maximum, or, where GitHub names none, a minute doubling for each further such refusal of that
// call, ending at the start's end, after which the call ends the start; and the total waited, the
// sum of the waits, each cut at that end. The start's calls run one after the other
// (openWorkflow), so no two waits of a start overlap.
func TestStartWaitsDecidesEachWait(t *testing.T) {
	t.Parallel()
	if want := (rateLimitPolicy{Max: time.Hour, Bound: 70 * time.Minute, NoTime: time.Minute}); productionAppCalls().rateLimits != want {
		t.Fatalf("the start's rate-limit policy = %+v, want R4's %+v", productionAppCalls().rateLimits, want)
	}
	start := time.Date(2026, 11, 20, 4, 0, 0, 0, time.UTC)
	retryAfter := func(seconds string) *githubrest.Answer {
		return &githubrest.Answer{Status: http.StatusTooManyRequests, RateLimited: true, Limit: githubrest.LimitHeaders{RetryAfter: seconds}}
	}
	spent := func(reset time.Duration) *githubrest.Answer {
		return &githubrest.Answer{Status: http.StatusForbidden, RateLimited: true,
			Limit: githubrest.LimitHeaders{Remaining: "0", Reset: strconv.FormatInt(start.Add(reset).Unix(), 10)}}
	}
	noHeader := &githubrest.Answer{Status: http.StatusTooManyRequests, RateLimited: true}
	bodyAlone := &githubrest.Answer{Status: http.StatusForbidden, Body: `{"message":"API rate limit exceeded for installation ID 7."}`,
		Limit: githubrest.LimitHeaders{Remaining: "14671"}}
	const proof, logins = "GitHub App key proof", "GitHub App logins read"
	// step is one refusal of an App call.
	type step struct {
		at     time.Duration
		call   string
		answer *githubrest.Answer
		until  time.Duration
		waited time.Duration
		ended  bool
	}
	for _, row := range []struct {
		name  string
		steps []step
	}{
		{name: "an App call's Retry-After at most the maximum", steps: []step{
			{call: proof, answer: retryAfter("30"), until: 30 * time.Second, waited: 30 * time.Second},
		}},
		{name: "an App call's Retry-After above the maximum", steps: []step{
			{call: proof, answer: retryAfter("7200"), until: time.Hour, waited: time.Hour},
		}},
		{name: "an App call's spent limit with its reset ahead", steps: []step{
			{call: proof, answer: spent(20 * time.Minute), until: 20 * time.Minute, waited: 20 * time.Minute},
		}},
		{name: "an App call that names no time, the n-th such refusal of the call", steps: []step{
			{call: proof, answer: noHeader, until: time.Minute, waited: time.Minute},
			{at: time.Minute, call: proof, answer: spent(-time.Minute), until: 3 * time.Minute, waited: 3 * time.Minute},
			{at: 3 * time.Minute, call: proof, answer: bodyAlone, until: 7 * time.Minute, waited: 7 * time.Minute},
		}},
		{name: "the first refusal that names no time of another call", steps: []step{
			{call: logins, answer: noHeader, until: time.Minute, waited: time.Minute},
			{at: time.Minute, call: logins, answer: noHeader, until: 3 * time.Minute, waited: 3 * time.Minute},
			{at: 3 * time.Minute, call: proof, answer: noHeader, until: 4 * time.Minute, waited: 4 * time.Minute},
		}},
		{name: "an App call whose wait passes the end", steps: []step{
			{call: proof, answer: retryAfter("1800"), until: 30 * time.Minute, waited: 30 * time.Minute},
			{at: 50 * time.Minute, call: proof, answer: retryAfter("3600"), until: 70 * time.Minute, waited: 50 * time.Minute},
		}},
		{name: "an App call at the end", steps: []step{
			{call: logins, answer: retryAfter("30"), until: 30 * time.Second, waited: 30 * time.Second},
			{at: 70 * time.Minute, call: proof, answer: retryAfter("30"), waited: 30 * time.Second, ended: true},
		}},
		{name: "an App call past the end", steps: []step{
			{call: logins, answer: retryAfter("30"), until: 30 * time.Second, waited: 30 * time.Second},
			{at: 75 * time.Minute, call: proof, answer: noHeader, waited: 30 * time.Second, ended: true},
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &setClock{now: start}
			calls := productionAppCalls()
			calls.clock = clock
			waits := newStartWaits(calls)
			for index, step := range row.steps {
				clock.now = start.Add(step.at)
				until, waited, ended := waits.wait(step.call, step.answer)
				if ended != step.ended || waited != step.waited || !step.ended && !until.Equal(start.Add(step.until)) {
					t.Fatalf("step %d: until %s, waited %s, ended %v; want until %s, waited %s, ended %v",
						index+1, until.Sub(start), waited, ended, step.until, step.waited, step.ended)
				}
			}
		})
	}
}

// setClock is a clock a test sets by hand (now), for a start's waits read with no sleep between
// them; its Sleep is never reached.
type setClock struct{ now time.Time }

func (c *setClock) Now() time.Time { return c.now }

func (c *setClock) Sleep(context.Context, time.Duration) error {
	panic("setClock: nothing sleeps on a clock set by hand")
}

// The project's `review_on_github` reaches its merge-queue reader through the supervisor: the
// outbox reads it from the supervisor's Deps (commentReviews), which openSupervision builds from
// the project's config (daemon_supervision.go). Under `comment` the merge-queue removal delivers
// comment-mode round rules (reviewround.Contract) to the reviewer, and under `approve` the
// approve-mode rules. Under no supervisor, which is a daemon that supervises nothing, the
// default is false (approve).
func TestTheProjectsReviewOnGitHubReachesTheMergeQueueRemoval(t *testing.T) {
	t.Parallel()
	// Control: the two settings produce different output, so the test below can tell them apart.
	const launched = "1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b"
	if reviewround.Contract(launched, true) == reviewround.Contract(launched, false) {
		t.Fatal("the round rules are the same under comment and approve, so this test cannot tell them apart")
	}
	if supervise.MergingTask("task", "LEGION-1", true) == supervise.MergingTask("task", "LEGION-1", false) {
		t.Fatal("the merging tasks are the same under comment and approve, so this test cannot tell them apart")
	}
	for _, comment := range []bool{false, true} {
		t.Run(fmt.Sprintf("comment=%t", comment), func(t *testing.T) {
			t.Parallel()
			// Build the supervisor's deps as daemon_supervision.go does: the config's
			// CommentReviews reaches the deps, and the outbox reads it.
			project := config.Project{CommentReviews: comment}
			sup := newSupervisor(context.Background(), nil, "legion", "LEGION", t.TempDir(), quietLogger())
			sup.deps = supervise.Deps{CommentReviews: project.CommentReviews}
			runner := &outbox{supervisor: sup}
			if got := runner.commentReviews(); got != comment {
				t.Errorf("outbox.commentReviews() = %t from config CommentReviews %t, want %t", got, comment, comment)
			}
		})
	}
	// An outbox whose supervisor is nil, a daemon that supervises nothing, returns
	// false. This case catches a commentReviews that defaults to true or reads from
	// another field.
	t.Run("no supervisor", func(t *testing.T) {
		t.Parallel()
		if (&outbox{}).commentReviews() {
			t.Error("outbox with no supervisor returned true, want false")
		}
	})
}
