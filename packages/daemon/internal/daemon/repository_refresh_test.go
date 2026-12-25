package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const anchorWidgets, anchorTools = "LEGION-9001", "LEGION-9002"

func anchorOn(key, repo string) record.Issue {
	return record.Issue{Key: key, Tree: key, Project: "LEGION", Title: "the tree the project boots over on " + repo, Phase: phase.Merging,
		Generation: 1, Status: "in_progress", Rank: "A", Repo: repo, DefaultBranch: "main", GitHubRepo: repo}
}

func repositoryRig(t *testing.T, missing map[string]bool) (*workflowRuntime, *repositoryDispatch, *installations, jetstream.Stream) {
	t.Helper()
	return repositoryRigWith(t, &installations{missing: missing})
}

func repositoryRigWith(t *testing.T, installs *installations, opts ...func(*workflowRuntime)) (*workflowRuntime, *repositoryDispatch, *installations, jetstream.Stream) {
	t.Helper()
	w, client, installs, stream, _ := repositoryRigJS(t, installs, opts...)
	return w, client, installs, stream
}

func repositoryRigJS(t *testing.T, installs *installations, opts ...func(*workflowRuntime)) (*workflowRuntime, *repositoryDispatch, *installations, jetstream.Stream, jetstream.JetStream) {
	t.Helper()
	w, client, installs, stream, js := bootingRepositoryRig(t, installs, opts...)
	startRefresher(t, w)
	return w, client, installs, stream, js
}

func bootingRepositoryRig(t *testing.T, installs *installations, opts ...func(*workflowRuntime)) (*workflowRuntime, *repositoryDispatch, *installations, jetstream.Stream, jetstream.JetStream) {
	t.Helper()
	ctx := context.Background()
	conn := testnats.Connect(t, workflowNATS(t))
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	github := newNamedGitHub(t, map[string]string{"acme/widgets": "acme/widgets@main", "zeta/tools": "zeta/tools@main", "orbit/gadgets": "orbit/gadgets@main"})
	client := &repositoryDispatch{outboxDispatch: outboxDispatch{t: t}}
	if installs.missing == nil {
		installs.missing = map[string]bool{}
	}
	w := &workflowRuntime{pool: isolatedOutboxPool(t), dispatch: client, dispatchProject: "LEGION", installs: installs, acts: ownActs{},
		repositories: newRepositories("LEGION", ghrepo.Renames{}), defaultBranches: newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now), log: quietLogger(),
		rereadWake: make(chan struct{}, 1), recoverWake: make(chan struct{}, 1), heardWake: make(chan struct{}, 1), heldWake: make(chan struct{}, 1), liveWake: make(chan struct{}, 1),
		followWake: make(chan struct{}, 1)}
	records := projectRecords{Store: record.NewStore(), project: "LEGION", live: w.wakeLive}
	w.records = records
	engine := workflow.New(w.records, workflow.Config{Project: "LEGION", Repositories: w, NoteUnread: w.noteUnread, HearRepository: w.hearRecorded,
		FollowIssue: w.requestFollowOf, Steps: config.DesignGateOff.Steps()}, quietLogger(), workflowtest.Core)
	w.engine, w.admission = engine, admit.New(w.records, engine, 3, "LEGION", quietLogger())
	w.handlers = []intake.Handler{blockers.NewMirror(w.records, "LEGION"), w.engine, w.admission}
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, anchor := range []record.Issue{anchorOn(anchorWidgets, "acme/widgets"), anchorOn(anchorTools, "zeta/tools")} {
			if _, err := seedIssueAt(ctx, tx, records.Store, anchor, anchor.Phase); err != nil {
				return err
			}
			if err := openTreeTx(ctx, tx, "LEGION", anchor.Key); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, opt := range opts {
		opt(w)
	}
	heard, err := w.heardAtBoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if w.consumers, err = intake.OpenConsumers(ctx, js, w.pool, intake.ConsumerSpec{Project: "LEGION", Repositories: heard, Logger: quietLogger(),
		AckWait: hangGuardAckWait(t), NakDelay: 10 * time.Millisecond, PrepareRepository: w.prepareRepository,
		ReadDispatchEvent: w.dispatch.IssueEvent, ReadDispatchProjectEvent: w.dispatch.ProjectEvent}); err != nil {
		t.Fatal(err)
	}
	return w, client, installs, stream, js
}

func startRefresher(t *testing.T, w *workflowRuntime) {
	t.Helper()
	startFixtureOwedPasses(t, w)
	running, stop := context.WithCancel(context.Background())
	refreshed := make(chan struct{})
	go func() {
		if fake, ok := w.refreshClock.(*refresherFake); ok {
			fake.started <- goroutineHeader()
		}
		w.refreshRepositories(running)
		close(refreshed)
	}()
	t.Cleanup(func() { stop(); testwait.Receive(t, "the refresher to return after its stop", refreshed) })
	testwait.Eventually(t, "the refresher's first job keeping GitHub's answer for acme/widgets and zeta/tools", func() bool {
		return prepared(w, "acme/widgets") && prepared(w, "zeta/tools")
	})
}

var refresherEpoch = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

var refreshRepositoriesFrame = frameOf((*workflowRuntime).refreshRepositories)

type refresherFake struct {
	*clocktest.Fake
	started chan string
	header  string
}

func newRefresherFake() *refresherFake {
	return &refresherFake{Fake: clocktest.New(refresherEpoch), started: make(chan string, 1)}
}

func (c *refresherFake) install(w *workflowRuntime) { w.refreshClock = c }

func (c *refresherFake) settle(t *testing.T) []time.Time {
	t.Helper()
	if c.header == "" {
		c.header = testwait.Receive(t, "the refresher's goroutine to start", c.started)
	}
	testwait.Eventually(t, "the refresher waiting on its wakes and its clock with no job running", func() bool {
		status, frames, found := goroutineDump(c.header)
		return found && strings.HasPrefix(status, "select") && strings.HasPrefix(frames, refreshRepositoriesFrame)
	})
	return c.Armed()
}

func (c *refresherFake) tick(t *testing.T) time.Duration {
	t.Helper()
	armed := c.settle(t)
	if len(armed) != 1 {
		t.Fatalf("the refresher's clock holds the waits %v at %s, want the one its next job of its own runs at", armed, c.Now())
	}
	wait := armed[0].Sub(c.Now())
	c.Set(armed[0])
	c.settle(t)
	return wait
}

func (c *refresherFake) run(t *testing.T, span time.Duration) {
	t.Helper()
	end := c.Now().Add(span)
	for armed := c.settle(t); len(armed) != 0 && !armed[0].After(end); armed = c.settle(t) {
		c.Set(armed[0])
	}
	c.Set(end)
}

func (c *refresherFake) serveAndRecover(t *testing.T, w *workflowRuntime, installs *installations) {
	t.Helper()
	c.settle(t)
	installs.setFailing(nil, "implement zeta/tools")
	c.tick(t)
	if !recordsOn(w, "zeta/tools") || len(w.unreadReasons()) != 0 || len(w.recoveringReasons()) != 0 {
		t.Fatalf("after the refresher's next run of its own zeta/tools is recorded on %t, unread %q and to recover %q; want it recorded on and recovered",
			recordsOn(w, "zeta/tools"), w.unreadReasons(), w.recoveringReasons())
	}
}

func goroutineDump(header string) (status, frames string, found bool) {
	buf := make([]byte, 1<<20)
	n := goruntime.Stack(buf, true)
	for n == len(buf) {
		buf = make([]byte, 2*len(buf))
		n = goruntime.Stack(buf, true)
	}
	for dump := range strings.SplitSeq(string(buf[:n]), "\n\n") {
		if rest, ok := strings.CutPrefix(dump, header); ok {
			status, frames, _ = strings.Cut(rest, "\n")
			for strings.HasPrefix(frames, "runtime.") {
				_, frames, _ = strings.Cut(frames, "\n")
				_, frames, _ = strings.Cut(frames, "\n")
			}
			return status, frames, true
		}
	}
	return "", "", false
}

func prepared(w *workflowRuntime, repo string) bool {
	entry := w.repositories.entryOf(repo)
	return recordsOn(w, repo) || entry.readError != "" || len(entry.missing()) != 0
}

func rigHandlers(w *workflowRuntime) (*workflow.Engine, *admit.Admission) {
	return w.engine, w.admission
}

func prepareAsDelivered(t *testing.T, w *workflowRuntime, fact intake.DispatchIssue) (intake.DispatchIssue, error) {
	t.Helper()
	var prepared intake.DispatchIssue
	var err error
	testwait.Holds(10*time.Second, testwait.Poll, func() bool {
		prepared, err = w.prepareRepository(context.Background(), fact)
		var later *intake.RetryLater
		return !errors.As(err, &later)
	})
	return prepared, err
}

func githubFilterSubjects(t *testing.T, stream jetstream.Stream) []string {
	t.Helper()
	consumer, err := stream.Consumer(context.Background(), "legion-go-LEGION-github")
	if err != nil {
		t.Fatal(err)
	}
	info, err := consumer.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return info.Config.FilterSubjects
}

