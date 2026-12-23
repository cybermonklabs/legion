//go:build e2e

// The live proof that a phase task queued on a worker in a turn of its own reaches that worker
// within one sweep of the turn's end when the daemon never reads the turn's agent_end
// (scripts/e2e/missed-turn-end.sh). It runs on the rig (RIG.md) as the first-message phase proof
// does: the whole daemon, scratch Dispatch, this checkout's listener and real Oh My Pi panes under
// the real `legion worker-shim`. The tester's first message opens a turn of the tester's own, no
// task's, which the proof's model holds; the implementer's handoff_complete then opens testing, so
// testing's task is queued on the working tester; the relay drops that turn's agent_end; and the
// daemon must find the agent idle by asking it, and send the task under the id it was queued with.
package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	envoytestwait "github.com/sjawhar/envoy/testwait"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// missedEndTaskText is in the text of every phase task of testing ("… Phase: testing."), and of no
// first message, so it tells the turn testing's task opens.
const missedEndTaskText = "Phase: testing"

// missedEndOverLine is the daemon's line for a turn it ends because the agent said it is in no
// prompt while an unread phase task waited behind that turn.
const missedEndOverLine = "a turn that held an unread phase task is over"

// TestAPhaseTaskHeldByAMissedTurnEndReachesItsWorkerLive queues testing's task on a tester that is
// in a turn of its own, drops that turn's agent_end on its way to the daemon, and holds the task to
// reach the tester within one sweep of the rig's runtime and the agent's answer to that sweep's ask
// (localObserveInterval plus WorkerRPCTimeout) of the drop, under the delivery id it was queued with.
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestAPhaseTaskHeldByAMissedTurnEndReachesItsWorkerLive(t *testing.T) {
	run := startFirstMessagePhase(t, "scripts/e2e/missed-turn-end.sh", "Missed turn end proof")
	r, issue, implementer, tester, call := run.r, run.issue, run.implementer, run.tester, run.call
	message := "MISSED-TURN-END-MESSAGE-" + issue
	model := serveMissedEndModel(t, r, run.model, message)
	pointFirstMessageModel(t, r, model.url)
	completionReached, releaseCompletion := holdFirstPhaseCompletion(t, r)
	r.boot()
	probe := r.cfg.ProbeInterval
	// sweep is one sweep of the rig's runtime (localRuntime.Observe reports every process each
	// localObserveInterval; ProbeInterval drives no sweep here) and the agent's answer to the ask
	// that sweep makes (WorkerRPCTimeout): the bound of the turn's end the daemon never read.
	sweep := localObserveInterval + r.cfg.WorkerRPCTimeout

	r.step("the-implementers-completion-reaches-the-daemon-and-waits", func() {
		call.awaitReached(r.t, 3*time.Minute)
		if _, found := r.heldClaim(implementer); !found {
			r.fails("implementer-claim", "the daemon holds no claim %s", implementer)
		}
		call.release()
		select {
		case <-completionReached:
		case <-time.After(3 * time.Minute):
			r.fails("completion-held", "the implementer's handoff_complete did not reach the daemon's address within 3m0s")
		}
		r.note("at %s the implementer's handoff_complete is held in front of the daemon, so testing stays closed", clockAt(time.Now()))
	})
	if t.Failed() {
		return
	}

	var turnStart time.Time
	r.step("the-testers-own-turn-starts-and-is-held", func() {
		mark := r.daemon.count()
		if err := rigPublishKept(testwait.Context(r.t), r.front.url, r.listenerToken, "notifications.role."+string(tester), message, nil, "missed-end-"+issue, rigLaunchSession); err != nil {
			r.fails("first-message", "publish the tester's first message: %v", err)
		}
		select {
		case <-model.own.reached:
		case <-time.After(paneReady + 2*time.Minute):
			r.fails("own-turn-at-the-model", "no turn whose messages carry %q reached the model within %s", message, paneReady+2*time.Minute)
		}
		var held api.OperatorClaim
		if !envoytestwait.Holds(time.Minute, 50*time.Millisecond, func() bool {
			held, _ = r.heldClaim(tester)
			return held.State == string(supervise.StateWorking) && held.LastTurnStart != nil
		}) {
			r.fails("turn-start-read", "%s's turn is at the model, and the daemon holds it as %s", tester, missedEndClaimText(held))
		}
		started := r.daemon.firstAfter(mark, func(rec loggedRecord) bool {
			return rec.Message == "supervise: a turn started" && rec.Attrs["claim"] == string(tester)
		})
		if started == nil {
			r.fails("turn-start-read", "the daemon logged no start of a turn of %s", tester)
		}
		if delivery, named := started.Attrs["delivery"]; named || held.Pending != nil {
			r.fails("own-turn", "the turn's start names delivery %v and the tester holds %s; want a turn of its own and no task", delivery, missedEndClaimText(held))
		}
		turnStart = *held.LastTurnStart
		r.note("the tester's first message opened a turn at %s, held at the model since %s; the daemon read its start (%s) and holds the tester %s",
			clockAt(turnStart), clockAt(model.own.at), started.Message, missedEndClaimText(held))
	})
	if t.Failed() {
		return
	}

	var queued api.DeliveryView
	r.step("testing-is-queued-on-the-working-tester", func() {
		releaseCompletion()
		if answer := call.awaitResult(r.t, 3*time.Minute); answer.isError {
			r.fails("handoff-taken", "the implementer's handoff_complete was refused: %s", answer.text)
		}
		if !envoytestwait.Holds(3*time.Minute, 100*time.Millisecond, func() bool { return r.issue(issue).Phase == phase.Testing }) {
			r.fails("testing-opened", "%s is in %s, want testing", issue, r.issue(issue).Phase)
		}
		var held api.OperatorClaim
		if !envoytestwait.Holds(3*time.Minute, 100*time.Millisecond, func() bool {
			held, _ = r.heldClaim(tester)
			return held.Pending != nil && held.Pending.Phase == phase.Testing
		}) {
			r.fails("task-queued", "the tester holds %s, want testing's task", missedEndClaimText(held))
		}
		if held.State != string(supervise.StateWorking) || held.Pending.DeliveredAt != nil || held.Pending.ConfirmedAt != nil ||
			held.LastTurnStart == nil || !held.LastTurnStart.Equal(turnStart) {
			r.fails("task-held-behind-the-turn", "the tester is %s, want it working in the turn that began at %s with the task neither delivered nor confirmed",
				missedEndClaimText(held), clockAt(turnStart))
		}
		// One snapshot of the transcript: it holds the tester's own message, so it is the tester's
		// session read after that turn began, and the task's text is not in it yet.
		var transcript []byte
		var readErr error
		if !envoytestwait.Holds(30*time.Second, 100*time.Millisecond, func() bool {
			transcript, readErr = os.ReadFile(held.SessionFile)
			return readErr == nil && strings.Contains(string(transcript), message)
		}) {
			r.fails("transcript-before", "the tester's transcript %s (read error %v) does not hold its own message %q", held.SessionFile, readErr, message)
		}
		if strings.Contains(string(transcript), missedEndTaskText) {
			r.fails("transcript-before", "the tester's transcript %s holds %q before its own turn ends", held.SessionFile, missedEndTaskText)
		}
		// The implementer's turn ends before the tester's does, so no hold of the working copy the
		// two share decides when the task goes.
		var implementerHeld api.OperatorClaim
		if !envoytestwait.Holds(3*time.Minute, 100*time.Millisecond, func() bool {
			var found bool
			implementerHeld, found = r.heldClaim(implementer)
			return !found || implementerHeld.State != string(supervise.StateWorking)
		}) {
			r.fails("implementer-turn-over", "the implementer is still %s", missedEndClaimText(implementerHeld))
		}
		queued = *held.Pending
		r.note("testing opened; at %s the tester holds testing's task %s, queued %s, neither delivered nor confirmed, while it is %s; its transcript holds its own message and no %q; the implementer is %s",
			clockAt(time.Now()), queued.ID, clockAt(queued.QueuedAt), held.State, missedEndTaskText, implementerHeld.State)
	})
	if t.Failed() {
		return
	}

	var drop relayDrop
	r.step("the-own-turn-ends-and-its-agent-end-is-dropped", func() {
		dropped := r.relay.dropTurnEnd(r.t, tester)
		answered := time.Now()
		model.own.release()
		select {
		case drop = <-dropped:
		case <-time.After(2 * time.Minute):
			r.fails("end-dropped", "the relay saw no agent_end of %s within 2m0s of the turn's answer at %s", tester, clockAt(answered))
		}
		runs := len(r.logs(func(rec loggedRecord) bool {
			return rec.Message == "supervise: a turn started" && rec.Attrs["claim"] == string(tester) && rec.Attrs["inOpenTurn"] == true &&
				!rec.at.Before(answered) && !rec.at.After(drop.at)
		}))
		r.note("the model answered the tester's own turn at %s; the daemon logged %d start(s) of a run inside the open turn before the relay dropped the turn's agent_end, from %s, at %s, the dropped end",
			clockAt(answered), runs, drop.conn, clockAt(drop.at))
	})
	if t.Failed() {
		return
	}

	r.step("the-held-task-reaches-the-worker-within-one-sweep", func() {
		r.note("the rig's runtime sweeps every %s (localObserveInterval) and the agent answers an ask within %s (WorkerRPCTimeout); the step holds the task to %s from the dropped end and watches for %s, three probe intervals (ProbeInterval %s, a production runtime's sweep)",
			localObserveInterval, r.cfg.WorkerRPCTimeout, sweep, 3*probe, probe)
		select {
		case <-model.task.reached:
		case <-time.After(time.Until(drop.at.Add(3 * probe))):
			r.note("at %s `legion claims list --json` says the tester is %s", missedEndFrom(time.Now(), drop.at), missedEndListed(r, tester))
			r.note("the daemon logged %d line(s) %q for the tester; the relay carried %d agent_end of the tester after the drop",
				len(missedEndOver(r, tester)), missedEndOverLine, len(r.relay.endsCarried(tester)))
			r.fails("sent-within-one-sweep", "no turn carrying testing's task %s reached the tester within %s of its dropped agent_end", queued.ID, 3*probe)
		}
		sent := model.task.at
		r.note("a turn carrying testing's task reached the model at %s", missedEndFrom(sent, drop.at))
		if sent.Sub(drop.at) > sweep {
			r.note("`legion claims list --json` says the tester is %s", missedEndListed(r, tester))
			r.fails("sent-within-one-sweep", "testing's task reached the tester %s after the dropped end, more than one sweep of the rig's runtime and the ask's bound (%s)",
				sent.Sub(drop.at).Round(time.Millisecond), sweep)
		}
		var held api.OperatorClaim
		if !envoytestwait.Holds(probe, 50*time.Millisecond, func() bool {
			held, _ = r.heldClaim(tester)
			return held.Pending != nil && held.Pending.ID == queued.ID && held.Pending.ConfirmedAt != nil
		}) {
			r.fails("same-delivery-confirmed", "the tester is %s, want task %s confirmed", missedEndClaimText(held), queued.ID)
		}
		r.note("the tester's pending task is %s, the id testing's task was queued with, delivered at %s and confirmed at %s",
			held.Pending.ID, missedEndFromRecorded(held.Pending.DeliveredAt, drop.at), missedEndFromRecorded(held.Pending.ConfirmedAt, drop.at))
		if !envoytestwait.Holds(probe, 100*time.Millisecond, func() bool {
			data, err := os.ReadFile(held.SessionFile)
			return err == nil && strings.Contains(string(data), missedEndTaskText)
		}) {
			r.fails("transcript", "the tester's transcript %s does not hold %q", held.SessionFile, missedEndTaskText)
		}
		r.note("the tester's transcript %s holds %q", held.SessionFile, missedEndTaskText)
		over := missedEndOver(r, tester)
		first := slices.IndexFunc(over, func(rec loggedRecord) bool { return !rec.at.Before(drop.at) })
		if first < 0 || over[first].Attrs["delivery"] != queued.ID || over[first].Attrs["phase"] != string(phase.Testing) || over[first].at.After(sent) {
			r.fails("daemon-reconciled", "the daemon logged %d line(s) %q for the tester (%v), want the first after the dropped end to name delivery %s of testing before the task's turn reached the model",
				len(over), missedEndOverLine, over, queued.ID)
		}
		r.note("the daemon logged %q at %s, naming delivery %v of phase %v (%d such line(s) for the tester in all)", over[first].Message,
			missedEndFrom(over[first].at, drop.at), over[first].Attrs["delivery"], over[first].Attrs["phase"], len(over))
		for _, carried := range r.relay.endsCarried(tester) {
			if !carried.After(sent) {
				r.fails("no-end-read", "the relay carried an agent_end of the tester at %s, before the task's turn reached the model", missedEndFrom(carried, drop.at))
			}
		}
		r.note("the relay carried no agent_end of the tester between the dropped end and the task's turn")
		model.task.release()
		if !envoytestwait.Holds(2*time.Minute, 100*time.Millisecond, func() bool { return len(r.relay.endsCarried(tester)) > 0 }) {
			r.fails("ends-recorded", "the task's turn was let go, and the relay recorded no agent_end of the tester within 2m0s: the record no-end-read reads saw nothing")
		}
		r.note("the relay recorded the tester's next agent_end at %s, so the record no-end-read reads sees a carried end", missedEndFrom(r.relay.endsCarried(tester)[0], drop.at))
		r.note("`legion claims list --json` says the tester is %s", missedEndListed(r, tester))
	})
}

