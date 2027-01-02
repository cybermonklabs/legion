package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type lateOrderRig struct {
	*busRig
	running, earlier, first string
	order                   atomic.Pointer[issues.ProjectWork]
	work                    atomic.Pointer[workflowRuntime]
}

func newLateOrderRig(t *testing.T) *lateOrderRig {
	t.Helper()
	r := &lateOrderRig{busRig: newBusRig(t)}
	r.cfg.AdmissionCap = 1
	r.running, r.earlier, r.first = r.key(1), r.key(3), r.key(4)
	for _, key := range []string{r.running, r.earlier, r.first} {
		r.board.feed(key, 1)
	}
	r.commit(1, r.running, r.earlier, r.first)
	cutoverBoard(r.busRig, func(w http.ResponseWriter, req *http.Request) bool {
		return serveRankOrder(t, w, req, *r.order.Load())
	})
	r.boot(func(o *overrides) { o.taskQueue = func(queue *taskIssueQueue) { r.work.Store(queue.work) } })
	return r
}

func (r *lateOrderRig) saveOrder(revision int64, keys ...string) {
	r.t.Helper()
	w := r.work.Load()
	type work struct{ owed, reconciles uint64 }
	var before work
	testwait.Eventually(r.t, "admission to have nothing left to do before the new order is saved", func() bool {
		owed, paid, _ := w.admission.OwedPasses()
		now := work{owed: owed, reconciles: w.flowReasonVersion.Load()}
		w.issueReconcileMu.Lock()
		reading := w.issueReconcileReading.all || len(w.issueReconcileReading.issues) != 0
		w.issueReconcileMu.Unlock()
		idle := w.taskIssues.idle() && owed <= paid && !reading && !w.owesIssueReconcile() && now == before
		before = now
		return idle
	})
	r.commit(revision, keys...)
}

func (q *taskIssueQueue) idle() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.issues) == 0 && len(q.retryReads) == 0 && len(q.retryAdmissions) == 0 && len(q.retryReplays) == 0 && !q.retryRoster
}

func (r *lateOrderRig) commit(revision int64, keys ...string) {
	r.order.Store(&issues.ProjectWork{Project: r.cfg.Project, Revision: revision, Keys: keys})
}

func (r *lateOrderRig) save(key, typ, status string, payload map[string]any) uint64 {
	r.t.Helper()
	r.board.show(key, status)
	return r.publish(r.storeNext(key, func(seq int64) busEvent {
		saved := r.issueUpdated(key, status, seq).with(payload)
		saved.Type = typ
		return saved
	}))
}

func (r *lateOrderRig) todo(key string) {
	r.t.Helper()
	r.handled(r.save(key, "issue.updated", "todo", nil))
}

func (r *lateOrderRig) storeComment(key string) busEvent {
	return r.storeNext(key, func(seq int64) busEvent {
		return r.event(key, "comment.created", seq, busPerson, map[string]any{"id": "c-1", "issue_key": key, "body": "A question.", "author": busPerson})
	})
}

func (r *lateOrderRig) comment(key string) {
	r.t.Helper()
	r.handled(r.publish(r.storeComment(key)))
}

func (r *lateOrderRig) granted() []string {
	var issues []string
	for _, call := range r.rt.CallsOf("Spawn") {
		if call.Spec.Role == claim.RoleArchitect {
			issues = append(issues, call.Spec.Issue)
		}
	}
	return issues
}

func (r *lateOrderRig) start(key string) {
	r.t.Helper()
	r.todo(key)
	testwait.Eventually(r.t, key+" to take the only slot", func() bool {
		return slices.Equal(r.granted(), []string{key}) && slices.Equal(slotHolders(r.t, r.st.Pool()), []string{key})
	})
}

func (r *lateOrderRig) openGate(key string) {
	r.t.Helper()
	r.seed("the approved spec of "+key, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutGate(ctx, tx, record.DesignGate{Issue: key, Step: record.DesignStepSpec, ArtifactID: "spec-of-" + key,
			LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true})
	})
}

