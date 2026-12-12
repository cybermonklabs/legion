package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The periodic turn re-reads from Dispatch exactly the issues something is waiting on, and
// nothing else: the unfinished blockers of the roots on the waiting line and of the children a
// blocker holds at phase.Admitted, each asked for once however many issues name it. A blocker the
// mirror already shows done is asked for nothing, and neither is an issue nothing waits on.
//
// This fake serves none of them, so every one of those reads answers not-found — an issue
// Dispatch no longer serves is no error, and the tick is applied all the same.
func TestThePeriodicTurnReReadsOnlyWhatSomethingWaitsOn(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	client := &tickDispatch{}
	w := tickRuntime(t, pool, client)

	seedWaitingRoot(t, pool, "LEGION-BLOCKED", "A")
	seedTickMirror(t, pool, "LEGION-BLOCKED", "todo", 1, "EXT-1")
	seedWaitingRoot(t, pool, "LEGION-FREE", "B")
	seedTickMirror(t, pool, "LEGION-FREE", "todo", 1)
	seedHeldChild(t, pool, "LEGION-CHILD", "LEGION-BLOCKED")
	seedTickMirror(t, pool, "LEGION-CHILD", "todo", 1, "EXT-1", "EXT-2", "EXT-DONE")
	seedTickMirror(t, pool, "EXT-DONE", "done", 1)

	w.applyControllerTick(context.Background(), time.Now())

	if asked, want := client.asked(), []string{"EXT-1", "EXT-2"}; !slices.Equal(asked, want) {
		t.Fatalf("the turn asked Dispatch for %v, want exactly %v", asked, want)
	}
	if listings := client.listings(); listings != 0 {
		t.Fatalf("the turn listed the project %d times, want none: two blockers are far under the bound", listings)
	}
	if processed := tickProcessed(t, pool); processed != 1 {
		t.Fatalf("processed ticks = %d, want the one tick applied: a read Dispatch answers not-found never costs the turn", processed)
	}
}

// Nothing waiting is almost every turn, and it reads nothing from Dispatch at all: the mirror
// alone answers, and the tick applied is the tick as it always was.
func TestThePeriodicTurnWithNothingWaitingReadsNothingFromDispatch(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	client := &tickDispatch{}
	w := tickRuntime(t, pool, client)

	seedWaitingRoot(t, pool, "LEGION-FREE", "A")
	seedTickMirror(t, pool, "LEGION-FREE", "todo", 1)
	seedFixtureRank(t, pool, "CAPTURE", nil, []string{"LEGION-FREE"}, []string{"LEGION-FREE"})

	w.applyControllerTick(context.Background(), time.Now())

	if asked, listings := client.asked(), client.listings(); len(asked) != 0 || listings != 0 {
		t.Fatalf("the turn asked Dispatch for %v and listed the project %d times, want neither", asked, listings)
	}
	if slotted := tickSlotted(t, pool); !slices.Equal(slotted, []string{"LEGION-FREE"}) {
		t.Fatalf("slots = %v, want the unblocked root admitted as ever", slotted)
	}
}