func recordedIssue(t *testing.T, w *workflowRuntime, key string) *record.Issue {
	t.Helper()
	var got *record.Issue
	if err := store.Transact(context.Background(), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		got, err = w.records.Issue(context.Background(), tx, key)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestAClosedTreesRepositoryStaysHeardAcrossARepublicationAndARestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, _, _, stream := repositoryRig(t, map[string]bool{})
	putOutboxIssue(t, w.pool, w.records, record.Issue{Key: "LEGION-300", Tree: "LEGION-300", Project: "LEGION", Title: "root", Phase: phase.Done,
		Generation: 1, Status: "done", Rank: "A", Repo: "orbit/gadgets", DefaultBranch: "main", GitHubRepo: "orbit/gadgets"})
	if err := w.republishHeard(ctx); err != nil {
		t.Fatal(err)
	}
	if filters := githubFilterSubjects(t, stream); !slices.Contains(filters, "notifications.github.orbit.gadgets.pr.>") {
		t.Fatalf("GitHub filters = %v after the heard set was published again, want orbit/gadgets heard: a closed root is recorded on it", filters)
	}
	heard, err := w.heardAtBoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := repositoryNames(heard), []string{"acme/widgets", "orbit/gadgets", "zeta/tools"}; !slices.Equal(got, want) {
		t.Fatalf("a restart hears %v, want %v", got, want)
	}
	confirmOutboxNeverMerged(t, w.pool, "LEGION-300")
	reopened := intake.DispatchIssue{Key: "LEGION-300", Seq: 2, Status: "todo", Title: "root", Rank: "A", HandedOver: true, ResolvedRepo: "orbit/gadgets"}
	if reopened, err = w.prepareRepository(ctx, reopened); err != nil {
		t.Fatal(err)
	}
	engine := workflow.New(w.records, workflow.Config{Project: "LEGION", Repositories: w, Steps: config.DesignGateOff.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(w.records, engine, 1, "LEGION", quietLogger())
	if _, err := intake.ApplyFact(ctx, w.pool, "test", "reopen", reopened, engine, admission); err != nil {
		t.Fatal(err)
	}
	if got := recordedIssue(t, w, "LEGION-300"); got == nil || got.Phase != phase.Admitted || got.Repo != "orbit/gadgets" {
		t.Fatalf("LEGION-300 = %+v, want it re-admitted on orbit/gadgets", got)
	}
	if filters := githubFilterSubjects(t, stream); !slices.Contains(filters, "notifications.github.orbit.gadgets.pr.>") {
		t.Fatalf("GitHub filters = %v, want orbit/gadgets heard for the re-admitted root", filters)
	}
}

func TestGitHubIntakeHearsEachRepositoryAsGitHubSpellsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, _, _, _ := repositoryRig(t, map[string]bool{})
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		for index, issue := range []record.Issue{
			{Key: "LEGION-300", Repo: "ACME/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"},
			{Key: "LEGION-301", Repo: "orbit/gadgets", DefaultBranch: "main", GitHubRepo: "Orbit/Gadgets"},
		} {
			issue.Tree, issue.Project, issue.Title, issue.Phase, issue.Generation, issue.Status, issue.Rank = issue.Key, "LEGION", issue.Key, phase.Planning, 1, "in_progress", "A"
			if _, err := seedIssueAt(ctx, tx, w.records, issue, phase.Planning); err != nil {
				return err
			}
			if err := w.records.PutSlot(ctx, tx, record.Slot{Issue: issue.Key, Index: index, AdmittedAt: time.Now()}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	heard, err := w.heardAtBoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := repositoryNames(heard), []string{"acme/widgets", "Orbit/Gadgets", "zeta/tools"}; !slices.Equal(got, want) {
		t.Fatalf("heard %v, want %v", got, want)
	}
}

func TestAProjectServingNoRepositoryStartsServingOnceItsAppIsInstalled(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, client, installs, stream := repositoryRig(t, map[string]bool{"review acme/widgets": true, "review zeta/tools": true})
	client.issue = dispatch.Issue{Key: "LEGION-301", Status: "todo", HandedOver: true, ResolvedRepo: "acme/widgets", LastSeq: 2}
	for _, repo := range []string{"acme/widgets", "zeta/tools"} {
		if entry := w.repositories.entryOf(repo); recordsOn(w, repo) || !slices.Equal(entry.missing(), []appauth.AppRole{appauth.Review}) {
			t.Fatalf("%s recorded on %v, entry %+v; want nothing recorded on it and its review App named missing", repo, recordsOn(w, repo), entry)
		}
	}
	if filters := githubFilterSubjects(t, stream); !slices.Contains(filters, "notifications.github.acme.widgets.pr.>") || !slices.Contains(filters, "notifications.github.zeta.tools.pr.>") {
		t.Fatalf("GitHub filters = %v, want both repositories the records name heard", filters)
	}
	engine := workflow.New(w.records, workflow.Config{Project: "LEGION", Repositories: w, Steps: config.DesignGateOff.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(w.records, engine, 1, "LEGION", quietLogger())
	handOver := func(seq int64) {
		t.Helper()
		fact := intake.DispatchIssue{Key: "LEGION-301", Seq: seq, Status: "todo", Title: "new", Rank: "A", HandedOver: true, ResolvedRepo: "acme/widgets"}
		prepared, err := prepareAsDelivered(t, w, fact)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := intake.ApplyFact(ctx, w.pool, "test", "todo-"+string(rune('0'+seq)), prepared, engine, admission); err != nil {
			t.Fatal(err)
		}
	}
	handOver(1)
	if got := recordedIssue(t, w, "LEGION-301"); got != nil {
		t.Fatalf("LEGION-301 recorded as %+v while the review App is not installed on acme/widgets", got)
	}
	if notes := repositoryNotes(t, w, "LEGION-301"); len(notes) != 1 || !strings.Contains(notes[0], "the review App is not installed on acme/widgets") {
		t.Fatalf("notes on LEGION-301 = %q, want one naming the review App acme/widgets lacks", notes)
	}

	installs.setMissing(false, "review acme/widgets")
	handOver(2)
	if got := recordedIssue(t, w, "LEGION-301"); got == nil || got.Repo != "acme/widgets" {
		t.Fatalf("LEGION-301 = %+v once the App is installed, want it recorded on acme/widgets", got)
	}
	if filters := githubFilterSubjects(t, stream); !slices.Contains(filters, "notifications.github.acme.widgets.pr.>") {
		t.Fatalf("GitHub filters = %v, want acme/widgets heard", filters)
	}
}

func TestAnIssueOnARepositoryNoRecordNamesIsAdmittedAsDispatchNowShowsIt(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		now       dispatch.Issue
		eventDate time.Time
		wantDate  time.Time
		wantOn    string
	}{
		{name: "still handed over in todo", now: dispatch.Issue{Key: "LEGION-302", Status: "todo", HandedOver: true, ResolvedRepo: "orbit/gadgets", LastSeq: 2, CreatedAt: created}, wantDate: created, wantOn: "orbit/gadgets"},
		{name: "withdrawn before its event was prepared", now: dispatch.Issue{Key: "LEGION-302", Status: "backlog", ResolvedRepo: "orbit/gadgets", LastSeq: 2}},
		{name: "on another repository with no event of its own", now: dispatch.Issue{Key: "LEGION-302", Status: "todo", HandedOver: true, ResolvedRepo: "acme/widgets", LastSeq: 1}, eventDate: created, wantDate: created, wantOn: "acme/widgets"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			w, client, _, stream := repositoryRig(t, map[string]bool{})
			client.issue = tc.now
			fact := intake.DispatchIssue{Key: "LEGION-302", CreatedAt: tc.eventDate, Seq: 1, Status: "todo", Title: "new", Rank: "A", HandedOver: true, ResolvedRepo: "orbit/gadgets"}
			prepared, err := prepareAsDelivered(t, w, fact)
			if err != nil {
				t.Fatal(err)
			}
			if !prepared.CreatedAt.Equal(tc.wantDate) {
				t.Fatalf("prepared creation time = %s; want %s", prepared.CreatedAt, tc.wantDate)
			}
			engine := workflow.New(w.records, workflow.Config{Project: "LEGION", Repositories: w, HearRepository: w.hearRecorded, Steps: config.DesignGateOff.Steps()}, quietLogger(), workflowtest.Core)
			admission := admit.New(w.records, engine, 1, "LEGION", quietLogger())
			if _, err := intake.ApplyFact(ctx, w.pool, "test", "handover", prepared, engine, admission); err != nil {
				t.Fatal(err)
			}
			got := recordedIssue(t, w, "LEGION-302")
			if tc.wantOn == "" {
				if got != nil {
					t.Fatalf("LEGION-302 = %+v, want nothing recorded: the person withdrew it before its event was prepared", got)
				}
				return
			}
			if got == nil || got.Repo != tc.wantOn {
				t.Fatalf("LEGION-302 = %+v, want it recorded on %s", got, tc.wantOn)
			}
			if filters := githubFilterSubjects(t, stream); !slices.Contains(filters, "notifications.github."+strings.ReplaceAll(tc.wantOn, "/", ".")+".pr.>") {
				t.Fatalf("GitHub filters = %v, want %s heard", filters, tc.wantOn)
			}
		})
	}
}

func TestAnAdmissionWhosePreparationFailedIsPreparedAsDispatchNowShowsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		now      dispatch.Issue
		admitted bool
	}{
		{"withdrawn after a failed preparation", dispatch.Issue{Key: "LEGION-305", Status: "backlog", ResolvedRepo: "acme/widgets", LastSeq: 2}, false},
		{"still handed over after a failed preparation", dispatch.Issue{Key: "LEGION-305", Status: "todo", HandedOver: true, ResolvedRepo: "acme/widgets", LastSeq: 2}, true},
		{"still handed over on a repository no record names", dispatch.Issue{Key: "LEGION-305", Status: "todo", HandedOver: true, ResolvedRepo: "orbit/gadgets", LastSeq: 2}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			w, client, _, _ := repositoryRig(t, map[string]bool{})
			fact := intake.DispatchIssue{Key: "LEGION-305", Seq: 1, Status: "todo", Title: "new", Rank: "A", HandedOver: true, ResolvedRepo: tc.now.ResolvedRepo}
			client.mu.Lock()
			client.failing = map[string]error{"LEGION-305": &dispatch.TransientError{Err: errors.New("Dispatch answered 502 to the read of the issue's row")}}
			client.mu.Unlock()
			if _, err := w.prepareRepository(ctx, fact); err == nil {
				t.Fatal("the delivery whose read of Dispatch failed was prepared, want it retried")
			}
			client.mu.Lock()
			client.failing = nil
			client.issues = map[string]dispatch.Issue{"LEGION-305": tc.now}
			client.mu.Unlock()
			prepared, err := prepareAsDelivered(t, w, fact)
			if err != nil {
				t.Fatal(err)
			}
			engine := workflow.New(w.records, workflow.Config{Project: "LEGION", Repositories: w, Steps: config.DesignGateOff.Steps()}, quietLogger(), workflowtest.Core)
			admission := admit.New(w.records, engine, 1, "LEGION", quietLogger())
			if _, err := intake.ApplyFact(ctx, w.pool, "test", "handover", prepared, engine, admission); err != nil {
				t.Fatal(err)
			}
			if got := recordedIssue(t, w, "LEGION-305"); (got != nil) != tc.admitted {
				t.Fatalf("LEGION-305 = %+v, want recorded %t", got, tc.admitted)
			}
		})
	}
}

func TestALateFirstDeliveryOfAnAdmissionEventIsPreparedAsDispatchNowShowsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, client, _, _ := repositoryRig(t, map[string]bool{})
	engine := workflow.New(w.records, workflow.Config{Project: "LEGION", Repositories: w, Steps: config.DesignGateOff.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(w.records, engine, 1, "LEGION", quietLogger())
	client.issue = dispatch.Issue{Key: "LEGION-307", Status: "backlog", Title: "new", Rank: "A", ResolvedRepo: "acme/widgets", LastSeq: 2}
	withdrawal := intake.DispatchIssue{Key: "LEGION-307", Seq: 2, Status: "backlog", Title: "new", Rank: "A", ResolvedRepo: "acme/widgets"}
	late := intake.DispatchIssue{Key: "LEGION-307", Seq: 1, Status: "todo", Title: "new", Rank: "A", HandedOver: true, ResolvedRepo: "acme/widgets"}
	for _, delivery := range []struct {
		id    string
		event intake.DispatchIssue
	}{{"withdrawal", withdrawal}, {"late-handover", late}} {
		prepared, err := w.prepareRepository(ctx, delivery.event)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := intake.ApplyFact(ctx, w.pool, "test", delivery.id, prepared, engine, admission); err != nil {
			t.Fatal(err)
		}
	}
	if got := recordedIssue(t, w, "LEGION-307"); got != nil {
		t.Fatalf("LEGION-307 = %+v, want nothing recorded: the person withdrew it before its hand-over reached the daemon", got)
	}
}

func TestAViewPreparedBeforeTheIssueWasRecordedNeverAppliesToItsRecord(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		releasedFirst bool
	}{
		{"an event's view, release_children recording the issue first", true},
		{"release_children's view, an event recording the issue first", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			w, client, _, _ := repositoryRig(t, map[string]bool{})
			engine := workflow.New(w.records, workflow.Config{Project: "LEGION", Repositories: w, Steps: config.DesignGateOff.Steps()}, quietLogger(), workflowtest.Core)
			admission := admit.New(w.records, engine, 1, "LEGION", quietLogger())
			apply := func(id string, fact intake.DispatchIssue) {
				t.Helper()
				if _, err := intake.ApplyFact(ctx, w.pool, "test", id, fact, engine, admission); err != nil {
					t.Fatal(err)
				}
			}
			atSix := dispatch.Issue{Key: "LEGION-308", Status: "todo", Title: "new", Rank: "A", HandedOver: true, ResolvedRepo: "acme/widgets", LastSeq: 6}
			var stale intake.DispatchIssue
			if tc.releasedFirst {
				client.issue = dispatch.Issue{Key: "LEGION-308", Status: "backlog", Title: "new", Rank: "A", ResolvedRepo: "acme/widgets", LastSeq: 7}
				handOver := intake.DispatchIssue{Key: "LEGION-308", Seq: 5, Status: "todo", Title: "new", Rank: "A", HandedOver: true, ResolvedRepo: "acme/widgets"}
				var err error
				if stale, err = w.prepareRepository(ctx, handOver); err != nil {
					t.Fatal(err)
				}
				released, err := w.prepareObserved(ctx, intake.ObservedIssue(atSix))
				if err != nil {
					t.Fatal(err)
				}
				apply("release", released)
			} else {
				var err error
				if stale, err = w.prepareObserved(ctx, intake.ObservedIssue(dispatch.Issue{Key: "LEGION-308", Status: "todo", Title: "renamed", Rank: "A", HandedOver: true, ResolvedRepo: "acme/widgets", LastSeq: 7})); err != nil {
					t.Fatal(err)
				}
				client.issue = atSix
				handOver := intake.DispatchIssue{Key: "LEGION-308", Seq: 6, Status: "todo", Title: "new", Rank: "A", HandedOver: true, ResolvedRepo: "acme/widgets"}
				event, err := w.prepareRepository(ctx, handOver)
				if err != nil {
					t.Fatal(err)
				}
				apply("handover", event)
			}
			before := recordedIssue(t, w, "LEGION-308")
			if before == nil || before.LastDispatchSeq != 6 {
				t.Fatalf("LEGION-308 = %+v, want it recorded at sequence 6", before)
			}
			apply("stale-view", stale)
			after := recordedIssue(t, w, "LEGION-308")
			if after.LastDispatchSeq != 6 || after.Status != before.Status || after.DispatchStatus != before.DispatchStatus || after.Title != before.Title {
				t.Fatalf("LEGION-308 = %+v after the view prepared before it was recorded, want it as recorded: %+v", after, before)
			}
		})
	}
}

func withReads(change func(*repositoryReadBounds)) func(*workflowRuntime) {
	return func(w *workflowRuntime) {
		reads := w.reads()
		change(&reads)
		w.readBounds = &reads
	}
}

func quickInstallReads(w *workflowRuntime) {
	withReads(func(reads *repositoryReadBounds) {
		reads.retry.Initial, reads.retry.Max = 20*time.Millisecond, 40*time.Millisecond
	})(w)
}

func recordsOn(w *workflowRuntime, repo string) bool {
	_, recorded := w.repositories.lookup(repo)
	return recorded
}

func repositoryNotes(t *testing.T, w *workflowRuntime, key string) []string {
	t.Helper()
	rows, err := w.pool.Query(context.Background(), "select payload->>'body' from outbox where issue = $1 and kind = 'dispatch_message'", key)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var notes []string
	for rows.Next() {
		var note string
		if err := rows.Scan(&note); err != nil {
			t.Fatal(err)
		}
		notes = append(notes, note)
	}
	return notes
}

