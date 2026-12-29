package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghbranch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/repocache"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

type installations struct {
	mu      sync.Mutex
	missing map[string]bool
	fail    error
	failing map[string]error
	asked   []string
	kinds   []string
	delay   time.Duration
}

func (i *installations) InstalledOn(ctx context.Context, role appauth.AppRole, repo ghrepo.Repository) (bool, error) {
	if i.delay > 0 {
		select {
		case <-time.After(i.delay):
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	key := string(role) + " " + repo.String()
	i.asked = append(i.asked, key)
	i.kinds = append(i.kinds, githubrate.CallerOf(ctx))
	if i.fail != nil {
		return false, i.fail
	}
	if err := i.failing[key]; err != nil {
		return false, err
	}
	return !i.missing[key], nil
}

func (i *installations) InstalledUnder(ctx context.Context, role appauth.AppRole, repo ghrepo.Repository) (bool, error) {
	return i.InstalledOn(ctx, role, repo)
}

func (i *installations) setFailing(err error, keys ...string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.failing == nil {
		i.failing = map[string]error{}
	}
	for _, key := range keys {
		i.failing[key] = err
	}
}

func (i *installations) reads(key string) int {
	i.mu.Lock()
	defer i.mu.Unlock()
	count := 0
	for _, asked := range i.asked {
		if asked == key {
			count++
		}
	}
	return count
}

func (i *installations) setMissing(missing bool, keys ...string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.missing == nil {
		i.missing = map[string]bool{}
	}
	for _, key := range keys {
		i.missing[key] = missing
	}
}

func (i *installations) asks() []string {
	i.mu.Lock()
	defer i.mu.Unlock()
	asked := slices.Clone(i.asked)
	slices.Sort(asked)
	return asked
}

type repositoryDispatch struct {
	outboxDispatch
	mu             sync.Mutex
	listed         []dispatch.IssueSummary
	listings       int
	listFailures   int
	issues         map[string]dispatch.Issue
	failing        map[string]error
	rowAsked       []string
	webhookMissing map[string]bool
	webhookAsked   []string
	hold           chan struct{}
	heldListings   int
	events         shelvedEvents
}

func (d *repositoryDispatch) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return d.events.readOr(ctx, key, id, d.outboxDispatch.IssueEvent)
}

func (d *repositoryDispatch) WebhookAppInstalled(_ context.Context, repo string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.webhookAsked = append(d.webhookAsked, repo)
	return !d.webhookMissing[strings.ToLower(repo)], nil
}
func (d *repositoryDispatch) ArtifactChanges(context.Context, string, int, int) (dispatch.ArtifactChanges, error) {
	return dispatch.ArtifactChanges{}, nil
}
func (d *repositoryDispatch) ApprovedVersionBefore(context.Context, string, int) (int, []dispatch.Review, error) {
	return 0, nil, nil
}

func (d *repositoryDispatch) webhookChecks() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	asked := slices.Clone(d.webhookAsked)
	slices.Sort(asked)
	return asked
}

func (d *repositoryDispatch) ListIssues(ctx context.Context, _ string, _ []string) ([]dispatch.IssueSummary, error) {
	d.mu.Lock()
	d.listings++
	if d.listFailures > 0 {
		d.listFailures--
		d.mu.Unlock()
		return nil, &dispatch.TransientError{Err: errors.New("Dispatch answered 502 to the listing")}
	}
	listed := append([]dispatch.IssueSummary{}, d.listed...)
	hold := d.hold
	if hold != nil {
		d.hold = nil
		d.heldListings++
	}
	d.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return listed, nil
}

func (d *repositoryDispatch) holdListing() (release func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	hold := make(chan struct{})
	d.hold = hold
	var once sync.Once
	return func() { once.Do(func() { close(hold) }) }
}

func (d *repositoryDispatch) heldListingCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.heldListings
}

func (d *repositoryDispatch) listingCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.listings
}

func (d *repositoryDispatch) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	d.mu.Lock()
	d.rowAsked = append(d.rowAsked, key)
	issue, named := d.issues[key]
	failure := d.failing[key]
	d.mu.Unlock()
	if failure != nil {
		return dispatch.Issue{}, failure
	}
	if named {
		return issue, nil
	}
	return d.outboxDispatch.IssueRow(ctx, key)
}

func (d *repositoryDispatch) rowReads(key string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	count := 0
	for _, asked := range d.rowAsked {
		if asked == key {
			count++
		}
	}
	return count
}

func TestEachInstallationReadIsBoundedOnItsOwn(t *testing.T) {
	t.Parallel()
	var repos []ghrepo.Repository
	named := map[string]string{}
	for i := range 10 {
		repo := fmt.Sprintf("acme/repo-%d", i)
		repos, named[repo] = append(repos, ghrepo.MustParse(repo)), repo+"@main"
	}
	github := newNamedGitHub(t, named)
	prepare := func(repos []ghrepo.Repository, attempt time.Duration) *workflowRuntime {
		reads := productionRepositoryReads()
		reads.attempt = attempt
		w := &workflowRuntime{dispatch: &repositoryDispatch{}, installs: &installations{delay: 150 * time.Millisecond},
			repositories: newRepositories("LEGION", ghrepo.Renames{}), log: quietLogger(), readBounds: &reads,
			defaultBranches: newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now)}
		eachRepository(repos, func(repo ghrepo.Repository) {
			_, _ = w.prepareLive(context.Background(), repo, w.onceRecordedBranches(context.Background()))
		})
		return w
	}

	w := prepare(repos, 400*time.Millisecond)
	for _, repo := range repos {
		if _, recorded := w.repositories.lookup(repo.String()); !recorded {
			t.Fatalf("%s is not recorded on after 20 slow reads (entry %+v), want every one answered", repo, w.repositories.entryOf(repo.String()))
		}
	}

	w = prepare(repos[:1], 50*time.Millisecond)
	entry := w.repositories.entryOf(repos[0].String())
	if _, recorded := w.repositories.lookup(repos[0].String()); recorded || entry.answered() || !strings.Contains(entry.readError, context.DeadlineExceeded.Error()) {
		t.Fatalf("%s after a read longer than its attempt bound = %+v, want it unanswered for now, its read error the read's deadline", repos[0], entry)
	}
}

