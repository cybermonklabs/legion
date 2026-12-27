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
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/envoy/acpclient"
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
	f.Turns = &Turns{Wakes: New(slog.New(slog.NewTextHandler(io.Discard, nil)), dir), uptake: uptake}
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

func (f *turnsFixture) prompt(t *testing.T, session *scriptedSession, text string) Turn {
	t.Helper()
	turn, err := f.Prompt(t.Context(), session, text)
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
	if turn := f.prompt(t, speaks, "work"); turn.Text != recorded.Last {
		t.Errorf("the turn's text is %q, and Codex recorded %q", turn.Text, recorded.Last)
	}
	if turn := f.prompt(t, &scriptedSession{answer: well}, "work that says nothing"); turn.Text != "" {
		t.Errorf("a turn without a message has the text of the turn before it: %q", turn.Text)
	}
	warning := recorded.Updates[0]
	if !strings.Contains(string(warning.Raw), "Warning: ") {
		t.Fatalf("the recorded turn begins with no warning: %s", warning.Raw)
	}
	if turn := f.prompt(t, &scriptedSession{answer: well, during: func() { f.Update(warning) }}, "work"); turn.Text != "" {
		t.Errorf("a warning of the adapter reads as the agent's words: %q", turn.Text)
	}
	speaks.during = func() {
		for _, u := range append(recorded.Updates, warning) {
			f.Update(u)
		}
	}
	if turn := f.prompt(t, speaks, "work"); turn.Text != recorded.Last {
		t.Errorf("with a warning after the last message, the turn's text is %q", turn.Text)
	}
}

func TestATurnNamesTheMessagesThatNeverEnteredIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		prompt         string
		steered, taken []string
		left           []string
	}{
		"all of them entered":             {"work", []string{"a", "b"}, []string{"work", "a", "b"}, nil},
		"a cancel dropped the last":       {"work", []string{"a", "b"}, []string{"work", "a"}, []string{"b"}},
		"the same text, and one entered":  {"work", []string{"a", "a"}, []string{"work", "a"}, []string{"a"}},
		"a message that repeats the task": {"work", []string{"work"}, []string{"work"}, []string{"work"}},
		"the prompt itself never entered": {"work", []string{"a"}, nil, []string{"work", "a"}},
	} {
		f := newTurns(t)
		session := &scriptedSession{answer: acp.PromptResponse{StopReason: acp.StopReasonCancelled}}
		session.during = func() {
			for _, text := range tc.steered {
				if err := f.Steer(t.Context(), session, text); err != nil {
					t.Errorf("%s: %v", name, err)
				}
			}
			f.entered(t, tc.taken...)
		}
		if turn := f.prompt(t, session, tc.prompt); !slices.Equal(turn.Left, tc.left) {
			t.Errorf("%s: left out %q, want %q", name, turn.Left, tc.left)
		}
		if turn := f.prompt(t, &scriptedSession{answer: well, during: func() { f.entered(t, "next") }}, "next"); len(turn.Left) != 0 {
			t.Errorf("%s: the next turn left out %q again", name, turn.Left)
		}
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
		"nobody knows":        {acpclient.ErrSteerUnknown, false, []string{"a"}},
		"the connection died": {io.ErrUnexpectedEOF, false, []string{"a"}},
	} {
		f := newTurns(t)
		session := &scriptedSession{answer: well, steer: func(string) error { return tc.answer }}
		session.during = func() {
			f.entered(t, "work")
			if err := f.Steer(t.Context(), session, "a"); (err != nil) != tc.refused || tc.refused && !errors.Is(err, tc.answer) {
				t.Errorf("%s: Steer = %v", name, err)
			}
		}
		if turn := f.prompt(t, session, "work"); !slices.Equal(turn.Left, tc.left) {
			t.Errorf("%s: the turn left out %q, want %q", name, turn.Left, tc.left)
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
		go func() { steered <- f.Steer(t.Context(), session, "a") }()
		<-asked
		time.AfterFunc(50*time.Millisecond, func() { close(release) })
	}
	turn := f.prompt(t, session, "work")
	if err := <-steered; err != nil || !slices.Equal(turn.Left, []string{"a"}) {
		t.Errorf("Steer = %v, and the turn left out %q: a message that Codex dropped is lost", err, turn.Left)
	}
}

func TestATurnTellsAModelsFailureFromADeadCodex(t *testing.T) {
	t.Parallel()
	refused := &acp.RequestError{Code: -32603, Message: "Internal error", Data: json.RawMessage(`{"codexErrorInfo":{"httpConnectionFailed":{"httpStatusCode":529}}}`)}
	died := &acp.RequestError{Code: 1001, Message: "The Codex app-server was killed by SIGKILL"}
	for name, tc := range map[string]struct {
		err  error
		want Turn
	}{
		"a model's 529":     {refused, Turn{Failure: &TurnFailure{Message: "Codex reported a provider error (HTTP 529)", HTTPStatus: 529}}},
		"a dead Codex":      {died, Turn{Lost: true}},
		"a cancelled wait":  {errors.New("the connection closed"), Turn{}},
		"a turn that ended": {nil, Turn{}},
	} {
		f := newTurns(t)
		if turn := f.prompt(t, &scriptedSession{err: tc.err, during: func() { f.entered(t, "work") }}, "work"); !reflect.DeepEqual(turn, tc.want) {
			t.Errorf("%s: the turn is %+v, want %+v", name, turn, tc.want)
		}
	}
}

func TestATurnDropsTheEndsThatItsModelWasGiven(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		given string
		due   bool
	}{"the model read the output": {"call_bg_6\n", false}, "it did not": {"", true}} {
		f := newTurns(t)
		f.prompt(t, &scriptedSession{answer: well, during: func() {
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
	turn, err := f.Prompt(t.Context(), &scriptedSession{answer: well, during: func() {
		f.Update(recordedUpdate(t, "command-spawned"))
		f.Update(recordedUpdate(t, "command-completed"))
		if err := os.Remove(f.transcript); err != nil {
			t.Error(err)
		}
	}}, "work")
	if err == nil || len(turn.Left) != 0 {
		t.Errorf("without its transcript the turn left out %q, %v: what entered is unknown", turn.Left, err)
	}
	if _, due := f.Due(); !due {
		t.Error("the turn never ended for the background work")
	}
}

func TestACompactionStartsNoTurnAndLosesNoEnd(t *testing.T) {
	t.Parallel()
	f := newTurns(t)
	if err := f.Compact(t.Context(), &scriptedSession{answer: well, during: func() {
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
	if err := f.Compact(t.Context(), &scriptedSession{err: io.ErrUnexpectedEOF}); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("a refused compaction answered %v", err)
	}
}
