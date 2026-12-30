package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testrank"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestTheCopyHoldsLabelsAndRank(t *testing.T) {
	t.Parallel()
	const key = "CAPTURE-3"
	labels, rank := []string{"design", "urgent"}, "a3"
	t.Run("an issue event", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		w := copyRuntime(t, pool, &copyBoard{}, 1)

		applyCopyFact(t, w, "dispatch", "labels-and-rank", capturedDispatchEvent(t, key, 4,
			eventEdit{`"labels":[]`, `"labels":` + jsonOf(t, labels)}, eventEdit{`"rank":"UUU"`, `"rank":` + jsonOf(t, rank)}))

		assertLabelsAndRank(t, pool, key, labels, rank, 4)
	})
	t.Run("a listing", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		w := copyRuntime(t, pool, &copyBoard{listing: []map[string]any{boardSummary(key, "backlog", 5, labels, rank)}}, 1)
		w.consumers = bootClaimConsumers(t, pool)

		if err := w.reconcile(context.Background()); err != nil {
			t.Fatalf("the boot's reconcile of the listing: %v", err)
		}

		assertLabelsAndRank(t, pool, key, labels, rank, 5)
	})
	t.Run("the turn's re-read of one issue", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		w := copyRuntime(t, pool, &copyBoard{issues: map[string]map[string]any{key: boardIssue(key, "in_progress", 7, labels, rank)}}, 1)
		seedWaitingRoot(t, pool, "CAPTURE-1", "A")
		seedTickMirror(t, pool, "CAPTURE-1", "todo", 1, key)
		seedTickMirror(t, pool, key, "todo", 1)

		w.applyControllerTick(context.Background(), time.Now())

		assertLabelsAndRank(t, pool, key, labels, rank, 7)
	})
	t.Run("the answer to the daemon's own status write", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		w := copyRuntime(t, pool, &copyBoard{issues: map[string]map[string]any{key: boardIssue(key, "backlog", 9, labels, rank)}}, 1)
		read, err := w.dispatch.IssueRow(context.Background(), key)
		if err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		written, err := w.dispatch.SetStatusAt(context.Background(), read, "todo")
		if err != nil {
			t.Fatalf("write the status of %s: %v", key, err)
		}

		event := intake.OwnStatusWrite(written, "", "")
		fact := intake.ObservedIssue(written)
		fact.Delivered = &event
		applyCopyFact(t, w, "api", "status/own-write", fact)

		assertLabelsAndRank(t, pool, key, labels, rank, 9)
	})
}