// The backstop the turn exists for: the event closing a blocker never arrived, so the mirror
// still shows it open and the root it holds has stood on the waiting line. The turn re-reads that
// blocker, and the mirror handler writes what Dispatch answered ahead of the handlers that judge in
// the same transaction: the judgement sees the root start to wait for a slot, which makes the
// decision read while it was held back no longer current, so the turn asks for a new one, and the
// root is admitted on the read that follows.
func TestThePeriodicTurnAdmitsARootWhoseBlockerClosedWithNoEvent(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	client := &tickDispatch{issues: map[string]dispatch.Issue{
		"CAPTURE-B1": {Key: "CAPTURE-B1", Project: "CAPTURE", Status: "done", LastSeq: 7},
	}}
	w := tickRuntime(t, pool, client)

	seedWaitingRoot(t, pool, "LEGION-BLOCKED", "A")
	seedTickMirror(t, pool, "LEGION-BLOCKED", "todo", 1, "CAPTURE-B1")
	seedTickMirror(t, pool, "CAPTURE-B1", "todo", 1)
	// The open blocker is not a rank input of the root, and the root waits on it, not for a slot.
	seedFixtureRank(t, pool, "CAPTURE", nil, []string{"LEGION-BLOCKED"}, nil)
	if slotted := tickSlotted(t, pool); len(slotted) != 0 {
		t.Fatalf("slots = %v before the turn, want the blocked root waiting", slotted)
	}

	w.applyControllerTick(context.Background(), time.Now())

	if row := tickMirrored(t, pool)["CAPTURE-B1"]; row.Status != "done" || row.Seq != 7 {
		t.Fatalf("the mirror holds CAPTURE-B1 at %q seq %d, want the turn's own reading (done, 7)", row.Status, row.Seq)
	}
	if unread := tickRankUnread(t, pool); unread != record.RankReasonWaitingChanged {
		t.Fatalf("the turn's rank state is unread %q, want %q: its judgement saw the root start to wait for a slot", unread, record.RankReasonWaitingChanged)
	}
	drainFixtureRank(t, pool, w.admission, client, w.handlers...)
	if slotted := tickSlotted(t, pool); !slices.Equal(slotted, []string{"LEGION-BLOCKED"}) {
		t.Fatalf("slots = %v, want the root admitted once the turn saw its blocker is done", slotted)
	}
}

// tickRankUnread is why the rig's line has no current delivery rank decision, "" where it has one.
func tickRankUnread(t *testing.T, pool *store.Pool) string {
	t.Helper()
	state, err := store.ReadOnly(t.Context(), pool, "read the rank state", func(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
		return record.NewStore().RankState(ctx, tx, "CAPTURE")
	})
	if err != nil {
		t.Fatal(err)
	}
	if state.Unread == nil {
		return ""
	}
	return state.Unread.Reason
}

// A failed read never skips the tick: the tick is also the controller's daily-report wake and the
// only wake a tree waiting on a refused root claim gets, so the turn logs the failure and applies
// the tick with what it has — here nothing, which leaves the blocked root exactly where it was.
func TestThePeriodicTurnWakesTheControllerWhenTheDispatchReadFails(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	registerProjectController(t, pool, "CAPTURE")
	client := &tickDispatch{err: errors.New("dispatch is unreachable")}
	w := tickRuntime(t, pool, client)

	seedWaitingRoot(t, pool, "LEGION-BLOCKED", "A")
	seedTickMirror(t, pool, "LEGION-BLOCKED", "todo", 1, "EXT-1")

	w.applyControllerTick(context.Background(), time.Now())

	if notices := tickNotices(t, pool); notices != 1 {
		t.Fatalf("tick controller notices = %d after a failed read, want the one wake the tick always carries", notices)
	}
	if slotted := tickSlotted(t, pool); len(slotted) != 0 {
		t.Fatalf("slots = %v, want the root still waiting: a failed read tells the daemon nothing new", slotted)
	}
}

// The fan-out is bounded on both sides: up to blockers.ReadFanout distinct blocker keys are read
// one at a time, and above it the project is listed once instead — one request rather than the
// twenty-six single reads the waiting set would otherwise ask for.
func TestThePeriodicTurnListsTheProjectOnceAboveTheSingleReadBound(t *testing.T) {
	t.Parallel()
	t.Run("at the bound, one read per key", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		client := &tickDispatch{}
		w := tickRuntime(t, pool, client)
		seedBlockedRoots(t, pool, blockers.ReadFanout)

		w.applyControllerTick(context.Background(), time.Now())

		if asked, listings := client.asked(), client.listings(); len(asked) != blockers.ReadFanout || listings != 0 {
			t.Fatalf("the turn made %d single reads and %d listings, want %d and none", len(asked), listings, blockers.ReadFanout)
		}
	})
	t.Run("above the bound, one listing", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		client := &tickDispatch{}
		for i := 1; i <= blockers.ReadFanout+1; i++ {
			client.summaries = append(client.summaries, dispatch.IssueSummary{Key: ownBlocker(i), Status: "done", LastSeq: 7})
		}
		w := tickRuntime(t, pool, client)
		seedBlockedRoots(t, pool, blockers.ReadFanout+1)

		w.applyControllerTick(context.Background(), time.Now())

		if asked, listings := client.asked(), client.listings(); len(asked) != 0 || listings != 1 {
			t.Fatalf("the turn made %d single reads and %d listings, want none and one", len(asked), listings)
		}
		mirrored := tickMirrored(t, pool)
		for i := 1; i <= blockers.ReadFanout+1; i++ {
			key := ownBlocker(i)
			if row := mirrored[key]; row.Status != "done" || row.Seq != 7 {
				t.Fatalf("the mirror holds %s at %q seq %d, want the listing's own reading (done, 7)", key, row.Status, row.Seq)
			}
		}
	})
}