func TestADefaultBranchReadGitHubNeverAnswersHoldsUpNoJobOfTheRefresher(t *testing.T) {
	t.Parallel()
	silent := githubtest.Server(t, githubtest.Spec{Handle: func(rw http.ResponseWriter, r *http.Request) {
		repo := strings.ToLower(strings.TrimPrefix(r.URL.Path, "/repos/"))
		if repo == "zeta/tools" {
			<-r.Context().Done()
			return
		}
		_, _ = rw.Write([]byte(`{"full_name":"` + repo + `","default_branch":"main"}`))
	}})
	w, _, _, _ := repositoryRigWith(t, &installations{}, withReads(func(reads *repositoryReadBounds) { reads.attempt = 300 * time.Millisecond }), func(w *workflowRuntime) {
		w.defaultBranches = newDefaultBranches(roleTokens{}, w.repositories, silent, defaultBranchTTL, time.Now)
	})
	if entry := w.repositories.entryOf("zeta/tools"); !strings.Contains(entry.readError, "the name and default branch of zeta/tools could not be read") ||
		!strings.Contains(entry.readError, context.DeadlineExceeded.Error()) {
		t.Fatalf("zeta/tools' entry = %+v, want the bounded read's deadline as its read error", entry)
	}
	if !recordsOn(w, "acme/widgets") {
		t.Fatalf("acme/widgets is not recorded on (entry %+v), want it prepared beside zeta/tools' unanswered read", w.repositories.entryOf("acme/widgets"))
	}
	closed := anchorOn(anchorTools, "zeta/tools")
	closed.Phase, closed.Status, closed.DispatchStatus = phase.Done, "done", "done"
	putOutboxIssue(t, w.pool, w.records, closed)
	testwait.Eventually(t, "the refresher's sixth job taking zeta/tools out of the cache set at its tree's close", func() bool {
		return slices.Equal(repositoryNames(w.cacheRepositories()), []string{"acme/widgets"})
	})
}

func TestAnAdmissionsReadOfANameGitHubNeverAnswersIsBounded(t *testing.T) {
	t.Parallel()
	silent := githubtest.Server(t, githubtest.Spec{Handle: func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }})
	reads := productionRepositoryReads()
	reads.attempt = 300 * time.Millisecond
	w := &workflowRuntime{dispatch: &repositoryDispatch{}, installs: &installations{}, repositories: newRepositories("LEGION", ghrepo.Renames{}), log: quietLogger(),
		readBounds: &reads, defaultBranches: newDefaultBranches(roleTokens{}, nil, silent, defaultBranchTTL, time.Now)}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	started := time.Now()
	if _, err := w.prepareUnrecorded(ctx, intake.DispatchIssue{Key: "LEGION-2", Seq: 1, Status: "todo", HandedOver: true, ResolvedRepo: "zeta/tools"}, false); err != nil {
		t.Fatalf("prepare a todo issue on zeta/tools = %v, want it prepared to be applied and acknowledged", err)
	}
	if took := time.Since(started); took > 10*time.Second {
		t.Fatalf("the preparation took %s, want it bounded by its read attempt bound", took)
	}
	if waiting := strings.Join(w.unreadReasons(), "\n"); !strings.Contains(waiting, "the name and default branch of zeta/tools could not be read") ||
		!strings.Contains(waiting, context.DeadlineExceeded.Error()) {
		t.Fatalf("the daemon waits on %q, want zeta/tools unread for the bounded read's deadline", waiting)
	}
	if entry := w.repositories.entryOf("zeta/tools"); !entry.answered() || !strings.Contains(entry.readError, "the name and default branch of zeta/tools could not be read") {
		t.Fatalf("zeta/tools' entry = %+v, want both Apps answered and the bounded read's failure as its read error", entry)
	}
}

func TestTheBootsPreparationRecordsOnTheRepositoriesWhoseInstallationReadsAnswer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	github := newNamedGitHub(t, map[string]string{"acme/widgets": "acme/widgets@main", "acme/gadgets": "acme/gadgets@main"})
	pool := isolatedOutboxPool(t)
	records := projectRecords{Store: record.NewStore(), project: "LEGION"}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, issue := range []record.Issue{doneOn("LEGION-1", "LEGION", "acme/widgets", "main"), doneOn("LEGION-2", "LEGION", "acme/gadgets", "main")} {
			if _, err := seedIssueAt(ctx, tx, records, issue, phase.Done); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, failure := range []error{&appauth.TransientError{Err: errors.New("GitHub answered 502")}, errors.New("read whether the implement App is installed on acme/gadgets failed (403)")} {
		installs := &installations{}
		installs.setFailing(failure, "implement acme/gadgets")
		var logged bytes.Buffer
		w := &workflowRuntime{pool: pool, records: records, dispatch: &repositoryDispatch{},
			dispatchProject: "LEGION", installs: installs, repositories: newRepositories("LEGION", ghrepo.Renames{}), log: slog.New(slog.NewTextHandler(&logged, nil)),
			defaultBranches: newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now)}
		w.prepareAtStart(ctx)
		if _, recorded := w.repositories.lookup("acme/widgets"); !recorded {
			t.Fatalf("acme/widgets is not recorded on, want it answered beside acme/gadgets' failed read (%v)", failure)
		}
		if _, recorded := w.repositories.lookup("acme/gadgets"); recorded {
			t.Fatalf("acme/gadgets is recorded on while its implement App's read fails (%v)", failure)
		}
		want := "the implement App's installation on acme/gadgets could not be read: " + failure.Error()
		view := w.repositories.view(liveOf(t, "acme/gadgets"), nil)
		if len(view.Live) != 1 || view.Live[0].ReadError != want || view.Live[0].Apps != nil {
			t.Fatalf("state's entry for acme/gadgets = %#v, want no Apps and the read error %q", view.Live, want)
		}
		if !strings.Contains(logged.String(), "level=WARN") || strings.Contains(logged.String(), "level=ERROR") {
			t.Fatalf("log = %s, want one warning and no error while acme/widgets is worked", logged.String())
		}
		var warned []string
		for line := range strings.SplitSeq(logged.String(), "\n") {
			if strings.Contains(line, "level=WARN") && strings.Contains(line, "leaves it unworkable for now") {
				warned = append(warned, line)
			}
		}
		if len(warned) != 1 || !strings.Contains(warned[0], "repo=acme/gadgets") || !strings.Contains(warned[0], "while a live record names it") ||
			!strings.Contains(warned[0], "live=false") || strings.Contains(warned[0], "retryIn=") {
			t.Fatalf("WARN lines for acme/gadgets = %q, want one saying no live record names it, with no retry", warned)
		}
	}
}

type webhookDispatch struct {
	url string

	mu        sync.Mutex
	route     bool
	installed map[string]bool
	failing   map[string]string
	asked     map[string]int
}

func newWebhookDispatch(t *testing.T, route bool, installed map[string]bool) *webhookDispatch {
	t.Helper()
	d := &webhookDispatch{route: route, installed: installed, failing: map[string]string{}, asked: map[string]int{}}
	if d.installed == nil {
		d.installed = map[string]bool{}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		repo, check := strings.CutPrefix(r.URL.Path, "/api/v1/github/app-installation/")
		switch {
		case r.Method == http.MethodGet && check:
			d.mu.Lock()
			defer d.mu.Unlock()
			d.asked[repo]++
			if !d.route {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if body, failing := d.failing[repo]; failing {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(body))
				return
			}
			_, _ = fmt.Fprintf(w, `{"installed":%t}`, d.installed[repo])
		default:
			t.Errorf("Dispatch request = %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected", http.StatusTeapot)
		}
	}))
	t.Cleanup(server.Close)
	d.url = server.URL
	return d
}

