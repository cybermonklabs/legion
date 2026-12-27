package codexacp

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func uptakeFixture(t *testing.T) (*Uptake, string, string) {
	t.Helper()
	dir := t.TempDir()
	transcript, commands := filepath.Join(dir, "rollout.jsonl"), filepath.Join(dir, "commands")
	writeFixture(t, transcript, "")
	given, err := OpenUptake(transcript, commands)
	if err != nil {
		t.Fatal(err)
	}
	return given, transcript, commands
}

func appendTo(t *testing.T, path, text string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(text); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func recorded(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func wantGiven(t *testing.T, given *Uptake, want ...string) {
	t.Helper()
	got, err := given.Read()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Ends, want) {
		t.Fatalf("the model was given %q, want %q", got.Ends, want)
	}
}

func TestUptakeReadsWhatThePinnedCodexRecorded(t *testing.T) {
	t.Parallel()
	given, transcript, _ := uptakeFixture(t)
	appendTo(t, transcript, recorded(t, "rollout-0.171.0-child-given.jsonl"))
	wantGiven(t, given, "/root/child_a", "/root/child_b")
	wantGiven(t, given)

	given, transcript, _ = uptakeFixture(t)
	appendTo(t, transcript, recorded(t, "rollout-0.171.0-child-not-given.jsonl"))
	wantGiven(t, given)
}

func TestUptakeHoldsAnAnswerUntilTheModelHasSampledIt(t *testing.T) {
	t.Parallel()
	const answer = `{"type":"response_item","payload":{"type":"agent_message","author":"/root/late","recipient":"/root","content":[{"type":"input_text","text":"Message Type: FINAL_ANSWER\nPayload:\ndone"}]}}` + "\n"
	const sampled = `{"type":"token_usage_record","payload":{"response_id":"r1"}}` + "\n"
	given, transcript, _ := uptakeFixture(t)
	appendTo(t, transcript, sampled+answer)
	wantGiven(t, given)
	appendTo(t, transcript, sampled)
	wantGiven(t, given, "/root/late")
}

func TestUptakeReadsOnlyWholeNewLines(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	transcript, commands := filepath.Join(dir, "rollout.jsonl"), filepath.Join(dir, "commands")
	writeFixture(t, transcript, recorded(t, "rollout-0.171.0-child-given.jsonl"))
	writeFixture(t, commands, "exec-before\n")
	given, err := OpenUptake(transcript, commands)
	if err != nil {
		t.Fatal(err)
	}
	wantGiven(t, given)
	appendTo(t, commands, "exec-1\nexec-")
	wantGiven(t, given, "exec-1")
	appendTo(t, commands, "2\n")
	wantGiven(t, given, "exec-2")
}

func TestUptakeWorksBeforeTheFirstCommandEnds(t *testing.T) {
	t.Parallel()
	given, _, commands := uptakeFixture(t)
	wantGiven(t, given)
	appendTo(t, commands, "call_bg_6\n")
	wantGiven(t, given, "call_bg_6")
}

func TestUptakeReportsATranscriptThatItCannotRead(t *testing.T) {
	t.Parallel()
	given, transcript, _ := uptakeFixture(t)
	if err := os.Remove(transcript); err != nil {
		t.Fatal(err)
	}
	if got, err := given.Read(); err == nil {
		t.Fatalf("a missing transcript answered %+v and no error", got)
	}
	if _, err := OpenUptake(transcript, transcript+".commands"); err == nil {
		t.Fatal("a missing transcript was opened")
	}
}

func TestUptakeTellsASteeredMessageThatEnteredFromOneThatCodexDropped(t *testing.T) {
	t.Parallel()
	for name, want := range map[string][]string{
		"rollout-0.171.0-steer-entered.jsonl": {"tool:4", "say:STEERED-WORD"},
		"rollout-0.171.0-steer-lost.jsonl":    {"tool:20"},
	} {
		uptake, transcript, _ := uptakeFixture(t)
		appendTo(t, transcript, recorded(t, name))
		got, err := uptake.Read()
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got.Messages, want) {
			t.Errorf("%s: the messages %q entered the thread, want %q", name, got.Messages, want)
		}
		if again, err := uptake.Read(); err != nil || len(again.Messages) != 0 {
			t.Errorf("%s: a second read answers %q, %v", name, again.Messages, err)
		}
	}
}