func TestEachReadingKindWritesItsBlockers(t *testing.T) {
	t.Parallel()
	const waiter, blocker, other = "CAPTURE-3", "CAPTURE-7", "CAPTURE-8"
	t.Run("an issue event", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		w := copyRuntime(t, pool, &copyBoard{}, 1)
		seedWaitingRoot(t, pool, waiter, "A")
		seedTickMirror(t, pool, blocker, "in_progress", 1)

		applyCopyFact(t, w, "dispatch", "blocked-by", capturedDispatchEvent(t, waiter, 4,
			eventEdit{`"labels":[]`, `"blocked_by":` + jsonOf(t, []string{blocker}) + `,"labels":["legion"]`}))

		if got := copied(t, pool, waiter); !slices.Equal(got.blockers, []string{blocker}) || got.blockersSeq != 4 {
			t.Fatalf("the copy holds %s waiting on %q at %d, want %s at the event's 4", waiter, got.blockers, got.blockersSeq, blocker)
		}
		if slotted := tickSlotted(t, pool); len(slotted) != 0 {
			t.Fatalf("slots = %v, want none: %s waits on %s, which is in progress", slotted, waiter, blocker)
		}
	})
	t.Run("the first boot's listing", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		w := copyRuntime(t, pool, &copyBoard{listing: []map[string]any{
			boardSummary(waiter, "todo", 4, []string{"legion"}, "A", blocker),
			boardSummary(blocker, "in_progress", 6, []string{}, "B"),
		}}, 1)
		w.consumers = bootClaimConsumers(t, pool)
		seedWaitingRoot(t, pool, waiter, "A")
		if _, err := pool.Exec(context.Background(), `insert into dispatch_issue_refills (project) values ($1)`, "CAPTURE"); err != nil {
			t.Fatalf("mark CAPTURE for the refill: %v", err)
		}

		if err := w.reconcile(context.Background()); err != nil {
			t.Fatalf("the boot's reconcile of the listing: %v", err)
		}

		if got := copied(t, pool, waiter); !slices.Equal(got.blockers, []string{blocker}) || got.blockersSeq != 4 {
			t.Fatalf("the copy holds %s waiting on %q at %d, want %s at the listed 4", waiter, got.blockers, got.blockersSeq, blocker)
		}
		if got := copied(t, pool, blocker); got.status != "in_progress" || got.statusSeq != 6 {
			t.Fatalf("the copy holds %s %q at %d, want in_progress at the listed 6", blocker, got.status, got.statusSeq)
		}
		if marks := refillMarks(t, pool); marks["CAPTURE"] == "" {
			t.Fatalf("the refill marks = %q, want CAPTURE's stamped by the boot that refilled", marks)
		}
		if slotted := tickSlotted(t, pool); len(slotted) != 0 {
			t.Fatalf("slots = %v, want none: %s waits on %s, which is in progress", slotted, waiter, blocker)
		}
	})
	t.Run("the turn's re-read", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		w := copyRuntime(t, pool, &copyBoard{issues: map[string]map[string]any{
			blocker: boardIssue(blocker, "in_progress", 7, []string{"legion"}, "B", other),
		}}, 1)
		seedWaitingRoot(t, pool, waiter, "A")
		seedTickMirror(t, pool, waiter, "todo", 1, blocker)
		seedWaitingRoot(t, pool, blocker, "B")
		seedTickMirror(t, pool, blocker, "todo", 1)

		w.applyControllerTick(context.Background(), time.Now())

		got := copied(t, pool, blocker)
		if got.status != "in_progress" || got.statusSeq != 7 || !slices.Equal(got.blockers, []string{other}) || got.blockersSeq != 7 {
			t.Fatalf("the copy holds %s %q at %d waiting on %q at %d, want the turn's reading: in_progress waiting on %s, both at 7",
				blocker, got.status, got.statusSeq, got.blockers, got.blockersSeq, other)
		}
		if slotted := tickSlotted(t, pool); len(slotted) != 0 {
			t.Fatalf("slots = %v, want none: %s waits on %s, in progress, and %s on %s, of which the copy holds no row",
				slotted, waiter, blocker, blocker, other)
		}
	})
	t.Run("a reparented queued issue's Dispatch event", func(t *testing.T) {
		const tree = "CAPTURE-1"
		pool := isolatedOutboxPool(t)
		w := copyRuntime(t, pool, &copyBoard{}, 2)
		seedLiveTree(t, pool, tree)
		seedWaitingRoot(t, pool, waiter, "B")
		seedTickMirror(t, pool, blocker, "in_progress", 1)

		applyCopyFact(t, w, "dispatch", "queued-root-reparented", intake.DispatchIssue{
			Key: waiter, Parent: tree, Status: "todo", Blockers: []string{blocker}, Seq: 4,
			Type: "issue.updated", Title: waiter, Rank: "B", HandedOver: true, ResolvedRepo: "acme/widgets",
		})

		if got := copied(t, pool, waiter); !slices.Equal(got.blockers, []string{blocker}) || got.blockersSeq != 4 {
			t.Fatalf("the copy holds %s waiting on %q at %d, want %s at the read's 4", waiter, got.blockers, got.blockersSeq, blocker)
		}
		recorded, err := w.recordedIssue(context.Background(), waiter)
		if err != nil {
			t.Fatalf("read the record of %s: %v", waiter, err)
		}
		if recorded == nil || recorded.Tree != tree || recorded.Phase != phase.Admitted {
			t.Fatalf("%s = %#v, want it in the tree of %s at admitted: its first phase waits on %s", waiter, recorded, tree, blocker)
		}
		if slotted := tickSlotted(t, pool); slices.Contains(slotted, waiter) {
			t.Fatalf("slots = %v, want none for %s: it waits on %s, which is in progress", slotted, waiter, blocker)
		}
	})
}