func (d *webhookDispatch) serve(w *workflowRuntime) {
	w.dispatch = dispatch.New(d.url, api.DaemonAPIVersion(), dispatch.BearerTransport("dispatch-test-token", nil))
}

func (d *webhookDispatch) install(repo string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.installed[repo] = true
}

func (d *webhookDispatch) fail(repo, body string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.failing[repo] = body
}

func (d *webhookDispatch) answer(repo string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.failing, repo)
}

func (d *webhookDispatch) checks(repo string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.asked[repo]
}

func liveView(w *workflowRuntime) api.RepositoriesView {
	return w.repositories.view(w.repositories.liveNames(), nil)
}

func liveOf(t *testing.T, repos ...string) map[string]ghrepo.Repository {
	t.Helper()
	issues := make([]record.Issue, 0, len(repos))
	for index, repo := range repos {
		issues = append(issues, record.Issue{Key: fmt.Sprintf("LEGION-%d", index+1), GitHubRepo: repo})
	}
	live, err := repositoriesOf(issues)
	if err != nil {
		t.Fatal(err)
	}
	return live
}

func liveEntry(w *workflowRuntime, repo string) (api.LiveRepositoryView, bool) {
	for _, entry := range liveView(w).Live {
		if strings.EqualFold(entry.Repo, repo) {
			return entry, true
		}
	}
	return api.LiveRepositoryView{}, false
}

func webhookGap(w *workflowRuntime, repo string) string {
	for _, gap := range liveView(w).WithoutWebhookApp {
		if strings.EqualFold(gap.Repo, repo) {
			return gap.Reason
		}
	}
	return ""
}

func notInstalledWebhookApp(repo string) string {
	return "Dispatch's GitHub App is not installed on " + repo + ": GitHub sends Legion none of its events, nothing redelivers them, and no periodic pass makes up for them, so its issues stand still until the App is installed"
}

func TestARepositoryWithoutTheWebhookAppIsWorkedAndNamed(t *testing.T) {
	t.Parallel()
	standIn := newWebhookDispatch(t, true, map[string]bool{"acme/widgets": false, "zeta/tools": false})
	w, _, _, _ := repositoryRigWith(t, &installations{missing: map[string]bool{"review zeta/tools": true}}, quickInstallReads, standIn.serve)
	if !recordsOn(w, "acme/widgets") || recordsOn(w, "zeta/tools") {
		t.Fatalf("recorded on acme/widgets %v, zeta/tools %v; want acme/widgets alone", recordsOn(w, "acme/widgets"), recordsOn(w, "zeta/tools"))
	}
	if gap := webhookGap(w, "acme/widgets"); gap != notInstalledWebhookApp("acme/widgets") {
		t.Fatalf("state's webhook App gap for acme/widgets = %q, want it named without Dispatch's GitHub App", gap)
	}
	if entry, _ := liveEntry(w, "zeta/tools"); entry.NotInstalled() != "the review App is not installed on zeta/tools" {
		t.Fatalf("state's entry for zeta/tools = %+v, want the review App it lacks named", entry)
	}

	standIn.install("acme/widgets")
	testwait.Eventually(t, "acme/widgets named without Dispatch's GitHub App no longer", func() bool {
		return webhookGap(w, "acme/widgets") == ""
	})
	if asked := standIn.checks("zeta/tools"); asked != 0 {
		t.Fatalf("Dispatch was asked %d times of its webhook App on zeta/tools, want never: the review App is not installed there", asked)
	}
}

func TestAFailedWebhookAppCheckIsNamedAndCheckedAgainWhileTheRepositoryIsWorked(t *testing.T) {
	t.Parallel()
	standIn := newWebhookDispatch(t, true, map[string]bool{"zeta/tools": true, "acme/widgets": true})
	message := "read the GitHub App's installation on acme/widgets: GET https://api.github.com/repos/acme/widgets/installation: status 500: Server Error"
	standIn.fail("acme/widgets", `{"code":"GITHUB_UNREADABLE","error":"`+message+`"}`)
	w, _, _, _ := repositoryRigWith(t, &installations{}, quickInstallReads, standIn.serve)
	if !recordsOn(w, "acme/widgets") || !recordsOn(w, "zeta/tools") {
		t.Fatalf("recorded on acme/widgets %v, zeta/tools %v; want both", recordsOn(w, "acme/widgets"), recordsOn(w, "zeta/tools"))
	}
	want := "the webhook App check failed: GITHUB_UNREADABLE: " + message
	if gap := webhookGap(w, "acme/widgets"); gap != want {
		t.Fatalf("state's webhook App gap for acme/widgets = %q, want %q", gap, want)
	}
	testwait.Eventually(t, "acme/widgets' webhook App checked again while the check fails", func() bool { return standIn.checks("acme/widgets") >= 3 })
	if !recordsOn(w, "acme/widgets") {
		t.Fatal("acme/widgets is no longer recorded on while its webhook App check fails, want it worked throughout")
	}
	standIn.answer("acme/widgets")
	testwait.Eventually(t, "acme/widgets named with no gap once Dispatch answers", func() bool {
		return webhookGap(w, "acme/widgets") == ""
	})
}

func TestAnOlderDispatchWithoutTheWebhookAppRouteIsNamed(t *testing.T) {
	t.Parallel()
	standIn := newWebhookDispatch(t, false, nil)
	w, _, _, _ := repositoryRigWith(t, &installations{}, standIn.serve)
	if !recordsOn(w, "acme/widgets") || !recordsOn(w, "zeta/tools") {
		t.Fatalf("recorded on acme/widgets %v, zeta/tools %v; want both", recordsOn(w, "acme/widgets"), recordsOn(w, "zeta/tools"))
	}
	for _, repo := range []string{"acme/widgets", "zeta/tools"} {
		if gap := webhookGap(w, repo); gap != "this Dispatch does not answer the webhook App check" {
			t.Fatalf("state's webhook App gap for %s = %q, want it named for the check this Dispatch does not answer", repo, gap)
		}
	}
}

func withoutWebhookAppFor(w *workflowRuntime) {
	w.dispatch.(*repositoryDispatch).webhookMissing = map[string]bool{strangerRepo: true}
}