// missedEndModel is the model the proof's panes reach: it holds the answer to two turns until the
// proof lets each go, and hands every other request to the completion stand-in, which answers the
// implementer's turn with its armed handoff_complete. The two are the tester's own turn, which its
// first message opens (own), and the turn testing's task opens (task). A request is a turn's when
// it is no plugin side question and the messages after its last assistant message carry the
// turn's text (turnOf).
type missedEndModel struct {
	url       string
	standin   *completionStandin
	own, task *missedEndTurn
}

// missedEndTurn is one turn the model holds: the text that tells it, when its first request
// arrived (reached is closed then), and the release that lets every answer to it go with text
// alone, which ends the turn.
type missedEndTurn struct {
	marker  string
	reached chan struct{}
	at      time.Time
	arrive  sync.Once
	let     chan struct{}
	release func()
}

func newMissedEndTurn(marker string) *missedEndTurn {
	let := make(chan struct{})
	return &missedEndTurn{marker: marker, reached: make(chan struct{}), let: let, release: sync.OnceFunc(func() { close(let) })}
}

// serveMissedEndModel serves that model in front of standin, its own turn told by message, at a
// loopback address of its own (testport.ListenLoopback) until the panes are stopped.
func serveMissedEndModel(t *testing.T, r *rig, standin *completionStandin, message string) *missedEndModel {
	t.Helper()
	m := &missedEndModel{standin: standin, own: newMissedEndTurn(message), task: newMissedEndTurn(missedEndTaskText)}
	server := httptest.NewUnstartedServer(m)
	_ = server.Listener.Close()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	server.Listener = listener
	server.Start()
	m.url = server.URL
	r.cleanupAfterPanes(server.Close)
	// These run before the runtime's cleanup stops the panes, so no pane is stopped while an
	// answer is held.
	t.Cleanup(m.own.release)
	t.Cleanup(m.task.release)
	return m
}

