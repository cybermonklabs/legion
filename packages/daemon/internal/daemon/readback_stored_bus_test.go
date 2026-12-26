package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestADispatchEventThatDispatchStoresApplies(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	approved, sequenced, diverged, copied, changes := r.key(1), r.key(3), r.key(4), r.key(5), r.key(8)
	asked, personsAnswer, sessionsAnswer := r.key(2), r.key(6), r.key(7)
	gated := []string{approved, sequenced, diverged, copied}
	for _, key := range gated {
		r.gatedRoot(key, "spec-"+key, 1)
	}
	r.gatedRoot(changes, "spec-"+changes, 4)
	gated = append(gated, changes)
	for _, key := range []string{asked, personsAnswer, sessionsAnswer} {
		r.waitingOnAsk(key, "ask-"+key)
	}
	architect, err := claim.NewToken(r.project, changes, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	r.notices.holds(string(architect), "ses_architect")
	r.boot()
	r.waitSeeded(record.OutboxKindGateSeed, gated...)
	for _, key := range gated {
		r.board.holdDocument("spec-" + key)
	}

	readOnce := func(t *testing.T, event busEvent) {
		t.Helper()
		if reads := r.board.idReadsOf(event.ID); len(reads) != 1 || reads[0].Issue != event.Key {
			t.Fatalf("the fake's reads of event %d = %v, want one, under %s: the daemon applies a Dispatch event only as its read shows it", event.ID, reads, event.Key)
		}
	}

	t.Run("an artifact.approved naming a person opens the gate", func(t *testing.T) {
		event := r.approval(approved, "spec-"+approved, 1, 2, busPerson)
		r.store(event)
		r.applied(event)
		if gate := r.gate(approved); !record.GateOpen(gate) {
			t.Fatalf("the spec step of %s = %s, want it open on the person's approval Dispatch stores", approved, gateShown(gate))
		}
		readOnce(t, event)
	})

	t.Run("an ask.answered naming a person answers the root's wait", func(t *testing.T) {
		event := r.askAnswered(asked, "ask-"+asked, 2, busPerson)
		r.store(event)
		r.applied(event)
		if lines := r.answeredByAsk(asked); len(lines) != 1 {
			t.Fatalf("lines %q of %s = %v, want one: the person's answer Dispatch stores answers the wait", answeredByAskLine, asked, lines)
		}
		readOnce(t, event)
	})

	t.Run("an issue.updated records the stored sequence and the next real event applies", func(t *testing.T) {
		event := r.issueUpdated(sequenced, "in_progress", 2)
		r.store(event)
		r.applied(event)
		if root := r.recorded(sequenced); root.LastDispatchSeq != 2 {
			t.Fatalf("%s's recorded sequence = %d, want the stored event's 2", sequenced, root.LastDispatchSeq)
		}
		readOnce(t, event)
		next := r.issueUpdated(sequenced, "in_progress", 3)
		r.store(next)
		r.applied(next)
		if root := r.recorded(sequenced); root.LastDispatchSeq != 3 {
			t.Fatalf("%s's recorded sequence after its next real event = %d, want 3", sequenced, root.LastDispatchSeq)
		}
	})

	t.Run("an issue.updated whose stored status and sequence differ from the delivered ones", func(t *testing.T) {
		event := r.issueUpdated(diverged, "in_progress", 5)
		r.store(event)
		delivered := event.with(map[string]any{"status": "backlog", "last_seq": 9})
		delivered.Seq = 9
		r.handled(r.publish(delivered))
		if root := r.recorded(diverged); root.LastDispatchSeq != 5 || root.DispatchStatus != "in_progress" {
			t.Fatalf("%s = sequence %d status %q, want the stored 5 and in_progress, not the delivered 9 and backlog", diverged, root.LastDispatchSeq, root.DispatchStatus)
		}
		if !r.processed(event.ID) {
			t.Fatalf("processed_events holds no dispatch-%d, want the stored event recorded under its id", event.ID)
		}
		readOnce(t, event)
	})

	t.Run("a copied payload under a stored id applies the stored event of that id", func(t *testing.T) {
		b := r.issueUpdated(copied, "in_progress", 2)
		a := r.approval(copied, "spec-"+copied, 1, 3, busPerson)
		r.store(b)
		r.store(a)
		subject := dispatchSubject(copied, a.Type)
		envelope := dispatchEnvelope(subject, a.ID, a.raw())
		envelope["event_id"] = fmt.Sprintf("dispatch-%d", b.ID)
		envelope["trace_id"] = envelope["event_id"]
		r.handled(r.publishEnvelope(subject, envelope))
		if gate := r.gate(copied); record.GateOpen(gate) {
			t.Fatalf("the spec step of %s = %s, want it closed: the envelope names B, an issue.updated, whatever its payload copies", copied, gateShown(gate))
		}
		if r.processed(a.ID) {
			t.Fatalf("processed_events holds dispatch-%d, A's, want it free for A's own envelope", a.ID)
		}
		if root := r.recorded(copied); root.LastDispatchSeq != 2 || !r.processed(b.ID) {
			t.Fatalf("%s's recorded sequence = %d, dispatch-%d recorded %t; want B's 2, recorded under its id", copied, root.LastDispatchSeq, b.ID, r.processed(b.ID))
		}
		if reads := r.board.idReadsOf(b.ID); len(reads) != 1 || reads[0].Issue != copied {
			t.Fatalf("the fake's reads of event %d = %v, want one, under %s", b.ID, reads, copied)
		}
		r.applied(a)
		if gate := r.gate(copied); !record.GateOpen(gate) {
			t.Fatalf("the spec step of %s after A's own envelope = %s, want it open", copied, gateShown(gate))
		}
	})

	t.Run("an answer delivered as a session's and stored as the person's", func(t *testing.T) {
		event := r.askAnswered(personsAnswer, "ask-"+personsAnswer, 2, busPerson)
		r.store(event)
		delivered := event
		delivered.Actor = busSession
		r.handled(r.publish(delivered))
		ask := r.rootAsk(personsAnswer, "ask-"+personsAnswer)
		if lines := r.answeredByAsk(personsAnswer); ask.PersonAnswerSeq != 2 || len(lines) != 1 {
			t.Fatalf("%s's ask has person_answer_seq %d, and lines %q = %v; want the stored person's answer at 2, answering the wait by the ask",
				personsAnswer, ask.PersonAnswerSeq, answeredByAskLine, lines)
		}
		readOnce(t, event)
	})

	t.Run("an answer delivered as the person's and stored as a session's", func(t *testing.T) {
		event := r.askAnswered(sessionsAnswer, "ask-"+sessionsAnswer, 2, busSession)
		r.store(event)
		delivered := event
		delivered.Actor = busPerson
		r.handled(r.publish(delivered))
		ask := r.rootAsk(sessionsAnswer, "ask-"+sessionsAnswer)
		closed := r.lines(itemLeftLine, map[string]any{"issue": sessionsAnswer, "ask": "ask-" + sessionsAnswer, "left_by": string(record.AnsweredByClosed)})
		if ask.PersonAnswerSeq != 0 || len(closed) != 1 {
			t.Fatalf("%s's ask has person_answer_seq %d, and lines %q = %v; want no person's answer, the session's close of the last question answering the wait",
				sessionsAnswer, ask.PersonAnswerSeq, itemLeftLine, closed)
		}
		readOnce(t, event)
	})

	t.Run("a changes request delivered as a person's and stored as a session's", func(t *testing.T) {
		opened := r.approval(changes, "spec-"+changes, 4, 2, busPerson)
		r.store(opened)
		r.applied(opened)
		if gate := r.gate(changes); !record.GateOpen(gate) {
			t.Fatalf("the spec step of %s = %s, want it open on the person's approval of version 4 before the changes request", changes, gateShown(gate))
		}
		stored := r.event(changes, "artifact.changes_requested", 3, busSession, reviewPayload("spec-"+changes, 4, busSession)).with(map[string]any{"reason": "stored"})
		r.store(stored)
		delivered := stored.with(map[string]any{"reason": "delivered", "actor": busPerson})
		delivered.Actor = busPerson
		r.handled(r.publish(delivered))
		if gate := r.gate(changes); record.GateOpen(gate) {
			t.Fatalf("the spec step of %s = %s, want it closed by the changes request on its approved version", changes, gateShown(gate))
		}
		if lines := r.lines("workflow: design gate closed", map[string]any{"issue": changes}); len(lines) != 1 {
			t.Fatalf("design gate closed lines of %s = %v, want one", changes, lines)
		}
		var told map[string]any
		testwait.Eventually(t, "the root architect's design-changes-requested notice", func() bool {
			for _, published := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(architect)) {
				var payload map[string]any
				if err := json.Unmarshal([]byte(published.Payload), &payload); err == nil && payload["kind"] == "design-changes-requested" {
					told = payload
					return true
				}
			}
			return false
		})
		if told["reason"] != "stored" || told["actor"] != actorName(busSession) {
			t.Fatalf("the notice told = reason %q actor %q, want the stored reason %q and maker %q", told["reason"], told["actor"], "stored", actorName(busSession))
		}
		readOnce(t, stored)
	})
}