func TestARepositoryOnlyARecordNamesWithoutTheWebhookAppIsWorkedAndNamed(t *testing.T) {
	t.Parallel()
	const key = "LEGION-951"
	w, client, _, _ := preparationRig(t, &installations{}, quickInstallReads, withoutWebhookAppFor)
	deliver(t, w, client, issue(key, strangerRepo, "todo", true, "", 1))
	if got := recordedIssue(t, w, key); got == nil || got.Repo != strangerNamed {
		t.Fatalf("%s = %+v, want it recorded on %s whatever Dispatch's GitHub App", key, got, strangerNamed)
	}
	entry, listed := liveEntry(w, strangerNamed)
	if gap := webhookGap(w, strangerNamed); !listed || gap != notInstalledWebhookApp(strangerNamed) || entry.Apps == nil || !entry.Apps.Implement || !entry.Apps.Review {
		t.Fatalf("state's entry for %s = %+v (listed %v), webhook App gap %q, want both Apps installed and Dispatch's GitHub App named missing", strangerNamed, entry, listed, gap)
	}

	client.mu.Lock()
	client.webhookMissing = nil
	client.mu.Unlock()
	testwait.Eventually(t, "the state naming "+strangerNamed+" with no gap once Dispatch's GitHub App is installed on it", func() bool {
		_, listed := liveEntry(w, strangerNamed)
		return listed && webhookGap(w, strangerNamed) == ""
	})
}

func TestARepositoryALiveRecordNamesIsNamedWithoutTheWebhookAppAfterARestart(t *testing.T) {
	t.Parallel()
	w, _, installs, _ := preparationRig(t, &installations{}, withoutWebhookAppFor, func(w *workflowRuntime) {
		putOutboxIssue(t, w.pool, w.records, record.Issue{Key: "LEGION-952", Tree: "LEGION-952", Project: "LEGION", Title: "a tree on a repository no other record names",
			Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A", Repo: strangerNamed, DefaultBranch: "trunk", GitHubRepo: strangerNamed})
	})
	testwait.Eventually(t, "the state naming "+strangerNamed+" without Dispatch's GitHub App from the first job", func() bool {
		_, listed := liveEntry(w, strangerNamed)
		return listed && webhookGap(w, strangerNamed) == notInstalledWebhookApp(strangerNamed)
	})
	if reads := installs.reads("implement " + strangerNamed); reads != 1 {
		t.Fatalf("the restarted daemon made %d installation reads of %s, want the first job's one", reads, strangerNamed)
	}
}

type hangingWebhookDispatch struct{ repositoryDispatch }

func (d *hangingWebhookDispatch) WebhookAppInstalled(ctx context.Context, repo string) (bool, error) {
	d.mu.Lock()
	d.webhookAsked = append(d.webhookAsked, repo)
	d.mu.Unlock()
	<-ctx.Done()
	return false, ctx.Err()
}

func TestTheCheckOfTheRepositoriesTheLiveRecordsAddIsBoundedPerCheck(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client := &hangingWebhookDispatch{}
	reads := productionRepositoryReads()
	reads.attempt = 50 * time.Millisecond
	w := &workflowRuntime{pool: isolatedOutboxPool(t), records: projectRecords{Store: record.NewStore(), project: "LEGION"}, dispatch: client,
		dispatchProject: "LEGION", repositories: newRepositories("LEGION", ghrepo.Renames{}), log: quietLogger(), readBounds: &reads}
	w.repositories.keepWebhookAnswer(ghrepo.MustParse("acme/widgets"), "")
	recorded := []record.Issue{{Key: "LEGION-1", Repo: "acme/widgets"}}
	var want []string
	for i := range repositoryReads + 2 {
		repo := fmt.Sprintf("stranger/repo-%02d", i)
		recorded = append(recorded, record.Issue{Key: fmt.Sprintf("LEGION-%d", 10+i), Repo: repo})
		want = append(want, repo)
	}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, issue := range recorded {
			issue.Tree, issue.Project, issue.Title, issue.Phase, issue.Generation, issue.Status, issue.Rank = issue.Key, "LEGION", issue.Key, phase.Planning, 1, "in_progress", "A"
			issue.DefaultBranch, issue.GitHubRepo = "main", issue.Repo
			if _, err := seedIssueAt(ctx, tx, w.records, issue, phase.Planning); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.refreshLive(ctx); err != nil {
		t.Fatalf("refreshLive: %v", err)
	}
	for _, repo := range want {
		if got := w.repositories.entryOf(repo).webhookApp; got != "the webhook App check failed: "+context.DeadlineExceeded.Error() {
			t.Fatalf("%s's webhook App gap = %q, want the check's deadline", repo, got)
		}
	}
	if asked := client.webhookChecks(); !slices.Equal(asked, want) {
		t.Fatalf("Dispatch was asked of %v, want %v: acme/widgets was checked by a preparation already", asked, want)
	}
}

type namedGitHub struct{ url string }

func newNamedGitHub(t *testing.T, repos map[string]string) *namedGitHub {
	t.Helper()
	return &namedGitHub{url: githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/repos/")
		named, ok := repos[strings.ToLower(path)]
		if r.Method != http.MethodGet || !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			return
		}
		if renamed, moved := strings.CutPrefix(named, "301 "); moved {
			http.Redirect(w, r, "/repos/"+renamed, http.StatusMovedPermanently)
			return
		}
		name, branch, _ := strings.Cut(named, "@")
		_, _ = w.Write([]byte(`{"full_name":"` + name + `","default_branch":"` + branch + `"}`))
	}})}
}

func TestTheStatesViewCarriesTheRepositoryCaches(t *testing.T) {
	t.Parallel()
	repos := newRepositories("LEGION", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse("Acme/Widgets"), ghrepo.MustParse("zeta/tools"))
	fetched := time.Date(2026, 10, 16, 19, 20, 30, 0, time.UTC)
	retained := time.Date(2026, 10, 23, 9, 0, 0, 0, time.UTC)
	view := repos.view(liveOf(t, "Acme/Widgets", "zeta/tools"), []sandbox.CacheStatus{
		{Repo: ghrepo.MustParse("acme/legacy"), Sandbox: "legion-legion-cache-acme-legacy-0a1b2c3d", State: "failing",
			Reason: "container cache ImagePullBackOff: pull access denied (restarted 0 times)", RetainedUntil: retained},
		{Repo: ghrepo.MustParse("acme/widgets"), Sandbox: "legion-legion-cache-acme-widgets-d782c874", State: "ready", Ready: true, Address: "http://legion-legion-cache-acme-widgets-d782c874.legion.svc:8418",
			Health: &repocache.Health{Ready: true, Repo: "acme/widgets", Head: "34a7ac80", LastFetchAt: fetched, Bytes: 6612345678}},
	})
	want := api.RepositoriesView{
		Live: []api.LiveRepositoryView{
			{Repo: "Acme/Widgets", Apps: &api.AppInstallationsView{Implement: true, Review: true}, Cache: &api.CacheView{
				Repo: "acme/widgets", Sandbox: "legion-legion-cache-acme-widgets-d782c874", State: "ready", Ready: true, Address: "http://legion-legion-cache-acme-widgets-d782c874.legion.svc:8418",
				Head: "34a7ac80", LastFetchAt: fetched, Bytes: 6612345678,
			}},
			{Repo: "zeta/tools", Apps: &api.AppInstallationsView{Implement: true, Review: true}},
		},
		Caches: []api.CacheView{{Repo: "acme/legacy", Sandbox: "legion-legion-cache-acme-legacy-0a1b2c3d", State: "failing", Reason: "container cache ImagePullBackOff: pull access denied (restarted 0 times)", RetainedUntil: retained}},
	}
	if !reflect.DeepEqual(view, want) {
		t.Fatalf("view = %+v\nwant %+v", view, want)
	}
}