// The turn's re-read carries the claim Dispatch shows on each issue it reads, by a single read
// and by the listing alike, and the mirror writes it.
func TestThePeriodicTurnsReReadMirrorsTheClaim(t *testing.T) {
	t.Parallel()
	t.Run("a single read", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		client := &tickDispatch{issues: map[string]dispatch.Issue{
			"CAPTURE-B1": {Key: "CAPTURE-B1", Project: "CAPTURE", Status: "in_progress", LastSeq: 7, Claim: &dispatch.Claim{Kind: "user", ID: "alice"}},
		}}
		w := tickRuntime(t, pool, client)
		seedWaitingRoot(t, pool, "LEGION-BLOCKED", "A")
		seedTickMirror(t, pool, "LEGION-BLOCKED", "todo", 1, "CAPTURE-B1")
		seedTickMirror(t, pool, "CAPTURE-B1", "todo", 1)

		w.applyControllerTick(context.Background(), time.Now())

		if row := tickMirrored(t, pool)["CAPTURE-B1"]; row.ClaimedBy != "user:alice" || row.ClaimSeq != 7 {
			t.Fatalf("the mirror holds CAPTURE-B1's claim as %q at %d, want the turn's reading (user:alice, 7)", row.ClaimedBy, row.ClaimSeq)
		}
	})
	t.Run("the listing", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		client := &tickDispatch{}
		for i := 1; i <= blockers.ReadFanout+1; i++ {
			client.summaries = append(client.summaries, dispatch.IssueSummary{Key: ownBlocker(i), Status: "in_progress", LastSeq: 7, ClaimedBy: "user:alice"})
		}
		w := tickRuntime(t, pool, client)
		seedBlockedRoots(t, pool, blockers.ReadFanout+1)

		w.applyControllerTick(context.Background(), time.Now())

		if row := tickMirrored(t, pool)[ownBlocker(1)]; row.ClaimedBy != "user:alice" || row.ClaimSeq != 7 {
			t.Fatalf("the mirror holds %s's claim as %q at %d, want the listing's reading (user:alice, 7)", ownBlocker(1), row.ClaimedBy, row.ClaimSeq)
		}
	})
}

// tickDispatch is Dispatch as the periodic turn reads it: it counts and records what the turn
// asked for, answers each key from its own table — not-found for a key it does not hold, as
// Dispatch answers for an issue it no longer serves — and fails every read while err is set.
// Nothing else of the client is reached by a turn.
type tickDispatch struct {
	noArtifacts
	mu        sync.Mutex
	issues    map[string]dispatch.Issue
	summaries []dispatch.IssueSummary
	keys      []string
	lists     int
	err       error
	// t is the test IssueEvent fails, since the fake serves no stored Dispatch event
	// (dispatchtest.NoStoredEvents); a rig that hands the fake to a consumer sets it.
	t testing.TB
}

func (d *tickDispatch) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.keys = append(d.keys, key)
	if d.err != nil {
		return dispatch.Issue{}, d.err
	}
	issue, served := d.issues[key]
	if !served {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "no such issue"}
	}
	return issue, nil
}

func (d *tickDispatch) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lists++
	if d.err != nil {
		return nil, d.err
	}
	return d.summaries, nil
}

// ListChildren answers the children of parent among the summaries, as Dispatch's list of an
// issue's children in every project would: the turn's list of a parent's children
// (workflowRuntime.readObserved), counted by no listing.
func (d *tickDispatch) ListChildren(_ context.Context, parent string) ([]dispatch.IssueSummary, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.err != nil {
		return nil, d.err
	}
	return childrenIn(d.summaries, parent), nil
}

