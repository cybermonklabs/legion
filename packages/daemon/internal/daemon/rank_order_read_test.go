package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type lateOrderRig struct {
	*busRig
	running, earlier, first string
	order                   atomic.Pointer[dispatch.RankOrder]
	orderReads              atomic.Int64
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
		served := serveRankOrder(t, w, req, *r.order.Load())
		if served {
			r.orderReads.Add(1)
		}
		return served
	})
	r.boot()
	return r
}

func (r *lateOrderRig) commit(revision int64, keys ...string) {
	r.order.Store(&dispatch.RankOrder{Project: r.cfg.Project, Revision: revision, Keys: keys})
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
	if !r.processedAs("dispatch", intake.DispatchEventID(id)) {
		r.t.Fatalf("the daemon did not take the order's own event %d", id)
	}
}

func (r *lateOrderRig) wantSecondGrant(key string) {
	r.t.Helper()
	testwait.Eventually(r.t, "the freed slot to be given", func() bool { return len(r.granted()) > 1 })
	if got := r.granted()[1]; got != key {
		r.t.Fatalf("the freed slot went to %s, want %s, which is first in the order Dispatch committed: %v", got, key, r.order.Load().Keys)
	}
	r.publishOrder()
	if granted, slotted := r.granted(), slotHolders(r.t, r.st.Pool()); len(granted) != 2 || !slices.Equal(slotted, []string{key}) {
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
		r.commit(2, r.first, r.earlier)
		r.save(r.running, "issue.closed", "done", map[string]any{"closed_at": time.Now().UTC()})
		r.wantSecondGrant(r.first)
	})
	t.Run("a blocker put on the running issue", func(t *testing.T) {
		t.Parallel()
		r := newLateOrderRig(t)
		r.start(r.running)
		r.todo(r.earlier)
		r.todo(r.first)
		r.commit(2, r.first, r.running, r.earlier)
		r.openGate(r.running)
		r.board.block(r.running, []string{r.first})
		r.save(r.running, "issue.updated", "in_progress", map[string]any{"changed": []string{"blocked_by"}, "blocked_by": []string{r.first}})
		r.wantSecondGrant(r.first)
	})
	t.Run("a blocker that another event of the issue finds", func(t *testing.T) {
		t.Parallel()
		r := newLateOrderRig(t)
		r.start(r.running)
		r.todo(r.earlier)
		r.todo(r.first)
		r.commit(2, r.first, r.running, r.earlier)
		r.openGate(r.running)
		r.board.block(r.running, []string{r.first})
		r.save(r.running, report.TaskChangedEvent, "in_progress", nil)
		r.wantSecondGrant(r.first)
	})
	t.Run("a blocker that the pass finds after a comment on another issue", func(t *testing.T) {
		t.Parallel()
		r := newLateOrderRig(t)
		r.start(r.running)
		r.todo(r.earlier)
		r.todo(r.first)
		r.commit(2, r.first, r.running, r.earlier)
		r.openGate(r.running)
		r.board.block(r.running, []string{r.first})
		r.comment(r.earlier)
		r.wantSecondGrant(r.first)
	})
	t.Run("a stop of an issue above it", func(t *testing.T) {
		t.Parallel()
		r := newLateOrderRig(t)
		r.start(r.running)
		r.todo(r.earlier)
		r.todo(r.first)
		r.commit(2, r.first, r.earlier)
		r.publish(r.storeNext(r.running, func(seq int64) busEvent {
			return r.event(r.running, intake.StopReachedEventType, seq, busPerson, map[string]any{"by": "OTHER-9", "by_seq": 5, "cause": "backlog"})
		}))
		r.wantSecondGrant(r.first)
	})
	t.Run("a comment that comes before the move to the backlog", func(t *testing.T) {
		t.Parallel()
		r := newLateOrderRig(t)
		r.start(r.running)
		r.todo(r.earlier)
		r.todo(r.first)
		comment := r.storeComment(r.running)
		r.commit(2, r.first, r.earlier)
		r.board.show(r.running, "backlog")
		move := r.storeNext(r.running, func(seq int64) busEvent { return r.issueUpdated(r.running, "backlog", seq) })
		r.publish(comment)
		r.wantSecondGrant(r.first)
		r.handled(r.publish(move))
		if got := slotHolders(t, r.st.Pool()); !slices.Equal(got, []string{r.first}) {
			t.Fatalf("after the move's own event %v holds the slot, want %s", got, r.first)
		}
	})
	t.Run("two issues that went to todo before the slot was free", func(t *testing.T) {
		t.Parallel()
		r := newLateOrderRig(t)
		r.commit(2, r.running)
		r.start(r.running)
		r.commit(3, r.running, r.earlier)
		r.todo(r.earlier)
		r.commit(4, r.running, r.first, r.earlier)
		r.todo(r.first)
		r.openGate(r.running)
		r.board.block(r.running, []string{"OTHER-9"})
		r.save(r.running, report.TaskChangedEvent, "in_progress", nil)
		r.wantSecondGrant(r.first)
	})
}