func (m *missedEndModel) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/v1/messages") {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if turn := m.heldTurnOf(body); turn != nil {
			turn.answer(w)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	m.standin.ServeHTTP(w, req)
}

// heldTurnOf is the held turn a Messages request asks the answer of, and nil for every other
// request.
func (m *missedEndModel) heldTurnOf(body []byte) *missedEndTurn {
	if isSideQuestion(string(body)) {
		return nil
	}
	var request messagesRequest
	if json.Unmarshal(body, &request) != nil {
		return nil
	}
	text := blocksText(turnOf(request))
	for _, turn := range []*missedEndTurn{m.own, m.task} {
		if strings.Contains(text, turn.marker) {
			return turn
		}
	}
	return nil
}

// answer holds the answer open, with a ping every fifteen seconds so the pane keeps waiting, until
// the proof lets the turn go or pingUntil's bound passes, and then ends the turn with text alone.
func (h *missedEndTurn) answer(w http.ResponseWriter) {
	h.arrive.Do(func() {
		h.at = time.Now()
		close(h.reached)
	})
	stream := anthropicHead(w, rigModelProvider+standinModelID)
	pingUntil(stream, h.let)
	anthropicTail(stream, "end_turn", anthropicText("Missed turn end proof: the turn ends here."))
}

// missedEndOver is every line the daemon logged that ends a turn of token's holding an unread
// phase task (missedEndOverLine).
func missedEndOver(r *rig, token claim.Token) []loggedRecord {
	return r.logs(func(rec loggedRecord) bool {
		return strings.Contains(rec.Message, missedEndOverLine) && rec.Attrs["claim"] == string(token)
	})
}