const (
	answeredByAskLine = "workflow: an architect ask was answered"
	itemLeftLine      = "workflow: an item of a root's wait left the person, and nothing else is with them"
)

func (r *busRig) answeredByAsk(key string) []map[string]any {
	return r.lines(answeredByAskLine, map[string]any{"issue": key, "ask": "ask-" + key})
}

const taskCutoverObservation = 10 * time.Second

func TestTaskReceiverLetsIssueBReadWhileIssueAIsHeld(t *testing.T) {
	t.Parallel()
	testTaskReceiverOrder(t, false)
}

func TestTaskReceiverKeepsIssueASecondReadBehindItsFirst(t *testing.T) {
	t.Parallel()
	testTaskReceiverOrder(t, true)
}

func testTaskReceiverOrder(t *testing.T, secondRead bool) {
	t.Helper()
	r := newBusRig(t)
	a, b := r.key(1), r.key(2)
	r.seedRoot(r.rootAt(a, phase.Admitted))
	r.seedRoot(r.rootAt(b, phase.Admitted))
	first, other := r.issueUpdated(a, "in_progress", 2), r.issueUpdated(b, "in_progress", 2)
	next := r.issueUpdated(a, "in_progress", 3)
	r.store(first)
	r.store(next)
	r.store(other)

	aEntered := make(chan struct{})
	aExited := make(chan struct{})
	aCanceled := make(chan error, 1)
	aNext := make(chan struct{})
	releaseA := make(chan struct{})
	bRead := make(chan bool, 1)
	var aContext context.Context
	var releaseOnce, recordNext, recordB sync.Once
	var armed, firstRead atomic.Bool
	release := func() { releaseOnce.Do(func() { close(releaseA) }) }
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		if !armed.Load() {
			for _, key := range []string{a, b} {
				if cutoverSnapshot(req, key) {
					writeCutoverSnapshot(t, w, r.cfg.Project, key, 1)
					return true
				}
			}
			return false
		}
		switch {
		case cutoverReads(req, first) && firstRead.CompareAndSwap(false, true):
			defer close(aExited)
			aContext = req.Context()
			close(aEntered)
			select {
			case <-releaseA:
			case <-req.Context().Done():
				aCanceled <- req.Context().Err()
				return true
			}
			if cutoverSnapshot(req, a) {
				writeCutoverSnapshot(t, w, r.cfg.Project, a, first.Seq)
				return true
			}
		case secondRead && cutoverReads(req, next):
			if cutoverSnapshot(req, a) {
				writeCutoverSnapshot(t, w, r.cfg.Project, a, next.Seq)
			} else {
				r.board.ServeHTTP(w, req)
			}
			recordNext.Do(func() { close(aNext) })
			return true
		case cutoverReads(req, other):
			inside := false
			select {
			case <-aEntered:
				inside = aContext.Err() == nil
			default:
			}
			select {
			case <-aExited:
				inside = false
			default:
			}
			if cutoverSnapshot(req, b) {
				writeCutoverSnapshot(t, w, r.cfg.Project, b, other.Seq)
			} else {
				r.board.ServeHTTP(w, req)
			}
			recordB.Do(func() { bRead <- inside })
			return true
		}
		return false
	})
	r.boot()
	defer release()
	armed.Store(true)
	r.publish(first)
	testwait.ReceiveWithin(t, taskCutoverObservation, "issue A's first read", "the broker must deliver A to the daemon", aEntered)
	if secondRead {
		r.publish(next)
	}
	r.publish(other)
	deadline := time.NewTimer(taskCutoverObservation)
	defer deadline.Stop()
	select {
	case err := <-aCanceled:
		t.Fatalf("issue A's held read was cancelled before issue B read: %v", err)
	case inside := <-bRead:
		if !inside {
			t.Fatal("issue B reached its read only after issue A left the held read")
		}
	case <-deadline.C:
		t.Fatal("issue B did not read while issue A was still held before its database transaction")
	}
	if secondRead {
		select {
		case <-aNext:
			t.Fatal("A started its next read while its first read was still held")
		case <-time.After(500 * time.Millisecond):
		}
		release()
		testwait.ReceiveWithin(t, taskCutoverObservation, "issue A's second read", "its newer change arrived after the first snapshot was cut", aNext)
	}
}