func TestARepositoryWhoseInstallationReadFailedIsServedOnceARetryReadsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	installs := &installations{}
	installs.setFailing(errors.New("read whether the implement App is installed on zeta/tools failed (403)"), "implement zeta/tools")
	refresher := newRefresherFake()
	w, client, installs, stream := repositoryRigWith(t, installs, quickInstallReads, refresher.install)
	if !recordsOn(w, "acme/widgets") {
		t.Fatal("acme/widgets is not recorded on, want it recorded on beside the repository whose read failed")
	}
	if entry := w.repositories.entryOf("zeta/tools"); entry.answered() || !strings.Contains(entry.readError, "the implement App's installation on zeta/tools could not be read") {
		t.Fatalf("zeta/tools' entry = %+v, want it unanswered for its failed read", entry)
	}
	for range 2 {
		reads := installs.reads("implement zeta/tools")
		refresher.tick(t)
		if got := installs.reads("implement zeta/tools"); got <= reads {
			t.Fatalf("zeta/tools' installation read %d times after a run of the refresher of its own, want more than the %d before it", got, reads)
		}
	}
	if recordsOn(w, "zeta/tools") {
		t.Fatal("zeta/tools recorded on while its read still fails")
	}

	engine, admission := rigHandlers(w)
	client.issue = dispatch.Issue{Key: "LEGION-301", Status: "todo", Title: "new", Rank: "A", HandedOver: true, ResolvedRepo: "zeta/tools", LastSeq: 1}
	client.mu.Lock()
	client.listed = []dispatch.IssueSummary{{Key: "LEGION-301", Status: "todo", Title: "new", Rank: "A", HandedOver: true, ResolvedRepo: "zeta/tools", LastSeq: 1}}
	client.mu.Unlock()
	fact := intake.DispatchIssue{Key: "LEGION-301", Seq: 1, Status: "todo", Title: "new", Rank: "A", HandedOver: true, ResolvedRepo: "zeta/tools"}
	prepared, err := w.prepareRepository(ctx, fact)
	if err != nil {
		t.Fatalf("prepare LEGION-301 on zeta/tools = %v, want it prepared to be applied and acknowledged", err)
	}
	if _, err := intake.ApplyFact(ctx, w.pool, "test", "todo-1", prepared, engine, admission); err != nil {
		t.Fatal(err)
	}
	if got := recordedIssue(t, w, "LEGION-301"); got != nil {
		t.Fatalf("LEGION-301 recorded as %+v while zeta/tools' read fails", got)
	}
	if notes := repositoryNotes(t, w, "LEGION-301"); len(notes) != 0 {
		t.Fatalf("notes on LEGION-301 = %q while it is held, want none", notes)
	}

	refresher.settle(t)
	installs.setFailing(nil, "implement zeta/tools")
	refresher.tick(t)
	if !recordsOn(w, "zeta/tools") {
		t.Fatalf("zeta/tools not recorded on after the refresher's next run once GitHub answers (entry %+v)", w.repositories.entryOf("zeta/tools"))
	}
	installs.setFailing(errors.New("GitHub answered 502"), "review acme/widgets")
	if _, err := w.prepareLive(ctx, ghrepo.MustParse("acme/widgets"), w.onceRecordedBranches(ctx)); err == nil {
		t.Fatal("the preparation of acme/widgets whose review App read failed answered, want its failure")
	}
	if !recordsOn(w, "acme/widgets") {
		t.Fatalf("acme/widgets no longer recorded on once its read failed (entry %+v), want it kept on its last answer", w.repositories.entryOf("acme/widgets"))
	}
	if bad := w.badAnswers(); len(bad) != 1 || !strings.HasPrefix(bad[0], "acme/widgets: ") {
		t.Fatalf("bad answers = %q, want acme/widgets alone", bad)
	}
	if filters := githubFilterSubjects(t, stream); !slices.Contains(filters, "notifications.github.zeta.tools.pr.>") || !slices.Contains(filters, "notifications.github.acme.widgets.pr.>") {
		t.Fatalf("GitHub filters = %v, want acme/widgets and zeta/tools heard", filters)
	}
	if got := recordedIssue(t, w, "LEGION-301"); got == nil || got.Repo != "zeta/tools" {
		t.Fatalf("LEGION-301 = %+v, want it admitted on zeta/tools with no one moving it", got)
	}
	if notes := repositoryNotes(t, w, "LEGION-301"); len(notes) != 0 {
		t.Fatalf("notes on LEGION-301 = %q, want none: it was left, then recovered", notes)
	}

	installs.setFailing(nil, "review acme/widgets")
	refresher.tick(t)
	if bad := w.badAnswers(); len(bad) != 0 {
		t.Fatalf("bad answers after the refresher read acme/widgets again = %q, want none", bad)
	}
	reads := installs.reads("review acme/widgets")
	refresher.run(t, 10*w.reads().retry.Max)
	if got := installs.reads("review acme/widgets"); got != reads {
		t.Fatalf("acme/widgets read %d times more once GitHub answered, want the reads again to stop", got-reads)
	}
	if armed := refresher.settle(t); len(armed) != 0 {
		t.Fatalf("the refresher armed the waits %v once GitHub answered for acme/widgets, want none: nothing is left to read again", armed)
	}
}

func TestANotInstalledRepositoryIsReadAgainAtTheNextPreparation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	installs := &installations{missing: map[string]bool{"review acme/widgets": true}}
	installs.setFailing(&appauth.TransientError{Err: errors.New("GitHub answered 502")}, "review zeta/tools")
	w, client, installs, _ := repositoryRigWith(t, installs)
	engine, admission := rigHandlers(w)
	if entry := w.repositories.entryOf("zeta/tools"); entry.readError == "" || len(entry.missing()) != 0 {
		t.Fatalf("zeta/tools' entry = %+v, want its failed read and no App named missing", entry)
	}
	if entry := w.repositories.entryOf("acme/widgets"); entry.readError != "" || !slices.Equal(entry.missing(), []appauth.AppRole{appauth.Review}) {
		t.Fatalf("acme/widgets' entry = %+v, want its review App named missing and no failed read", entry)
	}
	if bad := w.badAnswers(); len(bad) != 2 || bad[0] != "acme/widgets: the review App is not installed on acme/widgets" || !strings.HasPrefix(bad[1], "zeta/tools: ") {
		t.Fatalf("bad answers = %q, want acme/widgets' missing App and zeta/tools' failed read, each read again", bad)
	}
	reads := installs.reads("review acme/widgets")

	issue, fact := handedOver("LEGION-311", "acme/widgets", 1)
	client.issue = issue
	installs.setMissing(false, "review acme/widgets")
	prepared, err := prepareAsDelivered(t, w, fact)
	if err != nil {
		t.Fatalf("prepare LEGION-311 once the App is installed = %v, want its preparation to read the installation again", err)
	}
	if got := installs.reads("review acme/widgets"); got <= reads {
		t.Fatalf("the preparation made %d reads of the review App's installation, want it read again", got-reads)
	}
	if _, err := intake.ApplyFact(ctx, w.pool, "test", "todo-311", prepared, engine, admission); err != nil {
		t.Fatal(err)
	}
	if got := recordedIssue(t, w, "LEGION-311"); got == nil || got.Repo != "acme/widgets" {
		t.Fatalf("LEGION-311 = %+v, want it admitted on acme/widgets with no restart", got)
	}
}

func TestABootListingsRootOnARepositoryWhoseReadFailedIsAdmittedOnceItIsServed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	installs := &installations{missing: map[string]bool{"review acme/widgets": true}}
	installs.setFailing(errors.New("read whether the implement App is installed on zeta/tools failed (403)"), "implement zeta/tools")
	w, client, installs, _ := repositoryRigWith(t, installs, quickInstallReads)
	rigHandlers(w)
	w.bootID = "listing-boot"
	client.mu.Lock()
	client.listed = []dispatch.IssueSummary{
		{Key: "LEGION-401", ResolvedRepo: "zeta/tools", Title: "on the unread repository", Status: "todo", Rank: "A", HandedOver: true, LastSeq: 1},
		{Key: "LEGION-402", ResolvedRepo: "acme/widgets", Title: "on the repository missing an App", Status: "todo", Rank: "B", HandedOver: true, LastSeq: 1},
	}
	client.mu.Unlock()
	client.issue = dispatch.Issue{Key: "LEGION-401", ResolvedRepo: "zeta/tools", Title: "on the unread repository", Status: "todo", Rank: "A", HandedOver: true, LastSeq: 1}
	if err := w.reconcile(ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if got := recordedIssue(t, w, "LEGION-401"); got != nil {
		t.Fatalf("LEGION-401 recorded as %+v while zeta/tools' read fails", got)
	}
	if notes := repositoryNotes(t, w, "LEGION-401"); len(notes) != 0 {
		t.Fatalf("notes on LEGION-401 = %q while it is held, want none", notes)
	}
	assertUnprovedBootRepositoryHold(t, w, "LEGION-402")
	applyGivenUpBootSnapshots(t, w, map[string]int64{"LEGION-402": 1})
	testwait.Eventually(t, "LEGION-402 refused by the recovery, naming the App acme/widgets lacks", func() bool {
		notes := repositoryNotes(t, w, "LEGION-402")
		return len(notes) == 1 && strings.Contains(notes[0], "the review App is not installed on acme/widgets")
	})

	installs.setFailing(nil, "implement zeta/tools")
	waitUntilBootRepositoryReady(t, w, "zeta/tools")
	assertUnprovedBootRepositoryHold(t, w, "LEGION-401")
	applyGivenUpBootSnapshots(t, w, map[string]int64{"LEGION-401": 1})
	testwait.Eventually(t, "LEGION-401 admitted on zeta/tools", func() bool {
		got := recordedIssue(t, w, "LEGION-401")
		return got != nil && got.Repo == "zeta/tools"
	})
	if notes := repositoryNotes(t, w, "LEGION-401"); len(notes) != 0 {
		t.Fatalf("notes on LEGION-401 = %q, want none: it was held, then admitted", notes)
	}
	testwait.Eventually(t, "nothing left unread or to recover", func() bool { return len(w.recoveringReasons()) == 0 && len(w.unreadReasons()) == 0 })
	if got := recordedIssue(t, w, "LEGION-402"); got != nil {
		t.Fatalf("LEGION-402 recorded as %+v, want it left refused", got)
	}
	if notes := repositoryNotes(t, w, "LEGION-402"); len(notes) != 1 {
		t.Fatalf("notes on LEGION-402 = %q, want its one refusal", notes)
	}
}

func within(bound time.Duration, condition func() bool) bool {
	return testwait.Holds(bound, testwait.Poll, condition)
}

func TestAnUnreadEventIsAcknowledgedSoTheBootAdmitsRootsOnServedRepositories(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	installs := &installations{}
	installs.setFailing(errors.New("read whether the implement App is installed on zeta/tools failed (403)"), "implement zeta/tools")
	w, client, installs, _, js := repositoryRigJS(t, installs, quickInstallReads)
	engine, admission := rigHandlers(w)
	w.bootID, w.holdPollInterval = "held-event-boot", 10*time.Millisecond
	failing, served := dispatch.Issue{Key: "LEGION-501", ResolvedRepo: "zeta/tools", Title: "LEGION-501", Status: "todo", Rank: "A", HandedOver: true, LastSeq: 1},
		dispatch.Issue{Key: "LEGION-502", ResolvedRepo: "acme/widgets", Title: "LEGION-502", Status: "todo", Rank: "B", HandedOver: true, LastSeq: 1}
	client.mu.Lock()
	client.issues = map[string]dispatch.Issue{failing.Key: failing, served.Key: served}
	client.listed = []dispatch.IssueSummary{
		{Key: failing.Key, ResolvedRepo: failing.ResolvedRepo, Title: failing.Title, Status: "todo", Rank: "A", HandedOver: true, LastSeq: 1},
		{Key: served.Key, ResolvedRepo: served.ResolvedRepo, Title: served.Title, Status: "todo", Rank: "B", HandedOver: true, LastSeq: 1},
	}
	client.mu.Unlock()
	repo := "zeta/tools"
	if _, err := js.Publish(ctx, "notifications.dispatch.issue.LEGION-501.issue.updated",
		client.events.shelve(t, retainedIssueEnvelope(t, failing.Key, 501, 1, "todo", map[string]string{"kind": "user", "id": "a-person"}, &repo))); err != nil {
		t.Fatal(err)
	}
	if err := w.reconcile(ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !admission.Held() {
		t.Fatal("the boot's admission holds nothing for the consumer, want the listing held for the event still on the stream")
	}
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- w.consumers.Run(run, engine, admission) }()
	polled := make(chan struct{})
	go func() { w.pollHoldRelease(run); close(polled) }()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the consumers to return after the cancel", done)
		testwait.Receive(t, "the hold-release poller to return after the cancel", polled)
	})

	if !within(10*time.Second, func() bool { return recordedIssue(t, w, served.Key) != nil }) {
		position, _ := w.consumers.DispatchPosition(ctx)
		t.Fatalf("%s on served acme/widgets not admitted while zeta/tools' read fails: admission held %t, consumer at %+v", served.Key, admission.Held(), position)
	}
	if got := recordedIssue(t, w, failing.Key); got != nil {
		t.Fatalf("%s recorded as %+v while zeta/tools' read fails", failing.Key, got)
	}
	if notes := repositoryNotes(t, w, failing.Key); len(notes) != 0 {
		t.Fatalf("notes on %s = %q while it is held, want none", failing.Key, notes)
	}

	installs.setFailing(nil, "implement zeta/tools")
	testwait.Eventually(t, failing.Key+" admitted on zeta/tools", func() bool {
		got := recordedIssue(t, w, failing.Key)
		return got != nil && got.Repo == "zeta/tools"
	})
}