func (r *lateOrderRig) publishOrder() {
	r.t.Helper()
	order := r.order.Load()
	var event map[string]any
	id := r.freshID()
	if err := json.Unmarshal(r.projectUpdate(id, order.Revision), &event); err != nil {
		r.t.Fatal(err)
	}
	event["payload"] = map[string]any{"key": r.cfg.Project, "changed": []string{"rank_order"},
		"rank_order": map[string]any{"revision": order.Revision, "keys": order.Keys}}
	raw, err := json.Marshal(event)
	if err != nil {
		r.t.Fatal(err)
	}
	r.board.storeEvent("", id, raw)
	r.handled(r.publishProjectUpdate(id, raw))
	if !r.processedAs("dispatch", rankCueMarker(r.busRig, id)) {
		r.t.Fatalf("the daemon did not take the order's own event %d", id)
	}
}

func (r *lateOrderRig) wantGrant(number int, key string) {
	r.t.Helper()
	testwait.Eventually(r.t, "the free slot to be given", func() bool { return len(r.granted()) >= number })
	if got := r.granted()[number-1]; got != key {
		r.t.Fatalf("the free slot went to %s, want %s, which is first in the order Dispatch committed: %v", got, key, r.order.Load().Keys)
	}
	r.publishOrder()
	if granted, slotted := r.granted(), slotHolders(r.t, r.st.Pool()); len(granted) != number || !slices.Equal(slotted, []string{key}) {
		r.t.Fatalf("once the order's own event came, the daemon had started %v and slotted %v, want no grant after that of %s", granted, slotted, key)
	}
}

func TestAFreedSlotFollowsTheOrderThatDispatchHasCommitted(t *testing.T) {
	t.Parallel()
	t.Run("a close", func(t *testing.T) {
		t.Parallel()
		r := newLateOrderRig(t)
		r.start(r.running)
		r.todo(r.earlier)
		r.todo(r.first)
		r.saveOrder(2, r.first, r.earlier)
		r.save(r.running, "issue.closed", "done", map[string]any{"closed_at": time.Now().UTC()})
		r.wantGrant(2, r.first)
	})
	t.Run("a blocker put on the running issue", func(t *testing.T) {
		t.Parallel()
		r := newLateOrderRig(t)
		r.start(r.running)
		r.todo(r.earlier)
		r.todo(r.first)
		r.saveOrder(2, r.first, r.running, r.earlier)
		r.openGate(r.running)
		r.board.block(r.running, []string{r.first})
		r.save(r.running, "issue.updated", "in_progress", map[string]any{"changed": []string{"blocked_by"}, "blocked_by": []string{r.first}})
		r.wantGrant(2, r.first)
	})
	t.Run("a blocker that another event of the issue finds", func(t *testing.T) {
		t.Parallel()
		r := newLateOrderRig(t)
		r.start(r.running)
		r.todo(r.earlier)
		r.todo(r.first)
		r.saveOrder(2, r.first, r.running, r.earlier)
		r.openGate(r.running)
		r.board.block(r.running, []string{r.first})
		r.save(r.running, report.TaskChangedEvent, "in_progress", nil)
		r.wantGrant(2, r.first)
	})
	t.Run("a blocker that the pass finds after a comment on another issue", func(t *testing.T) {
		t.Parallel()
		r := newLateOrderRig(t)
		r.start(r.running)
		r.todo(r.earlier)
		r.todo(r.first)
		r.saveOrder(2, r.first, r.running, r.earlier)
		r.openGate(r.running)
		r.board.block(r.running, []string{r.first})
		r.comment(r.earlier)
		r.wantGrant(2, r.first)
	})
	t.Run("a stop of an issue above it", func(t *testing.T) {
		t.Parallel()
		r := newLateOrderRig(t)
		r.start(r.running)
		r.todo(r.earlier)
		r.todo(r.first)
		r.saveOrder(2, r.first, r.earlier)
		r.publish(r.storeNext(r.running, func(seq int64) busEvent {
			return r.event(r.running, intake.StopReachedEventType, seq, busPerson, map[string]any{"by": "OTHER-9", "by_seq": 5, "cause": "backlog"})
		}))
		r.wantGrant(2, r.first)
	})
	t.Run("a comment that comes before the move to the backlog", func(t *testing.T) {
		t.Parallel()
		r := newLateOrderRig(t)
		r.start(r.running)
		r.todo(r.earlier)
		r.todo(r.first)
		comment := r.storeComment(r.running)
		r.saveOrder(2, r.first, r.earlier)
		r.board.show(r.running, "backlog")
		move := r.storeNext(r.running, func(seq int64) busEvent { return r.issueUpdated(r.running, "backlog", seq) })
		r.publish(comment)
		r.wantGrant(2, r.first)
		r.handled(r.publish(move))
		if got := slotHolders(t, r.st.Pool()); !slices.Equal(got, []string{r.first}) {
			t.Fatalf("after the move's own event %v holds the slot, want %s", got, r.first)
		}
	})
	t.Run("two issues that went to todo before the slot was free", func(t *testing.T) {
		t.Parallel()
		r := newLateOrderRig(t)
		r.saveOrder(2, r.running)
		r.start(r.running)
		r.saveOrder(3, r.running, r.earlier)
		r.todo(r.earlier)
		r.saveOrder(4, r.running, r.first, r.earlier)
		r.todo(r.first)
		r.openGate(r.running)
		r.board.block(r.running, []string{"OTHER-9"})
		r.save(r.running, report.TaskChangedEvent, "in_progress", nil)
		r.wantGrant(2, r.first)
	})
	t.Run("a slot that was free before one save took the blocker of two issues away", func(t *testing.T) {
		t.Parallel()
		r := newLateOrderRig(t)
		for _, key := range []string{r.earlier, r.first} {
			r.board.show(key, "todo")
			r.board.block(key, []string{"OTHER-9"})
			r.todo(key)
		}
		if got := r.granted(); len(got) != 0 {
			t.Fatalf("%v started behind a blocker", got)
		}
		r.saveOrder(2, r.first, r.earlier, r.running)
		for _, key := range []string{r.earlier, r.first} {
			r.board.block(key, nil)
		}
		r.save(r.earlier, "issue.updated", "todo", map[string]any{"changed": []string{"blocked_by"}, "blocked_by": []string{}})
		r.wantGrant(1, r.first)
	})
}

