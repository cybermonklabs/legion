package codexacp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/legion/daemon/internal/acpbridge"
)

type turnsFixture struct {
	*Turns
	transcript, commands string
}

func newTurns(t *testing.T) *turnsFixture {
	t.Helper()
	dir := t.TempDir()
	f := &turnsFixture{transcript: filepath.Join(dir, "rollout.jsonl"), commands: filepath.Join(dir, "commands")}
	writeFixture(t, f.transcript, "")
	uptake, err := OpenUptake(f.transcript, f.commands)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	f.Turns = &Turns{Wakes: New(log, dir), log: log, uptake: uptake}
	return f
}

func (f *turnsFixture) entered(t *testing.T, texts ...string) {
	t.Helper()
	for _, text := range texts {
		line, err := json.Marshal(map[string]any{"type": "event_msg", "payload": map[string]any{
			"type": "item_completed", "item": map[string]any{"type": "UserMessage", "content": []any{map[string]string{"type": "text", "text": text}}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		appendTo(t, f.transcript, string(line)+"\n")
	}
}

type scriptedSession struct {
	during func()
	answer acp.PromptResponse
	err    error
	steer  func(text string) error
}

func (s *scriptedSession) Prompt(context.Context, acp.PromptRequest) (acp.PromptResponse, error) {
	if s.during != nil {
		s.during()
	}
	return s.answer, s.err
}

func (s *scriptedSession) Steer(_ context.Context, blocks []acp.ContentBlock, _ map[string]any) error {
	if s.steer == nil {
		return nil
	}
	return s.steer(blocks[0].Text.Text)
}

func (s *scriptedSession) ID() acp.SessionId { return rootThread }

func (s *scriptedSession) Close(context.Context) error { return errors.New("no move was asked for") }

func say(id, text string) acpbridge.Message {
	return acpbridge.Message{ID: id, Blocks: []acp.ContentBlock{acp.TextBlock(text)}}
}

func (f *turnsFixture) run(t *testing.T, session promptedSession, text string) acpbridge.Turn {
	t.Helper()
	turn, err := f.prompt(t.Context(), session, say("prompt", text))
	if err != nil {
		t.Fatal(err)
	}
	return turn
}

var well = acp.PromptResponse{StopReason: acp.StopReasonEndTurn}

func TestATurnsTextIsTheLastMessageThatCodexItselfRecorded(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("testdata", "messages-"+Pinned+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var recorded struct {
		Updates []Update `json:"updates"`
		Last    string   `json:"last_agent_message"`
	}
	if err := json.Unmarshal(data, &recorded); err != nil {
		t.Fatal(err)
	}
	f := newTurns(t)
	speaks := &scriptedSession{answer: well, during: func() {
		for _, u := range recorded.Updates {
			f.Update(u)
		}
	}}
	if turn := f.run(t, speaks, "work"); turn.Text != recorded.Last {
		t.Errorf("the turn's text is %q, and Codex recorded %q", turn.Text, recorded.Last)
	}
	if turn := f.run(t, &scriptedSession{answer: well}, "work that says nothing"); turn.Text != "" {
		t.Errorf("a turn without a message has the text of the turn before it: %q", turn.Text)
	}
	warning := recorded.Updates[0]
	if !strings.Contains(string(warning.Raw), "Warning: ") {
		t.Fatalf("the recorded turn begins with no warning: %s", warning.Raw)
	}
	if turn := f.run(t, &scriptedSession{answer: well, during: func() { f.Update(warning) }}, "work"); turn.Text != "" {
		t.Errorf("a warning of the adapter reads as the agent's words: %q", turn.Text)
	}
	speaks.during = func() {
		for _, u := range append(recorded.Updates, warning) {
			f.Update(u)
		}
	}
	if turn := f.run(t, speaks, "work"); turn.Text != recorded.Last {
		t.Errorf("with a warning after the last message, the turn's text is %q", turn.Text)
	}
}

func TestATurnNamesTheMessagesThatEnteredAndTheOnesThatDidNot(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		prompt           string
		steered, entered []string
		taken, left      []string
	}{
		"all of them entered":             {"work", []string{"a", "b"}, []string{"work", "a", "b"}, []string{"prompt", "steer-0", "steer-1"}, nil},
		"a cancel dropped the last":       {"work", []string{"a", "b"}, []string{"work", "a"}, []string{"prompt", "steer-0"}, []string{"steer-1"}},
		"the same text, and one entered":  {"work", []string{"a", "a"}, []string{"work", "a"}, []string{"prompt", "steer-0"}, []string{"steer-1"}},
		"a message that repeats the task": {"work", []string{"work"}, []string{"work"}, []string{"prompt"}, []string{"steer-0"}},
		"the prompt itself never entered": {"work", []string{"a"}, nil, nil, []string{"prompt", "steer-0"}},
	} {
		f := newTurns(t)
		session := &scriptedSession{answer: acp.PromptResponse{StopReason: acp.StopReasonCancelled}}
		session.during = func() {
			for i, text := range tc.steered {
				if err := f.steer(t.Context(), session, say(fmt.Sprintf("steer-%d", i), text)); err != nil {
					t.Errorf("%s: %v", name, err)
				}
			}
			f.entered(t, tc.entered...)
		}
		turn := f.run(t, session, tc.prompt)
		if left := ids(turn.Left); !slices.Equal(turn.Taken, tc.taken) || !slices.Equal(left, append([]string{}, tc.left...)) {
			t.Errorf("%s: taken %q and left out %q, want %q and %q", name, turn.Taken, left, tc.taken, tc.left)
		}
		if turn := f.run(t, &scriptedSession{answer: well, during: func() { f.entered(t, "next") }}, "next"); len(turn.Left) != 0 {
			t.Errorf("%s: the next turn left out %q again", name, ids(turn.Left))
		}
	}
}

func TestAMessageThatCodexCannotTakeWholeStartsNothing(t *testing.T) {
	t.Parallel()
	f := newTurns(t)
	untouched := &scriptedSession{during: func() { t.Error("a turn started") }, steer: func(string) error { t.Error("a message was steered"); return nil }}
	linked := acpbridge.Message{ID: "linked", Blocks: []acp.ContentBlock{acp.TextBlock("see"), acp.ResourceLinkBlock("a file", "file:///a")}}
	if turn, err := f.prompt(t.Context(), untouched, linked); err == nil {
		t.Errorf("Prompt = %+v", turn)
	}
	if err := f.steer(t.Context(), untouched, linked); err == nil {
		t.Error("Steer answered well")
	}
	pictured := acpbridge.Message{ID: "pictured", Blocks: []acp.ContentBlock{acp.TextBlock("look"), acp.ImageBlock("aGk=", "image/png")}}
	turn, err := f.prompt(t.Context(), &scriptedSession{answer: well, during: func() { f.entered(t, "look") }}, pictured)
	if err != nil || !slices.Equal(turn.Taken, []string{"pictured"}) {
		t.Errorf("a message with an image: %+v, %v", turn, err)
	}
}

func TestASteerThatCodexRefusedIsTheCallersToSendAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		answer  error
		refused bool
		left    []string
	}{
		"no turn runs":        {fmt.Errorf("steer: %w", acpclient.ErrIdle), true, nil},
		"the adapter refused": {acpclient.ErrSteerRefused, true, nil},
		"no steering offered": {acpclient.ErrNoSteering, true, nil},
		"nobody knows":        {acpclient.ErrSteerUnknown, false, []string{"steer"}},
		"the connection died": {fmt.Errorf("steer: %w", acpclient.ErrLost), false, []string{"steer"}},
		"nothing was sent":    {errors.Join(acpclient.ErrNotSent, context.Canceled), true, nil},
		"it was under way":    {context.Canceled, false, []string{"steer"}},
	} {
		f := newTurns(t)
		session := &scriptedSession{answer: well, steer: func(string) error { return tc.answer }}
		session.during = func() {
			f.entered(t, "work")
			if err := f.steer(t.Context(), session, say("steer", "a")); (err != nil) != tc.refused || tc.refused && !errors.Is(err, tc.answer) {
				t.Errorf("%s: Steer = %v", name, err)
			}
		}
		if turn := f.run(t, session, "work"); !slices.Equal(ids(turn.Left), append([]string{}, tc.left...)) {
			t.Errorf("%s: the turn left out %q, want %q", name, ids(turn.Left), tc.left)
		}
	}
}

func TestATurnThatEndsBeforeItsSteerIsAnsweredStillAccountsForIt(t *testing.T) {
	t.Parallel()
	f := newTurns(t)
	asked, release, steered := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	session := &scriptedSession{answer: well, steer: func(string) error {
		close(asked)
		<-release
		return nil
	}}
	session.during = func() {
		f.entered(t, "work")
		go func() { steered <- f.steer(t.Context(), session, say("steer", "a")) }()
		<-asked
		time.AfterFunc(50*time.Millisecond, func() { close(release) })
	}
	turn := f.run(t, session, "work")
	if err := <-steered; err != nil || !slices.Equal(ids(turn.Left), []string{"steer"}) {
		t.Errorf("Steer = %v, and the turn left out %q: a message that Codex dropped is lost", err, ids(turn.Left))
	}
}

func TestASteerThatNoTurnTookIsAccountedForByTheNextTurn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		entered     []string
		taken, left []string
	}{
		"it never entered":            {nil, []string{"prompt"}, []string{"late"}},
		"it entered beside a compact": {[]string{"late text"}, []string{"late", "prompt"}, []string{}},
	} {
		f := newTurns(t)
		unknown := &scriptedSession{steer: func(string) error { return acpclient.ErrSteerUnknown }}
		if err := f.steer(t.Context(), unknown, say("late", "late text")); err != nil {
			t.Fatal(err)
		}
		if err := f.compact(t.Context(), &scriptedSession{answer: well, during: func() { f.entered(t, tc.entered...) }}); err != nil {
			t.Fatal(err)
		}
		turn := f.run(t, &scriptedSession{answer: well, during: func() { f.entered(t, "work") }}, "work")
		if !slices.Equal(turn.Taken, tc.taken) || !slices.Equal(ids(turn.Left), tc.left) {
			t.Errorf("%s: taken %q and left out %q, want %q and %q", name, turn.Taken, ids(turn.Left), tc.taken, tc.left)
		}
	}
}