func TestARecoveryRecordsChildrenParentsFirst(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), "implement zeta/tools")
	w, client, installs, _ := repositoryRigWith(t, installs, quickInstallReads)
	engine, admission := rigHandlers(w)
	w.bootID = "parents-first-boot"
	root := dispatch.Issue{Key: "LEGION-98", ResolvedRepo: "acme/widgets", Title: "root", Status: "todo", Rank: "A", HandedOver: true, LastSeq: 1}
	parent := dispatch.Issue{Key: "LEGION-99", ResolvedRepo: "zeta/tools", Title: "parent", Status: "todo", Rank: "B", Parent: new(root.Key), LastSeq: 1}
	child := dispatch.Issue{Key: "LEGION-100", ResolvedRepo: "zeta/tools", Title: "child", Status: "todo", Rank: "C", Parent: new(parent.Key), LastSeq: 1}
	client.mu.Lock()
	client.issues = map[string]dispatch.Issue{root.Key: root, parent.Key: parent, child.Key: child}
	client.mu.Unlock()
	prepared, err := prepareAsDelivered(t, w, intake.DispatchIssue{Key: root.Key, Seq: 1, Status: "todo", Title: "root", Rank: "A", HandedOver: true, ResolvedRepo: "acme/widgets"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := intake.ApplyFact(ctx, w.pool, "test", "root-todo", prepared, engine, admission); err != nil {
		t.Fatal(err)
	}
	if got := recordedIssue(t, w, root.Key); got == nil {
		t.Fatalf("%s not admitted on acme/widgets", root.Key)
	}
	client.mu.Lock()
	client.listed = []dispatch.IssueSummary{
		{Key: child.Key, ResolvedRepo: "zeta/tools", Title: "child", Status: "todo", Rank: "C", Parent: child.Parent, LastSeq: 1},
		{Key: parent.Key, ResolvedRepo: "zeta/tools", Title: "parent", Status: "todo", Rank: "B", Parent: parent.Parent, LastSeq: 1},
	}
	client.mu.Unlock()
	if err := w.reconcile(ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	for _, key := range []string{parent.Key, child.Key} {
		if got := recordedIssue(t, w, key); got != nil {
			t.Fatalf("%s recorded as %+v while zeta/tools' read fails", key, got)
		}
	}

	installs.setFailing(nil, "implement zeta/tools")
	waitUntilBootRepositoryReady(t, w, "zeta/tools")
	assertUnprovedBootRepositoryHold(t, w, parent.Key, child.Key)
	applyGivenUpBootSnapshots(t, w, map[string]int64{parent.Key: 1, child.Key: 1})
	if !within(10*time.Second, func() bool {
		got := recordedIssue(t, w, child.Key)
		return got != nil && got.Tree == root.Key
	}) {
		t.Fatalf("%s = %+v and %s = %+v once zeta/tools is served, want both recorded in %s's tree", parent.Key, recordedIssue(t, w, parent.Key), child.Key, recordedIssue(t, w, child.Key), root.Key)
	}
	if got := recordedIssue(t, w, parent.Key); got == nil || got.Tree != root.Key {
		t.Fatalf("%s = %+v, want it recorded in %s's tree", parent.Key, got, root.Key)
	}
}

func TestASlowButAnsweringGitHubIsServedOnARefresh(t *testing.T) {
	t.Parallel()
	installs := &installations{delay: 600 * time.Millisecond}
	installs.setFailing(errors.New("GitHub answered 502"), "implement zeta/tools")
	w, _, installs, _ := repositoryRigWith(t, installs, quickInstallReads, withReads(func(reads *repositoryReadBounds) {
		reads.attempt = 2 * time.Second
	}), func(w *workflowRuntime) {
		calls := productionAppCalls()
		calls.attempt = 500 * time.Millisecond
		w.appCalls = &calls
	})
	if recordsOn(w, "zeta/tools") {
		t.Fatal("zeta/tools served at boot while its read fails")
	}
	installs.setFailing(nil, "implement zeta/tools")
	if !within(10*time.Second, func() bool { return recordsOn(w, "zeta/tools") }) {
		t.Fatalf("zeta/tools not served after %d slow reads, want it served once GitHub answers", installs.reads("implement zeta/tools"))
	}
}

func (d *repositoryDispatch) show(issues ...dispatch.Issue) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.issues == nil {
		d.issues = map[string]dispatch.Issue{}
	}
	for _, issue := range issues {
		d.issues[issue.Key] = issue
		summary := dispatch.IssueSummary{Key: issue.Key, Title: issue.Title, Status: issue.Status, Parent: issue.Parent, Rank: issue.Rank,
			HandedOver: issue.HandedOver, LastSeq: issue.LastSeq, ResolvedRepo: issue.ResolvedRepo}
		d.listed = slices.DeleteFunc(d.listed, func(listed dispatch.IssueSummary) bool { return listed.Key == issue.Key })
		d.listed = append(d.listed, summary)
	}
}

func deliver(t *testing.T, w *workflowRuntime, client *repositoryDispatch, issue dispatch.Issue) {
	t.Helper()
	applyEvent(t, w, issue, prepareEvent(t, w, client, issue))
}

func prepareEvent(t *testing.T, w *workflowRuntime, client *repositoryDispatch, issue dispatch.Issue) intake.DispatchIssue {
	t.Helper()
	client.show(issue)
	fact := intake.DispatchIssue{Key: issue.Key, Seq: issue.LastSeq, Type: "issue.updated", Status: issue.Status, Title: issue.Title, Rank: issue.Rank,
		Parent: intake.ParentKey(issue.Parent), HandedOver: issue.HandedOver, ResolvedRepo: issue.ResolvedRepo}
	prepared, err := prepareAsDelivered(t, w, fact)
	if err != nil {
		t.Fatal(err)
	}
	return prepared
}

func applyEvent(t *testing.T, w *workflowRuntime, issue dispatch.Issue, prepared intake.DispatchIssue) {
	t.Helper()
	if _, err := intake.ApplyFact(context.Background(), w.pool, "test", fmt.Sprintf("%s-%s-%d", issue.Key, issue.Status, issue.LastSeq), prepared, w.handlers...); err != nil {
		t.Fatal(err)
	}
	settleOwedPasses(t, w.pool, w.handlers...)
}

func issue(key, repo, status string, handed bool, parent string, seq int64) dispatch.Issue {
	shown := dispatch.Issue{Key: key, ResolvedRepo: repo, Title: key, Status: status, Rank: "A" + key, HandedOver: handed, LastSeq: seq}
	if parent != "" {
		shown.Parent = new(parent)
	}
	return shown
}

func liveRoot(t *testing.T, w *workflowRuntime, client *repositoryDispatch, key string) {
	t.Helper()
	deliver(t, w, client, issue(key, "acme/widgets", "todo", true, "", 1))
	if recordedIssue(t, w, key) == nil {
		t.Fatalf("%s not admitted on acme/widgets", key)
	}
}

func rowCount(t *testing.T, w *workflowRuntime, query string) int {
	t.Helper()
	var n int
	if err := w.pool.QueryRow(context.Background(), query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func serveAndRecover(t *testing.T, w *workflowRuntime, installs *installations) {
	t.Helper()
	installs.setFailing(nil, "implement zeta/tools")
	testwait.Eventually(t, "zeta/tools recorded on and recovered", func() bool {
		return recordsOn(w, "zeta/tools") && len(w.unreadReasons()) == 0 && len(w.recoveringReasons()) == 0
	})
}

func listedAgain(t *testing.T, client *repositoryDispatch) {
	t.Helper()
	listed := client.listingCount()
	testwait.Eventually(t, "a recovery listing after the last change", func() bool { return client.listingCount() > listed })
}

func waitUntilBootRepositoryReady(t *testing.T, w *workflowRuntime, repo string) {
	t.Helper()
	testwait.Eventually(t, repo+" ready after recovery", func() bool {
		return recordsOn(w, repo) && len(w.unreadReasons()) == 0 && len(w.recoveringReasons()) == 0
	})
}

func assertUnprovedBootRepositoryHold(t *testing.T, w *workflowRuntime, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if got := recordedIssue(t, w, key); got != nil || !w.admission.HoldsIssue(key) {
			t.Fatalf("repository recovery without Dispatch proof recorded %s as %+v, held=%t, want an unrecorded hold",
				key, got, w.admission.HoldsIssue(key))
		}
	}
}

func TestARepositoryUnreadAtBootIsRecoveredOnceServed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), "implement zeta/tools")
	refresher := newRefresherFake()
	w, client, installs, _ := repositoryRigWith(t, installs, quickInstallReads, refresher.install)
	rigHandlers(w)
	w.bootID = "recovery-boot"
	const tree, root, child, grandchild, epic, sub = "LEGION-1000", "LEGION-1001", "LEGION-1002", "LEGION-1003", "LEGION-1004", "LEGION-1005"
	client.show(
		issue(tree, "acme/widgets", "todo", true, "", 1),
		issue(root, "zeta/tools", "todo", true, "", 1),
		issue(child, "zeta/tools", "todo", false, tree, 1),
		issue(grandchild, "zeta/tools", "todo", false, child, 1),
		issue(epic, "zeta/tools", "in_progress", false, "", 1),
		issue(sub, "zeta/tools", "todo", false, epic, 1),
	)
	if err := w.reconcile(ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	assertUnprovedBootRepositoryHold(t, w, tree)
	applyGivenUpBootSnapshots(t, w, map[string]int64{tree: 1})
	if recordedIssue(t, w, tree) == nil {
		t.Fatalf("%s on served acme/widgets not admitted while zeta/tools' read fails", tree)
	}
	for _, key := range []string{root, child, grandchild, epic, sub} {
		if got := recordedIssue(t, w, key); got != nil {
			t.Fatalf("%s recorded as %+v while zeta/tools' read fails", key, got)
		}
	}
	notices := rowCount(t, w, "select count(*) from outbox where kind = 'controller_notice'")

	refresher.serveAndRecover(t, w, installs)
	assertUnprovedBootRepositoryHold(t, w, root, child, grandchild)
	applyGivenUpBootSnapshots(t, w, map[string]int64{root: 1, child: 1, grandchild: 1, epic: 1, sub: 1})
	if recordedIssue(t, w, root) == nil {
		t.Fatalf("%s, a labelled root on zeta/tools, not admitted once zeta/tools is served", root)
	}
	for _, key := range []string{child, grandchild} {
		if got := recordedIssue(t, w, key); got == nil || got.Tree != tree {
			t.Fatalf("%s = %+v once zeta/tools is served, want it recorded in %s's tree", key, got, tree)
		}
	}
	for _, key := range []string{epic, sub} {
		if got := recordedIssue(t, w, key); got != nil {
			t.Fatalf("%s, a person's issue, recorded as %+v, want it left as it is", key, got)
		}
	}
	listings, reads := client.listingCount(), installs.reads("implement zeta/tools")
	facts := rowCount(t, w, "select count(*) from processed_events")
	refresher.run(t, 10*w.reads().retry.Max)
	if got := client.listingCount(); got != listings {
		t.Fatalf("Dispatch listed %d times more once recovered, want none", got-listings)
	}
	if got := installs.reads("implement zeta/tools"); got != reads {
		t.Fatalf("zeta/tools read %d times more once recovered, want none", got-reads)
	}
	if got := rowCount(t, w, "select count(*) from processed_events"); got != facts {
		t.Fatalf("%d more facts applied once recovered, want none", got-facts)
	}
	if got := rowCount(t, w, "select count(*) from outbox where kind = 'controller_notice'"); got != notices {
		t.Fatalf("%d controller notices queued by the recovery, want none", got-notices)
	}
	if armed := refresher.settle(t); len(armed) != 0 {
		t.Fatalf("the refresher armed the waits %v once recovered, want none: nothing is left to recover", armed)
	}
}

func TestEventsDuringAnOutageEndWhereTheyWouldHaveServed(t *testing.T) {
	t.Parallel()
	installs := &installations{missing: map[string]bool{"review zeta/tools": true}}
	w, client, installs, _ := repositoryRigWith(t, installs, quickInstallReads)
	rigHandlers(w)
	const handed, withdrawn, prepared404 = "LEGION-1100", "LEGION-1101", "LEGION-1102"
	z := issue(prepared404, "zeta/tools", "todo", true, "", 1)
	client.show(z)
	prepared, err := prepareAsDelivered(t, w, intake.DispatchIssue{Key: z.Key, Seq: 1, Status: "todo", Title: z.Title, Rank: z.Rank, HandedOver: true, ResolvedRepo: "zeta/tools"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prepared.RepositoryRefusal, "the review App is not installed on zeta/tools") {
		t.Fatalf("%s's prepared refusal = %q, want the review App zeta/tools lacks", z.Key, prepared.RepositoryRefusal)
	}
	installs.setFailing(errors.New("GitHub answered 502"), "implement zeta/tools")
	testwait.Eventually(t, "a refresher read of zeta/tools meeting the outage", func() bool {
		return strings.Contains(w.repositories.entryOf("zeta/tools").readError, "the implement App's installation on zeta/tools could not be read")
	})
	installs.setMissing(false, "review zeta/tools")
	deliver(t, w, client, issue(handed, "zeta/tools", "todo", true, "", 1))
	if !w.repositoryUnread("zeta/tools") {
		t.Fatal("zeta/tools is not unread after the preparation whose installation read failed")
	}
	if _, err := intake.ApplyFact(context.Background(), w.pool, "test", z.Key+"-todo-1", prepared, w.handlers...); err != nil {
		t.Fatal(err)
	}
	deliver(t, w, client, issue(withdrawn, "zeta/tools", "todo", true, "", 1))
	deliver(t, w, client, issue(withdrawn, "zeta/tools", "backlog", true, "", 2))
	for _, key := range []string{handed, withdrawn, prepared404} {
		if got := recordedIssue(t, w, key); got != nil {
			t.Fatalf("%s recorded as %+v while zeta/tools' read fails", key, got)
		}
	}

	listedAgain(t, client)
	serveAndRecover(t, w, installs)
	for _, key := range []string{handed, prepared404} {
		if recordedIssue(t, w, key) == nil {
			t.Fatalf("%s not admitted once zeta/tools is served", key)
		}
	}
	if got := recordedIssue(t, w, withdrawn); got != nil {
		t.Fatalf("%s, moved to backlog during the outage, recorded as %+v", withdrawn, got)
	}
	deliver(t, w, client, issue(withdrawn, "zeta/tools", "todo", true, "", 3))
	if got := recordedIssue(t, w, withdrawn); got == nil || got.LastDispatchSeq != 3 {
		t.Fatalf("%s = %+v after its move to todo, want it admitted at that move", withdrawn, got)
	}
	for _, key := range []string{handed, withdrawn} {
		if notes := repositoryNotes(t, w, key); len(notes) != 0 {
			t.Fatalf("notes on %s = %q, want none", key, notes)
		}
	}
	if notes := repositoryNotes(t, w, prepared404); len(notes) != 1 || !strings.Contains(notes[0], "the review App is not installed on zeta/tools") {
		t.Fatalf("notes on %s = %q, want the one refusal its preparation read", prepared404, notes)
	}
}

func TestAChildOnAServedRepositoryUnderAnUnreadParentIsRecovered(t *testing.T) {
	t.Parallel()
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), "implement zeta/tools")
	w, client, installs, _ := repositoryRigWith(t, installs, quickInstallReads)
	rigHandlers(w)
	const root, parent, child = "LEGION-1200", "LEGION-1201", "LEGION-1202"
	liveRoot(t, w, client, root)
	deliver(t, w, client, issue(parent, "zeta/tools", "todo", false, root, 1))
	deliver(t, w, client, issue(child, "acme/widgets", "todo", false, parent, 1))
	for _, key := range []string{parent, child} {
		if got := recordedIssue(t, w, key); got != nil {
			t.Fatalf("%s recorded as %+v while zeta/tools' read fails", key, got)
		}
	}
	serveAndRecover(t, w, installs)
	for _, key := range []string{parent, child} {
		if got := recordedIssue(t, w, key); got == nil || got.Tree != root {
			t.Fatalf("%s = %+v once zeta/tools is served, want it recorded in %s's tree", key, got, root)
		}
	}
}

