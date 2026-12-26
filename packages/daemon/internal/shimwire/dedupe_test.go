package shimwire

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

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

func TestTheDeliveryDedupeReproducesTheShimsBehaviour(t *testing.T) {
	for _, tc := range []struct {
		name  string
		steps []step
	}{
		{
			name:  "a new deliveryId is recorded and forwarded",
			steps: []step{{daemon: from("r1", "d1"), wantForward: true}},
		},
		{
			name: "a retry while the delivery is still unacked is swallowed silently",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{daemon: from("r2", "d1"), wantForward: false},
			},
		},
		{
			name: "a retry after OMP acked is answered locally without a second prompt",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{agent: ack("r1")},
				{daemon: from("r2", "d1"), wantForward: false, wantOut: []Frame{ack("r2")}},
			},
		},
		{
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
			name: "a duplicate response fans out to every requestId that shared the delivery",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{daemon: from("r2", "d1"), wantForward: false},
				{daemon: from("r3", "d1"), wantForward: false},
				{agent: ack("r1"), wantOut: []Frame{ack("r2"), ack("r3")}},
			},
		},
		{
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
			name: "a result that ran no turn drops the delivery, and the same id starts over",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{agent: ack("r1")},
				{agent: PromptResult{ID: "r1", AgentInvoked: false, Error: &PromptError{Message: "no model"}}},
				{daemon: from("r2", "d1"), wantForward: true},
			},
		},
		{
			name: "a no-turn completion reaches every acknowledged retry once",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{agent: ack("r1")},
				{daemon: from("r2", "d1"), wantOut: []Frame{ack("r2")}},
				{daemon: from("r2", "d1"), wantOut: []Frame{ack("r2")}},
				{daemon: from("r3", "d1"), wantOut: []Frame{ack("r3")}},
				{
					agent: PromptResult{ID: "r1", Status: "completed", TurnSequence: 7},
					wantOut: []Frame{
						PromptResult{ID: "r2", Status: "completed", TurnSequence: 7},
						PromptResult{ID: "r3", Status: "completed", TurnSequence: 7},
					},
				},
				{agent: PromptResult{ID: "r1", Status: "completed", TurnSequence: 7}},
				{daemon: from("r4", "d1"), wantForward: true},
				{agent: ack("r4")},
				{agent: PromptResult{ID: "r1", Status: "completed", TurnSequence: 7}},
				{agent: PromptResult{ID: "unknown", Status: "completed"}},
				{daemon: from("r5", "d1"), wantOut: []Frame{ack("r5")}},
			},
		},
		{
			name: "a no-turn error preserves the complete payload for its aliases",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{agent: ack("r1")},
				{daemon: from("r2", "d1"), wantOut: []Frame{ack("r2")}},
				{
					agent: PromptResult{ID: "r1", Status: "error", TurnSequence: 11,
						Error: &PromptError{Message: "provider refused", Provider: "provider", Model: "model", HTTPStatus: 529, Retryable: true, Code: "provider_refused"}},
					wantOut: []Frame{PromptResult{ID: "r2", Status: "error", TurnSequence: 11,
						Error: &PromptError{Message: "provider refused", Provider: "provider", Model: "model", HTTPStatus: 529, Retryable: true, Code: "provider_refused"}}},
				},
				{daemon: from("r3", "d1"), wantForward: true},
			},
		},
		{
			name: "a busy no-turn result preserves the complete payload for its aliases",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{agent: ack("r1")},
				{daemon: from("r2", "d1"), wantOut: []Frame{ack("r2")}},
				{
					agent: PromptResult{ID: "r1", Status: "error", TurnSequence: 13,
						Error: &PromptError{Message: "already streaming", Provider: "provider", Model: "model", HTTPStatus: 409, Retryable: true, Code: CodeSessionBusy}},
					wantOut: []Frame{PromptResult{ID: "r2", Status: "error", TurnSequence: 13,
						Error: &PromptError{Message: "already streaming", Provider: "provider", Model: "model", HTTPStatus: 409, Retryable: true, Code: CodeSessionBusy}}},
				},
				{daemon: from("r3", "d1"), wantForward: true},
			},
		},
		{
			name: "a replaced delivery's result cannot complete the new delivery's aliases",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{agent: ack("r1")},
				{daemon: from("r2", "d1"), wantOut: []Frame{ack("r2")}},
				{daemon: from("r3", "d2"), wantForward: true},
				{agent: ack("r3")},
				{daemon: from("r4", "d2"), wantOut: []Frame{ack("r4")}},
				{agent: PromptResult{ID: "r1", Status: "completed"}},
				{agent: PromptResult{ID: "unknown", Status: "completed"}},
				{
					agent:   PromptResult{ID: "r3", Status: "completed"},
					wantOut: []Frame{PromptResult{ID: "r4", Status: "completed"}},
				},
				{daemon: from("r5", "d2"), wantForward: true},
			},
		},
		{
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
			name: "a local completion answers every waiting retry and completes every retained ID",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{daemon: from("r2", "d1"), wantForward: false},
				{
					agent: Response{ID: "r1", Command: TypePrompt, Success: true, Data: []byte(`{"agentInvoked":false}`)},
					wantOut: []Frame{
						Response{ID: "r2", Command: TypePrompt, Success: true, Data: []byte(`{"agentInvoked":false}`)},
						PromptResult{ID: "r1", AgentInvoked: false},
						PromptResult{ID: "r2", AgentInvoked: false},
					},
				},
				{daemon: from("r3", "d1"), wantForward: true},
			},
		},
		{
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
			name: "a real turn's error does not copy results to retained aliases",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{agent: ack("r1")},
				{daemon: from("r2", "d1"), wantOut: []Frame{ack("r2")}},
				{agent: AgentStart{}},
				{agent: AgentEnd{}},
				{agent: PromptResult{ID: "r1", AgentInvoked: true, Status: "error", Error: &PromptError{Message: "overloaded", HTTPStatus: 529, Retryable: true}}},
				{daemon: from("r3", "d1"), wantForward: true},
			},
		},
		{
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
			name: "a real turn's completion keeps its existing alias replay behavior",
			steps: []step{
				{daemon: from("r1", "d1"), wantForward: true},
				{agent: ack("r1")},
				{daemon: from("r2", "d1"), wantOut: []Frame{ack("r2")}},
				{agent: AgentStart{}},
				{agent: AgentEnd{}},
				{agent: PromptResult{ID: "r1", AgentInvoked: true, Status: "completed"}},
				{
					daemon: from("r3", "d1"),
					wantOut: []Frame{ack("r3"), AgentStart{DeliveryID: "d1"}, AgentEnd{},
						PromptResult{ID: "r3", AgentInvoked: true, Status: "completed"}},
				},
			},
		},
		{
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
			name: "a prompt without a deliveryId is forwarded untouched",
			steps: []step{
				{daemon: Prompt{ID: "r1", Message: "do the work"}, wantForward: true},
				{agent: ack("r1")},
				{daemon: Prompt{ID: "r2", Message: "do the work"}, wantForward: true},
			},
		},
		{
			name: "every other daemon frame is forwarded untouched",
			steps: []step{
				{daemon: GetState{ID: "r1"}, wantForward: true},
				{daemon: NegotiateProtocol{ID: "r2", ProtocolVersion: 2}, wantForward: true},
				{daemon: Raw{Type: "interrupt", JSON: []byte(`{"type":"interrupt"}`)}, wantForward: true},
			},
		},
		{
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