func TestAnEventsParentIsInTheCopyBeforeItsDecisions(t *testing.T) {
	t.Parallel()
	const root, child, elsewhere = "CAPTURE-1", "CAPTURE-3", "CAPTURE-9"
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	w := copyRuntime(t, pool, &copyBoard{workflows: map[string]dispatch.WorkflowSnapshot{root: {Issue: root, Project: "CAPTURE",
		Revision: 4, Open: true, Status: "in_progress", Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: true},
		Plan: &dispatch.WorkflowPlan{ID: workflow.PlanID(root, 1), Generation: 1, Source: record.PlanSourceDefault,
			Tasks: []dispatch.WorkflowTask{{ID: "default"}}}}}}, 1)
	var readsMu sync.Mutex
	reads := map[string]int{}
	w.admission.UseTaskReader(func(key string) {
		readsMu.Lock()
		defer readsMu.Unlock()
		reads[key]++
	})
	readsOf := func(key string) int {
		readsMu.Lock()
		defer readsMu.Unlock()
		return reads[key]
	}
	seedTickIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "CAPTURE", Title: root, Tree: root, Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "A", HandedOver: true})
	holdSlot(t, pool, root)
	openTree(t, pool, "CAPTURE", root)
	seedTickMirror(t, pool, root, "in_progress", 1)
	putOutboxGate(t, pool, record.NewStore(), record.DesignGate{Issue: root, ArtifactID: "artifact-1", LatestVersion: 1})
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutDispatchIssue(ctx, tx, record.DispatchReading{Key: child, Project: "CAPTURE", Seq: 5,
			Status: record.Carry("backlog"), Parent: record.Carry(root), Blockers: record.Carry[[]string](nil)})
	}); err != nil {
		t.Fatalf("seed the copy's row of %s: %v", child, err)
	}
	state := func(when string) {
		t.Helper()
		recorded, err := w.recordedIssue(ctx, root)
		if err != nil || recorded == nil {
			t.Fatalf("read %s: %#v, %v", root, recorded, err)
		}
		reserved, err := store.ReadOnly(ctx, pool, "read the reservations", w.records.SlotReservations)
		if err != nil {
			t.Fatalf("read the reservations: %v", err)
		}
		t.Logf("%s: %s phase %s released %t seq %d; slots %v; reservations %+v; reads %d", when, root, recorded.Phase,
			recorded.ReleasedForWaitAt != nil, recorded.LastDispatchSeq, tickSlotted(t, pool), reserved, readsOf(root))
	}
	applyReadCopyFact(t, w, root, "dispatch", "gate-approved", intake.DispatchArtifact{Key: root, ArtifactID: "artifact-1",
		Kind: intake.DispatchArtifactApproved, Version: 1, Mark: record.EventMark{Seq: 4, At: time.Now().Add(-time.Hour).UTC()}, Actor: dispatch.Actor{Kind: "user", ID: "alice"}})
	state("after the approval's pass")
	settleReadCopyFacts(t, w, root)
	state("after the approval's settle")

	applyReadCopyFact(t, w, root, "controller", "tick", intake.ControllerTick{})
	settleReadCopyFacts(t, w, root)
	state("after the tick")
	if got := recordedPhase(t, w, root); got != phase.Admitted {
		t.Fatalf("%s after a fact that changes nothing = %s, want it at admitted: %s, open under it, holds its first phase", root, got, child)
	}
	if got := readsOf(root); got != 0 {
		t.Fatalf("reads of %s's tasks before %s moved = %d, want none: %s, open under it in the copy, holds its first phase", root, child, got, child)
	}

	applyReadCopyFact(t, w, root, "dispatch", "moved", capturedDispatchEvent(t, child, 6,
		eventEdit{`"parent":null`, `"parent":` + jsonOf(t, elsewhere)}, eventEdit{`"status":"todo"`, `"status":"backlog"`}))
	state("after the move's pass")

	if got := copied(t, pool, child); got.parent != elsewhere || got.parentSeq != 6 {
		t.Fatalf("the copy holds %s under %q at %d, want %s at the event's 6", child, got.parent, got.parentSeq, elsewhere)
	}
	moveReads := readsOf(root)
	settleReadCopyFacts(t, w, root)
	state("after the move's settle")
	if moveReads != 1 {
		t.Fatalf("reads of %s's tasks that the event moving %s asked = %d, want one: that event's own admission pass reads %s under %s",
			root, child, moveReads, child, elsewhere)
	}
	startFirstPhaseOf(t, pool, w.engine, root)
	if got := recordedPhase(t, w, root); got != phase.Planning {
		t.Fatalf("%s after the read of its tasks = %s, want it planning", root, got)
	}
}

func applyReadCopyFact(t *testing.T, w *workflowRuntime, read, source, id string, fact intake.Fact) {
	t.Helper()
	result, err := intake.ApplyFact(w.admission.ReadTaskAdmission(context.Background(), []string{read}), w.pool, source, id, fact, w.handlers...)
	if err != nil {
		t.Fatalf("apply %s: %v", id, err)
	}
	if result.Refusal != nil {
		t.Fatalf("apply %s: refused %#v", id, result.Refusal)
	}
}