func TestTheDaemonsStartGivesAFreeSlotByTheCommittedOrderWithNoEvent(t *testing.T) {
	t.Parallel()
	r := newLateOrderRig(t)
	r.restart(func() {
		r.board.listing()
		for _, key := range []string{r.earlier, r.first} {
			r.board.show(key, "todo")
			r.storeNext(key, func(seq int64) busEvent { return r.issueUpdated(key, "todo", seq) })
		}
		r.commit(2, r.first, r.earlier, r.running)
	})
	r.wantGrant(1, r.first)
}

type orderedStopDispatch struct {
	*backlogStopDispatch
	order orderReader
}

func (d orderedStopDispatch) ProjectWork(ctx context.Context, project string) (issues.ProjectWork, error) {
	return d.order(ctx, project)
}

func (r *backlogStopRig) readOrder(limit time.Duration, order orderReader) {
	r.w.dispatch = orderedStopDispatch{r.client, order}
	r.w.orderReadLimit = limit
}

func (r *backlogStopRig) readOrderFrom(t *testing.T, limit time.Duration, serve http.HandlerFunc) {
	t.Helper()
	server := httptest.NewServer(serve)
	transport := &http.Transport{}
	t.Cleanup(func() {
		transport.CloseIdleConnections()
		server.Close()
	})
	r.readOrder(limit, dispatch.New(server.URL, 0, transport).ProjectWork)
}

func orderThatHangs(t *testing.T) orderReader {
	return func(ctx context.Context, _ string) (issues.ProjectWork, error) {
		if _, limited := ctx.Deadline(); !limited {
			t.Error("the pass gave its read of the order no limit")
			return issues.ProjectWork{}, errors.New("the read would never end")
		}
		<-ctx.Done()
		return issues.ProjectWork{}, ctx.Err()
	}
}

func (r *backlogStopRig) haveOrder(t *testing.T, keys ...string) {
	t.Helper()
	if err := store.TransactAdmission(t.Context(), r.w.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.w.admission.Apply(ctx, tx, intake.RankOrder{Project: "CAPTURE", Revision: 1, Keys: keys})
		return err
	}); err != nil {
		t.Fatalf("give the daemon the order %v: %v", keys, err)
	}
}