func TestTaskBootReadsAnIssueThatArrivedAfterTheRosterCut(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	key := r.key(1)
	arrived := r.issueUpdated(key, "in_progress", 7)
	r.store(arrived)

	listEntered := make(chan struct{})
	releaseList := make(chan struct{})
	snapshot := make(chan struct{})
	var listOnce, snapshotOnce, releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseList) }) }
	defer release()
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/api/v1/issues":
			listOnce.Do(func() { close(listEntered) })
			select {
			case <-releaseList:
			case <-req.Context().Done():
				return true
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("[]"))
			return true
		case cutoverSnapshot(req, key):
			writeCutoverSnapshot(t, w, r.cfg.Project, key, arrived.Seq)
			snapshotOnce.Do(func() { close(snapshot) })
			return true
		}
		return false
	})
	var logs syncBuffer
	_, cancel, done := runTo(t, r.cfg, r.bootOverrides(), &logs)
	t.Cleanup(func() { stopRun(t, cancel, done, &logs, stopHangGuard(stopBudget)) })
	testwait.ReceiveWithin(t, taskCutoverObservation, "the boot roster request", "the broker event is published only after this listing is held", listEntered)
	ctx, endRead := context.WithTimeout(t.Context(), taskCutoverObservation)
	defer endRead()
	stream, err := r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Consumer(ctx, "legion-go-"+r.cfg.Project+"-dispatch"); err != nil {
		t.Fatalf("the Dispatch consumer was absent while the initial roster was held: %v", err)
	}
	r.board.show(key, "in_progress")
	r.publish(arrived)
	release()
	testwait.ReceiveWithin(t, taskCutoverObservation, "the new issue's typed snapshot", "the roster returned empty; the issue must be read because its notification arrived during the listing", snapshot)
}

