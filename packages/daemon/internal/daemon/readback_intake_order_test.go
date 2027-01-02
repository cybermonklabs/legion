package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestReadbackHoldsOneIssuesSecondReadBehindItsFirstAndLeavesAnotherIssueFree(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	a, b := r.key(1), r.key(2)
	r.seedRoot(r.rootAt(a, phase.Admitted))
	r.seedRoot(r.rootAt(b, phase.Admitted))
	a1, a2, b1 := readbackPriorityUpdate(r, a, 2, 1), readbackPriorityUpdate(r, a, 3, 2), readbackPriorityUpdate(r, b, 2, 3)
	entered, exited, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	a2During, bDuring := make(chan bool, 1), make(chan bool, 1)
	var firstA1, firstA2, firstB sync.Once
	releaseOnce := sync.OnceFunc(func() { close(release) })
	defer releaseOnce()
	held := func() bool {
		select {
		case <-entered:
		default:
			return false
		}
		select {
		case <-release:
			return false
		case <-exited:
			return false
		default:
			return true
		}
	}
	cutoverBoard(r, func(_ http.ResponseWriter, req *http.Request) bool {
		switch {
		case readbackExactRead(req, a, a1.ID):
			firstA1.Do(func() {
				defer close(exited)
				close(entered)
				select {
				case <-release:
				case <-req.Context().Done():
				}
			})
		case readbackExactRead(req, a, a2.ID):
			firstA2.Do(func() { a2During <- held() })
		case readbackExactRead(req, b, b1.ID):
			firstB.Do(func() { bDuring <- held() })
		}
		return false
	})
	r.boot()
	r.store(a1)
	r.board.feed(a, a1.Seq)
	a1Stream := r.publish(a1)
	testwait.ReceiveWithin(t, taskCutoverObservation, "the held read of A1", "Dispatch must receive A1's read before A2 is offered", entered)
	r.store(a2)
	r.board.feed(a, a2.Seq)
	a2Stream := r.publish(a2)
	testwait.WithinPolling(t, taskCutoverObservation, testwait.Poll, "JetStream to deliver A2 while A1 is pending", func() bool {
		select {
		case <-a2During:
			t.Fatal("A2 was read while A1's read was held")
		default:
		}
		info := readbackConsumer(t, r)
		return info.Delivered.Stream >= a2Stream && info.AckFloor.Stream < a1Stream && info.NumAckPending >= 2
	})
	r.store(b1)
	r.board.feed(b, b1.Seq)
	bStream := r.publish(b1)
	if during := testwait.ReceiveWithin(t, taskCutoverObservation, "B's read", "B must be read while A1 is held", bDuring); !during {
		t.Fatal("B was read only after A1's read left its hold")
	}
	if !held() {
		t.Fatal("A1's read left its hold before the test released it")
	}
	select {
	case <-a2During:
		t.Fatal("A2 was read before A1's read was released")
	default:
	}
	releaseOnce()
	if during := testwait.ReceiveWithin(t, taskCutoverObservation, "A2's read", "A2 must be read after A1 is released", a2During); during {
		t.Fatal("A2 was read while A1's read was held")
	}
	if !readbackSettled(t, r, bStream) {
		t.Fatal("the acknowledgment floor did not pass A1, A2 and B once A1 was released")
	}
	if got := r.recorded(a).PrioritySeq; got != 3 {
		t.Errorf("%s's priority sequence = %d, want 3 after A1 and A2", a, got)
	}
}

type readbackTaskStart struct {
	r       *busRig
	issue   string
	genuine busEvent
	forged  busEvent
	enabled *atomic.Bool
	listing chan struct{}
	release func()
	spawned func() bool
}

