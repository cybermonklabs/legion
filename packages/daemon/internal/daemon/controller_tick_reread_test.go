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
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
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

	w.applyReconcileTick(context.Background(), time.Now())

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

func TestThePeriodicTurnExpiresOnlyItsProjectsOldControllerNotices(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	w := tickRuntimeIn(t, pool, &tickDispatch{}, "LEGION")
	at := time.Now().UTC().Truncate(time.Microsecond)
	cutoff := at.Add(-store.PublishedControllerNoticeRetention)
	if _, err := pool.Exec(ctx, `insert into published_controller_notices (id, project, issue, payload, published_at)
		values (1, 'LEGION', 'LEGION-1', '{}'::jsonb, $1),
		       (2, 'LEGION', 'LEGION-2', '{}'::jsonb, $2),
		       (3, 'ACME', 'ACME-1', '{}'::jsonb, $1)`, cutoff.Add(-time.Second), cutoff); err != nil {
		t.Fatal(err)
	}
	retained := func() []int64 {
		t.Helper()
		rows, err := pool.Query(ctx, "select id from published_controller_notices order by id")
		if err != nil {
			t.Fatal(err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}
	if got := retained(); !slices.Equal(got, []int64{1, 2, 3}) {
		t.Fatalf("controller notices before the project tick = %v, want [1 2 3]", got)
	}
	w.applyReconcileTick(ctx, at)
	if got := retained(); !slices.Equal(got, []int64{2, 3}) {
		t.Errorf("controller notices after the project tick = %v, want [2 3]: keep the cutoff row and the other project's row", got)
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

	w.applyReconcileTick(context.Background(), time.Now())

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
	registerProjectController(t, pool, "CAPTURE")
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

	w.applyReconcileTick(context.Background(), time.Now())

	if row := tickMirrored(t, pool)["CAPTURE-B1"]; row.Status != "done" || row.Seq != 7 {
		t.Fatalf("the mirror holds CAPTURE-B1 at %q seq %d, want the turn's own reading (done, 7)", row.Status, row.Seq)
	}
	if unread := tickRankUnread(t, pool); unread != "" {
		t.Fatalf("the turn's rank state is unread %q, want none: the decision read while the root was held back still ranks it", unread)
	}
	if slotted := tickSlotted(t, pool); !slices.Equal(slotted, []string{"LEGION-BLOCKED"}) {
		t.Fatalf("slots = %v, want the root admitted on the turn that saw its blocker is done", slotted)
	}
	if notices := tickNotices(t, pool); notices != 0 {
		t.Fatalf("tick controller notices = %d, want none after promoting the root", notices)
	}
	drainFixtureRank(t, pool, w.admission, client, w.handlers...)
	if accepted, decision := w.admission.RankDecision(); accepted == 0 || decision == nil ||
		len(decision.Holders) != 1 || decision.Holders[0].Issue != "LEGION-BLOCKED" {
		t.Fatalf("the decision after the turn is %d, %+v; want the fresh read the turn asked for, with the root holding", accepted, decision)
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

func TestThePeriodicTurnStillReconcilesWhenTheDispatchReadFails(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	registerProjectController(t, pool, "CAPTURE")
	client := &tickDispatch{err: errors.New("dispatch is unreachable")}
	w := tickRuntime(t, pool, client)

	seedWaitingRoot(t, pool, "LEGION-BLOCKED", "A")
	seedTickMirror(t, pool, "LEGION-BLOCKED", "todo", 1, "EXT-1")

	w.applyReconcileTick(context.Background(), time.Now())

	if ticks, notices := tickProcessed(t, pool), tickNotices(t, pool); ticks != 1 || notices != 0 {
		t.Fatalf("applied ticks = %d, controller notices = %d; want one applied and none sent", ticks, notices)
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

		w.applyReconcileTick(context.Background(), time.Now())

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

		w.applyReconcileTick(context.Background(), time.Now())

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

		w.applyReconcileTick(context.Background(), time.Now())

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

		w.applyReconcileTick(context.Background(), time.Now())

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
func (d *tickDispatch) SetAcceptanceStatus(ctx context.Context, write dispatch.AcceptanceWrite) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, dispatch.Issue{Key: write.Issue, LastSeq: write.Sequence}, write.Status)
}
func (d *tickDispatch) SetStatusMarked(ctx context.Context, issue dispatch.Issue, status, _ string, _ int) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, issue, status)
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
		`select count(*) from processed_events where event_id like 'reconcile-tick:CAPTURE:test-boot:%'`).Scan(&processed); err != nil {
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

func TestATodoReadingUsesItsNewestBoundedSourceWithoutLosingLinks(t *testing.T) {
	t.Parallel()
	event := func(seq int64, by, status, changed string, fields map[string]any) json.RawMessage {
		raw := liveChildStatusEvent(seq, by, status, changed)
		var envelope map[string]any
		if err := json.Unmarshal(raw, &envelope); err != nil {
			t.Fatal(err)
		}
		payload := envelope["payload"].(map[string]any)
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
	for _, tc := range []struct {
		name       string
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			reading := intake.DispatchIssue{Key: writeChild, Status: "todo", Seq: 5}
			if tc.detail {
				reading.LinksKnown, reading.Links = true, []intake.PullRequestLink{{Repo: "acme/detail", Number: 99}}
			}
			w := &workflowRuntime{dispatchProject: "CAPTURE"}
			source, err := w.todoReadingSource(reading, tc.after, tc.events)
			if tc.fails {
				if err == nil {
					t.Fatal("an inconclusive history supplied a todo preservation proof")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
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

func TestTheControllerReadsTodoHistoryOnlyForANewerClosedMember(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	client := &countedTodoLog{Client: &eventLogDispatch{}}
	w := tickRuntime(t, pool, client)
	var observed []intake.IssueStatus
	readings := map[string]intake.DispatchIssue{}
	for i, tc := range []struct {
		name, status, reading, dispatch string
		root, handed                    bool
		seq                             int64
		next                            uint64
		phase                           phase.Phase
		read                            bool
	}{
		{name: "newer todo of a done member", status: "done", reading: "todo", dispatch: "testing", seq: 4, phase: phase.Done, read: true},
		{name: "same endpoint still needs recovery", status: "done", reading: "todo", dispatch: "todo", seq: 4, phase: phase.Done, read: true},
		{name: "an open change does not skip source recovery", status: "done", reading: "todo", seq: 4, next: 1, phase: phase.Done, read: true},
		{name: "phase is checked again by the deciding handler", status: "done", reading: "todo", seq: 4, phase: phase.Verifying, read: true},
		{name: "a phase echo", status: "done", reading: "testing", seq: 4, phase: phase.Done},
		{name: "an active member", status: "testing", reading: "todo", seq: 4, phase: phase.Testing},
		{name: "an own root", status: "done", reading: "todo", root: true, seq: 4, phase: phase.Done},
		{name: "a handed-over child", status: "done", reading: "todo", handed: true, seq: 4, phase: phase.Done},
		{name: "equal sequence", status: "done", reading: "todo", seq: 3, phase: phase.Done},
		{name: "older sequence", status: "done", reading: "todo", seq: 2, phase: phase.Done},
		{name: "unsequenced", status: "done", reading: "todo", phase: phase.Done},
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
		seedTickIssue(t, pool, issue)
		observed = append(observed, intake.IssueStatus{Key: key, Project: "CAPTURE", Status: tc.reading, Seq: tc.seq})
		readings[key] = intake.DispatchIssue{Key: key, Status: tc.reading, Seq: tc.seq}
		if tc.read {
			client.want = append(client.want, key)
		}
	}
	observed = append(observed, observed[0])
	w.sourceTodoReadings(context.Background(), observed, readings)
	if !slices.Equal(client.keys, client.want) {
		t.Fatalf("todo source reads = %v, want only %v", client.keys, client.want)
	}
	for _, after := range client.afters {
		if after != 0 {
			t.Fatalf("todo recovery started after %d, hiding a consumed source at or below the record", after)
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
	if pg.CommitScoped(ctx) {
		return nil, errors.New("the todo history read ran inside an intake transaction")
	}
	d.keys = append(d.keys, key)
	d.afters = append(d.afters, after)
	return d.Client.EventsAfter(ctx, key, after)
}
