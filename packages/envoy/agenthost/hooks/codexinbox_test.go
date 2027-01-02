package hooks

import (
	"bytes"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/agenthost/hooks/kit"
)

func inboxItemsOf(t *testing.T, texts ...string) []inboxItem {
	t.Helper()
	items := make([]inboxItem, 0, len(texts))
	for _, text := range texts {
		value, err := kit.DecodeJS([]byte(text))
		if err != nil {
			t.Fatal(err)
		}
		item, err := keptItem(value)
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, item)
	}
	return items
}

func TestInboxContextQuotesEveryMessageWholeInOrder(t *testing.T) {
	got := inboxContext(inboxItemsOf(t, `{"content":"one"}`, `{"content":"two\nlines"}`))
	want := "Messages delivered to this session while it worked (Envoy, through the Envoy plugin):\n\none\n\ntwo\nlines"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestInboxContextNamesTheAttemptOfEachPersonsMessage(t *testing.T) {
	context := inboxContext(inboxItemsOf(t,
		`{"content":"ship it","dispatchMessageId":"m1","dispatchAttempt":1}`,
		`{"content":"ship it","dispatchMessageId":"m1","dispatchAttempt":2}`,
	))
	var labels []string
	for _, line := range strings.Split(context, "\n") {
		if strings.HasPrefix(line, "A person wrote") {
			labels = append(labels, line)
		}
	}
	want := []string{
		"A person wrote to you from Dispatch (message m1, attempt 1):",
		"A person wrote to you from Dispatch (message m1, attempt 2):",
	}
	if strings.Join(labels, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q, want %q", labels, want)
	}
}

type shortWriter struct{ err error }

func (w shortWriter) Write(data []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	return len(data) - 1, nil
}

func TestWriteHookContextSaysAShortWriteWasNotWrittenInFull(t *testing.T) {
	run := &Invocation{Process: &Process{Stdout: shortWriter{}}}
	err := run.writeHookContext("PostToolUse", "hi")
	if err == nil || err.Error() != "The Codex hook context was not written in full" {
		t.Fatalf("got %v", err)
	}
}

func TestWriteHookContextNamesAFailedWriteAsNodeDoes(t *testing.T) {
	run := &Invocation{Process: &Process{Stdout: shortWriter{err: syscall.ENOSPC}}}
	err := run.writeHookContext("UserPromptSubmit", "hi")
	if err == nil || err.Error() != "ENOSPC: no space left on device, write" {
		t.Fatalf("got %v", err)
	}
}

func TestWriteHookContextWritesTheOutputWithNoNewline(t *testing.T) {
	var out bytes.Buffer
	run := &Invocation{Process: &Process{Stdout: &out}}
	if err := run.writeHookContext("PostToolUse", "a <b> & \"c\""); err != nil {
		t.Fatal(err)
	}
	want := `{"hookSpecificOutput":{"additionalContext":"a <b> & \"c\"","hookEventName":"PostToolUse"}}`
	if out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}