// childrenIn is the summaries whose Dispatch parent is parent, in their order: what a fake that
// holds a listing answers for Dispatch's list of an issue's children.
func childrenIn(summaries []dispatch.IssueSummary, parent string) []dispatch.IssueSummary {
	var children []dispatch.IssueSummary
	for _, summary := range summaries {
		if summary.Parent != nil && *summary.Parent == parent {
			children = append(children, summary)
		}
	}
	return children
}

// asked is the keys the turn read one at a time, in the order it asked for them.
func (d *tickDispatch) asked() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.keys)
}

func (d *tickDispatch) listings() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.lists
}

// serve is what Dispatch answers for an issue from now on, which is how a test moves a blocker
// between two turns.
func (d *tickDispatch) serve(issue dispatch.Issue) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.issues == nil {
		d.issues = map[string]dispatch.Issue{}
	}
	d.issues[issue.Key] = issue
}

func (d *tickDispatch) SetStatusAt(context.Context, dispatch.Issue, string) (dispatch.Issue, error) {
	return dispatch.Issue{}, nil
}
func (d *tickDispatch) SetAcceptanceStatus(ctx context.Context, write dispatch.AcceptanceWrite) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, dispatch.Issue{Key: write.Issue, LastSeq: write.Sequence}, write.Status)
}
func (d *tickDispatch) SetStatusMarked(ctx context.Context, issue dispatch.Issue, status, _ string, _ int) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, issue, status)
}
func (d *tickDispatch) PostMessage(context.Context, string, string) error { return nil }
func (d *tickDispatch) HandOver(context.Context, dispatch.Issue, string) error {
	return nil
}
func (d *tickDispatch) ReleaseClaim(context.Context, string) error { return nil }
func (d *tickDispatch) MessageBodiesSince(context.Context, string, time.Time) ([]string, error) {
	return nil, nil
}
func (d *tickDispatch) EventsAfter(context.Context, string, int64) ([]json.RawMessage, error) {
	return nil, nil
}
func (d *tickDispatch) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "tickDispatch", key, id)
}
func (d *tickDispatch) ProjectEvent(_ context.Context, project string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "tickDispatch", project, id)
}
func (d *tickDispatch) Approval(context.Context, string) (dispatch.Approval, error) {
	return dispatch.Approval{}, nil
}
func (d *tickDispatch) Handoff(context.Context, string) (dispatch.Handoff, error) {
	return dispatch.Handoff{}, nil
}
func (d *tickDispatch) WebhookAppInstalled(context.Context, string) (bool, error) { return true, nil }
func (d *tickDispatch) ArtifactChanges(context.Context, string, int, int) (dispatch.ArtifactChanges, error) {
	return dispatch.ArtifactChanges{}, nil
}
func (d *tickDispatch) ApprovedVersionBefore(context.Context, string, int) (int, []dispatch.Review, error) {
	return 0, nil, nil
}
func (d *tickDispatch) PutGatedSteps(context.Context, string, []string) error             { return nil }
func (d *tickDispatch) PutStep(context.Context, string, string, dispatch.StepWrite) error { return nil }
func (d *tickDispatch) PutStepRating(context.Context, string, string, dispatch.StepWrite, dispatch.PlanRating) error {
	return nil
}
func (d *tickDispatch) PutStepExperiment(context.Context, string, string, dispatch.StepWrite, dispatch.StepExperiment) error {
	return nil
}
func (d *tickDispatch) PutPlan(context.Context, string, string, dispatch.PlanWrite) error { return nil }
func (d *tickDispatch) PutDesignGates(context.Context, string, []dispatch.DesignGateDocument) error {
	return nil
}

// tickRecords is the record store the boot gives the runtime (openWorkflow): this project's
// issues alone, with no outbox wake, since no outbox runs in a tick test.
func tickRecords() record.Store {
	return projectRecords{Store: record.NewStore(), project: "CAPTURE"}
}

// tickRuntime is a runtime of project CAPTURE whose turn reads client, with the production
// handler chain — the mirror first, then the two handlers that judge from its rows — and one
// admission slot.
func tickRuntime(t *testing.T, pool *store.Pool, client dispatch.Client) *workflowRuntime {
	t.Helper()
	return tickRuntimeIn(t, pool, client, "CAPTURE")
}