// missedEndListed is what `legion claims list --json`, the operator's command against the daemon,
// says of token (missedEndClaimText).
func missedEndListed(r *rig, token claim.Token) string {
	out, err := r.legionClaimsTry("list", "--json")
	if err != nil {
		return fmt.Sprintf("unread: the command failed (%v): %s", err, out)
	}
	var list api.OperatorClaims
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return fmt.Sprintf("unread: the command printed no claim list (%v): %s", err, out)
	}
	for _, held := range list.Claims {
		if held.Token == token {
			return missedEndClaimText(held)
		}
	}
	return fmt.Sprintf("unread: the command lists %d claims and none is %s", len(list.Claims), token)
}

// missedEndClaimText is a claim as a note prints it: its state, its last turn's start and end, and
// its pending task's id, phase, delivery and confirmation.
func missedEndClaimText(c api.OperatorClaim) string {
	text := fmt.Sprintf("%s (last turn start %s, last turn end %s", c.State, missedEndClock(c.LastTurnStart), missedEndClock(c.LastTurnEnd))
	if c.Pending == nil {
		return text + ", no pending task)"
	}
	return text + fmt.Sprintf(", pending task %s of phase %q, delivered %s, confirmed %s)",
		c.Pending.ID, c.Pending.Phase, missedEndClock(c.Pending.DeliveredAt), missedEndClock(c.Pending.ConfirmedAt))
}

// missedEndClock is a moment a claim may not record, as a note prints it.
func missedEndClock(at *time.Time) string {
	if at == nil {
		return clockAt(time.Time{})
	}
	return clockAt(*at)
}

// missedEndFrom is a moment as a note prints it, with how long after the dropped end it came.
func missedEndFrom(at, drop time.Time) string {
	return fmt.Sprintf("%s (%+.3fs from the dropped end)", clockAt(at), at.Sub(drop).Seconds())
}

// missedEndFromRecorded is missedEndFrom of a moment a claim may not record, which prints with no
// offset where the claim records none.
func missedEndFromRecorded(at *time.Time, drop time.Time) string {
	if at == nil {
		return clockAt(time.Time{})
	}
	return missedEndFrom(*at, drop)
}
