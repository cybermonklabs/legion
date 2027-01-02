package claude

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agenthost/abi/mod"
)

var mail = abi.Message{ID: "ev-1", At: "2027-01-02T13:00:00Z", From: "peer-session", Text: "The build passed."}

func deliver(t *testing.T, sink *Sink, m abi.Message) *evidence {
	t.Helper()
	got := &evidence{}
	if err := sink.Deliver(t.Context(), m, got.settled); err != nil {
		t.Fatal(err)
	}
	return got
}

func (c *modClient) absent(t *testing.T, eventID string) {
	t.Helper()
	recorded := c.pollFor(string(mod.CallSessionRecorded))
	var params mod.EventParams
	if err := json.Unmarshal(recorded.Args, &params); err != nil || params.EventID != eventID {
		t.Fatalf("session.recorded args %s, %v; want event %s", recorded.Args, err, eventID)
	}
	c.result(recorded.ID, mod.RecordedResult{})
}

func (c *modClient) takeMessage(t *testing.T, m abi.Message) mod.Request {
	t.Helper()
	request := c.pollFor(string(mod.CallSessionMessage))
	var params mod.SessionMessageParams
	if err := json.Unmarshal(request.Args, &params); err != nil {
		t.Fatal(err)
	}
	text := card(m)
	want := mod.SessionMessageParams{
		EventID: m.ID,
		Content: []mod.ContentBlock{{"type": json.RawMessage(`"text"`), "text": json.RawMessage(quoted(text))}},
		Message: mod.Message{Kind: "card", Text: text},
	}
	if !reflect.DeepEqual(params, want) {
		t.Fatalf("session.message args %s, want %+v", request.Args, want)
	}
	return request
}

