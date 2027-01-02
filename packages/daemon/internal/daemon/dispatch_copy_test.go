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
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testrank"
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
		const typed = "CAPTURE-5"
		pool := isolatedOutboxPool(t)
		w := copyRuntime(t, pool, &copyBoard{listing: []map[string]any{
			boardSummary(waiter, "todo", 4, []string{"legion"}, "A", blocker),
			boardSummary(typed, "todo", 3, []string{"legion"}, "D", blocker),
			boardSummary(blocker, "in_progress", 6, []string{}, "B"),
			boardSummary(other, "done", 5, []string{}, "C", "OTHER-1"),
		}, workflows: map[string]map[string]any{waiter: {
			"issue": waiter, "project": "CAPTURE", "revision": 4, "open": true, "labeled": true, "status": "todo",
			"plan":      map[string]any{"id": "positional", "source": "owner", "tasks": []map[string]any{{"id": "work"}}},
			"admission": map[string]any{"eligible": false, "blocked_by": []string{blocker}},
		}, typed: {
			"issue": typed, "project": "CAPTURE", "revision": 3, "open": true, "labeled": true, "status": "todo",
			"admission": map[string]any{"eligible": false, "blocked_by": []string{blocker}},
		}}}, 1)
		w.consumers = bootClaimConsumers(t, pool)
		w.taskIssues = &taskIssueQueue{work: w}
		seedWaitingRoot(t, pool, waiter, "A")
		seedWaitingRoot(t, pool, typed, "D")
		if _, err := pool.Exec(context.Background(), `insert into dispatch_issue_refills (project) values ($1)`, "CAPTURE"); err != nil {
			t.Fatalf("mark CAPTURE for the refill: %v", err)
		}

		if err := w.reconcileTaskAdmissionAtBoot(context.Background()); err != nil {
			t.Fatalf("the production boot's reconcile of the listing: %v", err)
		}

		if got := copied(t, pool, waiter); !slices.Equal(got.blockers, []string{blocker}) || got.blockersSeq != 4 {
			t.Fatalf("the copy holds %s waiting on %q at %d, want %s at the listed 4", waiter, got.blockers, got.blockersSeq, blocker)
		}
		if got := copied(t, pool, blocker); got.status != "in_progress" || got.statusSeq != 6 {
			t.Fatalf("the copy holds %s %q at %d, want in_progress at the listed 6", blocker, got.status, got.statusSeq)
		}
		if got := copied(t, pool, typed); len(got.blockers) != 0 || got.blockersSeq != 0 {
			t.Fatalf("the copy holds %s waiting on %q at %d, want no blockers: the boot asked Dispatch, which gives typed admission",
				typed, got.blockers, got.blockersSeq)
		}
		if got := copied(t, pool, other); got.status != "done" || !slices.Equal(got.blockers, []string{"OTHER-1"}) || got.blockersSeq != 5 {
			t.Fatalf("the copy holds %s %q waiting on %q at %d, want done waiting on OTHER-1 at the listed 5: the boot asked Dispatch nothing of it, so the refill keeps the listing's blockers",
				other, got.status, got.blockers, got.blockersSeq)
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
	positional := map[string]map[string]any{}
	for _, key := range []string{root, child, elsewhere} {
		positional[key] = map[string]any{"issue": key, "project": "CAPTURE", "revision": 100, "status": "in_progress", "open": true, "labeled": true,
			"plan": map[string]any{"id": "positional", "source": "owner", "tasks": []map[string]any{{"id": "work"}}}, "admission": map[string]any{"eligible": true}}
	}
	w := copyRuntime(t, pool, &copyBoard{workflows: positional,
		issues: map[string]map[string]any{root: boardIssue(root, "in_progress", 100, []string{"legion"}, "A")}}, 1)
	var read sync.Mutex
	var reads []string
	w.admission.UseTaskReader(func(key string) {
		read.Lock()
		defer read.Unlock()
		reads = append(reads, key)
	})
	taskReads := func() []string {
		read.Lock()
		defer read.Unlock()
		return slices.Clone(reads)
	}
	apply := func(source, id string, fact intake.Fact) {
		t.Helper()
		if result, err := intake.ApplyFact(ctx, w.pool, source, id, fact, w.handlers...); err != nil || result.Refusal != nil {
			t.Fatalf("apply %s = %+v, %v; want it accepted", id, result.Refusal, err)
		}
	}
	settle := func(id string) {
		t.Helper()
		work := pg.Worker(ctx, pg.ClassSupervise)
		for paid := 0; ; paid++ {
			answers, err := w.readOwedTaskAdmission(work)
			if err != nil {
				t.Fatalf("read Dispatch's admission answers after %s: %v", id, err)
			}
			if err := testrank.DrainAdmission(answers, w.pool, w.admission, w.handlers...); err != nil {
				t.Fatalf("answer the rank asks after %s: %v", id, err)
			}
			owed, settled, last := w.admission.OwedPasses()
			if owed <= settled {
				return
			}
			if paid == 3 {
				t.Fatalf("the owed passes after %s did not settle: owed %d, paid %d", id, owed, settled)
			}
			if _, err := w.applyOwedAdmissionPass(work, fmt.Sprintf("owed-pass:%s:%d", id, paid), intake.OwedPass{Since: last.Began}); err != nil {
				t.Fatalf("pay the owed pass %d after %s: %v", paid, id, err)
			}
		}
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
	apply("dispatch", "gate-approved", intake.DispatchArtifact{Key: root, ArtifactID: "artifact-1",
		Kind: intake.DispatchArtifactApproved, Version: 1, Mark: record.EventMark{Seq: 4, At: time.Now().Add(-time.Hour).UTC()}, Actor: dispatch.Actor{Kind: "user", ID: "alice"}})
	settle("gate-approved")
	apply("controller", "tick", intake.ControllerTick{})
	settle("tick")
	if got, asked := recordedPhase(t, w, root), taskReads(); got != phase.Admitted || len(asked) != 0 {
		t.Fatalf("%s after its approval and a tick = %s with the task reads %v, want it at admitted and no read: its plan names no roles, so the copy decides, and %s, open under it there, holds its first phase",
			root, got, asked, child)
	}

	apply("dispatch", "moved", capturedDispatchEvent(t, child, 6,
		eventEdit{`"parent":null`, `"parent":` + jsonOf(t, elsewhere)}, eventEdit{`"status":"todo"`, `"status":"backlog"`}))
	if got := copied(t, pool, child); got.parent != elsewhere || got.parentSeq != 6 {
		t.Fatalf("the copy holds %s under %q at %d, want %s at the event's 6", child, got.parent, got.parentSeq, elsewhere)
	}
	if asked := taskReads(); len(asked) != 0 {
		t.Fatalf("the event that moved %s asked for the task reads %v, want none: it carries no answer of Dispatch for %s, so the pass that reads one decides",
			child, asked, root)
	}
	settle("moved")
	if asked := taskReads(); !slices.Contains(asked, root) {
		t.Fatalf("the pass after the event that moved %s asked for the task reads %v, want %s's: its plan names no roles, so that pass reads %s under %s in the copy and starts %s's first phase from its task read",
			child, asked, root, child, elsewhere, root)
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
	mu        sync.Mutex
	listing   []map[string]any
	issues    map[string]map[string]any
	workflows map[string]map[string]any
	moves     map[string][]copyMove
	answers   map[string]map[string]any
}

type copyMove struct {
	seq   int64
	event json.RawMessage
}

func (b *copyBoard) serve(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if servedBootCall(t, w, r, "CAPTURE") {
			return
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		defer func() {
			t.Logf("BOARD %s %s key %q: moves %d, issue %v", r.Method, r.URL, r.Header.Get(dispatch.IdempotencyKeyHeader), len(b.moves["CAPTURE-1"]), b.issues["CAPTURE-1"])
		}()
		key, v2 := strings.CutPrefix(r.URL.Path, "/api/v2/issues/")
		work, ofWork := strings.CutPrefix(r.URL.Path, "/api/internal/issues/")
		var body any
		switch issue := b.issues[key]; {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues":
			body = dispatchtest.Page(r.URL.Query(), b.listing)
		case r.Method == http.MethodGet && v2 && strings.HasSuffix(key, "/events") &&
			slices.ContainsFunc(b.listing, func(row map[string]any) bool { return row["key"] == strings.TrimSuffix(key, "/events") }):
			after, err := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
			if err != nil {
				t.Errorf("the daemon's read of %s asks for the events after %q: %v", r.URL.Path, r.URL.Query().Get("after"), err)
			}
			later := []json.RawMessage{}
			for _, move := range b.moves[strings.TrimSuffix(key, "/events")] {
				if move.seq > after {
					later = append(later, move.event)
				}
			}
			body = dispatchtest.Page(r.URL.Query(), later)
		case r.Method == http.MethodGet && ofWork && strings.HasSuffix(work, "/workflow") && b.workflows[strings.TrimSuffix(work, "/workflow")] != nil:
			body = b.workflows[strings.TrimSuffix(work, "/workflow")]
		case r.Method == http.MethodGet && v2 && r.URL.RawQuery == "exclude=artifacts" && issue != nil:
			body = issue
		case r.Method == http.MethodPatch && v2 && issue != nil:
			body = b.write(t, key, r)
		default:
			t.Errorf("Dispatch request = %s %s", r.Method, r.URL.Path)
			http.Error(w, "not served", http.StatusNotFound)
			return
		}
		if idempotencyKey := r.Header.Get(dispatch.IdempotencyKeyHeader); idempotencyKey != "" {
			w.Header().Set(dispatch.IdempotencyKeyHeader, idempotencyKey)
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("write %s: %v", r.URL.Path, err)
		}
	}
}

func (b *copyBoard) write(t *testing.T, key string, r *http.Request) map[string]any {
	idempotencyKey := r.Header.Get(dispatch.IdempotencyKeyHeader)
	if answer := b.answers[idempotencyKey]; answer != nil {
		return answer
	}
	var write struct {
		Status         *string `json:"status"`
		CheckAdmission bool    `json:"check_admission"`
		Actor          struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"actor"`
	}
	if err := json.NewDecoder(r.Body).Decode(&write); err != nil {
		t.Errorf("decode the daemon's write of %s: %v", key, err)
	}
	written := maps.Clone(b.issues[key])
	written["admission_checked"] = write.CheckAdmission
	if write.Status != nil {
		written["status"] = *write.Status
		if workflow := b.workflows[key]; workflow != nil {
			moved, revision := maps.Clone(workflow), workflow["revision"].(int)+1
			moved["status"], moved["revision"], written["last_seq"] = *write.Status, revision, revision
			b.issues[key], b.workflows[key] = written, moved
			update := maps.Clone(written)
			update["changed"] = []string{"status"}
			if b.moves == nil {
				b.moves = map[string][]copyMove{}
			}
			b.moves[key] = append(b.moves[key], copyMove{seq: int64(revision), event: issueEvent(key, int64(revision), "issue.updated",
				dispatch.Actor{Kind: write.Actor.Kind, ID: write.Actor.ID}, update)})
		}
	}
	if idempotencyKey != "" {
		if b.answers == nil {
			b.answers = map[string]map[string]any{}
		}
		b.answers[idempotencyKey] = written
	}
	return written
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