func TestARecoveryWhoseListingFailsIsTriedAgain(t *testing.T) {
	t.Parallel()
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), "implement zeta/tools")
	refresher := newRefresherFake()
	w, client, installs, _ := repositoryRigWith(t, installs, quickInstallReads, refresher.install)
	rigHandlers(w)
	const key = "LEGION-1300"
	refresher.tick(t)
	deliver(t, w, client, issue(key, "zeta/tools", "todo", true, "", 1))
	refresher.tick(t)
	client.mu.Lock()
	client.listFailures = 1
	client.mu.Unlock()
	installs.setFailing(nil, "implement zeta/tools")
	refresher.tick(t)
	client.mu.Lock()
	left := client.listFailures
	client.mu.Unlock()
	if left != 0 {
		t.Fatal("the listing that fails was never read, want it read and then read again")
	}
	if got := recordedIssue(t, w, key); got != nil || len(w.unreadReasons())+len(w.recoveringReasons()) == 0 {
		t.Fatalf("%s recorded as %+v, unread %q and to recover %q after the failed listing, want it unrecorded and zeta/tools still to recover",
			key, got, w.unreadReasons(), w.recoveringReasons())
	}
	listings := client.listingCount()
	refresher.tick(t)
	if client.listingCount() == listings || recordedIssue(t, w, key) == nil {
		t.Fatalf("%s not admitted by the listing the refresher's backoff read after the failed one", key)
	}
	if unread, recovering := w.unreadReasons(), w.recoveringReasons(); len(unread)+len(recovering) != 0 {
		t.Fatalf("unread %q and to recover %q once %s is admitted, want nothing", unread, recovering, key)
	}
	listings = client.listingCount()
	refresher.run(t, 10*w.reads().retry.Max)
	if got := client.listingCount(); got != listings {
		t.Fatalf("Dispatch listed %d times more once recovered, want none", got-listings)
	}
	if armed := refresher.settle(t); len(armed) != 0 {
		t.Fatalf("the refresher armed the waits %v once recovered, want none: nothing is left to recover", armed)
	}
}

func TestARecoveryWhileTheConsumerIsBehindAdmitsOnceItCatchesUp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), "implement zeta/tools")
	w, client, installs, _, js := repositoryRigJS(t, installs, quickInstallReads)
	engine, admission := rigHandlers(w)
	w.bootID, w.holdPollInterval = "behind-boot", 10*time.Millisecond
	startFixtureRankReader(t, w)
	const first, second, unrelated = "LEGION-1400", "LEGION-1401", "LEGION-1499"
	client.show(issue(unrelated, "acme/widgets", "backlog", false, "", 1))
	repo := "acme/widgets"
	if _, err := js.Publish(ctx, "notifications.dispatch.issue."+unrelated+".issue.updated",
		client.events.shelve(t, retainedIssueEnvelope(t, unrelated, 1499, 1, "backlog", map[string]string{"kind": "user", "id": "a-person"}, &repo))); err != nil {
		t.Fatal(err)
	}
	deliver(t, w, client, issue(first, "zeta/tools", "todo", true, "", 1))
	serveAndRecover(t, w, installs)
	if !admission.Held() || recordedIssue(t, w, first) != nil {
		t.Fatalf("admission held %t, %s recorded %t; want the recovery held for the consumer behind the stream", admission.Held(), first, recordedIssue(t, w, first) != nil)
	}
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- w.consumers.Run(run, engine, admission) }()
	polled := make(chan struct{})
	go func() { w.pollHoldRelease(run); close(polled) }()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the consumers to return after the cancel", done)
		testwait.Receive(t, "the hold-release poller to return after the cancel", polled)
	})
	testwait.Eventually(t, first+" admitted once the consumer caught up", func() bool {
		return recordedIssue(t, w, first) != nil && slices.Contains(slotHolders(t, w.pool), first)
	})
	if n := rowCount(t, w, "select count(*) from slots where issue = '"+first+"'"); n != 1 {
		t.Fatalf("%s holds %d slots, want one", first, n)
	}

	installs.setFailing(errors.New("GitHub answered 502"), "implement orbit/gadgets")
	deliver(t, w, client, issue(second, "orbit/gadgets", "todo", true, "", 1))
	if got := recordedIssue(t, w, second); got != nil {
		t.Fatalf("%s recorded as %+v while orbit/gadgets' read fails", second, got)
	}
	installs.setFailing(nil, "implement orbit/gadgets")
	testwait.Eventually(t, second+" admitted by the second recovery", func() bool {
		return recordedIssue(t, w, second) != nil && slices.Contains(slotHolders(t, w.pool), second)
	})
}

func TestTheUnreadRepositoryBackoffDoublesToItsCapAndResets(t *testing.T) {
	t.Parallel()
	logs := &syncBuffer{}
	refresher := newRefresherFake()
	w, client, installs, _ := repositoryRigWith(t, &installations{}, withReads(func(reads *repositoryReadBounds) {
		reads.retry.Initial, reads.retry.Max = 10*time.Millisecond, 80*time.Millisecond
	}), refresher.install, func(w *workflowRuntime) {
		w.log = slog.New(slog.NewJSONHandler(logs, nil))
	})
	rigHandlers(w)
	installs.setFailing(errors.New("GitHub answered 502"), "implement orbit/gadgets")
	deliver(t, w, client, issue("LEGION-1450", "orbit/gadgets", "todo", true, "", 1))
	want := []time.Duration{10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond, 80 * time.Millisecond, 80 * time.Millisecond, 80 * time.Millisecond}
	for i, wait := range want {
		if got := refresher.tick(t); got != wait {
			t.Fatalf("the recovery's run %d of its own came %s after the one before it, want %s", i+1, got, wait)
		}
	}
	if got := recoveryRuns(t, logs); !slices.Equal(got, want) {
		t.Fatalf("the recovery's runs of its own waited %v, want %v", got, want)
	}

	installs.setFailing(nil, "implement orbit/gadgets")
	refresher.tick(t)
	if !recordsOn(w, "orbit/gadgets") || len(w.unreadReasons()) != 0 || len(w.recoveringReasons()) != 0 {
		t.Fatalf("orbit/gadgets recorded on %t, unread %q and to recover %q after the recovery's run once GitHub answers, want it recorded on and recovered",
			recordsOn(w, "orbit/gadgets"), w.unreadReasons(), w.recoveringReasons())
	}
	ran := len(recoveryRuns(t, logs))
	if armed := refresher.settle(t); len(armed) != 0 {
		t.Fatalf("the refresher armed the waits %v with nothing unread, want none", armed)
	}
	refresher.run(t, 10*w.reads().retry.Max)
	if got := len(recoveryRuns(t, logs)); got != ran {
		t.Fatalf("the recovery ran %d more times of its own with nothing unread, want none", got-ran)
	}
	installs.setFailing(errors.New("GitHub answered 502"), "implement orbit/tools")
	deliver(t, w, client, issue("LEGION-1451", "orbit/tools", "todo", true, "", 1))
	if got := refresher.tick(t); got != w.reads().retry.Initial {
		t.Fatalf("the first run of the recovery after orbit/tools was left unread came %s after it, want %s", got, w.reads().retry.Initial)
	}
	if got := recoveryRuns(t, logs); len(got) != ran+1 || got[ran] != w.reads().retry.Initial {
		t.Fatalf("the recovery's runs of its own after orbit/tools was left unread waited %v, want one of %s", got[ran:], w.reads().retry.Initial)
	}
}

func TestARecoveryWokenPastItsDueTimeKeepsItsBackoff(t *testing.T) {
	t.Parallel()
	const initial = 10 * time.Millisecond
	logs := &syncBuffer{}
	refresher := newRefresherFake()
	w, client, installs, _ := repositoryRigWith(t, &installations{}, withReads(func(reads *repositoryReadBounds) {
		reads.retry.Initial, reads.retry.Max = initial, 80*time.Millisecond
	}), refresher.install, func(w *workflowRuntime) {
		w.log = slog.New(slog.NewJSONHandler(logs, nil))
	})
	rigHandlers(w)
	installs.setFailing(errors.New("GitHub answered 502"), "implement orbit/gadgets")
	deliver(t, w, client, issue("LEGION-1452", "orbit/gadgets", "todo", true, "", 1))
	armed := refresher.settle(t)
	if len(w.unreadReasons()) == 0 || len(armed) != 1 {
		t.Fatalf("unread %q with the waits %v armed, want orbit/gadgets left unread and the recovery's first wait armed", w.unreadReasons(), armed)
	}
	release := client.holdListing()
	t.Cleanup(release)
	wake(w.recoverWake)
	testwait.Eventually(t, "the woken recovery's listing held", func() bool { return client.heldListingCount() == 1 })
	refresher.Set(refresher.Now().Add(5 * initial))
	if runs := recoveryRuns(t, logs); len(runs) != 0 {
		t.Fatalf("the recovery ran of its own (%v) before the woken run ended, so that run would not end past its due time", runs)
	}
	release()
	refresher.settle(t)
	if runs := recoveryRuns(t, logs); !slices.Equal(runs, []time.Duration{initial}) {
		t.Fatalf("the recovery's runs of its own once the woken run ended past their due time = %v, want the one then due, at once, having waited %s", runs, initial)
	}
	for range 3 {
		refresher.tick(t)
	}
	want := []time.Duration{initial, 2 * initial, 4 * initial, 8 * initial}
	if got := recoveryRuns(t, logs); !slices.Equal(got, want) {
		t.Fatalf("the recovery's runs of its own waited %v, want %v", got, want)
	}
}

const recoverAgainLine = "workflow: recovering again the issues of the repositories GitHub did not answer for"

func recoveryRuns(t *testing.T, logs *syncBuffer) []time.Duration {
	t.Helper()
	var waited []time.Duration
	for _, line := range loggedMessages(t, logs.String(), recoverAgainLine) {
		waited = append(waited, loggedDuration(t, line, "waited"))
	}
	return waited
}

func TestAZeroRetryingWaitsTheRetryItIsGiven(t *testing.T) {
	t.Parallel()
	retry := productionRepositoryReads().retry
	now := time.Now()
	var job retrying
	job.stand(true, now, retry)
	if want := now.Add(retry.Initial); !job.due.Equal(want) {
		t.Fatalf("a zero retrying whose cause stands is due at %s, want %s: the initial wait", job.due, want)
	}
	for _, want := range []time.Duration{2 * retry.Initial, 4 * retry.Initial, 8 * retry.Initial, 16 * retry.Initial, retry.Max, retry.Max} {
		job.ran(retry)
		job.stand(true, now, retry)
		if got := job.due.Sub(now); got != want {
			t.Fatalf("a job that ran of its own is due %s later, want %s: its wait doubled to its cap", got, want)
		}
	}
	job.stand(false, now, retry)
	job.stand(true, now, retry)
	if got := job.due.Sub(now); got != retry.Initial {
		t.Fatalf("a job whose cause went and came back is due %s later, want the initial %s", got, retry.Initial)
	}
}

func treeNotices(t *testing.T, w *workflowRuntime, tree string) []string {
	t.Helper()
	rows, err := w.pool.Query(context.Background(), "select payload::text from outbox where issue = $1 and kind = 'notice' order by id", tree)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var notices []string
	for rows.Next() {
		var notice string
		if err := rows.Scan(&notice); err != nil {
			t.Fatal(err)
		}
		notices = append(notices, notice)
	}
	return notices
}

func leftForRecovery(t *testing.T, w *workflowRuntime, child dispatch.Issue, tree, parent string) {
	t.Helper()
	if _, err := w.prepareObserved(context.Background(), intake.ObservedIssue(child)); err != nil {
		t.Fatal(err)
	}
	if !w.awaitRecovery(child.ResolvedRepo, tree, child.Key, parent) {
		t.Fatalf("release_children's wait for %s on %s was refused, want it held while %s is unread", child.Key, child.ResolvedRepo, child.ResolvedRepo)
	}
}

func TestAnIssueSilentForAnUnreadRepositoryIsRecoveredWhereverItResolvesThen(t *testing.T) {
	t.Parallel()
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), "implement zeta/tools")
	refresher := &heldRefresher{gate: make(chan struct{})}
	w, client, installs, _ := repositoryRigWith(t, installs, quickInstallReads, refresher.hold)
	const key = "LEGION-1500"
	deliver(t, w, client, issue(key, "zeta/tools", "todo", true, "", 1))
	if recordedIssue(t, w, key) != nil {
		t.Fatalf("%s recorded while zeta/tools' read fails", key)
	}
	refresher.park(t, w)
	client.show(issue(key, "acme/widgets", "todo", true, "", 1))
	installs.setFailing(nil, "implement zeta/tools")
	refresher.release(t, w)
	serveAndRecover(t, w, installs)
	if got := recordedIssue(t, w, key); got == nil || got.Repo != "acme/widgets" {
		t.Fatalf("%s = %+v once zeta/tools is recovered, want it admitted on acme/widgets, where it resolves now", key, got)
	}
}