func TestAHeldMessageOutlivesAPromptThatNoTurnTook(t *testing.T) {
	t.Parallel()
	f := newTurns(t)
	unknown := &scriptedSession{steer: func(string) error { return acpclient.ErrSteerUnknown }}
	for _, m := range []acpbridge.Message{say("late", "late text"), say("in", "it entered")} {
		if err := f.steer(t.Context(), unknown, m); err != nil {
			t.Fatal(err)
		}
	}
	f.entered(t, "it entered")
	for _, refusal := range []error{&acp.RequestError{Code: -32002, Message: "Session not found"}, errors.Join(acpclient.ErrNotSent, context.Canceled)} {
		if turn, err := f.prompt(t.Context(), &scriptedSession{err: refusal}, say("refused", "work")); err == nil {
			t.Fatalf("the prompt is the turn %+v", turn)
		}
	}
	turn := f.run(t, &scriptedSession{answer: well, during: func() { f.entered(t, "work") }}, "work")
	if !slices.Equal(turn.Taken, []string{"in", "prompt"}) || !slices.Equal(ids(turn.Left), []string{"late"}) {
		t.Errorf("the next turn took %q and left out %q", turn.Taken, ids(turn.Left))
	}
}

func TestTheSenderHearsDuringTheTurnThatItsMessageWasTaken(t *testing.T) {
	t.Parallel()
	f := newTurns(t)
	var heard []string
	f.took = func(ids ...string) { heard = append(heard, ids...) }
	works := func() { f.Update(recordedUpdate(t, "command-spawned")) }
	expect := func(when string, want ...string) {
		t.Helper()
		if !slices.Equal(heard, want) {
			t.Errorf("%s the sender heard of %q, want %q", when, heard, want)
		}
	}
	session := &scriptedSession{answer: well}
	session.during = func() {
		works()
		expect("before anything entered,", []string{}...)
		f.entered(t, "work")
		works()
		expect("after the prompt entered,", "prompt")
		if err := f.steer(t.Context(), session, say("steer", "a")); err != nil {
			t.Error(err)
		}
		works()
		expect("before the steer entered,", "prompt")
		f.entered(t, "a")
		works()
		works()
		expect("after the steer entered,", "prompt", "steer")
		if err := f.steer(t.Context(), session, say("last", "b")); err != nil {
			t.Error(err)
		}
		f.entered(t, "b")
	}
	turn := f.run(t, session, "work")
	expect("at the end of the turn,", "prompt", "steer", "last")
	if !slices.Equal(turn.Taken, []string{"prompt", "steer", "last"}) || len(turn.Left) != 0 {
		t.Errorf("the turn took %q and left out %q", turn.Taken, ids(turn.Left))
	}
}