func TestTheStatesRepositoriesAreTheOnesTheLiveRecordsName(t *testing.T) {
	t.Parallel()
	repos := newRepositories("LEGION", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse("Acme/Widgets"))
	repos.keepRead(ghrepo.MustParse("zeta/tools"), appInstallations{implement: appInstallation{answered: true, installed: true}, review: appInstallation{answered: true}}, "")
	repos.recordRepository("stranger/tools", ghbranch.Repository{Name: ghrepo.MustParse("Stranger/Tools"), DefaultBranch: "trunk"})
	view := repos.view(liveOf(t, "Acme/Widgets", "acme/widgets", "zeta/tools", "orbit/gadgets"), nil)
	want := []api.LiveRepositoryView{
		{Repo: "Acme/Widgets", Apps: &api.AppInstallationsView{Implement: true, Review: true}},
		{Repo: "orbit/gadgets"},
		{Repo: "zeta/tools", Apps: &api.AppInstallationsView{Implement: true}},
	}
	if !reflect.DeepEqual(view.Live, want) {
		t.Fatalf("state's live repositories = %+v\nwant %+v", view.Live, want)
	}
	if view.Caches != nil {
		t.Fatalf("state's caches = %+v, want none", view.Caches)
	}
}

func TestTheStatesWebhookAppGapsAreTheLiveRepositoriesThatHoldOne(t *testing.T) {
	t.Parallel()
	repos := newRepositories("LEGION", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse("Acme/Widgets"), ghrepo.MustParse("zeta/tools"), ghrepo.MustParse("orbit/gadgets"))
	failed := "the webhook App check failed: GITHUB_UNREADABLE: GitHub answered 500"
	repos.keepWebhookAnswer(ghrepo.MustParse("zeta/tools"), notInstalledWebhookApp("zeta/tools"))
	repos.keepWebhookAnswer(ghrepo.MustParse("acme/widgets"), failed)
	repos.keepWebhookAnswer(ghrepo.MustParse("orbit/gadgets"), "")
	repos.keepWebhookAnswer(ghrepo.MustParse("stranger/tools"), notInstalledWebhookApp("stranger/tools"))
	view := repos.view(liveOf(t, "zeta/tools", "Acme/Widgets", "orbit/gadgets"), nil)
	want := []api.WebhookAppGapView{
		{Repo: "Acme/Widgets", Reason: failed},
		{Repo: "zeta/tools", Reason: notInstalledWebhookApp("zeta/tools")},
	}
	if !reflect.DeepEqual(view.WithoutWebhookApp, want) {
		t.Fatalf("state's withoutWebhookApp = %+v\nwant %+v", view.WithoutWebhookApp, want)
	}
	if gaps := repos.view(liveOf(t, "orbit/gadgets"), nil).WithoutWebhookApp; len(gaps) != 0 {
		t.Fatalf("state's withoutWebhookApp over orbit/gadgets alone = %+v, want none", gaps)
	}
}

func TestTheRepositoriesBlockServesAPairsOldNameWhereTheRenameRuleDoes(t *testing.T) {
	t.Parallel()
	renames := ghrepo.MustRenames(ghrepo.MustRename("sjawhar/legion", "cybermonklabs/legion"))
	live := liveOf(t, "sjawhar/legion", "Acme/Widgets", "acme/widgets")
	both := appInstallations{implement: appInstallation{answered: true, installed: true}, review: appInstallation{answered: true, installed: true}}
	neither := appInstallations{implement: appInstallation{answered: true}, review: appInstallation{answered: true}}
	installed := &api.AppInstallationsView{Implement: true, Review: true}
	const widgetsFailed = "the implement App's installation on Acme/Widgets could not be read: GitHub answered 502"
	type read struct {
		apps      appInstallations
		readError string
	}
	for _, tc := range []struct {
		name  string
		reads map[string]read
		want  api.LiveRepositoryView
	}{
		{
			name:  "the transfer answered",
			reads: map[string]read{"sjawhar/legion": {apps: neither}, "cybermonklabs/legion": {apps: both}},
			want:  api.LiveRepositoryView{Repo: "sjawhar/legion", ServedAs: "cybermonklabs/legion", Apps: installed},
		},
		{
			name: "no read of either name answered",
			reads: map[string]read{"cybermonklabs/legion": {
				apps: appInstallations{implement: appInstallation{answered: true, installed: true}}, readError: "GitHub answered 502"}},
			want: api.LiveRepositoryView{Repo: "sjawhar/legion", ServedAs: "cybermonklabs/legion", ReadError: "GitHub answered 502"},
		},
		{
			name:  "both names served",
			reads: map[string]read{"sjawhar/legion": {apps: both}, "cybermonklabs/legion": {apps: both}},
			want:  api.LiveRepositoryView{Repo: "sjawhar/legion", Apps: installed},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repos := newRepositories("LEGION", renames)
			repos.keepRead(ghrepo.MustParse("Acme/Widgets"), appInstallations{}, widgetsFailed)
			for name, r := range tc.reads {
				repos.keepRead(ghrepo.MustParse(name), r.apps, r.readError)
			}
			view := repos.view(live, nil)
			want := []api.LiveRepositoryView{{Repo: "Acme/Widgets", ReadError: widgetsFailed}, tc.want}
			if !reflect.DeepEqual(view.Live, want) {
				t.Fatalf("live = %+v\nwant %+v", view.Live, want)
			}
			if view.WithoutWebhookApp != nil || view.Caches != nil {
				t.Fatalf("withoutWebhookApp = %+v, caches = %+v, want neither", view.WithoutWebhookApp, view.Caches)
			}
		})
	}
}

