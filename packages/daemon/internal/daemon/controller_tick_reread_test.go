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
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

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
	seedFixtureRank(t, pool, "CAPTURE", nil, []string{"LEGION-BLOCKED"}, nil)
	if slotted := tickSlotted(t, pool); len(slotted) != 0 {
		t.Fatalf("slots = %v before the turn, want the blocked root waiting", slotted)
	}

	w.applyControllerTick(context.Background(), time.Now())

	if row := tickMirrored(t, pool)["CAPTURE-B1"]; row.Status != "done" || row.Seq != 7 {
		t.Fatalf("the mirror holds CAPTURE-B1 at %q seq %d, want the turn's own reading (done, 7)", row.Status, row.Seq)
	}
	if unread := tickRankUnread(t, pool); unread != "" {
		t.Fatalf("the turn's rank state is unread %q, want none: the decision read while the root was held back still ranks it", unread)
	}
	if slotted := tickSlotted(t, pool); !slices.Equal(slotted, []string{"LEGION-BLOCKED"}) {
		t.Fatalf("slots = %v, want the root admitted on the turn that saw its blocker is done", slotted)
	}
	drainFixtureRank(t, pool, w.admission, client, w.handlers...)
	if accepted, decision := w.admission.RankDecision(); accepted == 0 || decision == nil ||
		len(decision.Holders) != 1 || decision.Holders[0].Issue != "LEGION-BLOCKED" {
		t.Fatalf("the decision after the turn is %d, %+v; want the fresh read the turn asked for, with the root holding", accepted, decision)
	}
}

func TestThePeriodicListingOwesACurrentReadOfTheRankedNativeRoot(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	const project, parent, child, blocker, root = "CAPTURE", "CAPTURE-10", "CAPTURE-11", "CAPTURE-12", "CAPTURE-13"
	client := &tickDispatch{summaries: []dispatch.IssueSummary{
		{Key: parent, Status: "in_progress", LastSeq: 6},
		{Key: child, Parent: new(parent), Status: "todo", LastSeq: 4},
		{Key: blocker, Status: "done", LastSeq: 5},
		{Key: root, Status: "todo", LastSeq: 3, HandedOver: true, Labels: []string{dispatch.LegionLabel}, BlockedBy: []string{blocker}},
	}}
	w := tickRuntime(t, pool, client)
	waited := time.Now()
	seedTickIssue(t, pool, record.Issue{
		Key: parent, Project: project, Tree: parent, Title: parent, Phase: phase.AwaitingChildren,
		Status: "in_progress", DispatchStatus: "in_progress", Generation: 1, HandedOver: true, LastDispatchSeq: 6,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", ChildrenWaitedAt: &waited,
		ChildrenWait: &record.ChildrenWait{Start: phase.Implementing, Task: "Finish the parent.", Reason: child + " is open", Since: waited},
	})
	seedTickIssue(t, pool, record.Issue{
		Key: root, Project: project, Tree: root, Title: root, Phase: phase.Admitted,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Status: "todo", DispatchStatus: "todo", Generation: 1, HandedOver: true, LastDispatchSeq: 2, Rank: "A",
	})
	seedTickMirror(t, pool, root, "todo", 2)
	seedTickMirror(t, pool, blocker, "in_progress", 4)
	seedFixtureRank(t, pool, project, nil, []string{root}, []string{root})
	w.admission.UseTaskAdmission(func(context.Context, string) (dispatch.WorkflowSnapshot, error) {
		t.Fatal("the scheduled admission transaction made an inline workflow call")
		return dispatch.WorkflowSnapshot{}, nil
	}, w.wakeIssueReconcile)

	w.applyControllerTick(t.Context(), time.Now())

	if client.listings() != 1 || len(client.asked()) != 0 || tickProcessed(t, pool) != 1 {
		t.Fatalf("the periodic pass made %d listings and requested %v individually, with %d ticks applied; want one listing and one applied tick", client.listings(), client.asked(), tickProcessed(t, pool))
	}
	mirror := tickMirrored(t, pool)
	if got := mirror[child]; got.Seq != 4 || got.Parent != parent {
		t.Fatalf("the periodic pass did not apply its listing: child at %d with parent %q", got.Seq, got.Parent)
	}
	if got, found := mirror[root]; !found || len(got.Blockers) != 0 {
		t.Fatalf("the native root's mirror = %+v (found %t), want it recorded without blocker edges", got, found)
	}
	if slots := tickSlotted(t, pool); len(slots) != 0 {
		t.Fatalf("the daemon admitted %v from the listing without checking Dispatch", slots)
	}
	owed := w.issueReconcileOwed.issues
	if !owed[root] || w.issueReconcileOwed.all {
		t.Fatalf("periodic native admission owed issues %v (relist %t) after listing %s at todo revision 3 and %s at done revision 5; want an exact read of %s (mirror revisions %d and %d)",
			owed, w.issueReconcileOwed.all, root, blocker, root, mirror[root].Seq, mirror[blocker].Seq)
	}
}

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

