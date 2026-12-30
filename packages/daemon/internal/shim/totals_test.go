package shim_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	modelA = "acme/model-a"
	modelB = "acme/model-b"
)

var setModelA = []string{"ready", "await-get-state", "answer-held " + modelA}

func callsOfA2B1(bEnd string) []string {
	return []string{"end acme model-a", "end acme model-a", bEnd, "end acme model-a error"}
}

var countsA2B1 = []shimwire.ModelCount{{Model: modelA, Calls: 2}, {Model: modelB, Calls: 1}}

func (p *peer) expectFrames(t *testing.T, types ...string) []shimwire.Frame {
	t.Helper()
	frames := make([]shimwire.Frame, len(types))
	for i, want := range types {
		frames[i] = p.nextWhole(t)
		if got := typeOf(frames[i]); got != want {
			t.Fatalf("frame %d from the shim is a %s, want a %s: %#v", i, got, want, frames[i])
		}
	}
	return frames
}

func typeOf(frame shimwire.Frame) string {
	if raw, ok := frame.(shimwire.Raw); ok {
		return raw.Type
	}
	return frame.FrameType()
}

func (p *peer) readTotals(t *testing.T, id string) (shimwire.ModelTotalsResult, []shimwire.Frame) {
	t.Helper()
	p.send(t, shimwire.ModelTotals{ID: id})
	return p.awaitResult(t, id)
}

func (p *peer) awaitResult(t *testing.T, id string) (shimwire.ModelTotalsResult, []shimwire.Frame) {
	t.Helper()
	var before []shimwire.Frame
	for {
		frame := p.nextWhole(t)
		result, ok := frame.(shimwire.ModelTotalsResult)
		if !ok || result.ID != id {
			before = append(before, frame)
			continue
		}
		if err := result.Validate(); err != nil {
			t.Fatalf("the shim answered the read %s with a frame the daemon refuses: %v", id, err)
		}
		return result, before
	}
}

func expectTotals(t *testing.T, result shimwire.ModelTotalsResult, want shimwire.Totals) {
	t.Helper()
	if !result.OK || result.Totals == nil {
		t.Fatalf("the shim refused the read %s: %q", result.ID, result.Error)
	}
	if !reflect.DeepEqual(*result.Totals, want) {
		t.Fatalf("the read %s gave %+v, want %+v", result.ID, *result.Totals, want)
	}
}

func messageModel(t *testing.T, frame shimwire.Frame) (string, int) {
	t.Helper()
	raw, ok := frame.(shimwire.Raw)
	if !ok || raw.Type != "message_end" {
		t.Fatalf("the frame %#v is no message_end", frame)
	}
	var end struct {
		Message struct{ Provider, Model string } `json:"message"`
	}
	if err := json.Unmarshal(raw.JSON, &end); err != nil {
		t.Fatalf("decode a message_end: %v", err)
	}
	return end.Message.Provider + "/" + end.Message.Model, len(raw.JSON)
}