func TestARecoveryListedBeforeGitHubAnswersRecordsTheIssueWhereItResolvesAfter(t *testing.T) {
	t.Parallel()
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), "implement zeta/tools")
	const key = "LEGION-1510"
	listing := &heldListing{key: key, repo: "zeta/tools", held: make(chan struct{}), release: make(chan struct{})}
	w, client, installs, _ := repositoryRigWith(t, installs, quickInstallReads, func(w *workflowRuntime) {
		listing.repositoryDispatch = w.dispatch.(*repositoryDispatch)
		w.dispatch = listing
	})
	release := sync.OnceFunc(func() { close(listing.release) })
	t.Cleanup(release)
	deliver(t, w, client, issue(key, "zeta/tools", "todo", true, "", 1))
	if recordedIssue(t, w, key) != nil {
		t.Fatalf("%s recorded while zeta/tools' read fails", key)
	}
	listing.armed.Store(true)
	select {
	case <-listing.held:
	case <-time.After(testwait.Bounded(t, time.Minute, time.Second)):
		t.Fatalf("no recovery listed %s on zeta/tools while GitHub failed for it", key)
	}
	client.show(issue(key, "acme/widgets", "todo", true, "", 1))
	installs.setFailing(nil, "implement zeta/tools")
	release()
	var got *record.Issue
	testwait.Eventually(t, key+" recorded once GitHub answers for zeta/tools", func() bool {
		got = recordedIssue(t, w, key)
		return got != nil
	})
	if got.Repo != "acme/widgets" {
		t.Fatalf("%s recorded on %s, want it on acme/widgets, where Dispatch resolves it once GitHub answers, and never on zeta/tools, where the listing read before the answer showed it", key, got.Repo)
	}
	testwait.Eventually(t, "zeta/tools recorded on and recovered", func() bool {
		return recordsOn(w, "zeta/tools") && len(w.unreadReasons()) == 0 && len(w.recoveringReasons()) == 0
	})
}

type heldListing struct {
	*repositoryDispatch
	key, repo     string
	armed         atomic.Bool
	held, release chan struct{}
}

func (d *heldListing) ListIssues(ctx context.Context, project string, statuses []string) ([]dispatch.IssueSummary, error) {
	issues, err := d.repositoryDispatch.ListIssues(ctx, project, statuses)
	shows := slices.ContainsFunc(issues, func(summary dispatch.IssueSummary) bool {
		return summary.Key == d.key && summary.ResolvedRepo == d.repo
	})
	if err != nil || !shows || !d.armed.CompareAndSwap(true, false) {
		return issues, err
	}
	close(d.held)
	select {
	case <-d.release:
	case <-ctx.Done():
	}
	return issues, nil
}

func TestARecoveryRecordsAnIssueOnAPairsFromThatItsRecordedToAnswersFor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const key, from, to = "LEGION-1530", "legacy/widgets", "acme/widgets"
	installs := &installations{missing: map[string]bool{"implement " + from: true, "review " + from: true}}
	w, client, _, _, _ := bootingRepositoryRig(t, installs, quickInstallReads, func(w *workflowRuntime) {
		w.repositories = newRepositories("LEGION", ghrepo.MustRenames(ghrepo.MustRename(from, to)))
	})
	w.bootID = "pair-from-boot"
	client.show(issue(key, from, "todo", true, "", 1))
	if err := w.reconcile(ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if got := recordedIssue(t, w, key); got != nil {
		t.Fatalf("%s recorded as %+v by the boot's listing, want it left for the recovery: the boot reads GitHub for no repository", key, got)
	}
	if !w.repositoryUnread(from) {
		t.Fatalf("%s is not left unread by the boot's listing (unread %q), want it left for the recovery", from, w.unreadReasons())
	}
	startRefresher(t, w)
	if !recordsOn(w, from) {
		t.Fatalf("no entry answers for %s once %s is recorded on, want the pair's `to` to answer for its `from`", from, to)
	}
	waitUntilBootRepositoryReady(t, w, from)
	assertUnprovedBootRepositoryHold(t, w, key)
	applyGivenUpBootSnapshots(t, w, map[string]int64{key: 1})
	var got *record.Issue
	if !within(10*time.Second, func() bool {
		got = recordedIssue(t, w, key)
		return got != nil && len(w.unreadReasons()) == 0 && len(w.recoveringReasons()) == 0
	}) {
		t.Fatalf("%s = %+v, unread %q, to recover %q; want it recorded on %s, and nothing left unread or to recover",
			key, got, w.unreadReasons(), w.recoveringReasons(), to)
	}
	if got.Repo != to {
		t.Fatalf("%s recorded on %s, want it on %s, the pair's `to`, whose entry answers for %s", key, got.Repo, to, from)
	}
}

func TestARecoveryRecordsAnIssueOnTheNameAnotherReadsRedirectRecorded(t *testing.T) {
	t.Parallel()
	github := newNamedGitHub(t, map[string]string{
		"acme/widgets": "acme/widgets@main", "zeta/tools": "zeta/tools@main", "orbit/gadgets": "orbit/gadgets@main",
		"stranger/old-tools": "301 stranger/tools", strangerRepo: strangerNamed + "@trunk",
	})
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), "implement "+strangerRepo, "implement "+strangerNamed)
	w, client, _, _, _ := bootingRepositoryRig(t, installs, quickInstallReads, func(w *workflowRuntime) {
		w.defaultBranches = newDefaultBranches(roleTokens{}, w.repositories, github.url, defaultBranchTTL, time.Now)
	})
	const a, b = "LEGION-1550", "LEGION-1551"
	deliver(t, w, client, issue(a, strangerRepo, "todo", true, "", 1))
	if got := recordedIssue(t, w, a); got != nil {
		t.Fatalf("%s recorded as %+v while %s's installation reads fail", a, got, strangerRepo)
	}
	deliver(t, w, client, issue(b, "stranger/old-tools", "todo", true, "", 1))
	if got := recordedIssue(t, w, b); got == nil || got.Repo != strangerNamed {
		t.Fatalf("%s = %+v, want it recorded on %s, the name GitHub redirects stranger/old-tools to", b, got, strangerNamed)
	}
	if !recordsOn(w, strangerRepo) {
		t.Fatalf("no entry answers for %s once GitHub's redirect from stranger/old-tools was read", strangerRepo)
	}
	w.recoveringMu.Lock()
	_, held := w.unread[strangerRepo]
	w.recoveringMu.Unlock()
	if !held {
		t.Fatalf("%s's marker is not held before the refresher starts (unread %q, to recover %q): %s's preparation drops only stranger/old-tools'",
			strangerRepo, w.unreadReasons(), w.recoveringReasons(), b)
	}
	startRefresher(t, w)
	if !within(10*time.Second, func() bool {
		got := recordedIssue(t, w, a)
		return got != nil && len(w.unreadReasons()) == 0 && len(w.recoveringReasons()) == 0
	}) {
		t.Fatalf("%s = %+v, unread %q, to recover %q; want it recorded on %s through the entry GitHub's redirect left, and nothing left unread or to recover",
			a, recordedIssue(t, w, a), w.unreadReasons(), w.recoveringReasons(), strangerNamed)
	}
	if got := recordedIssue(t, w, a); got.Repo != strangerNamed {
		t.Fatalf("%s recorded on %s, want it on %s, GitHub's spelling of the repository the entry answers with", a, got.Repo, strangerNamed)
	}
}

type heldRefresher struct {
	mu       sync.Mutex
	gate     chan struct{}
	opened   sync.Once
	armed    bool
	parked   bool
	released bool
}

func (h *heldRefresher) hold(w *workflowRuntime) {
	w.recheckAfter = func(d time.Duration) <-chan time.Time {
		h.mu.Lock()
		if h.released {
			h.mu.Unlock()
			return time.After(d)
		}
		if !h.armed || wakesWaiting(w) != 0 {
			h.mu.Unlock()
			return nil
		}
		h.parked = true
		h.mu.Unlock()
		<-h.gate
		return time.After(0)
	}
}

func wakesWaiting(w *workflowRuntime) int {
	return len(w.recoverWake) + len(w.rereadWake) + len(w.liveWake) + len(w.heardWake) + len(w.heldWake) + len(w.followWake)
}

func (h *heldRefresher) park(t *testing.T, w *workflowRuntime) {
	t.Helper()
	t.Cleanup(h.open)
	h.mu.Lock()
	h.armed = true
	wake(w.rereadWake)
	h.mu.Unlock()
	testwait.Eventually(t, "the refresher stopped with no job to run", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.parked
	})
}

func (h *heldRefresher) release(t *testing.T, w *workflowRuntime) {
	t.Helper()
	h.mu.Lock()
	waiting := wakesWaiting(w)
	h.released = true
	h.mu.Unlock()
	h.open()
	if waiting != 0 {
		t.Fatalf("%d wakes of the refresher came while it was parked, want none: the turn after the release would not be the first job it runs", waiting)
	}
}

func (h *heldRefresher) open() { h.opened.Do(func() { close(h.gate) }) }

func TestARecoveryTellsTheArchitectOfTheChildrenItDidNotRecord(t *testing.T) {
	t.Parallel()
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), "implement zeta/tools")
	refresher := newRefresherFake()
	w, client, installs, _ := repositoryRigWith(t, installs, quickInstallReads, refresher.install)
	const tree, p, c, e = "LEGION-1600", "LEGION-1601", "LEGION-1602", "LEGION-1603"
	liveRoot(t, w, client, tree)
	client.show(issue(p, "zeta/tools", "backlog", false, tree, 1), issue(c, "zeta/tools", "todo", false, p, 1), issue(e, "zeta/tools", "todo", false, tree, 1))
	leftForRecovery(t, w, issue(c, "zeta/tools", "todo", false, p, 1), tree, p)
	leftForRecovery(t, w, issue(e, "zeta/tools", "todo", false, tree, 1), tree, tree)
	before := len(treeNotices(t, w, tree))
	refresher.serveAndRecover(t, w, installs)
	if got := recordedIssue(t, w, e); got == nil || got.Tree != tree {
		t.Fatalf("%s = %+v, want the recovery to record it in %s's tree", e, got, tree)
	}
	if got := recordedIssue(t, w, c); got != nil {
		t.Fatalf("%s recorded as %+v under backlog %s", c, got, p)
	}
	notices := treeNotices(t, w, tree)[before:]
	if len(notices) != 1 || !strings.Contains(notices[0], "child-release-stalled") ||
		!strings.Contains(notices[0], c+" (its parent "+p+" is not recorded: release "+p+" first, then "+c+")") || strings.Contains(notices[0], e) {
		t.Fatalf("notices to %s's architect after the recovery = %q, want one naming %s and %s, not %s", tree, notices, c, p, e)
	}
	refresher.run(t, 10*w.reads().retry.Max)
	if got := treeNotices(t, w, tree)[before:]; len(got) != 1 {
		t.Fatalf("notices after the recovery = %d, want the one only", len(got))
	}
	if armed := refresher.settle(t); len(armed) != 0 {
		t.Fatalf("the refresher armed the waits %v once recovered, want none: nothing is left to recover", armed)
	}
}

func TestARecoveryTellsNothingOnceAChildUnderALaggingTodoParentIsRecorded(t *testing.T) {
	t.Parallel()
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), "implement zeta/tools")
	refresher := newRefresherFake()
	w, client, installs, _ := repositoryRigWith(t, installs, quickInstallReads, refresher.install)
	const tree, parent, child = "LEGION-1700", "LEGION-1701", "LEGION-1702"
	liveRoot(t, w, client, tree)
	client.show(issue(child, "zeta/tools", "todo", false, parent, 1), issue(parent, "acme/widgets", "todo", false, tree, 1))
	leftForRecovery(t, w, issue(child, "zeta/tools", "todo", false, parent, 1), tree, parent)
	deliver(t, w, client, issue(parent, "acme/widgets", "todo", false, tree, 1))
	before := len(treeNotices(t, w, tree))
	refresher.serveAndRecover(t, w, installs)
	for _, key := range []string{parent, child} {
		if got := recordedIssue(t, w, key); got == nil || got.Tree != tree {
			t.Fatalf("%s = %+v once zeta/tools is recovered, want it recorded in %s's tree", key, got, tree)
		}
	}
	refresher.run(t, 10*w.reads().retry.Max)
	if got := treeNotices(t, w, tree)[before:]; len(got) != 0 {
		t.Fatalf("notices after the recovery = %q, want none: nothing is left unrecorded", got)
	}
	if armed := refresher.settle(t); len(armed) != 0 {
		t.Fatalf("the refresher armed the waits %v once recovered, want none: nothing is left to recover", armed)
	}
}

func childEnvelope(t *testing.T, key, parent, repo string, id, seq int64) []byte {
	t.Helper()
	issue := map[string]any{"key": key, "status": "todo", "title": key, "rank": "A", "parent": parent, "labels": []string{}, "resolved_repo": repo}
	event, err := json.Marshal(map[string]any{"id": id, "issue_key": key, "seq": seq, "type": "issue.updated", "actor": map[string]string{"kind": "user", "id": "a-person"}, "notify": true, "payload": issue})
	if err != nil {
		t.Fatal(err)
	}
	eventID := fmt.Sprintf("dispatch-%d", id)
	envelope, err := json.Marshal(map[string]any{"event_id": eventID, "source": "dispatch", "source_event_id": fmt.Sprint(id), "topic": "issue",
		"dedupe_key": eventID, "issued_at": 1, "payload_summary": "issue updated", "payload": string(event), "trace_id": "child"})
	if err != nil {
		t.Fatal(err)
	}
	return envelope
}