func serveSecondOrder(t *testing.T, w http.ResponseWriter, req *http.Request, keys ...string) {
	t.Helper()
	serveRankOrder(t, w, req, issues.ProjectWork{Project: "CAPTURE", Revision: 2, Keys: keys})
}

func (r *backlogStopRig) addWaiting(t *testing.T, key, rank string) {
	t.Helper()
	putOutboxIssue(t, r.w.pool, r.w.records, record.Issue{Key: key, Tree: key, Project: "CAPTURE", Title: key,
		Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: rank, HandedOver: true,
		LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	r.list(key, rank, "todo")
}

func (r *backlogStopRig) list(key, rank, status string) {
	r.client.listed = append(r.client.listed,
		dispatch.IssueSummary{Key: key, Title: key, ResolvedRepo: "acme/widgets", Status: status, Rank: rank, HandedOver: true, LastSeq: 1})
}

func (r *backlogStopRig) offerMove(t *testing.T, issue, changed string, change func(*dispatch.IssueSummary), settled func(error)) {
	t.Helper()
	r.moves++
	id := 5000 + r.moves
	moved := r.client.moveWithEventID(t, id, issue, changed, backlogStopPerson, change)
	hint := intake.IssueHint{Issue: issue, Event: id, Revision: moved.Seq, Kind: "issue.updated", Lifecycle: true}
	if moved.Status == record.DoneStatus {
		hint.Kind, hint.Lifecycle = "issue.closed", false
	}
	if !r.w.taskIssues.offer(t.Context(), hint, settled) {
		t.Fatalf("the queue refused the change of %s at %s", changed, issue)
	}
}

func (r *backlogStopRig) move(t *testing.T, issue, status string) {
	t.Helper()
	settled := make(chan error, 1)
	r.offerMove(t, issue, "status", backlogStopTo(status), func(err error) { settled <- err })
	if err := testwait.Receive(t, issue+"'s move to "+status+" to be settled", settled); err != nil {
		t.Fatalf("the move of %s to %s came back for another delivery: %v", issue, status, err)
	}
}

func (r *backlogStopRig) slotHolder(t *testing.T) string {
	t.Helper()
	holders := slotHolders(t, r.w.pool)
	if len(holders) > 1 {
		t.Fatalf("%v hold slots, want one at most", holders)
	}
	return cmp.Or(append(holders, "")...)
}

func TestAnOrderThatCannotBeReadHoldsNoEventAndNoSlotBack(t *testing.T) {
	t.Parallel()
	const waitingFirst, parked = "CAPTURE-972", "CAPTURE-973"
	for _, answer := range []struct {
		name string
		read func(*testing.T, *backlogStopRig)
	}{
		{"500", func(t *testing.T, rig *backlogStopRig) {
			rig.readOrderFrom(t, time.Hour, func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "unavailable", http.StatusInternalServerError)
			})
		}},
		{"an answer with no revision", func(t *testing.T, rig *backlogStopRig) {
			rig.readOrderFrom(t, time.Hour, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"project":"CAPTURE","revision":null,"keys":null,"unread":{"code":"RANK_BOUND","reason":"the project holds more issues than one order places"}}`)
			})
		}},
		{"no answer", func(t *testing.T, rig *backlogStopRig) { rig.readOrder(20*time.Millisecond, orderThatHangs(t)) }},
	} {
		for _, event := range []struct {
			name, issue, to, holder string
		}{
			{"a close", backlogStopRoot, record.DoneStatus, waitingFirst},
			{"a backlog that stops a running issue", backlogStopRoot, "backlog", waitingFirst},
			{"a todo", parked, "todo", backlogStopRoot},
		} {
			t.Run(answer.name+" at "+event.name, func(t *testing.T) {
				t.Parallel()
				rig := newBacklogStopRig(t, true)
				rig.addWaiting(t, waitingFirst, "C")
				rig.list(parked, "D", "backlog")
				rig.haveOrder(t, backlogStopRoot, waitingFirst, backlogStopWaiting)
				answer.read(t, rig)
				var asked atomic.Int64
				read := rig.w.dispatch.(orderedStopDispatch).order
				rig.readOrder(rig.w.orderReadLimit, func(ctx context.Context, project string) (issues.ProjectWork, error) {
					asked.Add(1)
					return read(ctx, project)
				})

				acknowledged := make(chan error, 1)
				rig.offerMove(t, event.issue, "status", backlogStopTo(event.to), func(err error) { acknowledged <- err })
				if err := testwait.Receive(t, event.name+" to be settled", acknowledged); err != nil {
					t.Fatalf("%s came back for another delivery: %v", event.name, err)
				}
				if got := asked.Load(); got != 0 {
					t.Errorf("%s was settled after %d reads of the order, want none", event.name, got)
				}
				rig.settle(t)
				rig.settleAdmission(t)
				if got := readIssue(t, rig.w.pool, event.issue); got == nil || got.DispatchStatus != event.to {
					t.Fatalf("%s left %s at %+v, want it recorded as %s", event.name, event.issue, got, event.to)
				}
				if got := rig.slotHolder(t); got != event.holder {
					t.Errorf("after %s the only slot is at %q, want %s by the last order the daemon read", event.name, got, event.holder)
				}
				lines := loggedMessages(t, rig.logs.String(), "could not read Dispatch's order of the project before an admission pass")
				if len(lines) == 0 || lines[0]["level"] != "WARN" || cmp.Or(lines[0]["error"], any("")) == "" {
					t.Errorf("the warnings about the order are %v, want each with its error", lines)
				}
			})
		}
	}
}

func TestAFreedSlotIsGivenWhateverDispatchAnswersOfTheOrder(t *testing.T) {
	t.Parallel()
	const second = "CAPTURE-972"
	ranks := func(unread string, order ...string) issues.ProjectWork {
		if unread == "" {
			return ranksWithoutOrder("CAPTURE", 1, order)
		}
		return ranksWithoutOrder("CAPTURE", 1, order, unread)
	}
	neither := ranks("")
	neither.Ranks = nil
	for _, tc := range []struct {
		name, to string
		work     issues.ProjectWork
		status   int
		holder   string
	}{
		{name: "other ranks at the revision of the order in force", to: record.DoneStatus, work: ranks("", backlogStopRoot, backlogStopWaiting, second), holder: backlogStopWaiting},
		{name: "other ranks, at a backlog that stops a running issue", to: "backlog", work: ranks("", backlogStopRoot, backlogStopWaiting, second), holder: backlogStopWaiting},
		{name: "an issue outside the line whose rank is unread", to: record.DoneStatus, work: ranks("CAPTURE-5000", backlogStopWaiting, second), holder: backlogStopWaiting},
		{name: "the first issue of the line whose rank is unread", to: record.DoneStatus, work: ranks(second, backlogStopRoot, backlogStopWaiting), holder: second},
		{name: "the last issue of the line whose rank is unread", to: record.DoneStatus, work: ranks(backlogStopWaiting, second), holder: second},
		{name: "neither an order nor ranks", to: record.DoneStatus, work: neither, holder: second},
		{name: "no route", to: record.DoneStatus, status: http.StatusNotFound, holder: second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBacklogStopRig(t, true)
			rig.addWaiting(t, second, "C")
			rig.haveOrder(t, backlogStopRoot, second, backlogStopWaiting)
			rig.readOrderFrom(t, time.Hour, func(w http.ResponseWriter, r *http.Request) {
				if tc.status != 0 {
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, `{"code":"NO_ROUTE","error":"no route for GET `+r.URL.Path+`"}`)
					return
				}
				writeFixtureWork(t, w, r, tc.work)
			})

			rig.move(t, backlogStopRoot, tc.to)
			rig.settle(t)
			rig.settleAdmission(t)
			if got := rig.slotHolder(t); got != tc.holder {
				t.Errorf("the freed slot is at %q, want %s", got, tc.holder)
			}
			if lines := loggedMessages(t, rig.logs.String(), "could not read Dispatch's order of the project before an admission pass"); len(lines) != 0 {
				t.Errorf("the daemon took the answer for a failed read: %v", lines)
			}
			ranked := loggedMessages(t, rig.logs.String(), "admission: Dispatch can read no order of the project, so the ranks in its answer order the line")
			kept := loggedMessages(t, rig.logs.String(), "admission: the daemon read no newer order of the project, so the one that it has orders the line")
			if hasRanks := tc.work.Ranks != nil; hasRanks && (len(ranked) != 1 || len(kept) != 0) || !hasRanks && (len(ranked) != 0 || len(kept) != 1) {
				t.Errorf("the daemon says %d times that the ranks order the line, and %d times that its own order does; want the one that holds, once", len(ranked), len(kept))
			}
		})
	}
}

func TestEachPassGivesTheOrderItsOwnTime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		above, atMost time.Duration
		pass          func(*testing.T, *backlogStopRig)
	}{
		{"the owed pass", time.Second, 4 * time.Second, func(t *testing.T, rig *backlogStopRig) { rig.settleAdmission(t) }},
		{"a listing", 0, time.Second, func(t *testing.T, rig *backlogStopRig) {
			rig.w.wakeIssueReconcile(backlogStopWaiting)
			rig.settle(t)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBacklogStopRig(t, true)
			rig.haveOrder(t, backlogStopRoot, backlogStopWaiting)
			var reads atomic.Int64
			rig.readOrder(0, func(ctx context.Context, _ string) (issues.ProjectWork, error) {
				reads.Add(1)
				end, limited := ctx.Deadline()
				if left := time.Until(end); !limited || left <= tc.above || left > tc.atMost {
					t.Errorf("%s gives its read of the order %s (limited %t), want more than %s and at most %s", tc.name, left, limited, tc.above, tc.atMost)
				}
				return issues.ProjectWork{}, errors.New("no order now")
			})
			tc.pass(t, rig)
			if reads.Load() == 0 {
				t.Fatalf("%s read no order", tc.name)
			}
			for _, line := range loggedMessages(t, rig.logs.String(), "could not read Dispatch's order of the project before an admission pass") {
				if line["limit"] != float64(tc.atMost) {
					t.Errorf("the warning of %s is %v, want it to name the limit %s", tc.name, line, tc.atMost)
				}
			}
		})
	}
}

func TestATodoIsInTheLineOnceTheReadBeforeItHasHadItsTime(t *testing.T) {
	t.Parallel()
	const first = "CAPTURE-972"
	rig := newBacklogStopRig(t, true)
	rig.list(first, "C", "backlog")
	rig.haveOrder(t, backlogStopRoot, first, backlogStopWaiting)
	hangs, asked := orderThatHangs(t), make(chan struct{})
	var reads atomic.Int64
	rig.readOrder(0, func(ctx context.Context, project string) (issues.ProjectWork, error) {
		if reads.Add(1) == 1 {
			close(asked)
			if end, limited := ctx.Deadline(); !limited || time.Until(end) > 3*time.Second {
				t.Errorf("the listing can hold back the next one until %s (limited %t), want 3 s at most", end, limited)
				return issues.ProjectWork{}, errors.New("the read would hang for too long")
			}
			return hangs(ctx, project)
		}
		return issues.ProjectWork{Project: project, Revision: 2, Keys: []string{backlogStopRoot, first, backlogStopWaiting}}, nil
	})
	running, stop := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		rig.w.runIssueReconciliation(running, clock.Real(), time.Now)
	}()
	defer func() {
		stop()
		<-stopped
	}()
	rig.w.wakeIssueReconcile(backlogStopWaiting)
	testwait.Receive(t, "a listing to ask for the order", asked)
	rig.move(t, first, "todo")
	testwait.Eventually(t, first+" to be in the line", func() bool {
		issue := readIssue(t, rig.w.pool, first)
		return issue != nil && issue.Phase == phase.Admitted && issue.DispatchStatus == "todo"
	})
	stop()
	<-stopped
	rig.move(t, backlogStopRoot, record.DoneStatus)
	rig.settle(t)
	rig.settleAdmission(t)
	if got := rig.slotHolder(t); got != first {
		t.Errorf("the free slot is at %q, want %s, which was in the line first", got, first)
	}
}

func TestATodoThatComesWhileTheOwedPassWaitsForTheOrderGetsTheSlot(t *testing.T) {
	t.Parallel()
	const first = "CAPTURE-972"
	rig := newBacklogStopRig(t, true)
	rig.list(first, "C", "backlog")
	rig.haveOrder(t, backlogStopRoot, first, backlogStopWaiting)
	asked, end := make(chan struct{}), make(chan struct{})
	var reads atomic.Int64
	rig.readOrder(time.Hour, func(_ context.Context, project string) (issues.ProjectWork, error) {
		if reads.Add(1) == 1 {
			close(asked)
			<-end
			return issues.ProjectWork{}, errors.New("the read reached its limit")
		}
		return issues.ProjectWork{Project: project, Revision: 2, Keys: []string{backlogStopRoot, first, backlogStopWaiting}}, nil
	})
	_, _, last := rig.w.admission.OwedPasses()
	passed := make(chan error, 1)
	go func() {
		_, err := rig.w.applyOwedAdmissionPass(t.Context(), "a pass whose read of the order hangs", intake.OwedPass{Since: last.Began})
		passed <- err
	}()
	testwait.Receive(t, "the owed pass to ask for the order", asked)
	rig.move(t, first, "todo")
	rig.settle(t)
	rig.move(t, backlogStopRoot, record.DoneStatus)
	close(end)
	if err := testwait.Receive(t, "the owed pass to end", passed); err != nil {
		t.Fatal(err)
	}
	if got := rig.slotHolder(t); got == backlogStopWaiting {
		t.Fatalf("the pass gave the slot to %s, which is below %s: it read the issues before %s was in the line", got, first, first)
	}
	rig.settle(t)
	rig.settleAdmission(t)
	if got := rig.slotHolder(t); got != first {
		t.Errorf("the free slot is at %q, want %s, which went to todo while the owed pass waited for the order", got, first)
	}
}

func TestASaveWhileAPassReadsTheIssuesCountsForItsSlot(t *testing.T) {
	t.Parallel()
	const first = "CAPTURE-972"
	for _, tc := range []struct {
		name string
		owed bool
		pass func(*testing.T, *backlogStopRig)
	}{
		{"the owed pass", true, func(t *testing.T, rig *backlogStopRig) { rig.settleAdmission(t) }},
		{"a listing", false, func(t *testing.T, rig *backlogStopRig) {
			rig.w.wakeIssueReconcile(backlogStopWaiting)
			rig.settle(t)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBacklogStopRig(t, true)
			rig.addWaiting(t, first, "C")
			rig.haveOrder(t, backlogStopRoot, backlogStopWaiting, first)
			if _, err := rig.w.pool.Exec(t.Context(), `with closed as (update issues set status = 'done', dispatch_status = 'done', phase = 'done' where key = $1)
				delete from slots where issue = $1`, backlogStopRoot); err != nil {
				t.Fatal(err)
			}
			var saved atomic.Bool
			rig.w.admission.UseTaskAdmission(func(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
				saved.Store(true)
				return rig.w.taskIssues.client.WorkflowSnapshot(ctx, key)
			}, rig.w.wakeIssueReconcile)
			rig.readOrderFrom(t, time.Hour, func(w http.ResponseWriter, req *http.Request) {
				if saved.Load() {
					serveSecondOrder(t, w, req, first, backlogStopWaiting)
					return
				}
				serveRankOrder(t, w, req, issues.ProjectWork{Project: "CAPTURE", Revision: 1, Keys: []string{backlogStopRoot, backlogStopWaiting, first}})
			})
			tc.pass(t, rig)
			if got := rig.slotHolder(t); got != first {
				t.Errorf("the free slot is at %q, want %s, which was saved first while %s read the issues", got, first, tc.name)
			}
			if _, _, last := rig.w.admission.OwedPasses(); last.Owed != tc.owed {
				t.Errorf("the slot came from the pass %+v, want it from %s alone", last, tc.name)
			}
		})
	}
}

func TestTwoNewIssuesOfOnePassGoByTheOrderThatItReads(t *testing.T) {
	t.Parallel()
	const earlier, first = "CAPTURE-980", "CAPTURE-981"
	rig := newBacklogStopRig(t, true)
	rig.haveOrder(t, backlogStopRoot, backlogStopWaiting)
	order := issues.ProjectWork{Project: "CAPTURE", Revision: 1, Keys: []string{backlogStopRoot, backlogStopWaiting}}
	rig.readOrder(time.Hour, func(context.Context, string) (issues.ProjectWork, error) { return order, nil })
	for _, key := range []string{backlogStopRoot, backlogStopWaiting} {
		rig.offerMove(t, key, "status", backlogStopTo(record.DoneStatus), func(err error) {
			if err != nil {
				t.Errorf("the close of %s came back for another delivery: %v", key, err)
			}
		})
		rig.settle(t)
	}
	rig.settleAdmission(t)
	if got := rig.slotHolder(t); got != "" {
		t.Fatalf("%s holds the slot that must be free", got)
	}
	order = issues.ProjectWork{Project: "CAPTURE", Revision: 2, Keys: []string{first, earlier}}
	rig.list(earlier, "A", "todo")
	rig.list(first, "B", "todo")
	rig.w.wakeIssueReconcile(earlier)
	rig.w.wakeIssueReconcile(first)
	rig.settle(t)
	rig.settleAdmission(t)
	if got := rig.slotHolder(t); got != first {
		t.Errorf("the free slot went to %q, want %s, which is first in the order Dispatch committed", got, first)
	}
}

func TestAStopActsAtOnceWhileAPassWaitsForTheOrder(t *testing.T) {
	t.Parallel()
	const waitingLast = "CAPTURE-972"
	rig := newBacklogStopRig(t, true)
	rig.addWaiting(t, waitingLast, "C")
	rig.haveOrder(t, backlogStopRoot, backlogStopWaiting, waitingLast)
	others := make([]string, 24)
	for i := range others {
		others[i] = fmt.Sprintf("CAPTURE-%d", 2000+i)
		rig.list(others[i], "D", "backlog")
	}
	asked, answer := make(chan struct{}, 1), make(chan struct{})
	rig.readOrderFrom(t, time.Hour, func(w http.ResponseWriter, req *http.Request) {
		select {
		case asked <- struct{}{}:
		default:
		}
		select {
		case <-answer:
		case <-req.Context().Done():
			return
		}
		serveSecondOrder(t, w, req, slices.Concat([]string{backlogStopWaiting, waitingLast}, others)...)
	})
	settled := make(chan string, len(others)+1)
	offer := func(issue, status string) {
		rig.offerMove(t, issue, "status", backlogStopTo(status), func(err error) {
			if err != nil {
				t.Errorf("%s came back for another delivery: %v", issue, err)
			}
			settled <- issue
		})
	}
	offer(backlogStopRoot, "backlog")
	testwait.Receive(t, "the slot to come free", settled)
	_, _, last := rig.w.admission.OwedPasses()
	passed := make(chan error, 1)
	go func() {
		_, err := rig.w.applyOwedAdmissionPass(t.Context(), "a pass that waits for the order", intake.OwedPass{Since: last.Began})
		passed <- err
	}()
	testwait.Receive(t, "a pass to ask for the order", asked)
	for _, issue := range others {
		offer(issue, "todo")
	}
	offer(backlogStopWaiting, "backlog")
	for range len(others) + 1 {
		testwait.Receive(t, "every event to be settled while the pass waits for the order", settled)
	}
	if got := readIssue(t, rig.w.pool, backlogStopWaiting); got == nil || got.DispatchStatus != "backlog" {
		t.Fatalf("the stop behind %d events left %s at %+v, want it in the backlog", len(others), backlogStopWaiting, got)
	}
	close(answer)
	if err := testwait.Receive(t, "the pass to end once it has the order", passed); err != nil {
		t.Fatal(err)
	}
	rig.settle(t)
	rig.settleAdmission(t)
	if got := rig.slotHolder(t); got != waitingLast {
		t.Errorf("the only slot is at %q, want %s: %s stopped while the pass waited", got, waitingLast, backlogStopWaiting)
	}
}
