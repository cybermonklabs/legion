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
	"strings"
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

func TestThePeriodicTurnReadsOnlyTheOpenChildrenOfStartedParents(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	client := &tickDispatch{}
	w := tickRuntime(t, pool, client)

	seedWaitingRoot(t, pool, "LEGION-BLOCKED", "A")
	seedTickMirror(t, pool, "LEGION-BLOCKED", "todo", 1, "EXT-1")
	seedHeldChild(t, pool, "LEGION-CHILD", "LEGION-BLOCKED")
	seedTickMirror(t, pool, "LEGION-CHILD", "todo", 1, "EXT-1", "EXT-2")
	seedStartedParent(t, pool, startedParent)
	seedTickChild(t, pool, "EXT-OPEN", startedParent, "todo", 1)
	seedTickChild(t, pool, "EXT-DONE", startedParent, "done", 1)

	w.applyControllerTick(context.Background(), time.Now())

	if asked, want := client.asked(), []string{"EXT-OPEN"}; !slices.Equal(asked, want) {
		t.Fatalf("the turn asked Dispatch for %v, want exactly %v: it reads the open children of a started parent and no blocker of a waiting issue", asked, want)
	}
	if listings := client.listings(); listings != 1 {
		t.Fatalf("the turn listed the project %d times, want once, for the children of %s in this project", listings, startedParent)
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

	w.applyControllerTick(context.Background(), time.Now())

	if asked, listings := client.asked(), client.listings(); len(asked) != 0 || listings != 0 {
		t.Fatalf("the turn asked Dispatch for %v and listed the project %d times, want neither", asked, listings)
	}
	if slotted := tickSlotted(t, pool); !slices.Equal(slotted, []string{"LEGION-FREE"}) {
		t.Fatalf("slots = %v, want the unblocked root admitted as ever", slotted)
	}
}

func TestARootWhoseBlockerClosedWithNoEventWaitsForDispatchsUnmetList(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	client := &tickDispatch{issues: map[string]dispatch.Issue{
		"CAPTURE-B1": {Key: "CAPTURE-B1", Project: "CAPTURE", Status: "done", LastSeq: 7},
	}}
	w := tickRuntime(t, pool, client)

	seedWaitingRoot(t, pool, "LEGION-BLOCKED", "A")
	seedTickMirror(t, pool, "LEGION-BLOCKED", "todo", 1, "CAPTURE-B1")
	seedTickMirror(t, pool, "CAPTURE-B1", "todo", 1)

	w.applyControllerTick(context.Background(), time.Now())

	if asked, listings := client.asked(), client.listings(); len(asked) != 0 || listings != 0 {
		t.Fatalf("the turn asked Dispatch for %v and listed the project %d times, want neither: the turn reads no blocker", asked, listings)
	}
	if slotted := tickSlotted(t, pool); len(slotted) != 0 {
		t.Fatalf("slots = %v after the turn, want the root still waiting: Dispatch's list of its unmet blockers still names CAPTURE-B1", slotted)
	}

	applyFact(t, pool, "dispatch", "eligible", intake.DispatchEligibility{Key: "LEGION-BLOCKED", Seq: 2, Eligible: true}, w.handlers...)

	if slotted := tickSlotted(t, pool); !slices.Equal(slotted, []string{"LEGION-BLOCKED"}) {
		t.Fatalf("slots = %v, want the root admitted once Dispatch reports no unmet blocker", slotted)
	}
}

func TestThePeriodicTurnWakesTheControllerWhenTheDispatchReadFails(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	registerProjectController(t, pool, "CAPTURE")
	client := &tickDispatch{err: errors.New("dispatch is unreachable")}
	w := tickRuntime(t, pool, client)

	seedStartedParent(t, pool, startedParent)
	seedTickChild(t, pool, "EXT-1", startedParent, "todo", 1)

	w.applyControllerTick(context.Background(), time.Now())

	if asked := client.asked(); !slices.Equal(asked, []string{"EXT-1"}) {
		t.Fatalf("the turn asked Dispatch for %v, want EXT-1, the open child of %s", asked, startedParent)
	}
	if notices := tickNotices(t, pool); notices != 1 {
		t.Fatalf("tick controller notices = %d after a failed read, want the one wake the tick always carries", notices)
	}
	if row := tickMirrorRow(t, pool, "EXT-1"); row.Status != "todo" || row.Seq != 1 {
		t.Fatalf("the mirror holds EXT-1 as %+v, want it as it stood (todo, 1): a failed read tells the daemon nothing new", row)
	}
}

func TestThePeriodicTurnReadsTheOwnChildrenOfStartedParentsFromOneListing(t *testing.T) {
	t.Parallel()
	for _, count := range []int{blockers.ReadFanout, blockers.ReadFanout + 1} {
		t.Run(fmt.Sprintf("%d open children", count), func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			client := &tickDispatch{}
			parent := startedParent
			for i := 1; i <= count; i++ {
				client.summaries = append(client.summaries, dispatch.IssueSummary{Key: ownChild(i), Status: "done", Parent: &parent, LastSeq: 7})
			}
			w := tickRuntime(t, pool, client)
			seedStartedParent(t, pool, startedParent)
			seedOpenChildren(t, pool, startedParent, count)

			w.applyControllerTick(context.Background(), time.Now())

			if asked, listings := client.asked(), client.listings(); len(asked) != 0 || listings != 1 {
				t.Fatalf("the turn made %d single reads and %d listings, want none and one", len(asked), listings)
			}
			mirrored := tickMirrored(t, pool)
			for i := 1; i <= count; i++ {
				key := ownChild(i)
				if row := mirrored[key]; row.Status != "done" || row.Seq != 7 {
					t.Fatalf("the mirror holds %s at %q seq %d, want the listing's own reading (done, 7)", key, row.Status, row.Seq)
				}
			}
		})
	}
}