func TestARecoveryHeldPastItsBoundTellsItsReleaseWaitsOnce(t *testing.T) {
	t.Parallel()
	refresher := newRefresherFake()
	h := newHeldRecoveryWith(t, 40*time.Millisecond, 300*time.Millisecond, []func(*workflowRuntime){refresher.install})
	bound := h.w.reads().holdBound
	before := h.notices(t)
	h.behind(t, heldParent)
	h.serve()
	refresher.settle(t)
	if !recordsOn(h.w, "zeta/tools") || !h.admission.Held() {
		t.Fatalf("zeta/tools recorded on %t with the admission held %t once GitHub answered, want the recovery's listing held", recordsOn(h.w, "zeta/tools"), h.admission.Held())
	}
	since := h.heldSince()
	if since.IsZero() {
		t.Fatal("no run of the recovery found its listing held with release waits to tell, want the hold's clock started")
	}
	for refresher.Now().Before(since.Add(bound)) {
		if n := h.notices(t) - before; n != 0 {
			t.Fatalf("%d notices %s into the hold, want none before its %s bound", n, refresher.Now().Sub(since), bound)
		}
		refresher.tick(t)
	}
	notices := treeNotices(t, h.w, heldTree)[before:]
	if len(notices) != 1 || !strings.Contains(notices[0], heldChild+" (its parent "+heldParent+" is not recorded: release "+heldParent+" first, then "+heldChild+")") {
		t.Fatalf("notices once the hold outlasted its bound = %q, want one naming %s and %s", notices, heldChild, heldParent)
	}
	refresher.run(t, 4*bound)
	if n := h.notices(t) - before; n != 1 || !h.admission.Held() {
		t.Fatalf("notices = %d with the hold still %t, want the one only while the hold lasts", n, h.admission.Held())
	}
	if armed := refresher.settle(t); len(armed) != 0 {
		t.Fatalf("the refresher armed the waits %v after the pass that followed the told one, want none: a later pass could tell again", armed)
	}

	h.consume()
	testwait.Eventually(t, "the parent recorded and the hold released once the consumer catches up", func() bool {
		p := recordedIssue(t, h.w, heldParent)
		return p != nil && p.Tree == heldTree && !h.admission.Held()
	})
	refresher.run(t, 4*bound)
	if c := recordedIssue(t, h.w, heldChild); c == nil || c.Tree != heldTree {
		t.Fatalf("%s = %+v once the consumer caught up, want it recorded in %s's tree", heldChild, c, heldTree)
	}
	if reasons := h.w.recoveringReasons(); len(reasons) != 0 {
		t.Fatalf("still to recover once the consumer caught up: %q, want nothing", reasons)
	}
	if n := h.notices(t) - before; n != 1 {
		t.Fatalf("notices after the hold released = %d, want the one only", n)
	}
	if armed := refresher.settle(t); len(armed) != 0 {
		t.Fatalf("the refresher armed the waits %v with nothing left to recover, want none: a later pass could tell again", armed)
	}
}

func TestALetGoHeldPastItsBoundTellsItsReleaseWaits(t *testing.T) {
	t.Parallel()
	refresher := newRefresherFake()
	h := newHeldRecoveryWith(t, 40*time.Millisecond, 300*time.Millisecond, []func(*workflowRuntime){refresher.install})
	bound := h.w.reads().holdBound
	const let, stranger = "LEGION-1903", "stranger/tools"
	before := h.notices(t)
	h.behind(t, heldParent)
	h.client.show(issue(let, stranger, "backlog", false, heldTree, 1))
	h.w.recoveringMu.Lock()
	if h.w.unread == nil {
		h.w.unread = map[string]string{}
	}
	h.w.unread[stranger] = "the implement App's installation on stranger/tools could not be read: GitHub answered 502; Legion reads it again"
	if h.w.releaseWaits == nil {
		h.w.releaseWaits = map[string]map[string]releaseWait{}
	}
	h.w.releaseWaits[stranger] = map[string]releaseWait{let: {tree: heldTree, parent: heldTree}}
	h.w.recoveringMu.Unlock()
	wake(h.w.recoverWake)

	letGo := func() []string {
		var told []string
		for _, notice := range treeNotices(t, h.w, heldTree)[before:] {
			if strings.Contains(notice, "the daemon no longer waits for GitHub to answer for "+stranger) {
				told = append(told, notice)
			}
		}
		return told
	}
	refresher.settle(t)
	since := h.heldSince()
	if since.IsZero() {
		t.Fatalf("no run of the recovery found its listing held (held %t) with %s to let go, want the hold's clock started", h.admission.Held(), stranger)
	}
	for refresher.Now().Before(since.Add(bound)) {
		if told := letGo(); len(told) != 0 {
			t.Fatalf("the let-go was told %s into the hold, want it put back while the hold lasted less than %s", refresher.Now().Sub(since), bound)
		}
		refresher.tick(t)
	}
	if len(letGo()) == 0 {
		t.Fatalf("%s's architect was not told of %s while the hold stood (held %t, unread %q), want it told once the hold outlasted %s",
			heldTree, let, h.admission.Held(), h.w.unreadReasons(), bound)
	}
	if took := refresher.Now().Sub(since); took > 10*time.Second {
		t.Fatalf("the let-go was told %s into the hold, want it within 10 s", took)
	}
	if !h.admission.Held() {
		t.Fatal("the hold released before the let-go was told, want it told while the hold stands")
	}
	if notices := letGo(); len(notices) != 1 || !strings.Contains(notices[0], let+" (backlog in Dispatch now: release it again once it is todo)") {
		t.Fatalf("let-go notices = %q, want one naming %s", notices, let)
	}
	h.w.recoveringMu.Lock()
	left := len(h.w.releaseWaits[stranger])
	marker, unread := h.w.unread[stranger]
	h.w.recoveringMu.Unlock()
	if left != 0 || unread {
		t.Fatalf("%d release waits and a marker %q are left on %s, want both gone with the telling", left, marker, stranger)
	}
}

type heldRecovery struct {
	w          *workflowRuntime
	client     *repositoryDispatch
	js         jetstream.JetStream
	installs   *installations
	admission  *admit.Admission
	cancel     context.CancelFunc
	done       chan error
	seq        int64
	failNotice atomic.Bool
}

type noticeFailingStore struct {
	record.Store
	fail *atomic.Bool
}

func (s noticeFailingStore) Enqueue(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if s.fail.Load() && row.Kind == "notice" {
		return errors.New("the notice's write fails")
	}
	return s.Store.Enqueue(ctx, tx, row)
}

const heldTree, heldParent, heldChild = "LEGION-1900", "LEGION-1901", "LEGION-1902"

func newHeldRecoveryWith(t *testing.T, backoff, bound time.Duration, opts []func(*workflowRuntime), reader ...positionReader) *heldRecovery {
	t.Helper()
	h := &heldRecovery{installs: &installations{}}
	h.installs.setFailing(errors.New("GitHub answered 502"), "implement zeta/tools")
	opts = append([]func(*workflowRuntime){withReads(func(reads *repositoryReadBounds) {
		reads.retry.Initial, reads.retry.Max = backoff, backoff
		reads.holdBound = bound
	})}, opts...)
	h.w, h.client, h.installs, _, h.js = repositoryRigJS(t, h.installs, opts...)
	_, h.admission = rigHandlers(h.w)
	h.w.records = noticeFailingStore{Store: h.w.records, fail: &h.failNotice}
	h.w.bootID, h.w.holdPollInterval = "held-clock-boot", 10*time.Millisecond
	liveRoot(t, h.w, h.client, heldTree)
	h.client.show(issue(heldParent, "acme/widgets", "todo", false, heldTree, 1), issue(heldChild, "zeta/tools", "todo", false, heldParent, 1))
	leftForRecovery(t, h.w, issue(heldChild, "zeta/tools", "todo", false, heldParent, 1), heldTree, heldParent)
	var poll positionReader = h.w.consumers
	if len(reader) != 0 {
		poll = reader[0]
	}
	run, cancel := context.WithCancel(context.Background())
	polled := make(chan struct{})
	go func() { h.w.pollHoldReleaseWith(run, poll); close(polled) }()
	t.Cleanup(func() {
		h.pause(t)
		cancel()
		testwait.Receive(t, "the hold-release poller to return after the cancel", polled)
	})
	return h
}

func (h *heldRecovery) behind(t *testing.T, key string) {
	t.Helper()
	h.seq++
	h.client.show(issue(key, "acme/widgets", "todo", false, heldTree, 1))
	if _, err := h.js.Publish(context.Background(), "notifications.dispatch.issue."+key+".issue.updated",
		h.client.events.shelve(t, childEnvelope(t, key, heldTree, "acme/widgets", 2000+h.seq, 1))); err != nil {
		t.Fatal(err)
	}
}

func (h *heldRecovery) consume() {
	run, cancel := context.WithCancel(context.Background())
	h.cancel, h.done = cancel, make(chan error, 1)
	go func() { h.done <- h.w.consumers.Run(run, h.w.handlers...) }()
}

func (h *heldRecovery) pause(t *testing.T) {
	t.Helper()
	if h.cancel != nil {
		h.cancel()
		testwait.Receive(t, "the consumers to return after the pause", h.done)
		h.cancel = nil
	}
}

func (h *heldRecovery) serve() {
	h.installs.setFailing(nil, "implement zeta/tools")
	wake(h.w.recoverWake)
}

func (h *heldRecovery) notices(t *testing.T) int {
	t.Helper()
	return len(treeNotices(t, h.w, heldTree))
}

func (h *heldRecovery) heldSince() time.Time {
	h.w.recoveringMu.Lock()
	defer h.w.recoveringMu.Unlock()
	return h.w.recoveryHeldSince
}

func TestARecoveryHeldWithReleaseWaitsIsToldAtItsBoundNotItsBackoff(t *testing.T) {
	t.Parallel()
	refresher := newRefresherFake()
	h := newHeldRecoveryWith(t, 2*time.Second, 500*time.Millisecond, []func(*workflowRuntime){refresher.install})
	bound, backoff := h.w.reads().holdBound, h.w.reads().retry.Max
	before := h.notices(t)
	h.behind(t, "LEGION-1950")
	h.serve()
	refresher.settle(t)
	if !recordsOn(h.w, "zeta/tools") || !h.admission.Held() {
		t.Fatalf("zeta/tools recorded on %t with the admission held %t once GitHub answered, want the recovery's listing held", recordsOn(h.w, "zeta/tools"), h.admission.Held())
	}
	since := h.heldSince()
	if since.IsZero() {
		t.Fatal("no run of the recovery found its listing held with release waits to tell, want the hold's clock started")
	}
	if n := h.notices(t) - before; n != 0 {
		t.Fatalf("notices as the hold began = %d, want none", n)
	}
	refresher.tick(t)
	if at := refresher.Now().Sub(since); at != bound {
		t.Fatalf("the refresher's next run came %s after the hold began, want it at the %s bound, before the %s backoff", at, bound, backoff)
	}
	if n := h.notices(t) - before; n != 1 {
		t.Fatalf("notices = %d, want one", n)
	}
}

func TestARecoveryBoundThatPassesWhileAnotherJobRunsIsCheckedWhenTheJobEnds(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var waits []time.Duration
	passed := false
	h := newHeldRecoveryWith(t, 30*time.Second, 300*time.Millisecond, []func(*workflowRuntime){func(w *workflowRuntime) {
		w.recheckAfter = func(d time.Duration) <-chan time.Time {
			mu.Lock()
			defer mu.Unlock()
			waits = append(waits, d)
			if !passed {
				return nil
			}
			return time.After(d)
		}
	}})
	before := h.notices(t)
	h.behind(t, "LEGION-1951")
	h.serve()
	testwait.Eventually(t, "the recovery's listing held", func() bool { return recordsOn(h.w, "zeta/tools") && h.admission.Held() })
	testwait.Eventually(t, "the hold's bound passed", func() bool {
		h.w.recoveringMu.Lock()
		defer h.w.recoveringMu.Unlock()
		return !h.w.recoveryHeldSince.IsZero() && time.Since(h.w.recoveryHeldSince) > h.w.reads().holdBound
	})
	if got := h.notices(t) - before; got != 0 {
		t.Fatalf("notices before any wait fired = %d, want none", got)
	}
	mu.Lock()
	passed, asked := true, len(waits)
	mu.Unlock()
	wake(h.w.liveWake)
	testwait.Eventually(t, "a wait asked for after the read of the live records", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(waits) > asked
	})
	mu.Lock()
	next := waits[asked]
	mu.Unlock()
	if next > 50*time.Millisecond {
		t.Fatalf("the wait asked for once the bound had passed during another job = %s, want none: the bound is due, not the backoff", next)
	}
	testwait.Eventually(t, "the notice of the held recovery", func() bool { return h.notices(t) > before })
}

func TestARecoveryRunDueAtTheBoundWhoseListingFailsWaitsTheBackoff(t *testing.T) {
	t.Parallel()
	const backoff = 2 * time.Second
	type asked struct {
		wait     time.Duration
		listings int
	}
	var mu sync.Mutex
	var waits []asked
	var listings func() int
	passed := false
	h := newHeldRecoveryWith(t, backoff, 300*time.Millisecond, []func(*workflowRuntime){func(w *workflowRuntime) {
		w.recheckAfter = func(d time.Duration) <-chan time.Time {
			mu.Lock()
			defer mu.Unlock()
			listed := -1
			if listings != nil {
				listed = listings()
			}
			waits = append(waits, asked{wait: d, listings: listed})
			if !passed {
				return nil
			}
			return time.After(d)
		}
	}})
	mu.Lock()
	listings = h.client.listingCount
	mu.Unlock()
	h.behind(t, "LEGION-1952")
	h.serve()
	heldSince := func() time.Time {
		h.w.recoveringMu.Lock()
		defer h.w.recoveringMu.Unlock()
		return h.w.recoveryHeldSince
	}
	testwait.Eventually(t, "a run that found the recovery's listing held", func() bool {
		return recordsOn(h.w, "zeta/tools") && h.admission.Held() && !heldSince().IsZero()
	})
	h.client.mu.Lock()
	h.client.listFailures = 1 << 30
	h.client.mu.Unlock()
	testwait.Eventually(t, "the hold's bound passed", func() bool { return time.Since(heldSince()) > h.w.reads().holdBound })
	mu.Lock()
	passed, before := true, h.client.listingCount()
	mu.Unlock()
	wake(h.w.liveWake)
	afterTheDueRun := func() (asked, bool) {
		mu.Lock()
		defer mu.Unlock()
		for _, a := range waits {
			if a.listings > before {
				return a, true
			}
		}
		return asked{}, false
	}
	testwait.Eventually(t, "a wait asked after the due run's listing failed", func() bool { _, ok := afterTheDueRun(); return ok })
	if next, _ := afterTheDueRun(); next.wait < backoff/2 {
		t.Fatalf("the wait asked for after the due run's listing failed = %s, want the %s backoff: a run that began past the bound counts as its check", next.wait, backoff)
	}
}