func TestTaskStartDoesNotWaitOnTheLegacyProjectBarrier(t *testing.T) {
	t.Parallel()
	const (
		taskID = "work"
		block  = "67f85d71-257a-4241-9105-a299cee51d8c"
		run    = "93f067a9-c001-43cd-ac0d-7afc390e661f"
		planID = "3a0df619-5900-48b7-894d-88ca376f380d"
		head   = "0123456789abcdef0123456789abcdef01234567"
	)
	r := newBusRig(t)
	issue := r.key(2)
	r.seedRoot(r.rootAt(issue, phase.Implementing))
	r.seed("the issue's booked admission slot", func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutSlot(ctx, tx, record.Slot{Issue: issue, AdmittedAt: time.Now().UTC()})
	})
	changed := r.issueUpdated(issue, "in_progress", 2)
	r.store(changed)

	var enabled atomic.Bool
	var mu sync.Mutex
	var team string
	path := "/api/v2/issues/" + issue
	definition := map[string]any{
		"id": taskID, "block_id": block, "role": "implementer", "type": "implementation",
		"needs": []string{}, "attests": []string{}, "merges": false,
	}
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		mu.Lock()
		defer mu.Unlock()
		var answer any
		switch {
		case cutoverSnapshot(req, issue):
			if !enabled.Load() {
				writeCutoverSnapshot(t, w, r.cfg.Project, issue, 1)
				return true
			}
			revision := int64(2)
			task := map[string]any{
				"id": taskID, "key": block, "role": "implementer", "serves": nil, "merge_occurrence": nil,
				"child": nil, "readiness_revision": revision, "ready": true, "launch_ready": false, "cancelled": false,
			}
			attempts := []any{}
			if team != "" {
				revision++
				task["readiness_revision"], task["attempt"], task["team_run"], task["ready"] = revision, run, team, false
				task["launch_ready"] = true
				attempts = append(attempts, map[string]any{
					"id": run, "task": taskID, "task_key": block, "team_run": team, "team_project": r.cfg.Project,
					"plan_id": planID, "current": true, "definition": definition,
					"inputs": []any{}, "launches": []any{}, "findings": []any{}, "independent_for": []any{},
				})
			}
			answer = map[string]any{
				"issue": issue, "project": r.cfg.Project, "revision": revision, "repository": liveRepo, "open": true,
				"status": "in_progress", "labeled": true,
				"approval":  map[string]any{"required": false, "approved": true, "revision": revision, "cited": []any{}},
				"admission": map[string]any{"eligible": true, "rank": nil, "blocked_by": []any{}},
				"parent":    nil, "children": []any{}, "asks": []any{},
				"plan":  map[string]any{"id": planID, "issue": issue, "source": "default", "generation": 1, "tasks": []any{definition}},
				"tasks": []any{task}, "attempts": attempts, "failure_rounds": []any{}, "checks": []any{},
				"pull_requests": []any{}, "defects": []any{}, "ci_failures": []any{},
			}
		case req.Method == http.MethodPost && req.URL.Path == path+"/tasks/"+block+"/take":
			var take struct {
				Team      string `json:"team_run"`
				Request   string `json:"request_id"`
				Readiness int64  `json:"readiness_revision"`
			}
			if err := json.NewDecoder(req.Body).Decode(&take); err != nil || take.Team == "" || take.Request == "" || take.Readiness != 2 || !enabled.Load() {
				t.Errorf("take for %s carried %+v, decode error %v", issue, take, err)
				w.WriteHeader(http.StatusBadRequest)
				return true
			}
			team = take.Team
			answer = map[string]any{"task": block, "attempt": run, "team_run": team}
		case req.Method == http.MethodPut && req.URL.Path == path+"/runs/"+run+"/launches/1" && team != "":
			answer = map[string]any{"placement": map[string]any{
				"workspace": "issue", "place_key": issue, "repository": liveRepo, "revision": head,
			}}
		default:
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Errorf("write %s: %v", req.URL.Path, err)
		}
		return true
	})
	r.boot()
	spawned := func() bool {
		return slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool {
			return call.Method == "Spawn" && call.Spec.Issue == issue && call.Spec.Role == claim.RoleImplementer
		})
	}
	if spawned() {
		t.Fatal("the issue launched before the typed task was ready")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*taskCutoverObservation)
	defer cancel()
	holder, err := r.st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := treelock.HoldExclusiveForTests(ctx, holder, r.cfg.Project); err != nil {
		t.Fatal(err)
	}
	var pid int32
	if err := holder.QueryRow(ctx, "select pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	enabled.Store(true)
	r.publish(changed)
	if !testwait.Holds(taskCutoverObservation, testwait.Poll, spawned) {
		var waiting int
		if err := r.st.Pool().QueryRow(ctx, `
			select count(*) from pg_locks
			where locktype = 'advisory' and not granted and $1 = any(pg_blocking_pids(pid))
		`, pid).Scan(&waiting); err != nil {
			t.Fatalf("no process for %s, could not read waits on the planted project barrier: %v", issue, err)
		}
		t.Fatalf("no implementer process for %s while the project barrier was held; %d advisory lock waiters on its holder", issue, waiting)
	}
}

