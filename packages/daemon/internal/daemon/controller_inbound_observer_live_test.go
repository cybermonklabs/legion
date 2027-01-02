//go:build e2e

package daemon

import "testing"

func TestControllerInboundTranscriptSeparatesReceiptsAndTurns(t *testing.T) {
	t.Parallel()
	const transcript = `{"type":"title","v":1,"title":"Controller","updatedAt":"2026-11-20T00:00:00.000Z","pad":"   "}
{"type":"session","id":"controller"}
{"type":"custom_message","id":"a","parentId":null,"customType":"envoy-message","content":[{"type":"text","text":"first line\nsecond line"}],"details":{"event_id":"dispatch-42","dedupe_key":"one","handOver":"idle"}}
{"type":"message","id":"b","parentId":"a","message":{"role":"assistant","provider":"rig-provider","model":"rig-model","stopReason":"stop","content":[{"type":"text","text":"Answered"}]}}
{"type":"custom_message","id":"c","parentId":"b","customType":"envoy-message","content":"waiting"}
{"type":"message","id":"d","parentId":"b","message":{"role":"user","content":"typed input in a different branch"}}
{"type":"message","id":"e","parentId":"d","message":{"role":"assistant","provider":"rig-provider","model":"rig-model","stopReason":"stop","content":[]}}
{"type":"custom_message","id":"f","parentId":"e","customType":"envoy-message","content":"internal wake","display":false}
{"type":"custom_message","id":"g","parentId":"f","customType":"envoy-message","content":"card with no successful model request"}
{"type":"message","id":"h","parentId":"g","message":{"role":"assistant","provider":"rig-provider","model":"rig-model","stopReason":"error"}}
{"type":"message"`
	inputs, err := readControllerInboundTranscript([]byte(transcript), "controller", "rig-provider/rig-model")
	if err != nil {
		t.Fatal(err)
	}
	if len(inputs) != 4 {
		t.Fatalf("read %d inputs, want 4: %+v", len(inputs), inputs)
	}
	if got := inputs[0]; got.Text != "first line\nsecond line" || got.EventID != "dispatch-42" || got.DedupeKey != "one" || !got.Card || got.Turns != 1 {
		t.Fatalf("answered card = %+v", got)
	}
	if got := inputs[1]; got.Text != "waiting" || !got.Card || got.Turns != 0 {
		t.Fatalf("a model answer on another branch was attributed to the quiet card: %+v", got)
	}
	if got := inputs[2]; got.Text != "typed input in a different branch" || got.Card || got.Turns != 1 {
		t.Fatalf("typed input = %+v", got)
	}
	if got := inputs[3]; got.Text != "card with no successful model request" || !got.Card || got.Turns != 0 {
		t.Fatalf("a failed model request counted as a successful turn: %+v", got)
	}
	if _, err := readControllerInboundTranscript([]byte(transcript), "architect", "rig-provider/rig-model"); err == nil {
		t.Fatal("a different session's transcript satisfied the read")
	}
	if _, err := readControllerInboundTranscript(nil, "controller", "rig-provider/rig-model"); err == nil {
		t.Fatal("an unreadable transcript satisfied the read")
	}
	if _, err := readControllerInboundTranscript([]byte(`{"type":"title","v":1,"title":"Controller"}`), "controller", "rig-provider/rig-model"); err == nil {
		t.Fatal("title metadata alone satisfied the session identity check")
	}
}

func TestControllerInboundTranscriptDoesNotCountTwoInputsAsTwoTurns(t *testing.T) {
	t.Parallel()
	const transcript = `{"type":"session","id":"controller"}
{"type":"custom_message","id":"a","customType":"envoy-message","content":"queued first"}
{"type":"custom_message","id":"b","parentId":"a","customType":"envoy-message","content":"started the request"}
{"type":"message","id":"c","parentId":"b","message":{"role":"assistant","provider":"rig-provider","model":"rig-model","stopReason":"stop"}}`
	inputs, err := readControllerInboundTranscript([]byte(transcript), "controller", "rig-provider/rig-model")
	if err != nil {
		t.Fatal(err)
	}
	if len(inputs) != 2 || inputs[0].Turns != 0 || inputs[1].Turns != 1 {
		t.Fatalf("one request must not count as two turns: %+v", inputs)
	}
}

func TestControllerInboundTranscriptCountsRepeatedTurnsFromOneInput(t *testing.T) {
	t.Parallel()
	const transcript = `{"type":"session","id":"controller"}
{"type":"custom_message","id":"a","customType":"envoy-message","content":"one input"}
{"type":"message","id":"b","parentId":"a","message":{"role":"assistant","provider":"rig-provider","model":"rig-model","stopReason":"stop"}}
{"type":"message","id":"c","parentId":"a","message":{"role":"assistant","provider":"rig-provider","model":"rig-model","stopReason":"stop"}}`
	inputs, err := readControllerInboundTranscript([]byte(transcript), "controller", "rig-provider/rig-model")
	if err != nil {
		t.Fatal(err)
	}
	if len(inputs) != 1 || inputs[0].Turns != 2 {
		t.Fatalf("two turns from one input must count twice: %+v", inputs)
	}
}

func TestControllerInboundFeedTextReadsTheQuotedCardField(t *testing.T) {
	t.Parallel()
	card := "envoy:\n  dispatch:\n    type: controller.feed\n    payload:\n      write:\n        text: not the feed\n      text: \"Created BRK-3: \\\"Write the guide\\\"\\nAdded one priority\"\n"
	want := "Created BRK-3: \"Write the guide\"\nAdded one priority"
	if got := controllerInboundFeedText(card); got != want {
		t.Fatalf("read feed text %q, want %q", got, want)
	}
}