func TestAnEndThatWasReadEarlyInItsTurnStaysGiven(t *testing.T) {
	t.Parallel()
	f := newTurns(t)
	turn := f.run(t, &scriptedSession{answer: well, during: func() {
		f.Update(recordedUpdate(t, "command-spawned"))
		f.Update(recordedUpdate(t, "command-completed"))
		appendTo(t, f.commands, "call_bg_6\n")
		f.Update(recordedUpdate(t, "command-completed"))
		f.Update(recordedUpdate(t, "command-completed"))
		f.entered(t, "work")
	}}, "work")
	if text, due := f.Due(); due || !slices.Equal(turn.Taken, []string{"prompt"}) {
		t.Errorf("the model read the output in the turn %+v, and Due() = %q", turn, text)
	}
}

func TestWhatOneTurnReadIsNotCountedForTheNext(t *testing.T) {
	t.Parallel()
	f := newTurns(t)
	f.run(t, &scriptedSession{answer: well, during: func() {
		f.entered(t, "work", "same words")
		appendTo(t, f.commands, "call_bg_6\n")
	}}, "work")
	turn := f.run(t, &scriptedSession{answer: well, during: func() {
		f.Update(recordedUpdate(t, "command-spawned"))
		f.Update(recordedUpdate(t, "command-completed"))
	}}, "same words")
	if len(turn.Taken) != 0 || !slices.Equal(ids(turn.Left), []string{"prompt"}) {
		t.Errorf("the text of an earlier turn counts for this one: taken %q, left out %q", turn.Taken, ids(turn.Left))
	}
	if _, due := f.Due(); !due {
		t.Error("an end that an earlier turn was given drops this turn's")
	}
}

