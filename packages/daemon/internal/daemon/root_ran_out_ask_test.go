package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The literals a person reads in the question about LEGION-208, boundRoot's key, whose architect's claim ran out.
const (
	ranOutMessagesPath = "/api/v2/issues/LEGION-208/messages"
	ranOutCommentsPath = "/api/v2/issues/LEGION-208/notice-comments"
	ranOutToken        = "legion-legion-legion-208-architect"
	ranOutRetry        = "`legion claims retry --claim legion-legion-legion-208-architect`"
	ranOutPark         = "move LEGION-208 to backlog or icebox"
	ranOutParkCommand  = "`dispatch issue-update --issue LEGION-208 --status backlog`"
	ranOutKeyPrefix    = "legion-LEGION-outbox-"
	// ranOutProviderFailure is the claim's failure after its starts spent the launch budget on provider errors
	// that cannot clear, and ranOutProviderCause the cause the question quotes from it.
	ranOutProviderFailure = "launch failures ran out: a provider error that cannot clear ended a turn this claim's agent ran with no prompt of the daemon's: a provider error (HTTP 400)"
	ranOutProviderCause   = `Cause: "launch failures ran out: a provider error that cannot clear ended a turn this claim's agent ran with no prompt of the daemon's: a provider error (HTTP 400)"`
	// ranOutRefusal is the pane error of the launches the refused-launch cases refuse.
	ranOutRefusal = "the pane of the root's architect did not start"
)

// ranOutRequest is one request the Dispatch stub received.
type ranOutRequest struct {
	Method, Path, Key, Body string
	Notify                  bool
}

// ranOutDispatch is a Dispatch stub that keeps an issue message for each idempotency key, as Dispatch does: a
// request under a key it recorded gets the answer it recorded, and a request with no key writes a new message. With
// loseFirst, it records the first message and answers 502, as a Dispatch whose answer was lost after the write. With
// noPerson, it refuses each message for the assignee, as Dispatch does when neither the issue's assignee nor the
// project's default assignee is reachable, and writes nothing.
type ranOutDispatch struct {
	t         *testing.T
	loseFirst bool
	noPerson  bool

	mu       sync.Mutex
	requests []ranOutRequest
	messages []ranOutRequest
	keyed    map[string]int
	comments []ranOutRequest
}

func newRanOutDispatch(t *testing.T, r *boundRig, loseFirst, noPerson bool) *ranOutDispatch {
	t.Helper()
	d := &ranOutDispatch{t: t, loseFirst: loseFirst, noPerson: noPerson, keyed: map[string]int{}}
	server := httptest.NewServer(http.HandlerFunc(d.serve))
	t.Cleanup(server.Close)
	r.runner.dispatch = dispatch.New(server.URL, api.DaemonAPIVersion(), server.Client().Transport)
	return d
}

func (d *ranOutDispatch) serve(w http.ResponseWriter, r *http.Request) {
	var payload struct {
		Body   string `json:"body"`
		Notify bool   `json:"notify_assignee"`
	}
	if r.Body != nil && r.Method != http.MethodGet {
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			d.t.Errorf("decode the %s %s body: %v", r.Method, r.URL.Path, err)
		}
	}
	key := r.Header.Get(dispatch.IdempotencyKeyHeader)
	got := ranOutRequest{Method: r.Method, Path: r.URL.Path, Key: key, Body: payload.Body, Notify: payload.Notify}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.requests = append(d.requests, got)
	w.Header().Set(dispatch.IdempotencyKeyHeader, key)
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodPost && r.URL.Path == ranOutMessagesPath:
		if d.noPerson {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"code":"INVALID_MESSAGE","error":"neither the issue assignee nor the project default is reachable"}`)
			return
		}
		index, seen := d.keyed[key]
		if !seen || key == "" {
			d.messages = append(d.messages, got)
			index = len(d.messages) - 1
			if key != "" {
				d.keyed[key] = index
			}
			if d.loseFirst && index == 0 {
				w.WriteHeader(http.StatusBadGateway)
				fmt.Fprint(w, `{"code":"UPSTREAM","error":"the answer was lost after the write"}`)
				return
			}
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"id":"message-%d","notify_assignee":true}`, index+1)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/issues/LEGION-208/events":
		fmt.Fprint(w, `[]`)
	case r.Method == http.MethodPost && r.URL.Path == ranOutCommentsPath:
		d.comments = append(d.comments, got)
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{}`)
	default:
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"code":"NOT_FOUND","error":"the stub serves no such route"}`)
	}
}