// tickRuntimeIn is tickRuntime for the daemon of project.
func tickRuntimeIn(t *testing.T, pool *store.Pool, client dispatch.Client, project string) *workflowRuntime {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	records := record.Store(projectRecords{Store: record.NewStore(), project: project})
	engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log)
	admission := admit.New(records, engine, 1, project, log)
	return &workflowRuntime{
		pool: pool, records: records, admission: admission,
		handlers:        []intake.Handler{blockers.NewMirror(records, project), engine, admission},
		dispatch:        client,
		dispatchProject: project, bootID: "test-boot", log: log,
	}
}

// seedWaitingRoot records a handed-over root of this project in todo, where it waits for a slot
// (record.Waiting).
func seedWaitingRoot(t *testing.T, pool *store.Pool, key, rank string) {
	t.Helper()
	seedTickIssue(t, pool, record.Issue{
		Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "CAPTURE",
		Title: key, Tree: key, Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: rank,
		HandedOver: true, LastDispatchSeq: 1,
	})
}

// seedHeldChild records a child of tree where a blocker holds it: admitted into its tree and
// started by nothing until the last issue it waits on is done.
func seedHeldChild(t *testing.T, pool *store.Pool, key, tree string) {
	t.Helper()
	parent := tree
	seedTickIssue(t, pool, record.Issue{
		Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "CAPTURE",
		Title: key, Tree: tree, Parent: &parent, Phase: phase.Admitted, Generation: 1, Status: "todo",
		Rank: "A", LastDispatchSeq: 1,
	})
}

// seedBlockedRoots records count roots, each waiting on a distinct blocker of this daemon's own
// project that the mirror has never seen a row for, so the waiting set holds exactly count keys,
// all of them keys the turn's listing branch covers.
func seedBlockedRoots(t *testing.T, pool *store.Pool, count int) {
	t.Helper()
	for i := 1; i <= count; i++ {
		key := fmt.Sprintf("LEGION-%d", i)
		seedWaitingRoot(t, pool, key, fmt.Sprintf("A%03d", i))
		seedTickMirror(t, pool, key, "todo", 1, ownBlocker(i))
	}
}

func seedTickIssue(t *testing.T, pool *store.Pool, issue record.Issue) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutIssue(context.Background(), tx, issue)
	}); err != nil {
		t.Fatalf("seed the record of %s: %v", issue.Key, err)
	}
}

func seedTickMirror(t *testing.T, pool *store.Pool, key, status string, seq int64, blocked ...string) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutDispatchIssue(context.Background(), tx, record.DispatchReading{Key: key, Project: "CAPTURE", Seq: seq,
			Status: record.Carry(status), Parent: record.Carry(""), Blockers: record.Carry(blocked)})
	}); err != nil {
		t.Fatalf("seed the mirror row of %s: %v", key, err)
	}
}

// registerProjectController registers a controller for project, the daemon's own path: `legion
// controller start` mints the capability and its session registers with it, both under the
// project token (api/controller.go). Without one, a tick's wake, and every wake of the daemon that
// keeps a mark, is queued for nobody.
func registerProjectController(t *testing.T, pool *store.Pool, project string) {
	t.Helper()
	registerProjectControllerAs(t, pool.Config().ConnString(), project, "ses-controller")
}

// registerProjectControllerAs is registerProjectController under session, on the database dsn
// names: project is the Dispatch project key or its project token, which name the same row. It
// leaves the row an earlier boot's registration leaves, so a test that boots a daemon after it
// reads a controller registered.
func registerProjectControllerAs(t *testing.T, dsn, project, session string) {
	t.Helper()
	st, err := store.Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	token, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatal(err)
	}
	generation, err := st.MintController(context.Background(), token, []byte("capability"))
	if err != nil {
		t.Fatalf("mint the controller capability: %v", err)
	}
	if ok, err := st.RegisterController(context.Background(), token, generation, session, []byte("secret"), time.Now(), 0); err != nil || !ok {
		t.Fatalf("register %s as the controller = %t, %v", session, ok, err)
	}
}