func TestAnUpdateDoesNotWaitForTheSteerThatWaitsForIt(t *testing.T) {
	t.Parallel()
	f := newTurns(t)
	session := &scriptedSession{answer: well, steer: func(string) error {
		handled := make(chan struct{})
		go func() {
			f.Update(recordedUpdate(t, "command-spawned"))
			close(handled)
		}()
		select {
		case <-handled:
			return nil
		case <-time.After(10 * time.Second):
			return errors.New("the client answers a steer only after the updates before it, and one of them waits for the steer")
		}
	}}
	session.during = func() {
		f.entered(t, "work", "a")
		if err := f.steer(t.Context(), session, say("steer", "a")); err != nil {
			t.Error(err)
		}
	}
	started := time.Now()
	turn := f.run(t, session, "work")
	if time.Since(started) > 5*time.Second {
		t.Error("the update and the steer waited for each other")
	}
	if !slices.Equal(turn.Taken, []string{"prompt", "steer"}) {
		t.Errorf("the turn took %q", turn.Taken)
	}
}

func TestATurnTellsAModelsFailureFromADeadCodex(t *testing.T) {
	t.Parallel()
	refused := &acp.RequestError{Code: -32603, Message: "Internal error", Data: json.RawMessage(`{"codexErrorInfo":{"httpConnectionFailed":{"httpStatusCode":529}}}`)}
	died := &acp.RequestError{Code: 1001, Message: "The Codex app-server was killed by SIGKILL"}
	taken := []string{"prompt"}
	for name, tc := range map[string]struct {
		err  error
		want acpbridge.Turn
	}{
		"a model's 529":     {refused, acpbridge.Turn{Taken: taken, Failure: &acpbridge.TurnFailure{Message: "Codex reported a provider error (HTTP 529)", HTTPStatus: 529}}},
		"a dead Codex":      {died, acpbridge.Turn{Taken: taken, Lost: true}},
		"a lost connection": {fmt.Errorf("prompt: %w", acpclient.ErrLost), acpbridge.Turn{Taken: taken, Lost: true}},
		"an odd answer":     {errors.New("no JSON"), acpbridge.Turn{Taken: taken, Failure: &acpbridge.TurnFailure{Message: "no JSON"}}},
		"a turn that ended": {nil, acpbridge.Turn{Taken: taken}},
	} {
		f := newTurns(t)
		if turn := f.run(t, &scriptedSession{err: tc.err, during: func() { f.entered(t, "work") }}, "work"); !reflect.DeepEqual(turn, tc.want) {
			t.Errorf("%s: the turn is %+v, want %+v", name, turn, tc.want)
		}
	}
}