func TestTheShimCountsEachCallOfItsLaunchByModel(t *testing.T) {
	t.Parallel()
	const twoMiB = "2097152"
	for _, row := range []struct {
		name   string
		script []string
		drive  func(t *testing.T, sh *running, p *peer, child *omp)
	}{
		{
			name:   "1_the_ready_answer_names_the_set_model_and_each_call_counts",
			script: slices.Concat(setModelA, callsOfA2B1("end acme model-b")),
			drive: func(t *testing.T, _ *running, p *peer, _ *omp) {
				p.expectFrames(t, "ready", "message_end", "message_end", "message_end", "message_end")
				result, _ := p.readTotals(t, "read-1")
				expectTotals(t, result, shimwire.Totals{Read: 1, SetModel: modelA, Counts: countsA2B1})
			},
		},
		{
			name:   "2_a_call_of_2_MiB_counts_once_its_chunk_sequence_is_whole",
			script: slices.Concat(setModelA, callsOfA2B1("end-chunked acme model-b "+twoMiB)),
			drive: func(t *testing.T, _ *running, p *peer, _ *omp) {
				frames := p.expectFrames(t, "ready", "message_end", "message_end", "message_end", "message_end")
				if model, size := messageModel(t, frames[3]); model != modelB || size != 2<<20 {
					t.Fatalf("the daemon's reader got a message_end of %d bytes by %s, want the 2 MiB one by %s", size, model, modelB)
				}
				result, _ := p.readTotals(t, "read-1")
				expectTotals(t, result, shimwire.Totals{Read: 1, SetModel: modelA, Counts: countsA2B1})
			},
		},
		{
			name: "3_a_read_while_half_a_sequence_is_written_is_answered_after_all_of_it",
			script: []string{
				"end acme model-a", "end acme model-a", "end-chunked-half acme model-b " + twoMiB,
				"await-get-state", "end-chunked-rest", "end acme model-a error", "answer-held " + modelA,
			},
			drive: func(t *testing.T, _ *running, p *peer, child *omp) {
				p.expectFrames(t, "message_end", "message_end")
				child.awaitProgress(t, 3)
				result, before := p.readTotals(t, "read-1")
				if got := len(before); got != 2 {
					t.Fatalf("the daemon's reader got %d frames before the read's answer, want the chunked message_end and the error: %#v", got, before)
				}
				if model, size := messageModel(t, before[0]); model != modelB || size != 2<<20 {
					t.Fatalf("the daemon's reader got a message_end of %d bytes by %s, want the 2 MiB one by %s", size, model, modelB)
				}
				expectTotals(t, result, shimwire.Totals{Read: 1, Counts: countsA2B1})
			},
		},
		{
			name:   "4_a_call_before_the_ready_answer_leaves_the_set_model_unknown",
			script: []string{"ready", "await-get-state", "end acme model-a", "answer-held " + modelA},
			drive: func(t *testing.T, _ *running, p *peer, child *omp) {
				p.expectFrames(t, "ready", "message_end")
				child.awaitProgress(t, 4)
				result, _ := p.readTotals(t, "read-1")
				expectTotals(t, result, shimwire.Totals{Read: 1, Counts: []shimwire.ModelCount{{Model: modelA, Calls: 1}}})
			},
		},
		{
			name:   "5_the_last_frame_after_the_harness_exits_is_its_final_totals",
			script: slices.Concat(setModelA, callsOfA2B1("end acme model-b"), []string{"exit 0"}),
			drive: func(t *testing.T, sh *running, p *peer, _ *omp) {
				var last shimwire.Frame
				for {
					frame, ok := p.readWhole(t)
					if !ok {
						break
					}
					last = frame
				}
				final, ok := last.(shimwire.ModelTotalsFinal)
				if !ok {
					t.Fatalf("the last frame the shim sent is %#v, want its final totals", last)
				}
				if err := final.Validate(); err != nil {
					t.Fatalf("the final totals are a frame the daemon refuses: %v", err)
				}
				if want := (shimwire.Totals{Read: 1, SetModel: modelA, Counts: countsA2B1}); !reflect.DeepEqual(final.Totals, want) {
					t.Fatalf("the final totals are %+v, want %+v", final.Totals, want)
				}
				if code := sh.wait(t); code != 0 {
					t.Fatalf("the shim exited %d, want the harness's 0", code)
				}
			},
		},
		{
			name:   "6_a_65th_model_overflows_the_totals",
			script: []string{"models 65"},
			drive: func(t *testing.T, _ *running, p *peer, _ *omp) {
				p.expectFrames(t, slices.Repeat([]string{"message_end"}, 65)...)
				result, _ := p.readTotals(t, "read-1")
				if !result.OK || result.Totals == nil {
					t.Fatalf("the shim refused the read: %q", result.Error)
				}
				if got := result.Totals; !got.Overflowed || len(got.Counts) != 64 || got.OutsideForm != 0 {
					t.Fatalf("the read gave %+v, want 64 models counted and the totals overflowed", *got)
				}
			},
		},
		{
			name: "7_a_refusal_while_half_a_sequence_is_held_goes_before_the_whole_sequence",
			script: slices.Concat(
				[]string{"end-chunked-half acme model-b 8388608"},
				slices.Repeat([]string{"await-get-state"}, 16),
				[]string{"await-go", "end-chunked-rest"},
				slices.Repeat([]string{"answer-held " + modelA}, 16),
			),
			drive: func(t *testing.T, _ *running, p *peer, child *omp) {
				child.awaitProgress(t, 1)
				for n := 1; n <= 16; n++ {
					p.send(t, shimwire.ModelTotals{ID: fmt.Sprintf("read-%02d", n)})
				}
				p.send(t, shimwire.ModelTotals{ID: "read-17"})
				p.sendLine(t, `{"type":"fake_go"}`)
				frame := p.nextWhole(t)
				if refused, ok := frame.(shimwire.ModelTotalsResult); !ok || refused.ID != "read-17" || refused.OK || refused.Error != "16 reads already wait for the harness" {
					t.Fatalf("the shim's first frame is %#v, want the refusal of read-17, written before the sequence is whole", frame)
				}
				if model, size := messageModel(t, p.nextWhole(t)); model != modelB || size != 8<<20 {
					t.Fatalf("the daemon's reader got a message_end of %d bytes by %s after the refusal, want the 8 MiB one by %s", size, model, modelB)
				}
				for n := 1; n <= 16; n++ {
					result, before := p.awaitResult(t, fmt.Sprintf("read-%02d", n))
					if len(before) != 0 {
						t.Fatalf("frames %#v came before the answer to read %d", before, n)
					}
					expectTotals(t, result, shimwire.Totals{Read: uint64(n), Counts: []shimwire.ModelCount{{Model: modelB, Calls: 1}}})
				}
			},
		},
		{
			name:   "8_a_read_before_any_call_sends_an_empty_list",
			script: setModelA,
			drive: func(t *testing.T, _ *running, p *peer, child *omp) {
				p.expectFrames(t, "ready")
				child.awaitProgress(t, 3)
				result, _ := p.readTotals(t, "read-1")
				if !bytes.Contains(p.last, []byte(`"counts":[]`)) {
					t.Fatalf("the read's answer is %s, want its counts as an empty list", p.last)
				}
				expectTotals(t, result, shimwire.Totals{Read: 1, SetModel: modelA, Counts: []shimwire.ModelCount{}})
			},
		},
		{
			name:   "9_a_call_by_a_name_outside_the_form_counts_apart",
			script: slices.Concat(setModelA, []string{"end acme model-a", "end acme " + strings.Repeat("x", 129)}),
			drive: func(t *testing.T, _ *running, p *peer, _ *omp) {
				p.expectFrames(t, "ready", "message_end", "message_end")
				result, _ := p.readTotals(t, "read-1")
				expectTotals(t, result, shimwire.Totals{Read: 1, SetModel: modelA, Counts: []shimwire.ModelCount{{Model: modelA, Calls: 1}}, OutsideForm: 1})
			},
		},
		{
			name: "10_a_synthetic_response_and_a_users_message_count_for_no_model",
			script: slices.Concat(setModelA, []string{
				"end acme model-a", "end acme " + shimwire.SyntheticModel, "end-as user acme model-a",
			}),
			drive: func(t *testing.T, _ *running, p *peer, _ *omp) {
				p.expectFrames(t, "ready", "message_end", "message_end", "message_end")
				result, _ := p.readTotals(t, "read-1")
				expectTotals(t, result, shimwire.Totals{Read: 1, SetModel: modelA, Counts: []shimwire.ModelCount{{Model: modelA, Calls: 1}}})
			},
		},
		{
			name:   "11_the_bridges_frame_names_the_set_model_and_goes_no_further",
			script: []string{"set-model acme model-b", "end acme model-a"},
			drive: func(t *testing.T, _ *running, p *peer, _ *omp) {
				p.expectFrames(t, "message_end")
				result, _ := p.readTotals(t, "read-1")
				expectTotals(t, result, shimwire.Totals{Read: 1, SetModel: modelB, Counts: []shimwire.ModelCount{{Model: modelA, Calls: 1}}})
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			path := socketPath(t)
			daemon := listen(t, path)
			child := scripted(t, modelA, row.script...)
			sh := run(t, config(t, path, child), newClock())
			p := daemon.accept(t)
			p.open(t)
			p.readAhead(t)
			row.drive(t, sh, p, child)
		})
	}
}