func tickSlotted(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	var slots []record.Slot
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		slots, err = record.NewStore().Slots(context.Background(), tx)
		return err
	}); err != nil {
		t.Fatalf("read the admission slots: %v", err)
	}
	keys := make([]string, 0, len(slots))
	for _, slot := range slots {
		keys = append(keys, slot.Issue)
	}
	slices.Sort(keys)
	return keys
}

func tickMirrored(t *testing.T, pool *store.Pool) map[string]record.DispatchIssueRow {
	t.Helper()
	var mirrored []record.DispatchIssueRow
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		mirrored, err = record.NewStore().DispatchIssues(context.Background(), tx, "CAPTURE")
		return err
	}); err != nil {
		t.Fatalf("read the mirror: %v", err)
	}
	rows := make(map[string]record.DispatchIssueRow, len(mirrored))
	for _, row := range mirrored {
		rows[row.Key] = row
	}
	return rows
}

func tickProcessed(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var processed int
	if err := pool.QueryRow(context.Background(),
		`select count(*) from processed_events where event_id like 'controller-tick:CAPTURE:test-boot:%'`).Scan(&processed); err != nil {
		t.Fatalf("read the processed ticks: %v", err)
	}
	return processed
}

func tickNotices(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var notices int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where kind = $1 and payload->>'kind' = 'tick'`,
		string(record.OutboxKindControllerNotice)).Scan(&notices); err != nil {
		t.Fatalf("read the tick notices: %v", err)
	}
	return notices
}

// Source recovery selects the newest actual status change, not the newest author or event, and
// recovers links through the native decoder before the observation can advance the shared fence.
func TestAReadingUsesItsNewestBoundedSourceWithoutLosingLinks(t *testing.T) {
	t.Parallel()
	event := func(seq int64, by, status, changed string, fields map[string]any) json.RawMessage {
		raw := liveChildStatusEvent(seq, by, status, changed)
		var envelope map[string]any
		if err := json.Unmarshal(raw, &envelope); err != nil {
			t.Fatal(err)
		}
		payload := envelope["payload"].(map[string]any)
		// These historical inputs deliberately omit links unless fields supplies a snapshot.
		delete(payload, "external_links")
		for key, value := range fields {
			payload[key] = value
		}
		raw, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	const write = "00000000-0000-4000-8000-000000000001"
	marked := event(2, "daemon", "todo", "status", map[string]any{"write_id": write,
		"external_links": []map[string]string{{"url": "https://github.com/acme/old/pull/11"}}})
	linkEdit := event(4, "person", "todo", "external_links", map[string]any{
		"external_links": []map[string]string{{"url": "https://github.com/acme/new/pull/12"}}})
	edit := event(5, "person", "todo", "title", nil)
	away := event(3, "person", "in_progress", "status", nil)
	back := event(4, "person", "todo", "status", nil)
	phaseEcho := event(2, "daemon", "testing", "status", map[string]any{
		"external_links": []map[string]string{{"url": "https://github.com/acme/old/pull/11"}}})
	testingLinks := event(4, "person", "testing", "external_links", map[string]any{
		"external_links": []map[string]string{{"url": "https://github.com/acme/new/pull/12"}}})
	testingEdit := event(5, "person", "testing", "title", nil)
	for _, tc := range []struct {
		name       string
		status     string
		after      int64
		events     []json.RawMessage
		detail     bool
		seq        int64
		write      string
		linksKnown bool
		link       int
		fails      bool
	}{
		{name: "latest known link edit, later author changes no status", after: 1, events: []json.RawMessage{marked, linkEdit, edit}, seq: 2, write: write, linksKnown: true, link: 12},
		{name: "a newer person's round trip beats the mark", after: 1, events: []json.RawMessage{marked, away, back, edit}, seq: 4, linksKnown: true, link: 11},
		{name: "the source below the applied fence is still recovered", after: 4, events: []json.RawMessage{marked, linkEdit, edit}, seq: 2, write: write},
		{name: "an old links snapshot is not a new links observation", after: 3, events: []json.RawMessage{marked, edit}, seq: 2, write: write},
		{name: "a detail read keeps its own links", after: 1, detail: true, events: []json.RawMessage{marked, linkEdit, edit}, seq: 2, write: write, linksKnown: true, link: 99},
		{name: "an explicit empty links list clears links", after: 1, events: []json.RawMessage{marked,
			event(4, "person", "todo", "external_links", map[string]any{"external_links": []any{}}), edit}, seq: 2, write: write, linksKnown: true},
		{name: "unreadable new links make the read inconclusive", after: 1, events: []json.RawMessage{marked,
			event(4, "person", "todo", "external_links", map[string]any{"external_links": "not a list"}), edit}, fails: true},
		{name: "a future malformed change is not this reading's source", after: 1, events: []json.RawMessage{marked, edit,
			json.RawMessage(`{"seq":6,"type":"issue.updated","payload":false}`)}, seq: 2, write: write, linksKnown: true, link: 11},
		{name: "history that ends before the reading is inconclusive", after: 1, events: []json.RawMessage{marked}, fails: true},
		{name: "an edit proves no status change", after: 1, events: []json.RawMessage{edit}},
		{name: "a testing reading recovers its newest links", status: "testing", after: 1,
			events: []json.RawMessage{phaseEcho, testingLinks, testingEdit}, seq: 2, linksKnown: true, link: 12},
		{name: "a testing source below the applied fence is recovered", status: "testing", after: 4,
			events: []json.RawMessage{phaseEcho, testingLinks, testingEdit}, seq: 2},
		{name: "a mismatched bounded status is inconclusive", status: "testing", after: 1,
			events: []json.RawMessage{marked, edit}, fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reading := intake.DispatchIssue{Key: writeChild, Status: "todo", Seq: 5}
			if tc.status != "" {
				reading.Status = tc.status
			}
			if tc.detail {
				reading.LinksKnown, reading.Links = true, []intake.PullRequestLink{{Repo: "acme/detail", Number: 99}}
			}
			w := &workflowRuntime{dispatchProject: "CAPTURE"}
			source, err := w.readingSource(reading, tc.after, tc.events)
			if tc.fails {
				if err == nil {
					t.Fatal("an inconclusive history supplied a preservation proof")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if source.Reading.Key != reading.Key || source.Reading.Seq != reading.Seq || source.Reading.Status != reading.Status {
				t.Fatalf("the source changed its reading: got %+v, want %+v", source.Reading, reading)
			}
			if tc.seq == 0 {
				if source.Change != nil {
					t.Fatalf("an edit supplied status authority: %+v", source.Change)
				}
			} else if source.Change == nil || source.Change.Seq != tc.seq || source.Change.WriteID != tc.write {
				t.Fatalf("newest source = %+v, want sequence %d and exact write %q", source.Change, tc.seq, tc.write)
			}
			links := source.Reading.Links
			if source.Reading.LinksKnown != tc.linksKnown || tc.link == 0 && len(links) != 0 ||
				tc.link != 0 && (len(links) != 1 || links[0].Number != tc.link) {
				t.Fatalf("bounded links = %+v (known %t), want known %t and link %d", links, source.Reading.LinksKnown, tc.linksKnown, tc.link)
			}
		})
	}
}

// The controller reads history only for a closed member's newer in-workflow or unknown reading.
// The current phase, open change and DispatchStatus do not narrow eligibility.
func TestTheControllerReadsHistoryOnlyForAClosedMembersNewerReading(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	rows := &eventLogDispatch{chainDispatch: chainDispatch{issues: map[string]dispatch.Issue{}}}
	client := &countedTodoLog{Client: rows}
	w := tickRuntime(t, pool, client)
	var observed []intake.IssueStatus
	readings := map[string]intake.DispatchIssue{}
	for i, tc := range []struct {
		name, status, reading, dispatch string
		root, handed                    bool
		unrecorded, single              bool
		seq                             int64
		next                            uint64
		phase                           phase.Phase
		read                            bool
	}{
		{name: "newer todo of a done member", status: "done", reading: "todo", dispatch: "testing", seq: 4, phase: phase.Done, read: true},
		{name: "same endpoint still needs recovery", status: "done", reading: "todo", dispatch: "todo", seq: 4, phase: phase.Done, read: true},
		{name: "an open change does not skip source recovery", status: "done", reading: "todo", seq: 4, next: 1, phase: phase.Done, read: true},
		{name: "phase is checked again by the deciding handler", status: "done", reading: "todo", seq: 4, phase: phase.Verifying, read: true},
		{name: "a phase echo", status: "done", reading: "testing", seq: 4, phase: phase.Done, read: true},
		{name: "a phase echo read singly", status: "done", reading: "testing", seq: 4, phase: phase.Done, single: true, read: true},
		{name: "an unknown newer status", status: "done", reading: "future_status", seq: 4, phase: phase.Done, read: true},
		{name: "a done reading", status: "done", reading: "done", seq: 4, phase: phase.Done},
		{name: "a done reading read singly", status: "done", reading: "done", seq: 4, phase: phase.Done, single: true},
		{name: "a backlog reading", status: "done", reading: "backlog", seq: 4, phase: phase.Done},
		{name: "an active member", status: "testing", reading: "todo", seq: 4, phase: phase.Testing},
		{name: "an own root", status: "done", reading: "todo", root: true, seq: 4, phase: phase.Done},
		{name: "a handed-over child", status: "done", reading: "todo", handed: true, seq: 4, phase: phase.Done},
		{name: "equal sequence", status: "done", reading: "todo", seq: 3, phase: phase.Done},
		{name: "older sequence", status: "done", reading: "todo", seq: 2, phase: phase.Done},
		{name: "unsequenced", status: "done", reading: "todo", phase: phase.Done},
		{name: "an equal testing reading", status: "done", reading: "testing", seq: 3, phase: phase.Done},
		{name: "an older testing reading", status: "done", reading: "testing", seq: 2, phase: phase.Done},
		{name: "an unrecorded issue", reading: "testing", seq: 4, unrecorded: true},
	} {
		key := fmt.Sprintf("CAPTURE-%d", i+700)
		issue := record.Issue{Key: key, Project: "CAPTURE", Tree: "CAPTURE-699", Parent: record.ParentOf("CAPTURE-699"),
			Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Generation: 1,
			Phase: tc.phase, Status: tc.status, DispatchStatus: tc.dispatch, LastDispatchSeq: 3, NextChange: tc.next}
		if tc.root {
			issue.Tree = issue.Key
		}
		if tc.handed {
			issue.HandedOverFrom = "CAPTURE-698"
		}
		if !tc.unrecorded {
			seedTickIssue(t, pool, issue)
		}
		if tc.single {
			rows.issues[key] = dispatch.Issue{Key: key, Project: "CAPTURE", Status: tc.reading, LastSeq: tc.seq}
			status, ok := w.readBlocker(t.Context(), key, readings)
			if !ok {
				t.Fatalf("%s was not read singly", tc.name)
			}
			observed = append(observed, status)
		} else {
			observed = append(observed, w.observedSummary(dispatch.IssueSummary{Key: key, Status: tc.reading, LastSeq: tc.seq}, readings))
		}
		if _, kept := readings[key]; kept != (tc.reading != record.DoneStatus) {
			t.Fatalf("%s kept its whole reading %t, want %t", tc.name, kept, tc.reading != record.DoneStatus)
		}
		if tc.read {
			client.want = append(client.want, key)
		}
	}
	// A repeated mention of one issue on the turn must not make a second network read.
	observed = append(observed, observed[0])
	w.sourceClosedReadings(context.Background(), observed, readings)
	if !slices.Equal(client.keys, client.want) {
		t.Fatalf("closed-member source reads = %v, want only %v", client.keys, client.want)
	}
	for _, after := range client.afters {
		if after != 0 {
			t.Fatalf("reading recovery started after %d, hiding a consumed source at or below the record", after)
		}
	}
	for _, status := range observed {
		if status.Source != nil {
			t.Fatalf("an empty, inconclusive history supplied source authority: %+v", status)
		}
	}
}

type countedTodoLog struct {
	dispatch.Client
	keys, want []string
	afters     []int64
}

func (d *countedTodoLog) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	if store.CommitScoped(ctx) {
		return nil, errors.New("the closed-member history read ran inside an intake transaction")
	}
	d.keys = append(d.keys, key)
	d.afters = append(d.afters, after)
	return d.Client.EventsAfter(ctx, key, after)
}
