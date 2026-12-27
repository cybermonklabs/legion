package codexacp

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func givenFixture(t *testing.T) (*GivenEnds, string, string) {
	t.Helper()
	dir := t.TempDir()
	transcript, commands := filepath.Join(dir, "rollout.jsonl"), filepath.Join(dir, "commands")
	writeFixture(t, transcript, "")
	given, err := OpenGivenEnds(transcript, commands)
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

func wantGiven(t *testing.T, given *GivenEnds, want ...string) {
	t.Helper()
	got, err := given.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) || len(want) != 0 && !reflect.DeepEqual(got, want) {
		t.Fatalf("the model was given %q, want %q", got, want)
	}
}

func TestGivenEndsReadsWhatThePinnedCodexRecorded(t *testing.T) {
	t.Parallel()
	given, transcript, _ := givenFixture(t)
	appendTo(t, transcript, recorded(t, "rollout-0.171.0-child-given.jsonl"))
	wantGiven(t, given, "/root/child_a", "/root/child_b")
	wantGiven(t, given)

	given, transcript, _ = givenFixture(t)
	appendTo(t, transcript, recorded(t, "rollout-0.171.0-child-not-given.jsonl"))
	wantGiven(t, given)
}

func TestGivenEndsHoldsAnAnswerUntilTheModelHasSampledIt(t *testing.T) {
	t.Parallel()
	const answer = `{"type":"response_item","payload":{"type":"agent_message","author":"/root/late","recipient":"/root","content":[{"type":"input_text","text":"Message Type: FINAL_ANSWER\nPayload:\ndone"}]}}` + "\n"
	const sampled = `{"type":"token_usage_record","payload":{"response_id":"r1"}}` + "\n"
	given, transcript, _ := givenFixture(t)
	appendTo(t, transcript, sampled+answer)
	wantGiven(t, given)
	appendTo(t, transcript, sampled)
	wantGiven(t, given, "/root/late")
}

func TestGivenEndsReadsOnlyWholeNewLines(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	transcript, commands := filepath.Join(dir, "rollout.jsonl"), filepath.Join(dir, "commands")
	writeFixture(t, transcript, recorded(t, "rollout-0.171.0-child-given.jsonl"))
	writeFixture(t, commands, "exec-before\n")
	given, err := OpenGivenEnds(transcript, commands)
	if err != nil {
		t.Fatal(err)
	}
	wantGiven(t, given)
	appendTo(t, commands, "exec-1\nexec-")
	wantGiven(t, given, "exec-1")
	appendTo(t, commands, "2\n")
	wantGiven(t, given, "exec-2")
}

func TestGivenEndsWorksBeforeTheFirstCommandEnds(t *testing.T) {
	t.Parallel()
	given, _, commands := givenFixture(t)
	wantGiven(t, given)
	appendTo(t, commands, "call_bg_6\n")
	wantGiven(t, given, "call_bg_6")
}

func TestGivenEndsReportsATranscriptThatItCannotRead(t *testing.T) {
	t.Parallel()
	given, transcript, _ := givenFixture(t)
	if err := os.Remove(transcript); err != nil {
		t.Fatal(err)
	}
	if got, err := given.Read(); err == nil {
		t.Fatalf("a missing transcript answered %q and no error", got)
	}
	if _, err := OpenGivenEnds(transcript, transcript+".commands"); err == nil {
		t.Fatal("a missing transcript was opened")
	}
}