func TestThePeriodicTurnsReReadMirrorsTheClaim(t *testing.T) {
	t.Parallel()
	t.Run("a single read", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		client := &tickDispatch{issues: map[string]dispatch.Issue{
			"EXT-1": {Key: "EXT-1", Project: "EXT", Status: "in_progress", LastSeq: 7, Claim: &dispatch.Claim{Kind: "user", ID: "alice"}},
		}}
		w := tickRuntime(t, pool, client)
		seedStartedParent(t, pool, startedParent)
		seedTickChild(t, pool, "EXT-1", startedParent, "todo", 1)

		w.applyControllerTick(context.Background(), time.Now())

		if row := tickMirrorRow(t, pool, "EXT-1"); row.ClaimedBy != "user:alice" || row.ClaimSeq != 7 {
			t.Fatalf("the mirror holds EXT-1's claim as %q at %d, want the turn's reading (user:alice, 7)", row.ClaimedBy, row.ClaimSeq)
		}
	})
	t.Run("the listing", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		parent := startedParent
		client := &tickDispatch{summaries: []dispatch.IssueSummary{
			{Key: ownChild(1), Status: "in_progress", Parent: &parent, LastSeq: 7, ClaimedBy: "user:alice"},
		}}
		w := tickRuntime(t, pool, client)
		seedStartedParent(t, pool, startedParent)
		seedOpenChildren(t, pool, startedParent, 1)

		w.applyControllerTick(context.Background(), time.Now())

		if row := tickMirrored(t, pool)[ownChild(1)]; row.ClaimedBy != "user:alice" || row.ClaimSeq != 7 {
			t.Fatalf("the mirror holds %s's claim as %q at %d, want the listing's reading (user:alice, 7)", ownChild(1), row.ClaimedBy, row.ClaimSeq)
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

func ownChild(i int) string { return fmt.Sprintf("CAPTURE-C%d", i) }

func seedOpenChildren(t *testing.T, pool *store.Pool, parent string, count int) {
	t.Helper()
	for i := 1; i <= count; i++ {
		seedTickChild(t, pool, ownChild(i), parent, "in_progress", 1)
	}
}

func seedTickChild(t *testing.T, pool *store.Pool, key, parent, status string, seq int64) {
	t.Helper()
	project, _, _ := strings.Cut(key, "-")
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutDispatchIssue(ctx, tx, record.DispatchReading{Key: key, Project: project, Seq: seq,
			Status: record.Carry(status), Parent: record.Carry(parent), Eligible: record.Carry(true)})
	}); err != nil {
		t.Fatalf("seed the mirror row of %s under %s: %v", key, parent, err)
	}
}

func seedTickIssue(t *testing.T, pool *store.Pool, issue record.Issue, opts ...seedOption) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, record.NewStore(), issue, issue.Phase, opts...)
		return err
	}); err != nil {
		t.Fatalf("seed the record of %s: %v", issue.Key, err)
	}
}

func seedTickMirror(t *testing.T, pool *store.Pool, key, status string, seq int64, blocked ...string) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutDispatchIssue(context.Background(), tx, record.DispatchReading{Key: key, Project: "CAPTURE", Seq: seq,
			Status: record.Carry(status), Parent: record.Carry(""), Eligible: record.Carry(len(blocked) == 0)})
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

func tickMirrorRow(t *testing.T, pool *store.Pool, key string) record.DispatchIssueRow {
	t.Helper()
	rows, err := store.ReadOnly(context.Background(), pool, "read the mirror row of "+key, func(ctx context.Context, tx pgx.Tx) ([]record.DispatchIssueRow, error) {
		return record.NewStore().DispatchIssuesOf(ctx, tx, []string{key})
	})
	if err != nil {
		t.Fatalf("read the mirror row of %s: %v", key, err)
	}
	for _, row := range rows {
		if row.Key == key {
			return row
		}
	}
	t.Fatalf("the mirror holds no row of %s", key)
	return record.DispatchIssueRow{}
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