type orderedStopDispatch struct {
	*backlogStopDispatch
	order *dispatch.HTTPClient
}

func (d orderedStopDispatch) RankOrder(ctx context.Context, project string) (dispatch.RankOrder, error) {
	return d.order.RankOrder(ctx, project)
}

func (r *backlogStopRig) readOrderFrom(t *testing.T, serve http.HandlerFunc) *clocktest.Fake {
	t.Helper()
	server := httptest.NewServer(serve)
	transport := &http.Transport{}
	t.Cleanup(func() {
		transport.CloseIdleConnections()
		server.Close()
	})
	clock := clocktest.New(time.Unix(1, 0))
	r.w.rankClock = clock
	r.w.dispatch = orderedStopDispatch{r.client, dispatch.New(server.URL, 0, transport)}
	life, end := context.WithCancel(r.w.life)
	r.w.life = life
	r.w.orders = newOrderReads(r.w, 5*time.Second)
	r.w.admission.UseOrderRead(r.w.orders.readBefore)
	t.Cleanup(func() {
		end()
		r.w.orders.close()
	})
	return clock
}

func hangs(_ http.ResponseWriter, req *http.Request) { <-req.Context().Done() }

func TestAFailedOrderReadHoldsNoEventBack(t *testing.T) {
	t.Parallel()
	const waitingFirst = "CAPTURE-972"
	answers := []struct {
		name  string
		hangs bool
		serve http.HandlerFunc
	}{
		{name: "500", serve: func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "unavailable", http.StatusInternalServerError)
		}},
		{name: "an unread order", serve: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"project":"CAPTURE","revision":null,"keys":null,"unread":{"code":"RANK_BOUND","reason":"the project holds more issues than one order places"}}`)
		}},
		{name: "no answer", hangs: true, serve: hangs},
	}
	events := []struct {
		name, issue, changed string
		to                   string
		frees                bool
	}{
		{"a close", backlogStopRoot, "status", record.DoneStatus, true},
		{"a backlog that stops a running issue", backlogStopRoot, "status", "backlog", true},
		{"a todo", "CAPTURE-973", "status", "todo", false},
	}
	for _, answer := range answers {
		for _, event := range events {
			t.Run(answer.name+" at "+event.name, func(t *testing.T) {
				t.Parallel()
				rig := newBacklogStopRig(t, true)
				putOutboxIssue(t, rig.w.pool, rig.w.records, record.Issue{Key: waitingFirst, Tree: waitingFirst, Project: "CAPTURE", Title: waitingFirst,
					Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "C", HandedOver: true,
					LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
				rig.client.listed = append(rig.client.listed,
					dispatch.IssueSummary{Key: waitingFirst, Title: waitingFirst, ResolvedRepo: "acme/widgets", Status: "todo", Rank: "C", HandedOver: true, LastSeq: 1},
					dispatch.IssueSummary{Key: "CAPTURE-973", Title: "CAPTURE-973", ResolvedRepo: "acme/widgets", Status: "backlog", Rank: "D", HandedOver: true, LastSeq: 1})
				var failing atomic.Bool
				clock := rig.readOrderFrom(t, func(w http.ResponseWriter, req *http.Request) {
					if failing.Load() {
						answer.serve(w, req)
						return
					}
					serveFixtureRankOrder(t, w, req, "CAPTURE", []string{backlogStopRoot, waitingFirst, backlogStopWaiting})
				})
				if err := rig.w.readRankOrder(t.Context()); err != nil {
					t.Fatalf("read the order before it fails: %v", err)
				}
				failing.Store(true)

				moved := rig.client.move(t, event.issue, event.changed, backlogStopPerson, backlogStopTo(event.to))
				hint := intake.IssueHint{Issue: event.issue, Event: 1000 + moved.Seq, Revision: moved.Seq, Kind: "issue.updated", Lifecycle: true}
				if event.to == record.DoneStatus {
					hint.Kind, hint.Lifecycle = "issue.closed", false
				}
				acknowledged := make(chan error, 1)
				if !rig.w.taskIssues.offer(t.Context(), hint, func(err error) { acknowledged <- err }) {
					t.Fatalf("the queue refused %s", event.name)
				}
				if answer.hangs {
					clock.AwaitArmedAt(t, "the wait for the order", clock.Now().Add(rig.w.orders.limit))
					select {
					case err := <-acknowledged:
						t.Fatalf("%s was settled with %v before the wait for the order ended", event.name, err)
					default:
					}
					clock.Advance(rig.w.orders.limit)
				}
				if err := testwait.Receive(t, event.name+" to be settled without the order", acknowledged); err != nil {
					t.Fatalf("%s came back for another delivery: %v", event.name, err)
				}
				if got := readIssue(t, rig.w.pool, event.issue); event.frees && got.DispatchStatus != event.to {
					t.Fatalf("%s left %s at %+v", event.name, event.issue, got)
				}
				rig.settle(t)
				rig.settleAdmission(t)
				if got := readIssue(t, rig.w.pool, event.issue); got == nil || got.DispatchStatus != event.to {
					t.Fatalf("%s left %s at %+v, want it recorded as %s", event.name, event.issue, got, event.to)
				}
				holder := backlogStopRoot
				if event.frees {
					holder = waitingFirst
				}
				for _, key := range []string{backlogStopRoot, backlogStopWaiting, waitingFirst} {
					if got := backlogStopViewOf(t, rig.w.pool, key); got.Slot != (key == holder) {
						t.Errorf("after %s %s holds a slot = %t, want the only slot at %s, by the last order the daemon read", event.name, key, got.Slot, holder)
					}
				}
				lines := loggedMessages(t, rig.logs.String(), "could not read Dispatch's committed order before a change")
				if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["issue"] != event.issue || lines[0]["error"] == "" {
					t.Errorf("warnings about the order = %v, want one for %s with its error", lines, event.issue)
				}
			})
		}
	}
}

func TestOnlyAnEventThatMovesTheOrderReadsIt(t *testing.T) {
	t.Parallel()
	r := newLateOrderRig(t)
	r.start(r.running)
	r.todo(r.earlier)
	for _, row := range []struct {
		name, issue, status string
		payload             map[string]any
		reads               int64
	}{
		{"a new root", r.first, "todo", nil, 1},
		{"a new title", r.earlier, "todo", map[string]any{"changed": []string{"title"}, "title": "Another title"}, 0},
		{"a move to the backlog", r.earlier, "backlog", nil, 1},
		{"a close", r.running, record.DoneStatus, map[string]any{"closed_at": time.Now().UTC()}, 1},
		{"a removed legion label", r.first, "todo", map[string]any{"changed": []string{"labels"}, "labels": []string{}, "legion_label_change": "removed"}, 1},
		{"a comment", r.first, "", nil, 0},
	} {
		before := r.orderReads.Load()
		if row.status == "" {
			r.comment(row.issue)
		} else {
			r.handled(r.save(row.issue, "issue.updated", row.status, row.payload))
		}
		if got := r.orderReads.Load() - before; got != row.reads {
			t.Errorf("%s made %d reads of the order, want %d", row.name, got, row.reads)
		}
	}
}

func TestAnOrderThatHangsHoldsTheQueueOnce(t *testing.T) {
	t.Parallel()
	rig := newBacklogStopRig(t, true)
	others := make([]string, 24)
	for i := range others {
		others[i] = fmt.Sprintf("CAPTURE-%d", 2000+i)
		rig.client.listed = append(rig.client.listed, dispatch.IssueSummary{Key: others[i], Title: others[i], ResolvedRepo: "acme/widgets",
			Status: "backlog", Rank: "D", HandedOver: true, LastSeq: 1})
	}
	clock := rig.readOrderFrom(t, hangs)
	settled := make(chan string, len(others)+1)
	offer := func(issue, status string) {
		moved := rig.client.move(t, issue, "status", backlogStopPerson, backlogStopTo(status))
		if !rig.w.taskIssues.offer(t.Context(), intake.IssueHint{Issue: issue, Event: 1000 + moved.Seq, Revision: moved.Seq, Kind: "issue.updated", Lifecycle: true}, func(err error) {
			if err != nil {
				t.Errorf("%s came back for another delivery: %v", issue, err)
			}
			settled <- issue
		}) {
			t.Fatalf("the queue refused the move of %s", issue)
		}
	}
	for _, issue := range others {
		offer(issue, "todo")
	}
	offer(backlogStopRoot, "backlog")
	clock.AwaitArmedAt(t, "the wait for the order", clock.Now().Add(rig.w.orders.limit))
	clock.Advance(rig.w.orders.limit)
	for range len(others) + 1 {
		testwait.Receive(t, "every event to be settled once the order is late by one limit", settled)
	}
	if got := readIssue(t, rig.w.pool, backlogStopRoot); got == nil || got.DispatchStatus != "backlog" {
		t.Fatalf("the stop behind %d events left %s at %+v, want it in the backlog", len(others), backlogStopRoot, got)
	}
}

func TestTheDaemonWaitsForTheOrderAgainOnceDispatchGivesIt(t *testing.T) {
	t.Parallel()
	rig := newBacklogStopRig(t, true)
	var asked atomic.Int64
	clock := rig.readOrderFrom(t, func(w http.ResponseWriter, req *http.Request) {
		if asked.Add(1) == 1 {
			hangs(w, req)
			return
		}
		serveFixtureRankOrder(t, w, req, "CAPTURE", []string{backlogStopRoot, backlogStopWaiting})
	})
	first := make(chan error, 1)
	go func() { first <- rig.w.orders.read(t.Context()) }()
	clock.AwaitArmedAt(t, "the wait for the order", clock.Now().Add(rig.w.orders.limit))
	clock.Advance(rig.w.orders.limit)
	if err := testwait.Receive(t, "the first wait to end at its limit", first); !errors.Is(err, errOrderLate) {
		t.Fatalf("a wait for an order that never came ended with %v, want %v", err, errOrderLate)
	}
	testwait.Eventually(t, "a caller to get the order again", func() bool { return rig.w.orders.read(t.Context()) == nil })
}