func cutoverBoard(r *busRig, serve func(http.ResponseWriter, *http.Request) bool) {
	r.t.Helper()
	board := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !serve(w, req) {
			r.board.ServeHTTP(w, req)
		}
	})
	server := httptest.NewServer(sharedScratchBroker().answersWhoami(board))
	r.t.Cleanup(server.Close)
	r.cfg.DispatchURL = server.URL
}

func cutoverSnapshot(req *http.Request, issue string) bool {
	return req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues/"+issue+"/workflow"
}

func cutoverReads(req *http.Request, event busEvent) bool {
	return cutoverSnapshot(req, event.Key) || req.Method == http.MethodGet &&
		req.URL.Path == "/api/v1/issues/"+event.Key+"/events" && req.URL.Query().Get("ids") == fmt.Sprint(event.ID)
}

func writeCutoverSnapshot(t *testing.T, w http.ResponseWriter, project, issue string, revision int64) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]any{
		"issue": issue, "project": project, "revision": revision, "repository": liveRepo, "open": true, "plan": nil,
		"tasks": []any{}, "attempts": []any{}, "failure_rounds": []any{}, "checks": []any{},
		"pull_requests": []any{}, "defects": []any{}, "ci_failures": []any{},
	}); err != nil {
		t.Errorf("write workflow snapshot for %s: %v", issue, err)
	}
}