func TestEveryReaderOfARepositoryTakesItsAnswerFromOneLookup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	github := newNamedGitHub(t, map[string]string{"acme/widgets": "Acme/Widgets@release/v7.1", "acme/gadgets": "acme/gadgets@main", "other/thing": "Other/Thing@main"})
	installs := &installations{}
	w := &workflowRuntime{repositories: newRepositories("LEGION", ghrepo.MustRenames(ghrepo.MustRename("acme/widgets-legacy", "acme/widgets"))),
		dispatch: &repositoryDispatch{}, installs: installs, log: quietLogger(), defaultBranches: newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now)}
	read := ghbranch.Repository{Name: ghrepo.MustParse("Acme/Widgets"), DefaultBranch: "release/v7.1"}
	w.repositories.fillRead(read)
	if _, err := w.defaultBranches.Named(ctx, ghrepo.MustParse("acme/widgets")); err != nil {
		t.Fatalf("read acme/widgets' default branch: %v", err)
	}
	w.unread = map[string]string{"acme/gadgets": "the implement App's installation on acme/gadgets could not be read: GitHub answered 502; Legion reads it again"}
	recorded := workflow.Resolution{Repo: "Acme/Widgets", DefaultBranch: "release/v7.1", GitHubRepo: "Acme/Widgets"}
	for _, tc := range []struct {
		name, resolved string
		recorded       bool
		resolution     workflow.Resolution
		unread         bool
		reads          int
	}{
		{name: "a repository an entry records issues on", resolved: "acme/widgets", recorded: true, resolution: recorded},
		{name: "the pair's other name, which no read of its own names", resolved: "acme/widgets-legacy", recorded: true, resolution: recorded},
		{name: "a repository GitHub did not answer for", resolved: "acme/gadgets",
			resolution: workflow.Resolution{Refusal: "GitHub has not been read for acme/gadgets yet", Unread: true}, unread: true, reads: len(appauth.Roles)},
		{name: "a repository no entry names", resolved: "other/thing",
			resolution: workflow.Resolution{Refusal: "GitHub has not been read for other/thing yet", Unread: true}, reads: len(appauth.Roles)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, got := w.repositories.lookup(tc.resolved); got != tc.recorded {
				t.Fatalf("lookup(%s) answered recorded %v, want %v", tc.resolved, got, tc.recorded)
			}
			if got, err := w.ResolveRepository(tc.resolved); err != nil || got != tc.resolution {
				t.Fatalf("ResolveRepository(%s) = %+v, %v; want %+v", tc.resolved, got, err, tc.resolution)
			}
			if got := w.repositoryUnread(tc.resolved); got != tc.unread {
				t.Fatalf("repositoryUnread(%s) = %v, want %v", tc.resolved, got, tc.unread)
			}
			asked := len(installs.asks())
			fact := intake.DispatchIssue{Key: "LEGION-7", Seq: 1, Status: "todo", Title: "todo", Rank: "A", HandedOver: true, ResolvedRepo: tc.resolved}
			if _, err := w.prepareUnrecorded(ctx, fact, false); err != nil {
				t.Fatalf("prepare a todo issue on %s: %v", tc.resolved, err)
			}
			if got := len(installs.asks()) - asked; got != tc.reads {
				t.Fatalf("the preparation of a todo issue on %s made %d installation reads of its own, want %d", tc.resolved, got, tc.reads)
			}
		})
	}
}

func TestOneAppForBothRolesReadsARepositorysInstallationOnce(t *testing.T) {
	t.Parallel()
	installed := appInstallation{answered: true, installed: true}
	missing := appInstallation{answered: true}
	for _, tc := range []struct {
		name    string
		oneApp  bool
		missing bool
		asks    []string
		want    appInstallations
	}{
		{name: "two Apps", asks: []string{"implement acme/widgets", "review acme/widgets"}, want: appInstallations{installed, installed}},
		{name: "one App, installed", oneApp: true, asks: []string{"implement acme/widgets"}, want: appInstallations{installed, installed}},
		{name: "one App, not installed", oneApp: true, missing: true, asks: []string{"implement acme/widgets"}, want: appInstallations{missing, missing}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			installs := &installations{}
			installs.setMissing(tc.missing, "implement acme/widgets")
			w := &workflowRuntime{installs: installs, oneApp: tc.oneApp, repositories: newRepositories("LEGION", ghrepo.Renames{}), log: quietLogger()}
			apps, unread := w.readInstallations(context.Background(), ghrepo.MustParse("acme/widgets"))
			if apps != tc.want || unread != "" {
				t.Errorf("readInstallations = %+v, %q; want %+v and every read answered", apps, unread, tc.want)
			}
			if got := installs.asks(); !slices.Equal(got, tc.asks) {
				t.Errorf("the preparation asked GitHub %q, want %q", got, tc.asks)
			}
		})
	}
}

func TestAnUnlabelledTodoIssueUnderAParentOfAnotherProjectIsNoAdmissionEvent(t *testing.T) {
	t.Parallel()
	const repo = "other/thing"
	for _, tc := range []struct {
		name, parent string
		bound        bool
	}{
		{name: "under a parent of another project", parent: "OTHR-4"},
		{name: "under a parent of its own project", parent: "LEGION-3", bound: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fact := intake.DispatchIssue{Key: "LEGION-7", Seq: 1, Status: "todo", Title: "todo", Rank: "A", Parent: tc.parent, ResolvedRepo: repo}
			if got := fact.AdmissionBound(); got != tc.bound {
				t.Errorf("AdmissionBound(%s under %s) = %v, want %v", fact.Key, tc.parent, got, tc.bound)
			}
			for _, boot := range []bool{false, true} {
				installs := &installations{fail: errors.New("GitHub answered 502")}
				w := &workflowRuntime{installs: installs, repositories: newRepositories("LEGION", ghrepo.Renames{}), dispatch: &repositoryDispatch{}, log: quietLogger()}
				if _, err := w.prepareUnrecorded(context.Background(), fact, boot); err != nil {
					t.Fatalf("prepare %s under %s (boot %v): %v", fact.Key, tc.parent, boot, err)
				}
				reads := 0
				if tc.bound && !boot {
					reads = len(appauth.Roles)
				}
				if got := installs.asks(); len(got) != reads {
					t.Errorf("the preparation of %s under %s (boot %v) asked GitHub %v, want %d installation reads", fact.Key, tc.parent, boot, got, reads)
				}
				if got := w.repositoryUnread(repo); got != tc.bound {
					t.Errorf("after the preparation of %s under %s (boot %v), %s unread = %v, want %v", fact.Key, tc.parent, boot, repo, got, tc.bound)
				}
			}
		})
	}
}