// A failed read wakes no controller either: the controller gets only the creation, close and priority-change
// feeds (dispatch://INFRA-3570/spec#b-w-engine-controller-feeds).
func TestThePeriodicTurnQueuesNoControllerNoticeWhenTheDispatchReadFails(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	registerProjectController(t, pool, "CAPTURE")
	client := &tickDispatch{err: errors.New("dispatch is unreachable")}
	w := tickRuntime(t, pool, client)

	seedWaitingRoot(t, pool, "LEGION-BLOCKED", "A")
	seedTickMirror(t, pool, "LEGION-BLOCKED", "todo", 1, "EXT-1")

	w.applyControllerTick(context.Background(), time.Now())

	if notices := tickNotices(t, pool); notices != 0 {
		t.Fatalf("tick controller notices = %d after a failed read, want none: the tick wakes no controller", notices)
	}
	if slotted := tickSlotted(t, pool); len(slotted) != 0 {
		t.Fatalf("slots = %v, want the root still waiting: a failed read tells the daemon nothing new", slotted)
	}
}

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

type tickDispatch struct {
	noArtifacts
	mu        sync.Mutex
	issues    map[string]dispatch.Issue
	summaries []dispatch.IssueSummary
	keys      []string
	lists     int
	err       error
	t         testing.TB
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

func (d *tickDispatch) ListChildren(_ context.Context, parent string) ([]dispatch.IssueSummary, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.err != nil {
		return nil, d.err
	}
	return childrenIn(d.summaries, parent), nil
}

func childrenIn(summaries []dispatch.IssueSummary, parent string) []dispatch.IssueSummary {
	var children []dispatch.IssueSummary
	for _, summary := range summaries {
		if summary.Parent != nil && *summary.Parent == parent {
			children = append(children, summary)
		}
	}
	return children
}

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

func (d *tickDispatch) serve(issue dispatch.Issue) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.issues == nil {
		d.issues = map[string]dispatch.Issue{}
	}
	d.issues[issue.Key] = issue
}

func (d *tickDispatch) SetStatusAtKeyed(ctx context.Context, issue dispatch.Issue, status, _ string) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, issue, status)
}
func (d *tickDispatch) SetStatusAt(context.Context, dispatch.Issue, string) (dispatch.Issue, error) {
	return dispatch.Issue{}, nil
}
func (d *tickDispatch) PostComment(context.Context, string, string, string) error { return nil }
func (d *tickDispatch) HandOver(context.Context, dispatch.Issue, string) error {
	return nil
}
func (d *tickDispatch) ReleaseClaim(context.Context, string) error { return nil }
func (d *tickDispatch) NoticeBodiesSince(context.Context, string, time.Time) ([]dispatch.NoticeBody, error) {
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
func (d *tickDispatch) WriteHandoff(context.Context, dispatch.HandoffWrite) (dispatch.Handoff, error) {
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
func (d *tickDispatch) PutDesignGates(context.Context, string, []dispatch.DesignGateDocument, *bool) error {
	return nil
}

func tickRecords() record.Store {
	return projectRecords{Store: record.NewStore(), project: "CAPTURE"}
}

func tickRuntime(t *testing.T, pool *store.Pool, client dispatch.Client) *workflowRuntime {
	t.Helper()
	return tickRuntimeIn(t, pool, client, "CAPTURE")
}

func tickRuntimeIn(t *testing.T, pool *store.Pool, client dispatch.Client, project string) *workflowRuntime {
	t.Helper()
	return tickRuntimeWithStore(t, pool, client, project, record.NewStore())
}

func tickRuntimeWithStore(t *testing.T, pool *store.Pool, client dispatch.Client, project string, postgres *record.Postgres) *workflowRuntime {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	records := record.Store(projectRecords{Store: postgres, project: project})
	engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 1, project, log)
	return &workflowRuntime{
		pool: pool, records: records, recordStore: postgres, admission: admission,
		handlers:        []intake.Handler{blockers.NewMirror(records, project), engine, admission},
		dispatch:        client,
		dispatchProject: project, bootID: "test-boot", log: log,
	}
}

func seedWaitingRoot(t *testing.T, pool *store.Pool, key, rank string) {
	t.Helper()
	seedTickIssue(t, pool, record.Issue{
		Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "CAPTURE",
		Title: key, Tree: key, Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: rank,
		HandedOver: true, LastDispatchSeq: 1,
	})
}

func seedHeldChild(t *testing.T, pool *store.Pool, key, tree string) {
	t.Helper()
	parent := tree
	seedTickIssue(t, pool, record.Issue{
		Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "CAPTURE",
		Title: key, Tree: tree, Parent: &parent, Phase: phase.Admitted, Generation: 1, Status: "todo",
		Rank: "A", LastDispatchSeq: 1,
	})
}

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
		_, err := seedIssueAt(ctx, tx, record.NewStore(), issue, issue.Phase)
		return err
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

func registerProjectController(t *testing.T, pool *store.Pool, project string) {
	t.Helper()
	registerProjectControllerAs(t, pool.Config().ConnString(), project, "ses-controller")
}

func registerProjectControllerAs(t *testing.T, dsn, project, session string) {
	t.Helper()
	st, err := testpg.OpenStore(context.Background(), dsn)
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