func TestATurnSaysThatItWasCancelled(t *testing.T) {
	t.Parallel()
	for reason, want := range map[acp.StopReason]bool{acp.StopReasonCancelled: true, acp.StopReasonEndTurn: false} {
		f := newTurns(t)
		if turn := f.run(t, &scriptedSession{answer: acp.PromptResponse{StopReason: reason}, during: func() { f.entered(t, "work") }}, "work"); turn.Cancelled != want {
			t.Errorf("a turn that stopped with %q says cancelled: %v", reason, turn.Cancelled)
		}
	}
}

func TestAPromptThatNoTurnTookIsAnError(t *testing.T) {
	t.Parallel()
	unknown := &acp.RequestError{Code: -32002, Message: "Session not found"}
	f := newTurns(t)
	if turn, err := f.prompt(t.Context(), &scriptedSession{err: unknown}, say("prompt", "work")); !errors.Is(err, error(unknown)) {
		t.Errorf("a prompt that the adapter refused is the turn %+v, %v", turn, err)
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	unsent := errors.Join(acpclient.ErrNotSent, context.Canceled)
	if turn, err := f.prompt(ctx, &scriptedSession{err: unsent}, say("prompt", "work")); !errors.Is(err, acpclient.ErrNotSent) {
		t.Errorf("a prompt that was never sent is the turn %+v, %v", turn, err)
	}
}

func TestAPromptThatWentOutBeforeTheConnectionEndedIsAccountedFor(t *testing.T) {
	t.Parallel()
	for name, entered := range map[string][]string{"it entered": {"work"}, "it did not": nil} {
		f := newTurns(t)
		turn := f.run(t, &scriptedSession{err: acpclient.ErrLost, during: func() { f.entered(t, entered...) }}, "work")
		if !turn.Lost || turn.Failure != nil || (len(turn.Taken) == 1) != (len(entered) == 1) || (len(turn.Left) == 1) == (len(entered) == 1) {
			t.Errorf("%s: the turn is %+v", name, turn)
		}
	}
}

func TestAPromptWhoseCallerStopsWaitingIsATurnThatNobodyHears(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		entered     []string
		taken, left []string
	}{
		"before the prompt entered": {nil, nil, []string{"prompt", "steer"}},
		"after both entered":        {[]string{"work", "a"}, []string{"prompt", "steer"}, []string{}},
	} {
		f := newTurns(t)
		ctx, stop := context.WithCancel(t.Context())
		session := &scriptedSession{err: context.Canceled}
		session.during = func() {
			if err := f.steer(ctx, session, say("steer", "a")); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			f.entered(t, tc.entered...)
			stop()
		}
		turn, err := f.prompt(ctx, session, say("prompt", "work"))
		if err != nil || !turn.Lost || turn.Failure != nil {
			t.Errorf("%s: the turn is %+v, %v: an error says that nothing entered, and the turn still runs", name, turn, err)
		}
		if !slices.Equal(turn.Taken, tc.taken) || !slices.Equal(ids(turn.Left), tc.left) {
			t.Errorf("%s: taken %q and left out %q, want %q and %q", name, turn.Taken, ids(turn.Left), tc.taken, tc.left)
		}
	}
}