// personFacing answers each request that writes what a person reads on the root: an issue message or a comment.
func (d *ranOutDispatch) personFacing() []ranOutRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	var written []ranOutRequest
	for _, request := range d.requests {
		if request.Method == http.MethodPost && (request.Path == ranOutMessagesPath || request.Path == ranOutCommentsPath) {
			written = append(written, request)
		}
	}
	return written
}

func (d *ranOutDispatch) stored() (messages, comments []ranOutRequest) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]ranOutRequest(nil), d.messages...), append([]ranOutRequest(nil), d.comments...)
}

// ranOutQuestionsServed holds, for each issue message path, the idempotency keys and the bodies of the ran-out
// questions that servedRanOutQuestion answered. Each rig's project key is its own, so a path names one test's root.
var ranOutQuestionsServed = struct {
	sync.Mutex
	keys, bodies map[string][]string
}{keys: map[string][]string{}, bodies: map[string][]string{}}

// ranOutQuestionsTo answers the idempotency keys of the ran-out questions served on path, one for each request.
func ranOutQuestionsTo(path string) []string {
	ranOutQuestionsServed.Lock()
	defer ranOutQuestionsServed.Unlock()
	return append([]string(nil), ranOutQuestionsServed.keys[path]...)
}

// ranOutQuestionBodiesTo answers the bodies of the ran-out questions served on path, one for each request.
func ranOutQuestionBodiesTo(path string) []string {
	ranOutQuestionsServed.Lock()
	defer ranOutQuestionsServed.Unlock()
	return append([]string(nil), ranOutQuestionsServed.bodies[path]...)
}