func settleReadCopyFacts(t *testing.T, w *workflowRuntime, read string) {
	t.Helper()
	ctx := pg.Worker(t.Context(), pg.ClassSupervise)
	if err := payOwedPasses(w.admission.ReadTaskAdmission(ctx, []string{read}), w.pool, w.handlers...); err != nil {
		t.Fatal(err)
	}
	if err := testrank.Answer(w.admission.ReadTaskAdmission(ctx, []string{read}), w.pool, w.admission,
		func(ctx context.Context, ask intake.RankAsk) (*record.RankDecision, error) {
			requestedAt := time.Now()
			answer, err := w.dispatch.DeliveryRank(ctx, ask.Project, ask.Returned, ask.Starting, ask.Holding, ask.Waiting)
			if err != nil {
				return nil, err
			}
			if answer.Decision == nil {
				return nil, fmt.Errorf("no decision in %+v", answer)
			}
			return rankDecisionFromDispatch(answer.Decision, requestedAt), nil
		}, w.handlers...); err != nil {
		t.Fatal(err)
	}
}

func copyRuntime(t *testing.T, pool *store.Pool, board *copyBoard, slots int) *workflowRuntime {
	t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	registerProjectController(t, pool, "CAPTURE")
	cfg := config.Config{Project: "CAPTURE", DispatchURL: dispatchBoard(t, board.serve(t)), AdmissionCap: slots,
		Projects: map[string]config.Project{"CAPTURE": {}}}
	tokens := loginTokens{appauth.Implement: "legion-implementer[bot]", appauth.Review: "legion-reviewer[bot]"}
	w, err := openWorkflow(ctx, cfg, st, stateTestRun, "project-id", sharedScratchBroker().daemonTransport(cfg.Project, nil), nil, newRepositories(cfg.Project, cfg.RepositoryRenames),
		appauth.NewInstalled(), slog.New(slog.NewTextHandler(io.Discard, nil)), tokens, repositoriesGitHub(t), nil, "", time.Now, nil, nil, ownActs{}, nil, func() {})
	if err != nil {
		t.Fatalf("open the workflow: %v", err)
	}
	w.bootID = "test-boot"
	return w
}

type copyBoard struct {
	listing   []map[string]any
	issues    map[string]map[string]any
	workflows map[string]dispatch.WorkflowSnapshot
}

func (b *copyBoard) serve(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if servedBootCall(t, w, r, "CAPTURE") {
			return
		}
		key, v2 := strings.CutPrefix(r.URL.Path, "/api/v2/issues/")
		if !v2 {
			key = strings.TrimPrefix(r.URL.Path, "/api/v1/issues/")
		}
		var body any
		snapshot, read := b.workflows[strings.TrimSuffix(key, "/workflow")]
		switch issue := b.issues[key]; {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/issues":
			body = b.listing
		case r.Method == http.MethodGet && !v2 && strings.HasSuffix(key, "/events") &&
			slices.ContainsFunc(b.listing, func(row map[string]any) bool { return row["key"] == strings.TrimSuffix(key, "/events") }):
			body = []json.RawMessage{}
		case r.Method == http.MethodGet && v2 && r.URL.RawQuery == "exclude=artifacts" && issue != nil:
			body = issue
		case r.Method == http.MethodGet && v2 && strings.HasSuffix(key, "/workflow") && read:
			body = snapshot
		case r.Method == http.MethodPatch && !v2 && issue != nil:
			var write struct {
				Status string `json:"status"`
			}
			if err := json.NewDecoder(r.Body).Decode(&write); err != nil {
				t.Errorf("decode the daemon's write of %s: %v", key, err)
			}
			written := maps.Clone(issue)
			written["status"] = write.Status
			body = written
		default:
			t.Errorf("Dispatch request = %s %s", r.Method, r.URL.Path)
			http.Error(w, "not served", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("write %s: %v", r.URL.Path, err)
		}
	}
}

func boardSummary(key, status string, seq int64, labels []string, rank string, blockedBy ...string) map[string]any {
	return map[string]any{"key": key, "title": key, "status": status, "rank": rank, "labels": labels, "parent": nil,
		"blocked_by": append([]string{}, blockedBy...), "last_seq": seq, "claim": nil, "resolved_repo": "acme/widgets"}
}

func boardIssue(key, status string, seq int64, labels []string, rank string, blockedBy ...string) map[string]any {
	issue := boardSummary(key, status, seq, labels, rank, blockedBy...)
	issue["project"] = "CAPTURE"
	return issue
}