func TestARecoverySettlesOnlyTheRepositoriesGitHubAnsweredFor(t *testing.T) {
	t.Parallel()
	const repo = "stranger/tools"
	waits := map[string]map[string]releaseWait{repo: {"LEGION-2": {tree: "LEGION-1", parent: "LEGION-1"}}}
	for _, tc := range []struct {
		name                                            string
		unread, recovering, silent, failed, answeredNow bool
		answered, kept, gone                            bool
	}{
		{name: "GitHub answered and the pass left nothing silent", recovering: true, answered: true},
		{name: "GitHub answered after an issue of the pass fell silent", recovering: true, silent: true},
		{name: "GitHub answered once and fails again for the todo issue the pass deferred", recovering: true, unread: true, silent: true, kept: true},
		{name: "GitHub does not answer and no todo issue is left on it", unread: true, gone: true},
		{name: "GitHub does not answer and an issue fell silent for it: the todo issue the pass deferred, or an event's after the listing", unread: true, silent: true, kept: true},
		{name: "an issue moved to todo after the listing finds GitHub failing", unread: true, failed: true, kept: true},
		{name: "GitHub answers an issue of its own while the pass runs", unread: true, answeredNow: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &workflowRuntime{repositories: newRepositories("LEGION", ghrepo.Renames{}), log: quietLogger()}
			if tc.unread {
				w.unread = map[string]string{repo: "GitHub answered 502"}
			}
			if tc.recovering {
				w.recovering = map[string]bool{repo: true}
			}
			if tc.silent {
				w.noteUnread("LEGION-3", repo)
			}
			w.releaseWaits = map[string]map[string]releaseWait{repo: maps.Clone(waits[repo])}
			marks := map[string]uint64{repo: w.unreadMarks[repo]}
			if tc.failed {
				w.leaveUnread(ghrepo.MustParse(repo), "the implement App's installation on stranger/tools could not be read: GitHub answered 502")
			}
			if tc.answeredNow {
				w.readAnswered(ghrepo.MustParse(repo))
			}
			answered, told, dropped := w.settleRecovery([]string{repo}, waits, marks)
			if got := slices.Contains(answered, repo); got != tc.answered || (len(told) != 0) != tc.answered {
				t.Fatalf("the pass recovered %v and tells %v, want %s recovered: %v, with its release wait told exactly then", answered, told, repo, tc.answered)
			}
			if _, kept := w.unread[repo]; kept != tc.kept {
				t.Fatalf("%s is left unread after the pass: %v, want %v", repo, kept, tc.kept)
			}
			taken := len(waitingLetGo(dropped)) == 1 && len(w.releaseWaits[repo]) == 0
			if taken != tc.gone {
				t.Fatalf("the pass took %v out to tell, leaving %d waits on %s; want its release wait taken out with its marker: %v",
					dropped, len(w.releaseWaits[repo]), repo, tc.gone)
			}
		})
	}
}

func TestAReleaseWaitIsHeldOnlyWhileItsRepositoryIsUnread(t *testing.T) {
	t.Parallel()
	const repo = "stranger/tools"
	for _, tc := range []struct {
		name   string
		unread bool
		entry  string
		held   bool
	}{
		{name: "a repository GitHub did not answer an admission's reads for", unread: true, held: true},
		{name: "a repository a pass has let go"},
		{name: "a repository whose refresher read did not answer, with no admission waiting on it", entry: "unanswered"},
		{name: "a repository an entry records issues on, its marker still held", unread: true, entry: "recorded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &workflowRuntime{repositories: newRepositories("LEGION", ghrepo.Renames{}), log: quietLogger()}
			switch tc.entry {
			case "unanswered":
				w.repositories.keepRead(ghrepo.MustParse(repo), appInstallations{}, "GitHub answered 502")
			case "recorded":
				w.repositories.fill(ghrepo.MustParse("Stranger/Tools"))
			}
			if tc.unread {
				w.unread = map[string]string{repo: "GitHub answered 502"}
			}
			if got := w.awaitRecovery("Stranger/Tools", "LEGION-1", "LEGION-2", "LEGION-1"); got != tc.held {
				t.Fatalf("awaitRecovery = %v, want %v", got, tc.held)
			}
			if got := len(w.releaseWaits[repo]) == 1; got != tc.held {
				t.Fatalf("%d waits held on %s, want one exactly when the wait is accepted", len(w.releaseWaits[repo]), repo)
			}
		})
	}
}

func TestAReleaseWaitInFlightAcrossAnAnswerIsRefusedRatherThanStranded(t *testing.T) {
	t.Parallel()
	const repo, tree, filed, inFlight = "zeta/tools", "LEGION-1", "LEGION-2", "LEGION-3"
	w := &workflowRuntime{repositories: newRepositories("LEGION", ghrepo.Renames{}), log: quietLogger()}
	w.unread = map[string]string{repo: "the implement App's installation on zeta/tools could not be read: GitHub answered 502; Legion reads it again"}
	if !w.awaitRecovery(repo, tree, filed, tree) {
		t.Fatalf("the wait for %s was refused while zeta/tools is unread", filed)
	}

	w.recoveringMu.Lock()
	answered := make(chan bool, 1)
	calling := make(chan string, 1)
	go func() {
		calling <- goroutineHeader()
		answered <- w.awaitRecovery(repo, tree, inFlight, tree)
	}()
	header := testwait.Receive(t, "the in-flight release wait's goroutine to start", calling)
	testwait.Eventually(t, "the in-flight release wait waiting for recoveringMu", func() bool {
		status, frames, found := goroutineDump(header)
		return found && strings.HasPrefix(status, "sync.Mutex.Lock") && strings.Contains(frames, awaitRecoveryFrame)
	})
	w.repositories.fill(ghrepo.MustParse(repo))
	delete(w.unread, repo)
	w.recovering = map[string]bool{repo: true}
	taken := maps.Clone(w.releaseWaits[repo])
	w.recoveringMu.Unlock()
	held := testwait.Receive(t, "the in-flight release wait's answer", answered)

	if _, told := taken[filed]; !told {
		t.Fatalf("the pass took the waits %v, want %s, filed before the answer, among them to tell", taken, filed)
	}
	w.recoveringMu.Lock()
	_, stranded := w.releaseWaits[repo][inFlight]
	w.recoveringMu.Unlock()
	if held || stranded {
		t.Fatalf("the wait for %s in flight across the answer was held (%v, holding it: %v) though the pass had taken its set %v: no pass will read it, so it must be refused, for the route to retry the child",
			inFlight, held, stranded, taken)
	}
}

var awaitRecoveryFrame = frameOf((*workflowRuntime).awaitRecovery)