func TestTheShimReportsHowLongItsModelCountsHaveBeenStable(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	daemon := listen(t, path)
	child := scripted(t, modelA, slices.Concat(setModelA, []string{"await-go", "end acme model-a"})...)
	run(t, config(t, path, child), newClock())
	p := daemon.accept(t)
	p.open(t)
	p.readAhead(t)

	p.expectFrames(t, "ready")
	beforeCall := time.Now()
	p.sendLine(t, `{"type":"fake_go"}`)
	p.expectFrames(t, "message_end")
	afterCall := time.Now()
	beforeRead := time.Now()
	result, _ := p.readTotals(t, "read-1")
	afterRead := time.Now()
	expectTotals(t, result, shimwire.Totals{Read: 1, SetModel: modelA, Counts: []shimwire.ModelCount{{Model: modelA, Calls: 1}}})

	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		StableFor time.Duration `json:"stableForNanos"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatal(err)
	}
	earliest, latest := beforeRead.Sub(afterCall), afterRead.Sub(beforeCall)
	if wire.StableFor <= 0 || wire.StableFor < earliest || wire.StableFor > latest {
		t.Fatalf("snapshot reports %s since the last model call, want a duration in [%s, %s]", wire.StableFor, earliest, latest)
	}
}

func TestTheShimKeepsTheAnswersToItsOwnGetState(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	daemon := listen(t, path)
	child := scripted(t, modelA, slices.Concat(setModelA, []string{"end acme model-a"})...)
	child.env = append(child.env, "FAKE_OMP_STATE_BYTES=2097152")
	run(t, config(t, path, child), newClock())
	p := daemon.accept(t)
	p.open(t)
	p.readAhead(t)

	child.awaitProgress(t, 4)
	var seen []shimwire.Frame
	for n, id := range []string{"read-1", "read-2"} {
		result, before := p.readTotals(t, id)
		expectTotals(t, result, shimwire.Totals{Read: uint64(n + 1), SetModel: modelA, Counts: []shimwire.ModelCount{{Model: modelA, Calls: 1}}})
		seen = append(seen, before...)
	}
	for _, frame := range seen {
		if response, ok := frame.(shimwire.Response); ok && strings.HasPrefix(response.ID, "legion-shim-") {
			t.Fatalf("the harness's answer to the shim's own get_state reached the daemon: %#v", response)
		}
	}
	if len(seen) != 2 || typeOf(seen[0]) != "ready" || typeOf(seen[1]) != "message_end" {
		t.Fatalf("the daemon's reader got %#v before the answers, want the harness's ready and message_end alone", seen)
	}
	var own []string
	for _, frame := range child.received(t) {
		if state, ok := frame.(shimwire.GetState); ok && strings.HasPrefix(state.ID, "legion-shim-") {
			own = append(own, state.ID)
		}
	}
	if len(own) != 3 {
		t.Fatalf("the harness read %d get_state frames of the shim's own (%v), want one for the ready frame and one for each of the two reads", len(own), own)
	}
}

func TestTheHelloSaysTheShimCountsModels(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	daemon := listen(t, path)
	run(t, config(t, path, newOMP(t)), newClock())
	p := daemon.accept(t)

	frame := p.next(t)
	if hello, ok := frame.(shimwire.Hello2); !ok || hello.BootToken != bootToken || !hello.ModelTotals || !hello.TurnEnds {
		t.Fatalf("the shim's first frame is %#v, want a hello2 with its boot token, modelTotals and turnEnds", frame)
	}
}

func TestTheShimRefusesModelTotalsForCodex(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	daemon := listen(t, path)
	child := scripted(t, modelA, "ready")
	child.env = append(child.env, "LEGION_CODEX_THREAD_FILE="+path+".thread")
	sh := run(t, config(t, path, child), newClock())
	p := daemon.accept(t)
	hello, ok := p.next(t).(shimwire.Hello2)
	if !ok {
		t.Fatalf("the worker did not send hello2")
	}
	p.send(t, shimwire.HelloAck{})
	p.readAhead(t)
	frame := p.nextWhole(t)
	final, ok := frame.(shimwire.ModelTotalsFinal)
	if !ok || final.Validate() != nil || !bytes.Contains(p.last, []byte(`"unavailable":true`)) {
		t.Fatalf("before starting the Codex harness the shim sent %s, want unavailable model totals", p.last)
	}
	p.expectFrames(t, "fake_ready", "ready")

	if result, _ := p.readTotals(t, "codex"); result.OK || result.Totals != nil || !strings.Contains(result.Error, "Codex") {
		t.Fatalf("the Codex totals read gave %#v, want an explicit refusal without counts", result)
	}
	if hello.ModelTotals {
		t.Fatal("the Codex shim advertised model totals")
	}

	p.sendLine(t, `{"type":"fake_exit","message":"0"}`)
	if code := sh.wait(t); code != 0 {
		t.Fatalf("the shim exited %d, want the harness's 0", code)
	}
	for _, frame := range child.received(t) {
		if _, ok := frame.(shimwire.GetState); ok {
			t.Fatalf("the Codex shim requested accounting from the harness: %#v", frame)
		}
	}
}

func TestAChunkedAnswerDoesNotEndTheTurnForTheDedupe(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	daemon := listen(t, path)
	child := newOMP(t, "FAKE_OMP_STATE_BYTES=2097152")
	run(t, config(t, path, child), newClock())
	p := daemon.accept(t)
	p.open(t)
	ack := func(id string) shimwire.Response {
		return shimwire.Response{ID: id, Command: shimwire.TypePrompt, Success: true}
	}

	p.send(t, shimwire.Prompt{ID: "r1", DeliveryID: "d1", Message: "hold"})
	p.expect(t, ack("r1"))
	p.expect(t, shimwire.AgentStart{})
	p.send(t, shimwire.GetState{ID: "probe"})
	if frame := p.nextWhole(t); !isAnswerTo(frame, "probe") {
		t.Fatalf("the probe was answered as %#v", frame)
	}

	p.send(t, shimwire.Prompt{ID: "r2", DeliveryID: "d1", Message: "hold"})
	p.expect(t, ack("r2"))
	p.expect(t, shimwire.AgentStart{DeliveryID: "d1"})
	p.send(t, shimwire.GetState{ID: "after"})
	if frame := p.nextWhole(t); !isAnswerTo(frame, "after") {
		t.Fatalf("the shim sent %#v after the repeat's start, want the answer to the next get_state: the turn still runs", frame)
	}
}

func isAnswerTo(frame shimwire.Frame, id string) bool {
	answer, ok := frame.(shimwire.Response)
	return ok && answer.ID == id
}

func TestAChunkedAgentEndEndsTheTurnForTheDedupe(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	daemon := listen(t, path)
	run(t, config(t, path, newOMP(t)), newClock())
	p := daemon.accept(t)
	p.open(t)
	ack := func(id string) shimwire.Response {
		return shimwire.Response{ID: id, Command: shimwire.TypePrompt, Success: true}
	}

	p.send(t, shimwire.Prompt{ID: "r1", DeliveryID: "d1", Message: "hold"})
	p.expect(t, ack("r1"))
	p.expect(t, shimwire.AgentStart{})
	p.sendLine(t, `{"type":"fake_end_turn_chunked"}`)
	if frame := p.nextWhole(t); typeOf(frame) != shimwire.TypeAgentEnd {
		t.Fatalf("the shim sent %#v, want the whole agent_end", frame)
	}

	p.send(t, shimwire.Prompt{ID: "r2", DeliveryID: "d1", Message: "hold"})
	p.expect(t, ack("r2"))
	p.expect(t, shimwire.AgentStart{DeliveryID: "d1"})
	p.expect(t, shimwire.AgentEnd{TurnEnd: 2})
}

func TestADeliverySentAgainDuringAChunkedAgentEndIsAnsweredBeforeTheEnd(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	daemon := listen(t, path)
	child := scripted(t, modelA, "await-go", "agent-end-chunked-half", "await-go", "end-chunked-rest")
	run(t, config(t, path, child), newClock())
	p := daemon.accept(t)
	p.open(t)
	p.readAhead(t)
	ack := func(id string) shimwire.Response {
		return shimwire.Response{ID: id, Command: shimwire.TypePrompt, Success: true}
	}

	p.send(t, shimwire.Prompt{ID: "r1", DeliveryID: "d1", Message: "hold"})
	p.expect(t, ack("r1"))
	p.expect(t, shimwire.AgentStart{})
	p.sendLine(t, `{"type":"fake_go"}`)
	child.awaitProgress(t, 2)
	p.send(t, shimwire.Prompt{ID: "r2", DeliveryID: "d1", Message: "hold"})
	p.sendLine(t, `{"type":"fake_go"}`)
	if frame := p.nextWhole(t); !reflect.DeepEqual(frame, ack("r2")) {
		t.Fatalf("the daemon's reader got %#v first, want the acknowledgment of r2", frame)
	}
	if frame := p.nextWhole(t); !reflect.DeepEqual(frame, shimwire.AgentStart{DeliveryID: "d1"}) {
		t.Fatalf("the daemon's reader got %#v after the acknowledgment, want the start of d1", frame)
	}
	if frame := p.nextWhole(t); typeOf(frame) != shimwire.TypeAgentEnd {
		t.Fatalf("the daemon's reader got %#v after the start of d1, want the turn's whole agent_end", frame)
	}
}

func TestALineThatIsNotAFrameGoesOnWhileASequenceIsHeld(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	daemon := listen(t, path)
	child := scripted(t, modelA, slices.Concat(setModelA, []string{
		"end-chunked-half acme model-b 2097152", "noise 3", "await-go", "end-chunked-rest",
	})...)
	run(t, config(t, path, child), newClock())
	p := daemon.accept(t)
	p.open(t)
	p.readAhead(t)

	p.expectFrames(t, "ready")
	for n := 1; n <= 3; n++ {
		if line, ok := p.readLine(t); !ok || string(line) != noiseLine(n) {
			t.Fatalf("the daemon's reader got %q while the sequence is open, want the harness's line %q", line, noiseLine(n))
		}
	}
	p.sendLine(t, `{"type":"fake_go"}`)
	if model, size := messageModel(t, p.nextWhole(t)); model != modelB || size != 2<<20 {
		t.Fatalf("the daemon's reader got a message_end of %d bytes by %s after the lines, want the 2 MiB one by %s", size, model, modelB)
	}
	result, _ := p.readTotals(t, "read-1")
	expectTotals(t, result, shimwire.Totals{Read: 1, SetModel: modelA, Counts: []shimwire.ModelCount{{Model: modelB, Calls: 1}}})
}