func TestATurnThatEndedWhileItsCallerLeftIsNotLost(t *testing.T) {
	t.Parallel()
	f := newTurns(t)
	ctx, stop := context.WithCancel(t.Context())
	session := &scriptedSession{answer: well, err: context.Canceled, during: func() { f.entered(t, "work"); stop() }}
	turn, err := f.prompt(ctx, session, say("prompt", "work"))
	if err != nil || turn.Lost || turn.Failure != nil || !slices.Equal(turn.Taken, []string{"prompt"}) {
		t.Errorf("Codex answered, and the turn is %+v, %v", turn, err)
	}
}

type silentSession struct{ *scriptedSession }

func (silentSession) Steer(ctx context.Context, _ []acp.ContentBlock, _ map[string]any) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestASteerThatIsNeverAnsweredDoesNotHoldItsTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newTurns(t)
		session := silentSession{&scriptedSession{answer: well}}
		session.during = func() {
			f.entered(t, "work")
			if err := f.steer(context.Background(), session, say("steer", "a")); err != nil {
				t.Error(err)
			}
		}
		began := time.Now()
		turn, err := f.prompt(t.Context(), session, say("prompt", "work"))
		if err != nil || !slices.Equal(ids(turn.Left), []string{"steer"}) {
			t.Errorf("the turn is %+v, %v", turn, err)
		}
		if waited := time.Since(began); waited > 5*time.Minute {
			t.Errorf("the turn waited %v for its steer", waited)
		}
	})
}

type movedSession struct {
	*scriptedSession
	codex *movingCodex
}

func (s movedSession) ID() acp.SessionId               { return s.codex.ID() }
func (s movedSession) Close(ctx context.Context) error { return s.codex.Close(ctx) }

func TestATasksTurnRunsInItsWorkingCopy(t *testing.T) {
	t.Parallel()
	f, codex, checkout := newTurns(t), newMovingCodex(t), filepath.Join(t.TempDir(), "widgets-7")
	f.agent, f.home, f.dir = codex, codex.home, "/launch"
	session := movedSession{&scriptedSession{answer: well}, codex}
	prompt := func(dir string) {
		t.Helper()
		m := say("prompt", "work")
		m.Dir = dir
		session.during = func() { codex.calls = append(codex.calls, "turn"); f.entered(t, "work") }
		if turn, err := f.prompt(t.Context(), session, m); err != nil || turn.Lost {
			t.Fatalf("the turn is %+v, %v", turn, err)
		}
	}
	moved := []string{"close", "resume " + rootThread + " in " + checkout, "turn"}
	expect := func(what string, want ...string) {
		t.Helper()
		if !slices.Equal(codex.calls, want) {
			t.Errorf("%s: Codex got %q, want %q", what, codex.calls, want)
		}
		codex.calls = nil
	}
	prompt("")
	expect("a message that names no directory", "turn")
	prompt(checkout)
	expect("a working copy that does not exist yet", "turn")
	if err := os.Mkdir(checkout, 0o700); err != nil {
		t.Fatal(err)
	}
	f.Update(recordedUpdate(t, "command-spawned"))
	prompt("")
	expect("while a command runs", "turn")
	f.Update(recordedUpdate(t, "command-completed"))
	prompt("")
	expect("the first turn that can move", moved...)
	prompt(checkout)
	expect("a turn that is there already", "turn")
}

