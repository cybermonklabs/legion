package shimwire

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A step is one frame crossing the shim in one direction, with what the dedupe must do about it:
// for a daemon frame, whether OMP sees it and what goes straight back; for an OMP frame, what is
// written to the daemon after it.
type step struct {
	daemon      Frame
	agent       Frame
	wantForward bool
	wantOut     []Frame
}

func ack(id string) Response { return Response{ID: id, Command: TypePrompt, Success: true} }
func from(id, delivery string) Prompt {
	return Prompt{ID: id, DeliveryID: delivery, Message: "do the work"}
}

// The shim-side delivery dedupe: one logical delivery, its request ids, and the phase it has
// reached (worker-shim.ts:223-231). The daemon retries a delivery it has not seen confirmed;
// the shim answers the retry itself rather than prompting OMP twice.
func TestTheDeliveryDedupeReproducesTheShimsBehaviour(t *testing.T) {
	for _, tc := range []struct {
		name  string
		steps []step
	}{
		{
			// worker-shim.ts:372-377 — a deliveryId the shim has not seen becomes the delivery,
			// and the prompt goes to OMP.
			name:  "a new deliveryId is recorded and forwarded",
			steps: []step{{daemon: from("r1", "d1"), wantForward: true}},
		},
		{
			// :352-354 and :370 — the first prompt is still unanswered, so the retry is
			// swallowed: OMP is not prompted twice, and OMP's own answer will cover both ids.
			name: "a retry while the delivery is still unacked is swallowed silently",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{daemon: from("r2", "d1"), wantForward: false},
			},
		},
		{
			// :263-264 advances to acked; :354-362 answers the retry locally. The phase is not
			// started, so nothing is replayed.
			name: "a retry after OMP acked is answered locally without a second prompt",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{agent: ack("r1")},
				{daemon: from("r2", "d1"), wantForward: false, wantOut: []Frame{ack("r2")}},
			},
		},
		{
			// :275-283 advances to started; :363-366 replays the start, and :365 is the detail
			// that lives only here — the synthetic agent_start carries the deliveryId, which a
			// real OMP agent_start does not.
			name: "a retry after the turn started replays a start carrying the deliveryId",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{agent: ack("r1")},
				{agent: AgentStart{}},
				{
					daemon:      from("r2", "d1"),
					wantForward: false,
					wantOut:     []Frame{ack("r2"), AgentStart{DeliveryID: "d1"}},
				},
			},
		},
		{
			// :367 — the turn is over, so the replay seeds the daemon idle rather than leaving
			// it waiting for an agent_end that already happened.
			name: "a retry after the turn ended replays the end as well",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{agent: ack("r1")},
				{agent: AgentStart{}},
				{agent: AgentEnd{}},
				{
					daemon:      from("r2", "d1"),
					wantForward: false,
					wantOut:     []Frame{ack("r2"), AgentStart{DeliveryID: "d1"}, AgentEnd{}},
				},
			},
		},
		{
			// The shim shows the dedupe whole frames: it joins an rpc_chunk sequence first. A chunk
			// is a part of some frame, a get_state answer as likely as an agent_end. So it ends no
			// turn, and the replay of a turn still running leaves it running.
			name: "a chunk is no frame, so it ends no turn",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{agent: ack("r1")},
				{agent: AgentStart{}},
				{agent: RPCChunk{ChunkID: "state-1", Index: 0, Count: 5, ByteLength: 2 << 20, Data: "eA=="}},
				{
					daemon:      from("r2", "d1"),
					wantForward: false,
					wantOut:     []Frame{ack("r2"), AgentStart{DeliveryID: "d1"}},
				},
			},
		},
		{
			// :260-269 — OMP answers only the request id it was given, but every retry of that
			// delivery is a request the daemon is still waiting on. One answer fans out to all
			// of them, in the order they arrived.
			name: "a duplicate response fans out to every requestId that shared the delivery",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{daemon: from("r2", "d1"), wantForward: false},
				{daemon: from("r3", "d1"), wantForward: false},
				{agent: ack("r1"), wantOut: []Frame{ack("r2"), ack("r3")}},
			},
		},
		{
			// :261-262 — a refusal is not a delivery; the record is dropped, so the same
			// deliveryId arriving again is a fresh prompt for OMP rather than a local answer.
			name: "a refused prompt drops the delivery, and the same id starts over",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{
					agent: Response{ID: "r1", Command: TypePrompt, Success: false, Error: "busy"},
				},
				{daemon: from("r2", "d1"), wantForward: true},
			},
		},
		{
			// :372-377 — the shim tracks one delivery. A new one replaces the record, and the
			// superseded id is no longer a retry to answer.
			name: "a new deliveryId replaces the record",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{agent: ack("r1")},
				{agent: AgentStart{}},
				{agent: AgentEnd{}},
				{daemon: from("r2", "d2"), wantForward: true},
				{daemon: from("r3", "d1"), wantForward: true},
			},
		},
		{
			// OMP took the prompt and its result says no turn ran: nothing will ever start for
			// it, so the record goes and the daemon's next send of the same id reaches OMP.
			name: "a result that ran no turn drops the delivery, and the same id starts over",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{agent: ack("r1")},
				{agent: PromptResult{ID: "r1", AgentInvoked: false, Error: &PromptError{Message: "no model"}}},
				{daemon: from("r2", "d1"), wantForward: true},
			},
		},
		{
			// A prompt OMP finished locally completes on its response (data.agentInvoked false),
			// with no prompt_result behind it, so that response drops the record as well, and the
			// shim writes the prompt's result itself, with no turn run, so the daemon reads the
			// prompt as it reads every other that ran none.
			name: "an acknowledgement that says no turn ran drops the delivery, writes its no-turn result, and the same id starts over",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{
					agent:   Response{ID: "r1", Command: TypePrompt, Success: true, Data: []byte(`{"agentInvoked":false}`)},
					wantOut: []Frame{PromptResult{ID: "r1", AgentInvoked: false}},
				},
				{daemon: from("r2", "d1"), wantForward: true},
			},
		},
		{
			// A retry that waited with the prompt gets OMP's local completion as its answer too,
			// and the prompt still completes once: one result, under the answered request's id.
			name: "a local completion answers a waiting retry and writes one no-turn result",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{daemon: from("r2", "d1"), wantForward: false},
				{
					agent: Response{ID: "r1", Command: TypePrompt, Success: true, Data: []byte(`{"agentInvoked":false}`)},
					wantOut: []Frame{
						Response{ID: "r2", Command: TypePrompt, Success: true, Data: []byte(`{"agentInvoked":false}`)},
						PromptResult{ID: "r1", AgentInvoked: false},
					},
				},
				{daemon: from("r3", "d1"), wantForward: true},
			},
		},
		{
			// The turn ran and ended in a provider error, and the daemon sends the same task to
			// this session again: that send reaches OMP.
			name: "a result of a turn that ended in an error drops the delivery, and the same id starts over",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{agent: ack("r1")},
				{agent: AgentStart{}},
				{agent: AgentEnd{}},
				{agent: PromptResult{ID: "r1", AgentInvoked: true, Status: "error", Error: &PromptError{Message: "overloaded", HTTPStatus: 529, Retryable: true}}},
				{daemon: from("r2", "d1"), wantForward: true},
			},
		},
		{
			// A turn that ran to its result is the task's: a later send of the same id is answered
			// from the record and never reaches OMP, and the record replays the result under the
			// later send's request id, so a daemon that missed the turn learns how it ended.
			name: "a result of a turn that ran keeps the delivery, and a retry replays the turn and its result",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{agent: ack("r1")},
				{agent: AgentStart{}},
				{agent: AgentEnd{}},
				{agent: PromptResult{ID: "r1", AgentInvoked: true, Status: "completed"}},
				{
					daemon:      from("r2", "d1"),
					wantForward: false,
					wantOut: []Frame{ack("r2"), AgentStart{DeliveryID: "d1"}, AgentEnd{},
						PromptResult{ID: "r2", AgentInvoked: true, Status: "completed"}},
				},
			},
		},
		{
			// A turn already running when the prompt went out is not the prompt's, so no start is
			// attributed to it, but its result still says the prompt's work is over: a retry gets
			// the answer and the result.
			name: "a result of a prompt whose start was never attributed is replayed with the answer",
			steps: []step{
				{agent: AgentStart{}},
				{daemon: from("r1", "d1"), wantForward: true},
				{agent: ack("r1")},
				{agent: AgentEnd{}},
				{agent: AgentStart{}},
				{agent: AgentEnd{}},
				{agent: PromptResult{ID: "r1", AgentInvoked: true, Status: "completed"}},
				{
					daemon:      from("r2", "d1"),
					wantForward: false,
					wantOut:     []Frame{ack("r2"), PromptResult{ID: "r2", AgentInvoked: true, Status: "completed"}},
				},
			},
		},
		{
			// A result names its prompt by request id. One for a request of another delivery says
			// nothing of the one the shim carries now.
			name: "a result of another delivery's prompt keeps the delivery in hand",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{agent: ack("r1")},
				{daemon: from("r2", "d2"), wantForward: true},
				{agent: ack("r2")},
				{agent: PromptResult{ID: "r1", AgentInvoked: false}},
				{daemon: from("r3", "d2"), wantForward: false, wantOut: []Frame{ack("r3")}},
			},
		},
		{
			// :376 records whether a turn was already running when the prompt went out, and
			// :278 only attributes a start to the delivery when it was not. A foreign turn's
			// agent_start never advances someone else's delivery to started, so a retry replays
			// nothing it did not observe.
			name: "a start belonging to a turn already running never advances the delivery",
			steps: []step{
				{agent: AgentStart{}},
				{daemon: from("r1", "d1"), wantForward: true},
				{agent: ack("r1")},
				{agent: AgentEnd{}},
				{agent: AgentStart{}},
				{daemon: from("r2", "d1"), wantForward: false, wantOut: []Frame{ack("r2")}},
			},
		},
		{
			// :347-351 — a prompt without a deliveryId predates the dedupe (a daemon mid-
			// deployment); it is forwarded untouched and never becomes a delivery.
			name: "a prompt without a deliveryId is forwarded untouched",
			steps: []step{
				{daemon: Prompt{ID: "r1", Message: "do the work"}, wantForward: true},
				{agent: ack("r1")},
				{daemon: Prompt{ID: "r2", Message: "do the work"}, wantForward: true},
			},
		},
		{
			// Everything else the daemon sends is a frame for OMP; the dedupe passes it through.
			name: "every other daemon frame is forwarded untouched",
			steps: []step{
				{daemon: GetState{ID: "r1"}, wantForward: true},
				{daemon: NegotiateProtocol{ID: "r2", ProtocolVersion: 2}, wantForward: true},
				{daemon: Raw{Type: "interrupt", JSON: []byte(`{"type":"interrupt"}`)}, wantForward: true},
			},
		},
		{
			// A response to something other than a prompt is not a delivery's answer and fans
			// out to nothing (:255-256).
			name: "a get_state answer is never mistaken for a delivery's answer",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{daemon: from("r2", "d1"), wantForward: false},
				{agent: Response{ID: "r1", Command: TypeGetState, Success: true}},
				{daemon: from("r3", "d1"), wantForward: false},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var dedupe Dedupe
			for i, s := range tc.steps {
				if s.daemon != nil {
					forward, replies := dedupe.DaemonFrame(s.daemon)
					if forward != s.wantForward {
						t.Fatalf("step %d: DaemonFrame(%#v) forward = %v, want %v", i, s.daemon, forward, s.wantForward)
					}
					if !sameFrames(replies, s.wantOut) {
						t.Fatalf("step %d: DaemonFrame(%#v) replied %#v, want %#v", i, s.daemon, replies, s.wantOut)
					}
					continue
				}
				extra := dedupe.AgentFrame(s.agent)
				if !sameFrames(extra, s.wantOut) {
					t.Fatalf("step %d: AgentFrame(%#v) wrote %#v, want %#v", i, s.agent, extra, s.wantOut)
				}
			}
		})
	}
}

// The shim reads the daemon's stream and the wrapped process's stdout on two goroutines; the
// delivery record is shared between them, so it is the dedupe's own lock that keeps it whole.
// Under -race, an unguarded state machine fails here.
func TestTheDedupeIsSafeForTheShimsTwoPumps(t *testing.T) {
	var dedupe Dedupe
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 500 {
			dedupe.AgentFrame(ack("r1"))
			dedupe.AgentFrame(AgentStart{})
			if i%2 == 0 {
				dedupe.AgentFrame(AgentEnd{})
			}
		}
	}()
	for range 500 {
		dedupe.DaemonFrame(from("r1", "d1"))
		dedupe.DaemonFrame(from("r2", "d1"))
	}
	testwait.Receive(t, "the agent pump's goroutine to end", done)
}

func sameFrames(got, want []Frame) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if !reflect.DeepEqual(got[i], want[i]) {
			return false
		}
	}
	return true
}