func TestAnUnrecordedIssuesLaunchWorksItsResolvedRepository(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	github := newNamedGitHub(t, map[string]string{"acme/widgets": "Acme/Widgets@release/v7.1", "zeta/tools": "zeta/tools@main", "zeta/gadgets": "zeta/gadgets@main"})
	installs := &installations{missing: map[string]bool{"review zeta/tools": true}}
	installs.setFailing(errors.New("GitHub answered 502"), "implement zeta/gadgets")
	client := &repositoryDispatch{
		issues: map[string]dispatch.Issue{
			"LEGION-9":  {Key: "LEGION-9", Project: "LEGION", ResolvedRepo: "acme/widgets"},
			"LEGION-10": {Key: "LEGION-10", Project: "LEGION"},
			"LEGION-12": {Key: "LEGION-12", Project: "LEGION", ResolvedRepo: "zeta/tools"},
			"LEGION-13": {Key: "LEGION-13", Project: "LEGION", ResolvedRepo: "zeta/gadgets"},
			"LEGION-14": {Key: "LEGION-14", Project: "LEGION", ResolvedRepo: "acme/widgets"},
		},
		failing: map[string]error{"LEGION-11": errors.New("Dispatch answered 503")},
	}
	held := true
	w := &workflowRuntime{pool: isolatedOutboxPool(t), records: record.NewStore(), dispatch: client, dispatchProject: "LEGION", installs: installs,
		repositories: newRepositories("LEGION", ghrepo.Renames{}), log: quietLogger(), setRepositories: hearsNothing,
		defaultBranches: newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now),
		workspaceHeld:   func(string, ghrepo.Repository) bool { return held }}

	if repo, branch, err := launchedRepository(ctx, w, "LEGION-9"); err != nil || repo.String() != "Acme/Widgets" || branch != "release/v7.1" {
		t.Fatalf("LEGION-9's launch works %s@%s, %v; want its resolved Acme/Widgets@release/v7.1", repo, branch, err)
	}
	if repo, _, err := launchedRepository(ctx, w, "LEGION-9"); err != nil || repo.String() != "Acme/Widgets" || client.rowReads("LEGION-9") != 1 {
		t.Fatalf("LEGION-9's second launch works %s, %v, after %d reads of Dispatch; want Acme/Widgets kept for the issue, Dispatch read once", repo, err, client.rowReads("LEGION-9"))
	}
	held = false
	if _, _, err := launchedRepository(ctx, w, "LEGION-9"); err != nil || client.rowReads("LEGION-9") != 2 {
		t.Fatalf("LEGION-9's launch once its workspace is gone = %v after %d reads of Dispatch, want Dispatch read again", err, client.rowReads("LEGION-9"))
	}

	for _, tc := range []struct{ key, want string }{
		{"LEGION-10", "LEGION-10 names no repository: set the repository of LEGION-10, or the default repository of project LEGION, in Dispatch"},
		{"LEGION-11", "read the repository of LEGION-11 from Dispatch: Dispatch answered 503"},
		{"LEGION-12", "prepare zeta/tools, the repository Dispatch resolves LEGION-12 to: the review App is not installed on zeta/tools"},
		{"LEGION-13", "prepare zeta/gadgets, the repository Dispatch resolves LEGION-13 to: the implement App's installation on zeta/gadgets could not be read: GitHub answered 502"},
	} {
		if repo, _, err := launchedRepository(ctx, w, tc.key); err == nil || err.Error() != tc.want {
			t.Fatalf("%s's launch works %s, %v; want it refused with %q", tc.key, repo, err, tc.want)
		}
	}
	if repo, _, err := launchedRepository(ctx, w, "LEGION-14"); err != nil || repo.String() != "Acme/Widgets" {
		t.Fatalf("LEGION-14's launch after the refusals works %s, %v; want Acme/Widgets: one launch's refusal stops nothing else", repo, err)
	}
}

func TestALaterLaunchOfAKeptIssuePutsItsRepositoryBackInTheCacheSet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	github := newNamedGitHub(t, map[string]string{"acme/widgets": "Acme/Widgets@main"})
	client := &repositoryDispatch{issues: map[string]dispatch.Issue{"LEGION-9": {Key: "LEGION-9", Project: "LEGION", ResolvedRepo: "acme/widgets"}}}
	installs := &installations{}
	w := &workflowRuntime{pool: isolatedOutboxPool(t), records: record.NewStore(), dispatch: client, dispatchProject: "LEGION", installs: installs,
		repositories: newRepositories("LEGION", ghrepo.Renames{}), log: quietLogger(), setRepositories: hearsNothing,
		defaultBranches: newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now),
		workspaceHeld:   func(string, ghrepo.Repository) bool { return true }}
	cached := func() []string { return repositoryNames(w.cacheRepositories()) }

	if _, _, err := launchedRepository(ctx, w, "LEGION-9"); err != nil || !slices.Equal(cached(), []string{"Acme/Widgets"}) {
		t.Fatalf("LEGION-9's first launch = %v with the cache set %v, want Acme/Widgets in it", err, cached())
	}
	if err := w.refreshLive(ctx); err != nil {
		t.Fatalf("read the live records again: %v", err)
	}
	if got := cached(); len(got) != 0 {
		t.Fatalf("the cache set after the read of the live records = %v, want none: no live record names Acme/Widgets", got)
	}
	repo, branch, err := launchedRepository(ctx, w, "LEGION-9")
	if err != nil || repo.String() != "Acme/Widgets" || branch != "main" {
		t.Fatalf("LEGION-9's second launch works %s@%s, %v; want the kept Acme/Widgets@main", repo, branch, err)
	}
	if reads, asked := client.rowReads("LEGION-9"), installs.reads("implement acme/widgets"); reads != 1 || asked != 1 {
		t.Fatalf("Dispatch was read %d times and GitHub's installation %d times for LEGION-9, want once each: the second launch answers from what is kept", reads, asked)
	}
	if got := cached(); !slices.Equal(got, []string{"Acme/Widgets"}) {
		t.Fatalf("the cache set after LEGION-9's second launch = %v, want Acme/Widgets back in it", got)
	}
}

func TestAnAdoptedPanesRepositoryIsTheOneItsIssueWorks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	github := newNamedGitHub(t, map[string]string{"acme/widgets": "Acme/Widgets@main"})
	client := &repositoryDispatch{issues: map[string]dispatch.Issue{"LEGION-9": {Key: "LEGION-9", Project: "LEGION", ResolvedRepo: "acme/widgets"}}}
	w := &workflowRuntime{pool: isolatedOutboxPool(t), records: record.NewStore(), dispatch: client, dispatchProject: "LEGION", installs: &installations{},
		repositories: newRepositories("LEGION", ghrepo.Renames{}), log: quietLogger(), setRepositories: hearsNothing,
		defaultBranches: newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now)}
	putOutboxIssue(t, w.pool, w.records, record.Issue{Key: "LEGION-2", Tree: "LEGION-2", Project: "LEGION", Title: "root", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", Rank: "A", Repo: "zeta/tools", DefaultBranch: "main", GitHubRepo: "zeta/tools"})
	issues := map[claim.Token]string{}
	for _, issue := range []string{"LEGION-2", "LEGION-9"} {
		token, err := claim.NewToken("legion", issue, claim.RoleImplementer)
		if err != nil {
			t.Fatal(err)
		}
		issues[token] = issue
	}
	issueOf := func(_ context.Context, token claim.Token) (string, error) {
		issue, ok := issues[token]
		if !ok {
			return "", errors.New("no claim holds token " + string(token))
		}
		return issue, nil
	}
	repository := claimRepository(issueOf, w.issueRepository)
	want := map[string]string{"LEGION-2": "zeta/tools", "LEGION-9": "Acme/Widgets"}
	for token, issue := range issues {
		if got, err := repository(ctx, token); err != nil || got.String() != want[issue] {
			t.Errorf("the repository of %s = %q, %v; want %q", token, got, err, want[issue])
		}
	}
	if got, err := repository(ctx, claim.ControllerToken("legion")); err == nil {
		t.Errorf("the repository of a token no claim holds = %q, want a refusal", got)
	}
}