// servedRanOutQuestion answers a root architect's ran-out question as Dispatch does once it notified the root's
// assignee, for the Dispatch boards of rigs in which a root architect's claim can run out, and records it for
// ranOutQuestionsTo. It serves no other request: an issue message that is not that question still reaches the board's
// refusal.
func servedRanOutQuestion(t *testing.T, w http.ResponseWriter, r *http.Request) bool {
	t.Helper()
	if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, "/api/v2/issues/") || !strings.HasSuffix(r.URL.Path, "/messages") {
		return false
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		t.Errorf("read the body of %s %s: %v", r.Method, r.URL.Path, err)
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	var payload struct {
		Body   string `json:"body"`
		Notify bool   `json:"notify_assignee"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil || !payload.Notify || !strings.Contains(payload.Body, "legion claims retry --claim ") {
		return false
	}
	key := r.Header.Get(dispatch.IdempotencyKeyHeader)
	ranOutQuestionsServed.Lock()
	ranOutQuestionsServed.keys[r.URL.Path] = append(ranOutQuestionsServed.keys[r.URL.Path], key)
	ranOutQuestionsServed.bodies[r.URL.Path] = append(ranOutQuestionsServed.bodies[r.URL.Path], payload.Body)
	ranOutQuestionsServed.Unlock()
	w.Header().Set(dispatch.IdempotencyKeyHeader, key)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	fmt.Fprint(w, `{"id":"root-ran-out-question","notify_assignee":true}`)
	return true
}

// wantRanOutQuestionNotWorkerDied waits until the daemon applied the failed fact of owner's claim at generation, a
// tree root architect's claim that ran out its launch budget, and fails the test if that end sent or queued a
// worker-died notice: the end of such a claim is the question to the root's assignee alone.
func (r *scopedCodexTaskRig) wantRanOutQuestionNotWorkerDied(t *testing.T, owner supervise.Claim, generation uint64) {
	t.Helper()
	pool := r.daemon.storePool()
	event := fmt.Sprintf("supervise:%s:%d:failed", owner.Token, generation)
	if !testwait.Holds(10*time.Second, testwait.Poll, func() bool {
		var applied bool
		if err := pool.QueryRow(t.Context(), `select exists (select 1 from processed_events where source = 'supervise' and event_id = $1)`,
			event).Scan(&applied); err != nil {
			t.Fatalf("read whether the fact %s was applied: %v", event, err)
		}
		return applied
	}) {
		t.Fatalf("the failed fact %s of the root's architect was not applied in 10s", event)
	}
	topic := notify.RoleTopicPrefix + string(owner.Token)
	if told := selectOwnerNoticePublishes(r.notices.acceptedOn(topic), noticeSummary("worker-died", owner.Issue)); len(told) != 0 {
		t.Errorf("the failed root architect was sent the worker-died notices %+v of its ran-out claim, want none: its end is the question to the root's assignee", told)
	}
	for _, payload := range outboxPayloads(t, pool, owner.Issue, record.OutboxKindNotice) {
		if strings.Contains(payload, `"worker-died"`) {
			t.Errorf("the root's outbox holds the worker-died notice %s of its architect's ran-out claim, want none", payload)
		}
	}
}

// ranOutRows answers the ids of the root's queued Dispatch message rows and the worker-died notices it holds of a
// failure that ran out the launch budget.
func ranOutRows(t *testing.T, r *boundRig) (asks []int64, died []record.Notice) {
	t.Helper()
	rows, err := r.pool.Query(context.Background(), `select id from outbox where issue = 'LEGION-208' and kind = 'dispatch_message' order by id`)
	if err != nil {
		t.Fatalf("read the root's message rows: %v", err)
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan a message row: %v", err)
		}
		asks = append(asks, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the root's message rows: %v", err)
	}
	for _, payload := range outboxPayloads(t, r.pool, "LEGION-208", record.OutboxKindNotice) {
		var notice record.Notice
		if err := json.Unmarshal([]byte(payload), &notice); err != nil {
			t.Fatalf("decode the notice %q: %v", payload, err)
		}
		ranOut := strings.Contains(notice.Reason, "launch failures ran out: ") ||
			notice.Failure != nil && strings.HasPrefix(notice.Failure.Detail, "launch failures ran out: ")
		if notice.Kind == "worker-died" && ranOut {
			died = append(died, notice)
		}
	}
	return asks, died
}

// ranOutAfterEachReady launches the root architect, and then brings it to ready and fails it for a provider error
// that cannot clear until a failure ends its claim as its launch failures ran out, as failsAfterEachReady does. After
// each failure that the daemon starts a next architect for, it runs the outbox and checks that nothing reached a
// person. It stops before the outbox runs after the failure that ran out, and answers the number of next architects.
func ranOutAfterEachReady(t *testing.T, r *boundRig, d *ranOutDispatch) int {
	t.Helper()
	r.must(supervise.RequestSpawn{Claim: r.token})
	for failure := 1; failure <= boundFailures; failure++ {
		r.ready()
		r.must(supervise.RequestTurnOutcome{Claim: r.token, Generation: r.machine.Claim().Generation, Sequence: uint64(failure), Refused: true,
			HTTPStatus: 400, Unprompted: true, Message: refusal400})
		r.settle()
		got := r.machine.Claim()
		if got.State != supervise.StateFailed {
			t.Fatalf("premise: after failure %d the root architect is %s (%q), want it failed", failure, got.State, got.Failure)
		}
		if strings.HasPrefix(got.Failure, "launch failures ran out: ") {
			return failure - 1
		}
		launched := r.launches()
		r.runOutbox("failure " + strconv.Itoa(failure))
		if r.launches() == launched {
			t.Fatalf("premise: failure %d, inside the launch budget, started no next architect; the claim is %s with failure %q",
				failure, r.machine.Claim().State, r.machine.Claim().Failure)
		}
		// Control: a root whose next architect starts asks nobody.
		if written := d.personFacing(); len(written) != 0 {
			t.Errorf("after failure %d the daemon started a next architect and wrote %+v to the root in Dispatch, want nothing a person reads", failure, written)
		}
	}
	t.Fatalf("premise: %d failures after ready did not end the root architect's claim as its launch failures ran out", boundFailures)
	return 0
}

// ranOutOnRefusedLaunch refuses each launch of the root architect with a launch failure limit of one, so its first
// launch ends its claim as its launch failures ran out.
func ranOutOnRefusedLaunch(t *testing.T, r *boundRig) {
	t.Helper()
	for range boundFailures {
		r.rt.ScriptSpawn(fake.SpawnResult{Err: errors.New(ranOutRefusal)})
		r.rt.ScriptResume(fake.SpawnResult{Err: errors.New(ranOutRefusal)})
	}
	_ = r.machine.Handle(r.ctx, supervise.RequestSpawn{Claim: r.token})
	r.settle()
	if got := r.machine.Claim(); got.State != supervise.StateFailed || !strings.HasPrefix(got.Failure, "launch failures ran out: ") {
		t.Fatalf("premise: after its refused launch the root architect is %s (%q), want it failed as its launch failures ran out", got.State, got.Failure)
	}
}

// wantOneRanOutAsk checks, before the outbox runs, that the daemon queued exactly one question about the ended
// claim and no worker-died notice of it, and answers the question's row.
func wantOneRanOutAsk(t *testing.T, r *boundRig) int64 {
	t.Helper()
	asks, died := ranOutRows(t, r)
	if len(died) != 0 {
		t.Errorf("the root's outbox holds the worker-died notices %+v of the failure that ended its architect's claim, want none: "+
			"the root has no architect above it, and the question to a person is the end's one message", died)
	}
	if len(asks) != 1 {
		t.Fatalf("after its architect's claim ran out the root's outbox holds %d Dispatch message rows %v, want exactly one question; "+
			"the claim is %s with failure %q", len(asks), asks, r.machine.Claim().State, r.machine.Claim().Failure)
	}
	return asks[0]
}

// wantRanOutMessage checks that Dispatch holds exactly one message, the question for the root's assignee, sent
// under the key of the question's row, naming the claim, the cause and both choices.
func wantRanOutMessage(t *testing.T, d *ranOutDispatch, row int64, cause string) {
	t.Helper()
	messages, comments := d.stored()
	if len(messages) != 1 || len(comments) != 0 {
		t.Fatalf("Dispatch holds the messages %+v and the comments %+v for the root, want exactly one message and no comment", messages, comments)
	}
	got := messages[0]
	if want := ranOutKeyPrefix + strconv.FormatInt(row, 10); got.Method != http.MethodPost || got.Path != ranOutMessagesPath || !got.Notify || got.Key != want {
		t.Errorf("the question went as %s %s with notify_assignee %t under key %q, want POST %s with notify_assignee true under key %q",
			got.Method, got.Path, got.Notify, got.Key, ranOutMessagesPath, want)
	}
	for _, want := range []string{ranOutToken, cause, ranOutRetry, ranOutPark, ranOutParkCommand} {
		if !strings.Contains(got.Body, want) {
			t.Errorf("the question reads %q, want it to name %q", got.Body, want)
		}
	}
}

// A tree root architect whose claim ends with its launch budget spent is not started again, and a root has no
// architect above it: the worker-died notice would go to the failed architect itself and end undelivered. So the
// daemon asks the root issue's assignee, as one Dispatch issue message with notify_assignee, which names the claim,
// the cause and the two choices, and queues no worker-died notice of that end. This holds outside the root's
// acceptance and in its acceptance with no hold, for failures after each ready and for refused launches. The claim's
// failed fact applied again, as a boot's replay does, and the send run again after its answer was lost, each leave
// exactly one message. Where Dispatch finds no person to notify, the question is posted on the root as a comment. A
// root whose next architect starts, a parked root and a done root ask nobody.
func TestARootArchitectWhoseClaimRanOutAsksTheRootsAssigneeOnce(t *testing.T) {
	t.Parallel()
	for _, at := range []phase.Phase{phase.Implementing, phase.Accepting} {
		t.Run("failures after each ready, the root in "+string(at), func(t *testing.T) {
			t.Parallel()
			root := boundRoot(at)
			r := newBoundRig(t, boundLimit, root.Key, root)
			d := newRanOutDispatch(t, r, false, false)
			if restarts := ranOutAfterEachReady(t, r, d); restarts != boundLimit {
				t.Fatalf("premise: the root architect was started again %d times before its claim ran out, want %d", restarts, boundLimit)
			}
			if got := r.machine.Claim().Failure; got != ranOutProviderFailure {
				t.Fatalf("premise: the claim ended with failure %q, want %q", got, ranOutProviderFailure)
			}
			row := wantOneRanOutAsk(t, r)
			r.runOutbox("the failure that ran out")
			wantRanOutMessage(t, d, row, ranOutProviderCause)

			// The boot replays a stored claim's terminal fact that no daemon applied; a repeated state callback
			// applies it again too. Both go through applyTerminal, on a new engine here as after a restart.
			engine := workflow.New(record.NewStore(), workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			booted := &workflowRuntime{pool: r.pool, records: record.NewStore(), handlers: []intake.Handler{engine}, log: quietLogger()}
			if err := booted.applyTerminal(r.ctx, r.machine.Claim(), supervise.StateFailed); err != nil {
				t.Fatalf("apply the ended claim's failed fact again: %v", err)
			}
			if asks, _ := ranOutRows(t, r); len(asks) != 0 {
				t.Errorf("the failed fact applied again queued the message rows %v, want none: the claim's end was asked about once", asks)
			}
			r.runOutbox("the failed fact applied again")
			wantRanOutMessage(t, d, row, ranOutProviderCause)
		})
	}

	t.Run("the answer to the question is lost, and the send runs again", func(t *testing.T) {
		t.Parallel()
		root := boundRoot(phase.Implementing)
		r := newBoundRig(t, boundLimit, root.Key, root)
		d := newRanOutDispatch(t, r, true, false)
		if restarts := ranOutAfterEachReady(t, r, d); restarts != boundLimit {
			t.Fatalf("premise: the root architect was started again %d times before its claim ran out, want %d", restarts, boundLimit)
		}
		row := wantOneRanOutAsk(t, r)
		r.runOutbox("the failure that ran out")
		if sent := d.personFacing(); len(sent) != 1 {
			t.Fatalf("premise: the outbox sent the question %d times before its lost answer, want once: %+v", len(sent), sent)
		}
		if _, err := r.pool.Exec(r.ctx, `update outbox set next_at = now() where id = $1`, row); err != nil {
			t.Fatalf("make the question's row due again: %v", err)
		}
		r.runOutbox("the lost answer")
		sent := d.personFacing()
		if len(sent) != 2 || sent[0].Key != sent[1].Key || sent[0].Key == "" {
			t.Errorf("the outbox sent the question as %+v, want it sent again once under the same key as before", sent)
		}
		wantRanOutMessage(t, d, row, ranOutProviderCause)
	})

	t.Run("every launch refused, the root in its acceptance with no hold", func(t *testing.T) {
		t.Parallel()
		root := boundRoot(phase.Accepting)
		r := newBoundRig(t, 1, root.Key, root)
		d := newRanOutDispatch(t, r, false, false)
		ranOutOnRefusedLaunch(t, r)
		row := wantOneRanOutAsk(t, r)
		r.runOutbox("the refused launch")
		wantRanOutMessage(t, d, row, ranOutRefusal)
	})

	t.Run("no person to notify: the question is posted on the root as a comment", func(t *testing.T) {
		t.Parallel()
		root := boundRoot(phase.Implementing)
		r := newBoundRig(t, 1, root.Key, root)
		d := newRanOutDispatch(t, r, false, true)
		ranOutOnRefusedLaunch(t, r)
		wantOneRanOutAsk(t, r)
		r.runOutbox("the refused launch")
		r.runOutbox("the refused question")
		messages, comments := d.stored()
		if len(messages) != 0 || len(comments) != 1 {
			t.Fatalf("Dispatch holds the messages %+v and the comments %+v, want no message and one comment", messages, comments)
		}
		if asked := d.personFacing(); len(asked) != 2 || asked[0].Path != ranOutMessagesPath || !asked[0].Notify {
			t.Errorf("the daemon wrote %+v to the root, want the question for the assignee once and then the comment", asked)
		}
		for _, want := range []string{ranOutToken, ranOutRefusal, ranOutRetry, ranOutPark, ranOutParkCommand} {
			if !strings.Contains(comments[0].Body, want) {
				t.Errorf("the comment reads %q, want it to name %q", comments[0].Body, want)
			}
		}
	})

	for _, tc := range []struct {
		name   string
		status string
		at     phase.Phase
	}{
		{"control: a root parked in backlog", "backlog", phase.Implementing},
		{"control: a root parked in icebox", "icebox", phase.Implementing},
		{"control: a done root", "done", phase.Done},
	} {
		t.Run(tc.name+" asks nobody", func(t *testing.T) {
			t.Parallel()
			root := boundRoot(tc.at)
			root.Status = tc.status
			r := newBoundRig(t, 1, root.Key, root)
			d := newRanOutDispatch(t, r, false, false)
			ranOutOnRefusedLaunch(t, r)
			asks, died := ranOutRows(t, r)
			if len(asks) != 0 {
				t.Errorf("the root's outbox holds the message rows %v, want none: %s asks nobody", asks, tc.name)
			}
			// The ran-out failure reached the workflow: its worker-died notice is queued as before.
			if len(died) != 1 {
				t.Errorf("premise: the root's outbox holds the ran-out worker-died notices %+v, want one, the sign that the failed fact was applied", died)
			}
			r.runOutbox("the refused launch")
			if written := d.personFacing(); len(written) != 0 {
				t.Errorf("the daemon wrote %+v to the root in Dispatch, want nothing a person reads", written)
			}
		})
	}
}