func (e *evidence) stays(t *testing.T, want string, during time.Duration) {
	t.Helper()
	deadline := time.Now().Add(during)
	for time.Now().Before(deadline) {
		if got := e.statuses(); got != want {
			t.Fatalf("evidence %q, want %q", got, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (e *evidence) becomes(t *testing.T, want string) {
	t.Helper()
	eventually(t, "evidence "+want, 5*time.Second, func() bool { return e.statuses() == want })
	e.stays(t, want, 2*testHold)
}

func TestAMessageIsCommittedOnlyWhenTheModAnswersIt(t *testing.T) {
	term := newTerminal(t, "session-x")
	sink := term.start("session-x")
	a := newMod(t, "mod-a", sink.SocketPath())
	a.hello("session-x")
	got := deliver(t, sink, mail)
	a.absent(t, mail.ID)
	message := a.takeMessage(t, mail)
	got.stays(t, "", 2*testHold)
	a.result(message.ID, mod.SessionMessageResult{As: "row", UUID: "u1"})
	got.becomes(t, abi.Applied)
}

func TestAWaitingRowIsCommittedWhenTheModReadsIt(t *testing.T) {
	term := newTerminal(t, "session-x")
	sink := term.start("session-x")
	a := newMod(t, "mod-a", sink.SocketPath())
	a.hello("session-x")
	got := deliver(t, sink, mail)
	a.absent(t, mail.ID)
	a.result(a.takeMessage(t, mail).ID, mod.SessionMessageResult{As: "row", UUID: "u1", Waits: true})
	got.stays(t, "", 2*testHold)
	a.events(mod.Event{Kind: mod.EventRowsRead, UUIDs: []string{"u0"}})
	got.stays(t, "", testHold)
	a.events(mod.Event{Kind: mod.EventRowsRead, UUIDs: []string{"u1"}})
	got.becomes(t, abi.Applied)
}

func TestAReplayWithDurableModEvidenceSettlesOnceAsAlreadyApplied(t *testing.T) {
	term := newTerminal(t, "session-x")
	sink := term.start("session-x")
	a := newMod(t, "mod-a", sink.SocketPath())
	a.hello("session-x")
	got := deliver(t, sink, mail)
	a.result(a.pollFor(string(mod.CallSessionRecorded)).ID, mod.RecordedResult{UUID: "u0"})
	got.becomes(t, abi.AlreadyApplied)
	if _, body := a.poll(); len(body.Requests) != 0 {
		t.Fatalf("after durable evidence the mod was asked %+v", body.Requests)
	}
	again := deliver(t, sink, mail)
	again.becomes(t, abi.AlreadyApplied)
	got.stays(t, abi.AlreadyApplied, testHold)
}

func TestARowTheModLetsGoIsSentAgainAndCommittedOnce(t *testing.T) {
	term := newTerminal(t, "session-x")
	sink := term.start("session-x")
	a := newMod(t, "mod-a", sink.SocketPath())
	a.hello("session-x")
	got := deliver(t, sink, mail)
	a.absent(t, mail.ID)
	a.result(a.takeMessage(t, mail).ID, mod.SessionMessageResult{As: "row", UUID: "u1", Waits: true})
	a.events(mod.Event{Kind: mod.EventRowsLetGo, UUIDs: []string{"u1"}})
	a.absent(t, mail.ID)
	a.result(a.takeMessage(t, mail).ID, mod.SessionMessageResult{As: "row", UUID: "u2"})
	got.becomes(t, abi.Applied)
}

func TestARowReadBeforeTheSinkHearsItsAnswerIsCommitted(t *testing.T) {
	term := newTerminal(t, "session-x")
	sink := term.start("session-x")
	a := newMod(t, "mod-a", sink.SocketPath())
	a.hello("session-x")
	a.events(mod.Event{Kind: mod.EventRowsRead, UUIDs: []string{"u1"}})
	got := deliver(t, sink, mail)
	a.absent(t, mail.ID)
	a.result(a.takeMessage(t, mail).ID, mod.SessionMessageResult{As: "row", UUID: "u1", Waits: true})
	got.becomes(t, abi.Applied)
}

func TestARefusedMessageIsNeverCommitted(t *testing.T) {
	term := newTerminal(t, "session-x")
	sink, warnings := term.startWarning("session-x")
	a := newMod(t, "mod-a", sink.SocketPath())
	a.hello("session-x")
	got := deliver(t, sink, mail)
	a.absent(t, mail.ID)
	a.result(a.takeMessage(t, mail).ID, mod.SessionMessageResult{As: "row", Deny: "Claude Code refused the message's row"})
	got.stays(t, "", 3*testHold)
	if _, body := a.poll(); len(body.Requests) != 0 {
		t.Fatalf("a refused message was sent again: %+v", body.Requests)
	}
	if warned := warnings.all(); !slices.Contains(warned, "the session refused message ev-1: Claude Code refused the message's row") {
		t.Fatalf("warnings %q", warned)
	}
}

func TestWithdrawDropsAMessageTheModHasNotTaken(t *testing.T) {
	term := newTerminal(t, "session-x")
	sink := term.start("session-x")
	got := deliver(t, sink, mail)
	sink.Withdraw(mail.ID, "delivered elsewhere")
	a := newMod(t, "mod-a", sink.SocketPath())
	a.hello("session-x")
	for range 3 {
		if _, body := a.poll(); len(body.Requests) != 0 {
			t.Fatalf("a withdrawn message reached the mod: %+v", body.Requests)
		}
	}
	got.stays(t, "", testHold)
}

func TestWithdrawTakesBackAWaitingRow(t *testing.T) {
	term := newTerminal(t, "session-x")
	sink := term.start("session-x")
	a := newMod(t, "mod-a", sink.SocketPath())
	a.hello("session-x")
	got := deliver(t, sink, mail)
	a.absent(t, mail.ID)
	a.result(a.takeMessage(t, mail).ID, mod.SessionMessageResult{As: "row", UUID: "u1", Waits: true})
	sink.Withdraw(mail.ID, "delivered elsewhere")
	takeBack := a.pollFor(string(mod.CallSessionTakeBack))
	var params mod.TakeBackParams
	if err := json.Unmarshal(takeBack.Args, &params); err != nil || params.EventID != mail.ID {
		t.Fatalf("session.take-back args %s, %v", takeBack.Args, err)
	}
	a.result(takeBack.ID, mod.TakeBackResult{End: "withdrawn"})
	a.events(mod.Event{Kind: mod.EventRowsRead, UUIDs: []string{"u1"}})
	got.stays(t, "", 3*testHold)
}

func TestADeliverOfAnIDStillInFlightIsOneDelivery(t *testing.T) {
	term := newTerminal(t, "session-x")
	sink := term.start("session-x")
	a := newMod(t, "mod-a", sink.SocketPath())
	a.hello("session-x")
	first := deliver(t, sink, mail)
	second := deliver(t, sink, mail)
	a.absent(t, mail.ID)
	a.result(a.takeMessage(t, mail).ID, mod.SessionMessageResult{As: "row", UUID: "u1"})
	second.becomes(t, abi.Applied)
	first.stays(t, "", testHold)
	if _, body := a.poll(); len(body.Requests) != 0 {
		t.Fatalf("the repeat was sent as well: %+v", body.Requests)
	}
}

func TestCallDecodesTheModsResultOrItsRefusal(t *testing.T) {
	term := newTerminal(t, "session-x")
	sink := term.start("session-x")
	a := newMod(t, "mod-a", sink.SocketPath())
	a.hello("session-x")
	go func() {
		a.result(a.pollFor(string(mod.CallSessionModel)).ID, "claude-opus-5-5")
		refused := a.pollFor(string(mod.CallSessionState))
		a.post(mod.RouteResults, mod.ResultsBody{Results: []mod.Result{{ID: refused.ID, Error: "no state"}}}, nil)
	}()
	model, err := Call(t.Context(), sink, mod.CallSessionModel, mod.NoArgs{}, 5*time.Second)
	if err != nil || model != "claude-opus-5-5" {
		t.Fatalf("session.model = %q, %v", model, err)
	}
	_, err = Call(t.Context(), sink, mod.CallSessionState, mod.NoArgs{}, 5*time.Second)
	var refusal *ModError
	if !errors.As(err, &refusal) || err.Error() != "the mod could not session.state: no state" {
		t.Fatalf("a refused session.state = %v", err)
	}
	if _, err := Call(t.Context(), sink, mod.CallSessionModel, mod.NoArgs{}, testHold); !errors.Is(err, ErrRequestNotSent) {
		t.Fatalf("a request no mod takes = %v, want %v", err, ErrRequestNotSent)
	}
	taken := make(chan string, 1)
	go func() { taken <- a.pollFor(string(mod.CallSessionModel)).ID }()
	if _, err := Call(t.Context(), sink, mod.CallSessionModel, mod.NoArgs{}, 2*testHold); !errors.Is(err, ErrRequestLate) || !errors.Is(err, ErrRequestUnanswered) {
		t.Fatalf("a taken request the mod does not answer = %v, want %v", err, ErrRequestLate)
	}
	if got := a.result(<-taken, "claude-opus-5-5"); got.status != 200 {
		t.Fatalf("a late result = %d %s, want 200", got.status, got.body)
	}
}

func TestTheCardNamesTheSenderTimeIDTopicAndText(t *testing.T) {
	got := card(abi.Message{ID: "ev 2", At: "2027-01-02T13:00:00Z", From: "peer (\"the lead\")", Topic: "team.agent-host.all", Text: "line one\nline <two> & three"})
	want := "envoy:\n" +
		"  from: \"peer (\\\"the lead\\\")\"\n" +
		"  at: \"2027-01-02T13:00:00Z\"\n" +
		"  id: \"ev 2\"\n" +
		"  topic: \"team.agent-host.all\"\n" +
		"  message: \"line one\\nline <two> & three\""
	if got != want {
		t.Fatalf("card:\n%s\nwant:\n%s", got, want)
	}
	if got := card(mail); got != "envoy:\n  from: \"peer-session\"\n  at: \"2027-01-02T13:00:00Z\"\n  id: ev-1\n  message: \"The build passed.\"" {
		t.Fatalf("direct card:\n%s", got)
	}
}

func TestSourcesStateFromWhichSessionsTheTranscriptComes(t *testing.T) {
	term := newTerminal(t, "session-x")
	transcript := filepath.Join(term.config, "projects", "-work-legion", "session-x.jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sink := term.start("session-x")
	check := func(name string, want abi.Source) {
		t.Helper()
		got, err := sink.Sources(t.Context())
		if err != nil || !reflect.DeepEqual(got, []abi.Source{want}) {
			t.Fatalf("%s: sources %+v, %v; want %+v", name, got, err, want)
		}
	}
	check("no transcript", abi.Source{Kind: "incomplete", Sessions: []string{}})
	write(transcript, `{"uuid":"r1","sessionId":"session-x"}`+"\n")
	check("no kept sources", abi.Source{Kind: "incomplete", Sessions: []string{}})
	kept := keptFile(transcript)
	write(kept, `{"session":"session-x","complete":true,"sources":[]}`+"\n")
	check("began here", abi.Source{Kind: "none"})
	write(kept, `{"session":"session-w","complete":true,"sources":["session-v"]}`+"\n"+`{"session":"session-x","complete":true,"sources":["session-w"]}`+"\n")
	check("resumed", abi.Source{Kind: "sessions", Sessions: []string{"session-w", "session-v"}})
	write(kept, `{"session":"session-x","complete":true,"sources":["session-w"]}`)
	check("only a cut-off line", abi.Source{Kind: "incomplete", Sessions: []string{}})
	write(kept, `{"session":"session-x","complete":true,"sources":["session-w"]}`+"\n"+`{"session":"sess`)
	check("cut off", abi.Source{Kind: "incomplete", Sessions: []string{"session-w"}})
	write(kept, `{"session":"session-x","complete":true,"sources":["session-w"]}`+"\n")
	write(transcript, `{"uuid":"r1","sessionId":"session-x","remoteSourced":true}`+"\n")
	check("a cloud row", abi.Source{Kind: "incomplete", Sessions: []string{"session-w"}})
}