func newReadbackTaskStart(t *testing.T, holdListing bool, event func(r *busRig, issue string, seq int64) busEvent) *readbackTaskStart {
	t.Helper()
	const (
		taskID = "work"
		block  = "5f0b7c1e-2c4d-4a7b-9d41-6e0d2a9c3b10"
		run    = "8a1d3e55-7b0c-4f6e-a2d9-14c7e8b6f203"
		planID = "c2e4a6f8-1b3d-4c5e-8f7a-9b0c1d2e3f40"
		head   = "0123456789abcdef0123456789abcdef01234567"
	)
	r := newBusRig(t)
	issue := r.key(1)
	r.seedRoot(r.rootAt(issue, phase.Implementing))
	r.seed("the issue's admission slot", func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutSlot(ctx, tx, record.Slot{Issue: issue, AdmittedAt: time.Now().UTC()})
	})
	r.board.feed(issue, 1)
	s := &readbackTaskStart{r: r, issue: issue, enabled: new(atomic.Bool), listing: make(chan struct{})}
	s.genuine = r.storeNext(issue, func(seq int64) busEvent { return event(r, issue, seq) })
	s.forged = event(r, issue, 50)
	var mu sync.Mutex
	var team string
	var listOnce sync.Once
	releaseList := make(chan struct{})
	s.release = sync.OnceFunc(func() { close(releaseList) })
	t.Cleanup(s.release)
	path := "/api/v2/issues/" + issue
	definition := map[string]any{"id": taskID, "block_id": block, "role": "implementer", "type": "implementation",
		"needs": []string{}, "attests": []string{}, "merges": false}
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		if holdListing && req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues" {
			listOnce.Do(func() { close(s.listing) })
			select {
			case <-releaseList:
			case <-req.Context().Done():
				return true
			}
			return false
		}
		mu.Lock()
		defer mu.Unlock()
		var answer any
		switch {
		case cutoverSnapshot(req, issue):
			if !s.enabled.Load() {
				writeCutoverSnapshot(t, w, r.cfg.Project, issue, 1)
				return true
			}
			revision := s.genuine.Seq
			task := map[string]any{"id": taskID, "key": block, "role": "implementer", "serves": nil, "merge_occurrence": nil,
				"child": nil, "readiness_revision": revision, "ready": true, "launch_ready": false, "cancelled": false}
			attempts := []any{}
			if team != "" {
				revision++
				task["readiness_revision"], task["attempt"], task["team_run"], task["ready"] = revision, run, team, false
				task["launch_ready"] = true
				attempts = append(attempts, map[string]any{"id": run, "task": taskID, "task_key": block, "team_run": team,
					"team_project": r.cfg.Project, "plan_id": planID, "current": true, "definition": definition,
					"inputs": []any{}, "launches": []any{}, "findings": []any{}, "independent_for": []any{}})
			}
			answer = map[string]any{"issue": issue, "project": r.cfg.Project, "revision": revision, "repository": liveRepo, "open": true,
				"status": "in_progress", "labeled": true,
				"approval":  map[string]any{"required": false, "approved": true, "revision": revision, "cited": []any{}},
				"admission": map[string]any{"eligible": true, "rank": nil, "blocked_by": []any{}},
				"parent":    nil, "children": []any{}, "asks": []any{},
				"plan":  map[string]any{"id": planID, "issue": issue, "source": "default", "generation": 1, "tasks": []any{definition}},
				"tasks": []any{task}, "attempts": attempts, "failure_rounds": []any{}, "checks": []any{},
				"pull_requests": []any{}, "defects": []any{}, "ci_failures": []any{}}
		case req.Method == http.MethodPost && req.URL.Path == path+"/tasks/"+block+"/take":
			var take struct {
				Team      string `json:"team_run"`
				Request   string `json:"request_id"`
				Readiness int64  `json:"readiness_revision"`
			}
			if err := json.NewDecoder(req.Body).Decode(&take); err != nil || take.Team == "" || take.Request == "" || take.Readiness != s.genuine.Seq || !s.enabled.Load() {
				t.Errorf("the take of %s carried %+v, decode error %v; want readiness %d", issue, take, err, s.genuine.Seq)
				w.WriteHeader(http.StatusBadRequest)
				return true
			}
			if team == "" {
				r.board.mu.Lock()
				r.board.appendEvent(issue, report.TaskChangedEvent, map[string]string{"kind": "session", "id": dispatch.DaemonSession(issue)}, func() map[string]any {
					return map[string]any{"task": taskID}
				})
				r.board.mu.Unlock()
			}
			team = take.Team
			answer = map[string]any{"task": block, "attempt": run, "team_run": team}
		case req.Method == http.MethodPut && req.URL.Path == path+"/runs/"+run+"/launches/1" && team != "":
			answer = report.Confirmation{ReportWriteRoute: report.DurableWriteRoute, Placement: &report.Placement{
				Workspace: "issue", PlaceKey: issue, Repository: liveRepo, Revision: head}}
		default:
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Errorf("write %s: %v", req.URL.Path, err)
		}
		return true
	})
	s.spawned = func() bool {
		return slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool {
			return call.Method == "Spawn" && call.Spec.Issue == issue && call.Spec.Role == claim.RoleImplementer
		})
	}
	return s
}

