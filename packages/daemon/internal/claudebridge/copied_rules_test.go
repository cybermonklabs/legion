package claudebridge

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// readContractsFixture decodes the fixture name of packages/contracts/fixtures into fixture, read
// by relative path as the other shared fixtures of this repository are.
func readContractsFixture(t *testing.T, name string, fixture any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", name))
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	if err := json.Unmarshal(raw, fixture); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
}

// comparableWords and pictureSyntax copy comparableLines and its picture syntax from
// packages/contracts/src/dispatch-text-rules.ts by hand, and the contracts test of that rule reads
// the same rows: a change to the rule that this copy does not follow is red on this side.
func TestComparableWordsReadsTheContractsFixture(t *testing.T) {
	var fixture struct {
		Cases []struct {
			Name  string   `json:"name"`
			Text  string   `json:"text"`
			Lines []string `json:"lines"`
		} `json:"cases"`
	}
	readContractsFixture(t, "comparable-lines.json", &fixture)
	if len(fixture.Cases) == 0 {
		t.Fatal("comparable-lines.json holds no case")
	}
	for _, c := range fixture.Cases {
		if got, want := comparableWords(c.Text), strings.Join(c.Lines, "\n"); got != want {
			t.Errorf("%s:\ncomparableWords(%q)\n= %q\nwant %q", c.Name, c.Text, got, want)
		}
	}
}

// midTurnMessage copies claude-envoy's claudeMidTurnMessage (packages/claude-envoy/src/claude-rows.ts)
// by hand, and claude-envoy's test of that reading reads the same rows: a change to the wrapper
// either side reads that the other does not follow is red on the side that did not move.
func TestMidTurnMessageReadsTheContractsFixture(t *testing.T) {
	var fixture struct {
		Cases []struct {
			Name  string  `json:"name"`
			Text  string  `json:"text"`
			Words *string `json:"words"`
		} `json:"cases"`
	}
	readContractsFixture(t, "claude-mid-turn-message.json", &fixture)
	if len(fixture.Cases) == 0 {
		t.Fatal("claude-mid-turn-message.json holds no case")
	}
	for _, c := range fixture.Cases {
		got, ok := midTurnMessage(c.Text)
		switch {
		case c.Words == nil && ok:
			t.Errorf("%s:\nmidTurnMessage(%q)\n= %q, true\nwant no wrapper", c.Name, c.Text, got)
		case c.Words != nil && (!ok || got != *c.Words):
			t.Errorf("%s:\nmidTurnMessage(%q)\n= %q, %t\nwant %q, true", c.Name, c.Text, got, ok, *c.Words)
		}
	}
}

// TestHeldSendRepliesReadTheContractsFixture holds the reply texts and the unreached rule this
// bridge copies from claude-envoy to fixtures/handled-send-replies.json, which claude-envoy's
// tests/handled-send-replies.test.ts reads against the TypeScript.
func TestHeldSendRepliesReadTheContractsFixture(t *testing.T) {
	var fixture struct {
		Replies struct {
			MovedAcceptedSend  string            `json:"moved_accepted_send"`
			NativeWriteUnknown string            `json:"native_write_unknown"`
			GivenUp            map[string]string `json:"given_up"`
		} `json:"replies"`
		Session     string         `json:"session"`
		Message     string         `json:"message"`
		Envelope    string         `json:"envelope"`
		BaseAttempt map[string]any `json:"base_attempt"`
		Cases       []struct {
			Name    string              `json:"name"`
			Attempt map[string]any      `json:"attempt"`
			Replies []heldThreadMessage `json:"replies"`
			Want    *string             `json:"want"`
		} `json:"cases"`
	}
	readContractsFixture(t, "handled-send-replies.json", &fixture)
	if movedAcceptedSendReply != fixture.Replies.MovedAcceptedSend {
		t.Errorf("movedAcceptedSendReply = %q, want %q", movedAcceptedSendReply, fixture.Replies.MovedAcceptedSend)
	}
	if cannotTellReply != fixture.Replies.NativeWriteUnknown {
		t.Errorf("cannotTellReply = %q, want %q", cannotTellReply, fixture.Replies.NativeWriteUnknown)
	}
	if !maps.Equal(givenUpReplies, fixture.Replies.GivenUp) {
		t.Errorf("givenUpReplies = %q, want %q", givenUpReplies, fixture.Replies.GivenUp)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("handled-send-replies.json holds no case")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, c := range fixture.Cases {
		fields := maps.Clone(fixture.BaseAttempt)
		fields["created_at"], fields["accepted_at"] = now, now
		maps.Copy(fields, c.Attempt)
		raw, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		var attempt heldDelivery
		if err := json.Unmarshal(raw, &attempt); err != nil {
			t.Fatalf("%s: decode the attempt: %v", c.Name, err)
		}
		thread := heldThread{Replies: c.Replies}
		thread.ID = fixture.Message
		thread.Author.Kind = "user"
		thread.Deliveries = []heldDelivery{attempt}
		want := c.Want != nil && *c.Want == "turn"
		if got := thread.unreached(fixture.Message, fixture.Session, fixture.Envelope); got != want {
			t.Errorf("%s: unreached = %t, want %t (the fixture's want is %v)", c.Name, got, want, c.Want)
		}
	}
}
