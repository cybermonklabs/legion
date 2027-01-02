package delivery

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	recordedEnvelopeFile = "../../../contracts/fixtures/envelope-without-role.json"
	recordedCardsFile    = "../../../claude-envoy/tests/fixtures/claude/stored-rows.json"
	recordedFramesFile   = "../../cmd/listener/testdata/dispatch-frames.json"
)

func recordedEnvelope(t *testing.T, change func(fields map[string]any)) (listenerwire.Envelope, map[string]any) {
	t.Helper()
	data, err := os.ReadFile(recordedEnvelopeFile)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if change != nil {
		change(fields)
	}
	if data, err = json.Marshal(fields); err != nil {
		t.Fatal(err)
	}
	var env listenerwire.Envelope
	if err := json.Unmarshal(data, &env); err != nil {
		t.Fatalf("the recorded envelope does not read: %v", err)
	}
	return env, fields
}

func shownFor(t *testing.T, env listenerwire.Envelope) abi.Message {
	t.Helper()
	r := newRig(t, &memStore{}).start()
	r.receive(frameOf("stream-1", 1, "r1", env))
	shown := r.sink.messages()
	if len(shown) != 1 {
		t.Fatalf("the host was shown %d messages; want the recorded one", len(shown))
	}
	return shown[0]
}

type recordedReply struct {
	from, id, tool string
	args           [][2]string
}

func recordedReplyWith(t *testing.T) recordedReply {
	t.Helper()
	data, err := os.ReadFile(recordedCardsFile)
	if err != nil {
		t.Fatal(err)
	}
	var rows any
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	var card string
	var find func(any)
	find = func(v any) {
		switch v := v.(type) {
		case string:
			if card == "" && strings.HasPrefix(v, "envoy:\n") && strings.Contains(v, "\n  reply_with:\n") {
				card = v
			}
		case []any:
			for _, each := range v {
				find(each)
			}
		case map[string]any:
			for _, each := range v {
				find(each)
			}
		}
	}
	find(rows)
	if card == "" {
		t.Fatal("the recorded Claude Code rows hold no card with a reply_with block")
	}
	var got recordedReply
	inBlock, inArgs := false, false
	for _, line := range strings.Split(card, "\n") {
		name, value, _ := strings.Cut(strings.TrimSpace(line), ": ")
		indent := len(line) - len(strings.TrimLeft(line, " "))
		switch {
		case indent == 2 && name == "from":
			got.from = value
		case indent == 2 && name == "id":
			got.id = value
		case indent == 2 && strings.TrimSpace(line) == "reply_with:":
			inBlock = true
		case indent <= 2:
			inBlock, inArgs = false, false
		case inBlock && indent == 4 && name == "tool":
			got.tool = value
		case inBlock && indent == 4 && strings.TrimSpace(line) == "args:":
			inArgs = true
		case inArgs && indent == 6:
			got.args = append(got.args, [2]string{name, value})
		}
	}
	if got.tool == "" || len(got.args) == 0 {
		t.Fatalf("the recorded reply_with block does not read: %q", card)
	}
	return got
}

func TestTheCardCarriesTheUrgencyOfTheEnvelope(t *testing.T) {
	env, fields := recordedEnvelope(t, nil)
	want, _ := fields["urgency"].(string)
	if want == "" {
		t.Fatal("the recorded envelope names no urgency")
	}
	if got := shownFor(t, env); got.Urgency != want {
		t.Fatalf("urgency = %q; the recorded envelope says %q", got.Urgency, want)
	}
	env, _ = recordedEnvelope(t, func(fields map[string]any) { delete(fields, "urgency") })
	if got := shownFor(t, env); got.Urgency != "" {
		t.Fatalf("urgency = %q for an envelope that names none", got.Urgency)
	}
}

func TestTheCardCarriesExpectsReplyAsTheEnvelopeSaysIt(t *testing.T) {
	for _, value := range []any{"recorded", "optional", false} {
		env, fields := recordedEnvelope(t, func(fields map[string]any) {
			if value != "recorded" {
				fields["expects_reply"] = value
			}
		})
		want, err := json.Marshal(fields["expects_reply"])
		if err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(shownFor(t, env).ExpectsReply)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Fatalf("expects_reply = %s; the envelope says %s", got, want)
		}
	}
	env, _ := recordedEnvelope(t, func(fields map[string]any) { delete(fields, "expects_reply") })
	if got := shownFor(t, env).ExpectsReply; got != listenerwire.ExpectsReplyUnset {
		t.Fatalf("expects_reply = %q for an envelope that names none", got)
	}
}

func TestTheCardOfAnAgentsMessageCarriesTheReplyWithBlockOfTheRecordedCard(t *testing.T) {
	recorded := recordedReplyWith(t)
	env, fields := recordedEnvelope(t, nil)
	var want []abi.ReplyArg
	for _, arg := range recorded.args {
		value := arg[1]
		switch value {
		case recorded.from:
			value, _ = fields["source_session"].(string)
		case recorded.id:
			value, _ = fields["event_id"].(string)
		}
		want = append(want, abi.ReplyArg{Name: arg[0], Value: value})
	}
	got := shownFor(t, env).ReplyWith
	if got == nil || got.Tool != recorded.tool || !slices.Equal(got.Args, want) || got.Command != "" {
		t.Fatalf("reply_with = %+v; the recorded card has tool %s with %v", got, recorded.tool, want)
	}
	for name, change := range map[string]func(map[string]any){
		"an envelope that expects no reply": func(fields map[string]any) { fields["expects_reply"] = false },
		"a message of the Legion daemon": func(fields map[string]any) {
			fields["source_session"] = contracts.LegionDaemonSessionPrefix + "default"
		},
		"a message of no agent": func(fields map[string]any) { fields["source"] = "github" },
	} {
		env, _ := recordedEnvelope(t, change)
		if got := shownFor(t, env).ReplyWith; got != nil {
			t.Fatalf("%s: reply_with = %+v; want none", name, got)
		}
	}
}

func TestTheCardOfADispatchCommentCarriesItsReplyCommand(t *testing.T) {
	data, err := os.ReadFile(recordedFramesFile)
	if err != nil {
		t.Fatal(err)
	}
	var recorded struct {
		Frames map[string]string `json:"frames"`
	}
	if err := json.Unmarshal(data, &recorded); err != nil {
		t.Fatal(err)
	}
	raw := recorded.Frames["owner route: INFRA's issue event"]
	var env listenerwire.Envelope
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		t.Fatalf("the recorded frame does not read: %v", err)
	}
	var payload struct {
		Type    string `json:"type"`
		Payload struct {
			ID string `json:"id"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(env.Payload), &payload); err != nil || payload.Type != "comment.created" || payload.Payload.ID == "" {
		t.Fatalf("the recorded frame is no comment: %+v, %v", payload, err)
	}
	got := shownFor(t, env).ReplyWith
	if got == nil || got.Tool != "" || !strings.HasPrefix(got.Command, "dispatch comment ") || !strings.Contains(got.Command, " "+payload.Payload.ID+" ") {
		t.Fatalf("reply_with = %+v; want the dispatch comment command that answers comment %s", got, payload.Payload.ID)
	}
}