type eventEdit struct{ from, to string }

func capturedDispatchEvent(t *testing.T, key string, seq int64, edits ...eventEdit) intake.Fact {
	t.Helper()
	captured, err := os.ReadFile("../intake/testdata/dispatch/issue-updated.json")
	if err != nil {
		t.Fatalf("read the captured Dispatch issue.updated event: %v", err)
	}
	var envelope struct {
		Payload string `json:"payload"`
	}
	if err := json.Unmarshal(captured, &envelope); err != nil {
		t.Fatalf("decode the captured envelope: %v", err)
	}
	event := strings.ReplaceAll(envelope.Payload, `"CAPTURE-3"`, strconv.Quote(key))
	for _, edit := range append([]eventEdit{
		{`"seq":2,`, fmt.Sprintf(`"seq":%d,`, seq)},
		{`"last_seq":2,`, fmt.Sprintf(`"last_seq":%d,`, seq)},
		{`"resolved_repo":"sjawhar/legion"`, `"resolved_repo":"acme/widgets"`},
	}, edits...) {
		edited := strings.Replace(event, edit.from, edit.to, 1)
		if edited == event {
			t.Fatalf("the captured event has no %s to replace", edit.from)
		}
		event = edited
	}
	fact, _, err := intake.DecodeDispatchEvent("CAPTURE", key, []byte(event))
	if err != nil || fact == nil {
		t.Fatalf("decode the captured event = %#v, %v; want an issue fact", fact, err)
	}
	return fact
}

func jsonOf(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %#v: %v", value, err)
	}
	return string(encoded)
}

func applyCopyFact(t *testing.T, w *workflowRuntime, source, id string, fact intake.Fact) {
	t.Helper()
	result, err := intake.ApplyFact(context.Background(), w.pool, source, id, fact, w.handlers...)
	if err != nil {
		t.Fatalf("apply %s: %v", id, err)
	}
	if result.Refusal != nil {
		t.Fatalf("apply %s: refused %#v", id, result.Refusal)
	}
	drainFixtureRank(t, w.pool, w.admission, w.dispatch, w.handlers...)
}

type copiedValues struct {
	status      string
	statusSeq   int64
	parent      string
	parentSeq   int64
	blockers    []string
	blockersSeq int64
	labels      []string
	labelsSeq   int64
	rank        string
	rankSeq     int64
}

func copied(t *testing.T, pool *store.Pool, key string) copiedValues {
	t.Helper()
	var row copiedValues
	if err := pool.QueryRow(context.Background(), `select status, status_seq, coalesce(parent, ''), parent_seq, blockers, blockers_seq,
		labels, labels_seq, rank, rank_seq from dispatch_issues where key = $1`, key).Scan(&row.status, &row.statusSeq, &row.parent,
		&row.parentSeq, &row.blockers, &row.blockersSeq, &row.labels, &row.labelsSeq, &row.rank, &row.rankSeq); err != nil {
		t.Fatalf("read the row of %s in the copy: %v", key, err)
	}
	return row
}

func assertLabelsAndRank(t *testing.T, pool *store.Pool, key string, labels []string, rank string, seq int64) {
	t.Helper()
	got := copied(t, pool, key)
	if !slices.Equal(got.labels, labels) || got.labelsSeq != seq || got.rank != rank || got.rankSeq != seq {
		t.Fatalf("the copy holds %s's labels %q at %d and rank %q at %d, want the reading's %q and %q, both at %d",
			key, got.labels, got.labelsSeq, got.rank, got.rankSeq, labels, rank, seq)
	}
}

func recordedPhase(t *testing.T, w *workflowRuntime, key string) phase.Phase {
	t.Helper()
	recorded, err := w.recordedIssue(context.Background(), key)
	if err != nil || recorded == nil {
		t.Fatalf("read the record of %s = %#v, %v; want it recorded", key, recorded, err)
	}
	return recorded.Phase
}

func seedLiveTree(t *testing.T, pool *store.Pool, tree string) {
	t.Helper()
	seedTickIssue(t, pool, record.Issue{Key: tree, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "CAPTURE", Title: tree, Tree: tree, Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "A",
		HandedOver: true, LastDispatchSeq: 1})
	holdSlot(t, pool, tree)
	openTree(t, pool, "CAPTURE", tree)
	approved := 1
	putOutboxGate(t, pool, record.NewStore(), record.DesignGate{Issue: tree, ArtifactID: "artifact-" + tree, LatestVersion: 1, ApprovedVersion: &approved})
}