func TestASessionThatDoesNotOpenAgainIsLost(t *testing.T) {
	t.Parallel()
	f, codex := newTurns(t), newMovingCodex(t)
	f.agent, f.home, f.dir = codex, codex.home, "/launch"
	codex.next, codex.resumeErr = nil, errors.New("refused")
	if err := f.steer(t.Context(), &scriptedSession{steer: func(string) error { return acpclient.ErrSteerUnknown }}, say("late", "a")); err != nil {
		t.Fatal(err)
	}
	m := say("prompt", "work")
	m.Dir = t.TempDir()
	turn, err := f.prompt(t.Context(), movedSession{&scriptedSession{during: func() { t.Error("a turn started in a closed session") }}, codex}, m)
	if err != nil || !turn.Lost || !slices.Equal(ids(turn.Left), []string{"late", "prompt"}) {
		t.Errorf("the turn is %+v, %v", turn, err)
	}
}

func TestAnUpdateOfAnotherSessionIsNoneOfThisOne(t *testing.T) {
	t.Parallel()
	f := newTurns(t)
	for _, name := range []string{"command-spawned", "command-completed"} {
		u := recordedUpdate(t, name)
		u.SessionID = otherThread
		f.Update(u)
	}
	if text, due := f.Due(); due || len(f.Running()) != 0 {
		t.Errorf("another session's work makes Due() = %q, %v", text, due)
	}
}

func TestATurnDropsTheEndsThatItsModelWasGiven(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		given string
		due   bool
	}{"the model read the output": {"call_bg_6\n", false}, "it did not": {"", true}} {
		f := newTurns(t)
		f.run(t, &scriptedSession{answer: well, during: func() {
			f.entered(t, "work")
			f.Update(recordedUpdate(t, "command-spawned"))
			f.Update(recordedUpdate(t, "command-completed"))
			if _, due := f.Due(); due {
				t.Errorf("%s: a turn is due inside a turn", name)
			}
			appendTo(t, f.commands, tc.given)
		}}, "work")
		if text, due := f.Due(); due != tc.due {
			t.Errorf("%s: Due() = %q, %v", name, text, due)
		}
	}
}

func TestATurnThatCannotReadItsTranscriptStillEnds(t *testing.T) {
	t.Parallel()
	f := newTurns(t)
	turn := f.run(t, &scriptedSession{answer: well, during: func() {
		f.Update(recordedUpdate(t, "command-spawned"))
		f.Update(recordedUpdate(t, "command-completed"))
		if err := os.Remove(f.transcript); err != nil {
			t.Error(err)
		}
	}}, "work")
	if len(turn.Taken) != 0 || len(turn.Left) != 0 {
		t.Errorf("without its transcript the turn says that it took %q and left out %q", turn.Taken, ids(turn.Left))
	}
	if _, due := f.Due(); !due {
		t.Error("the turn never ended for the background work")
	}
}

func TestACompactionStartsNoTurnAndLosesNoEnd(t *testing.T) {
	t.Parallel()
	f := newTurns(t)
	if err := f.compact(t.Context(), &scriptedSession{answer: well, during: func() {
		f.Update(recordedUpdate(t, "command-spawned"))
		f.Update(recordedUpdate(t, "command-completed"))
		if text, due := f.Due(); due {
			t.Errorf("a turn is due inside a compaction: %q", text)
		}
	}}); err != nil {
		t.Fatal(err)
	}
	if _, due := f.Due(); !due {
		t.Error("the end of background work was lost in the compaction")
	}
	if err := f.compact(t.Context(), &scriptedSession{err: io.ErrUnexpectedEOF}); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("a refused compaction answered %v", err)
	}
}
