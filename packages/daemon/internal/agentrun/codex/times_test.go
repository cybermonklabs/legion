package codex_test

import (
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
)

func TestTimesOfAConversation(t *testing.T) {
	t.Parallel()
	program, settings := prepare(t)
	if times, err := program.Times(conversation); len(times) != 0 || err != nil {
		t.Fatalf("a conversation without a file has the times %v (%v)", times, err)
	}
	const (
		message = `{"timestamp":"2026-12-31T09:17:40.000Z","ordinal":110,"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"msg_7","content":[{"type":"Text","text":"OK"}]},"started_at_ms":1798708658000,"completed_at_ms":1798708660000}}`
		command = `{"timestamp":"2026-12-31T09:18:40.000Z","ordinal":112,"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"exec-1","command":["true"]},"started_at_ms":1798708662000,"completed_at_ms":1798708720000}}`
	)
	keep(t, settings, first, question, shown, requested)
	keep(t, settings, second, shownPicture, message, command)
	got, err := program.Times(conversation)
	if err != nil {
		t.Fatal(err)
	}
	for id, span := range got {
		got[id] = agentrun.Span{First: span.First.UTC(), Last: span.Last.UTC()}
	}
	span := func(first, last int64) agentrun.Span {
		return agentrun.Span{First: time.UnixMilli(first).UTC(), Last: time.UnixMilli(last).UTC()}
	}
	if want := (agentrun.Times{
		"item_1": span(1798609014205, 1798609014205), "item_2": span(1798708652335, 1798708652336),
		"msg_7": span(1798708658000, 1798708660000), "exec-1": span(1798708662000, 1798708720000),
	}); !maps.Equal(got, want) {
		t.Fatalf("the conversation has the times\n%v\nwant\n%v", got, want)
	}
}