func readbackTaskChanged(r *busRig, issue string, seq int64) busEvent {
	return r.event(issue, report.TaskChangedEvent, seq, busSession, map[string]any{"task": "work"})
}

func TestReadbackAFalseFutureSequenceBlocksNeitherTheNextTaskStartNorTheHeldListing(t *testing.T) {
	t.Parallel()
	s := newReadbackTaskStart(t, true, func(r *busRig, issue string, seq int64) busEvent { return r.issueUpdated(issue, "in_progress", seq) })
	r, issue, genuine, forged := s.r, s.issue, s.genuine, s.forged
	_, cancel, done := runTo(t, r.cfg, r.bootOverrides(), r.logs)
	t.Cleanup(func() { stopRun(t, cancel, done, r.logs, stopHangGuard(stopBudget)) })
	testwait.ReceiveWithin(t, taskCutoverObservation, "the boot's roster listing", "the notices go out while the listing is held", s.listing)
	s.enabled.Store(true)
	forgedStream := r.publish(forged)
	genuineStream := r.publish(genuine)
	testwait.WithinPolling(t, taskCutoverObservation, testwait.Poll, "JetStream to deliver both notices while the listing is held", func() bool {
		return readbackConsumer(t, r).Delivered.Stream >= genuineStream
	})
	s.release()
	if !testwait.Holds(2*taskCutoverObservation, testwait.Poll, s.spawned) {
		t.Errorf("no implementer started for %s after the genuine notice of event %d at sequence %d, behind a notice of absent event %d claiming sequence %d",
			issue, genuine.ID, genuine.Seq, forged.ID, forged.Seq)
	}
	if !testwait.Holds(taskCutoverObservation, testwait.Poll, func() bool { return len(r.lines(bootPassLine, nil)) > 0 }) {
		t.Errorf("the boot's first roster pass did not finish once its held listing was released")
	}
	info := readbackConsumer(t, r)
	t.Logf("forged=%d stream=%d genuine=%d stream=%d ack floor %d, %d awaiting acknowledgment", forged.ID, forgedStream, genuine.ID, genuineStream,
		info.AckFloor.Stream, info.NumAckPending)
	readbackRequireReceipts(t, r, forged.ID, 0)
	if got := r.recorded(issue).LastDispatchSeq; got >= forged.Seq {
		t.Errorf("%s records sequence %d, the false sequence of the notice of absent event %d", issue, got, forged.ID)
	}
}

func TestReadbackARetryingNoticeDoesNotDelayALaterGenuineNoticeOfTheSameIssue(t *testing.T) {
	t.Parallel()
	s := newReadbackTaskStart(t, false, readbackTaskChanged)
	r, issue, genuine, forged := s.r, s.issue, s.genuine, s.forged
	r.boot()
	s.enabled.Store(true)
	forgedStream := r.publish(forged)
	testwait.WithinPolling(t, taskCutoverObservation, testwait.Poll, "the notice of absent event to be read and returned", func() bool {
		return len(r.board.idReadsOf(forged.ID)) > 0
	})
	genuineStream := r.publish(genuine)
	if !testwait.Holds(taskCutoverObservation, testwait.Poll, s.spawned) {
		t.Fatalf("no implementer started for %s after the genuine notice of event %d at sequence %d while the notice of absent event %d claiming sequence %d retried",
			issue, genuine.ID, genuine.Seq, forged.ID, forged.Seq)
	}
	info := readbackConsumer(t, r)
	t.Logf("forged=%d stream=%d genuine=%d stream=%d delivered %d ack floor %d, %d awaiting acknowledgment", forged.ID, forgedStream, genuine.ID, genuineStream,
		info.Delivered.Stream, info.AckFloor.Stream, info.NumAckPending)
	if info.AckFloor.Stream >= forgedStream {
		t.Errorf("the notice of absent event %d at stream message %d was acknowledged (ack floor %d) before the task started; want it still retrying", forged.ID, forgedStream, info.AckFloor.Stream)
	}
	if owed := r.lines(intake.DispatchNoticeOwedLine, map[string]any{"event_id": intake.DispatchEventID(forged.ID)}); len(owed) != 0 {
		t.Errorf("the task started only after the notice of absent event %d was kept for a read-back: %+v", forged.ID, owed)
	}
	if reads := r.board.idReadsOf(genuine.ID); len(reads) == 0 || reads[0].Issue != issue {
		t.Errorf("the reads of the genuine event %d = %+v, want a read under %s", genuine.ID, reads, issue)
	}
	readbackRequireReceipts(t, r, forged.ID, 0)
}