func TestARecoveryWhoseHoldFlapsIsToldOnceAtTheBound(t *testing.T) {
	t.Parallel()
	caughtUp := &failingPositionReader{position: intake.DispatchConsumerPosition{AckFloorStream: 1 << 40, Idle: true}}
	refresher := newRefresherFake()
	h := newHeldRecoveryWith(t, 100*time.Millisecond, time.Second, []func(*workflowRuntime){refresher.install}, caughtUp)
	bound := h.w.reads().holdBound
	before := h.notices(t)
	h.behind(t, "LEGION-1960")
	h.serve()
	refresher.settle(t)
	if !recordsOn(h.w, "zeta/tools") {
		t.Fatal("zeta/tools not recorded on once GitHub answered and the recovery ran")
	}
	since := h.heldSince()
	if since.IsZero() {
		t.Fatal("no run of the recovery found its listing held with release waits to tell, want the hold's clock started")
	}
	cycles := 0
	for refresher.Now().Before(since.Add(bound)) {
		testwait.Eventually(t, "the recovery's hold released by the poller before the next run", func() bool { return !h.admission.Held() })
		if n := h.notices(t) - before; n != 0 {
			t.Fatalf("%d notices %s into the flapping hold, want none before its %s bound", n, refresher.Now().Sub(since), bound)
		}
		listings := h.client.listingCount()
		refresher.tick(t)
		if h.client.listingCount() == listings {
			t.Fatalf("the refresher's run %s into the flapping hold listed nothing, want the recovery's listing read again", refresher.Now().Sub(since))
		}
		cycles++
	}
	if cycles < 3 {
		t.Fatalf("the recovery's hold was taken and released %d times before its %s bound, want at least three", cycles, bound)
	}
	if got := refresher.Now().Sub(since); got != bound {
		t.Fatalf("the flapping hold's notice came %s into the hold, want it at its %s bound", got, bound)
	}
	if n := h.notices(t) - before; n != 1 {
		t.Fatalf("notices once the flapping hold reached its %s bound = %d, want one", bound, n)
	}
	refresher.run(t, 500*time.Millisecond)
	if n := h.notices(t) - before; n != 1 {
		t.Fatalf("notices = %d, want one", n)
	}
	if armed := refresher.settle(t); len(armed) != 0 {
		t.Fatalf("the refresher armed the waits %v after the pass that followed the told one, want none: a later pass could tell again", armed)
	}
}

func failPastTheBound(t *testing.T, fault, clear func(h *heldRecovery)) {
	t.Helper()
	const backoff = time.Second
	refresher := newRefresherFake()
	h := newHeldRecoveryWith(t, backoff, 300*time.Millisecond, []func(*workflowRuntime){refresher.install})
	bound := h.w.reads().holdBound
	before := h.notices(t)
	h.behind(t, "LEGION-1970")
	h.serve()
	refresher.settle(t)
	if !recordsOn(h.w, "zeta/tools") || !h.admission.Held() || h.heldSince().IsZero() {
		t.Fatalf("zeta/tools recorded on %t with the admission held %t and the hold's clock started %t once GitHub answered, want the recovery's listing held",
			recordsOn(h.w, "zeta/tools"), h.admission.Held(), !h.heldSince().IsZero())
	}
	since := h.heldSince()
	listings, reads := h.client.listingCount(), h.installs.reads("implement zeta/tools")
	fault(h)
	for refresher.Now().Before(since.Add(bound)) {
		refresher.tick(t)
	}
	if first := refresher.tick(t); first < backoff/2 {
		t.Fatalf("the wait asked after the recovery's first run past the bound = %s, want the %s backoff: a fault past the bound must not run it again at once", first, backoff)
	}
	if next := refresher.tick(t); next < backoff/2 {
		t.Fatalf("the wait asked after the recovery's second run past the bound = %s, want the %s backoff: a fault past the bound must not run it again at once after one wait", next, backoff)
	}
	refresher.run(t, since.Add(2*bound+2*time.Second).Sub(refresher.Now()))
	if got, read := h.client.listingCount()-listings, h.installs.reads("implement zeta/tools")-reads; got >= 5 || read >= 5 {
		t.Fatalf("from the hold on to 2 s past twice its bound: %d Dispatch listings and %d installation reads of zeta/tools, want fewer than 5 each at a %s backoff", got, read, backoff)
	}
	if n := h.notices(t) - before; n != 0 {
		t.Fatalf("notices while the fault lasts = %d, want none", n)
	}
	cleared := refresher.Now()
	clear(h)
	refresher.tick(t)
	if h.notices(t) == before {
		t.Fatal("no notice once the fault cleared")
	}
	if took := refresher.Now().Sub(cleared); took > 4*time.Second {
		t.Fatalf("the notice came %s after the fault cleared, want it within 4 s", took)
	}
	refresher.run(t, backoff)
	if n := h.notices(t) - before; n != 1 {
		t.Fatalf("notices = %d, want one", n)
	}
	if armed := refresher.settle(t); len(armed) != 0 {
		t.Fatalf("the refresher armed the waits %v after the pass that followed the told one, want none: a later pass could tell again", armed)
	}
}

func TestARecoveryWhoseListingFailsPastItsBoundWaitsItsBackoff(t *testing.T) {
	t.Parallel()
	failPastTheBound(t, func(h *heldRecovery) {
		h.client.mu.Lock()
		h.client.listFailures = 1 << 30
		h.client.mu.Unlock()
	}, func(h *heldRecovery) {
		h.client.mu.Lock()
		h.client.listFailures = 0
		h.client.mu.Unlock()
	})
}

func TestARecoveryWhoseNoticeFailsPastItsBoundWaitsItsBackoff(t *testing.T) {
	t.Parallel()
	failPastTheBound(t, func(h *heldRecovery) { h.failNotice.Store(true) }, func(h *heldRecovery) { h.failNotice.Store(false) })
}

func TestTheBootHearsTheRecordsRepositoriesAndCachesTheLiveOnes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("Dispatch request = %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)
	w := &workflowRuntime{pool: isolatedOutboxPool(t), records: projectRecords{Store: record.NewStore(), project: "LEGION"}, dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), dispatch.BearerTransport("dispatch-test-token", nil)),
		dispatchProject: "LEGION", repositories: newRepositories("LEGION", ghrepo.MustRenames(ghrepo.MustRename("acme/widgets", "cybermonklabs/widgets"))), log: quietLogger()}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, issue := range []record.Issue{anchorOn("LEGION-1", "acme/widgets"), doneOn("LEGION-2", "LEGION", "orbit/gadgets", "main")} {
			if _, err := seedIssueAt(ctx, tx, w.records, issue, issue.Phase); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	heard, err := w.heardAtBoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := repositoryNames(heard), []string{"acme/widgets", "cybermonklabs/widgets", "orbit/gadgets"}; !slices.Equal(got, want) {
		t.Fatalf("the boot hears %v, want %v: the records' repositories and their configured rename partners", got, want)
	}
	if got, want := repositoryNames(w.cacheRepositories()), []string{"acme/widgets"}; !slices.Equal(got, want) {
		t.Fatalf("the boot caches %v, want %v: the live record's repository alone, with no partner", got, want)
	}
	if got := slices.Sorted(maps.Keys(w.repositories.liveNames())); !slices.Equal(got, []string{"acme/widgets"}) {
		t.Fatalf("the live records name %v, want acme/widgets alone", got)
	}
}

func TestEachRefresherJobRunsOnItsOwnCause(t *testing.T) {
	t.Parallel()
	t.Run("job 1 prepares the repositories the records name as the refresher starts", func(t *testing.T) {
		installs := &installations{}
		w, client, _, _ := repositoryRigWith(t, installs)
		for _, repo := range []string{"acme/widgets", "zeta/tools"} {
			if !recordsOn(w, repo) {
				t.Fatalf("%s is not recorded on after the refresher's start (entry %+v), want the first job's preparation of it", repo, w.repositories.entryOf(repo))
			}
			for _, role := range []string{"implement ", "review "} {
				if reads := installs.reads(role + repo); reads != 1 {
					t.Fatalf("%d reads of %q, want the first job's one", reads, role+repo)
				}
			}
		}
		if checked := client.webhookChecks(); !slices.Equal(checked, []string{"acme/widgets", "zeta/tools"}) {
			t.Fatalf("Dispatch was asked of its webhook App on %v, want both repositories the records name", checked)
		}
	})
	t.Run("job 2 checks again the webhook App of a repository only a record names", func(t *testing.T) {
		w, client, _, _ := repositoryRigWith(t, &installations{}, quickInstallReads, func(w *workflowRuntime) {
			w.dispatch.(*repositoryDispatch).webhookMissing = map[string]bool{"zeta/tools": true}
		})
		if gap := w.repositories.entryOf("zeta/tools").webhookApp; gap != notInstalledWebhookApp("zeta/tools") {
			t.Fatalf("zeta/tools' webhook App gap = %q, want it named without Dispatch's GitHub App", gap)
		}
		client.mu.Lock()
		client.webhookMissing = nil
		client.mu.Unlock()
		testwait.Eventually(t, "zeta/tools' webhook App checked again and found installed", func() bool {
			return w.repositories.entryOf("zeta/tools").webhookApp == ""
		})
	})
	t.Run("job 3 reads an unread repository again and recovers its issue", func(t *testing.T) {
		installs := &installations{}
		installs.setFailing(errors.New("GitHub answered 502"), "implement orbit/gadgets")
		w, client, installs, _ := repositoryRigWith(t, installs, quickInstallReads)
		deliver(t, w, client, issue("LEGION-1460", "orbit/gadgets", "todo", true, "", 1))
		if got := recordedIssue(t, w, "LEGION-1460"); got != nil {
			t.Fatalf("LEGION-1460 recorded as %+v while orbit/gadgets' read fails", got)
		}
		installs.setFailing(nil, "implement orbit/gadgets")
		testwait.Eventually(t, "LEGION-1460 admitted on orbit/gadgets with no one moving it", func() bool {
			got := recordedIssue(t, w, "LEGION-1460")
			return got != nil && got.Repo == "orbit/gadgets"
		})
	})
	t.Run("job 4 publishes the heard set again after JetStream refused an update", func(t *testing.T) {
		var refused atomic.Bool
		w, client, _, stream := repositoryRigWith(t, &installations{}, func(w *workflowRuntime) {
			w.setRepositories = func(ctx context.Context, repositories []ghrepo.Repository) error {
				if !refused.Swap(true) {
					return errors.New("JetStream refused the consumer update")
				}
				return w.consumers.SetRepositories(ctx, repositories)
			}
		})
		deliver(t, w, client, issue("LEGION-1470", "orbit/gadgets", "todo", true, "", 1))
		if got := recordedIssue(t, w, "LEGION-1470"); got == nil || got.Repo != "orbit/gadgets" {
			t.Fatalf("LEGION-1470 = %+v, want it recorded on orbit/gadgets", got)
		}
		testwait.Eventually(t, "orbit/gadgets heard once the heard set is published again", func() bool {
			return refused.Load() && !w.heardPending.Load() && slices.Contains(githubFilterSubjects(t, stream), "notifications.github.orbit.gadgets.pr.>")
		})
	})
	t.Run("job 5 reads a default branch held through a rate limit again after the limit", func(t *testing.T) {
		var reset atomic.Int64
		github := newLimitedGitHub(t, limitedBoth, spendsOnce("zeta/tools", 2*time.Second, &reset))
		w, _, _, _ := repositoryRigWith(t, &installations{}, limitedRig(t, github, &syncBuffer{}))
		resetAt := time.Unix(reset.Load(), 0)
		if !recordsOn(w, "zeta/tools") {
			t.Fatalf("zeta/tools is not recorded on through the limit (entry %+v), want it served on the branch its record holds", w.repositories.entryOf("zeta/tools"))
		}
		testwait.Eventually(t, "zeta/tools read from GitHub again after the limit's reset", func() bool {
			kept, ok := w.defaultBranches.Kept("zeta/tools")
			return ok && kept.DefaultBranch == "trunk"
		})
		if reads := github.readsOf("zeta/tools"); len(reads) != 2 || reads[1].Before(resetAt) {
			t.Fatalf("GitHub was read for zeta/tools at %v, want the refused read and one more after the reset at %s", reads, resetAt)
		}
	})
	t.Run("job 6 reads the live records again at the commit of a tree's close", func(t *testing.T) {
		w, _, _, _ := repositoryRigWith(t, &installations{})
		if got := repositoryNames(w.cacheRepositories()); !slices.Equal(got, []string{"acme/widgets", "zeta/tools"}) {
			t.Fatalf("the cache set at boot = %v, want both anchors' repositories", got)
		}
		closed := anchorOn(anchorTools, "zeta/tools")
		closed.Phase, closed.Status, closed.DispatchStatus = phase.Done, "done", "done"
		putOutboxIssue(t, w.pool, w.records, closed)
		testwait.Eventually(t, "zeta/tools out of the cache set once its tree closed", func() bool {
			return slices.Equal(repositoryNames(w.cacheRepositories()), []string{"acme/widgets"})
		})
	})
}
