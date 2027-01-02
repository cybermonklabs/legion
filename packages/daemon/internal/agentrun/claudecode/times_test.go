package claudecode_test

import (
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
)

func TestTimesOfAConversation(t *testing.T) {
	t.Parallel()
	claude, settings := prepare(t)
	if times, err := claude.Times(conversation); len(times) != 0 || err != nil {
		t.Fatalf("a conversation without a file has the times %v (%v)", times, err)
	}
	keep(t, settings,
		`{"type":"user","message":{"role":"user","content":"Do it."},"uuid":"u1","timestamp":"2026-12-27T07:12:00.000Z","origin":{"kind":"human"}}`,
		`{"type":"assistant","message":{"id":"msg_1","role":"assistant","content":[{"type":"text","text":"I look."}]},"uuid":"a1","timestamp":"2026-12-27T07:12:01.000Z"}`,
		`{"type":"assistant","message":{"id":"msg_1","role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{}}]},"uuid":"a2","timestamp":"2026-12-27T07:12:02.000Z"}`,
		`{"type":"assistant","message":{"id":"msg_1","role":"assistant","content":[{"type":"tool_use","id":"toolu_2","name":"Bash","input":{}}]},"uuid":"a3","timestamp":"2026-12-27T07:12:03.000Z"}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"done"}]},"uuid":"r1","timestamp":"2026-12-27T07:12:09.000Z"}`,
		`{"type":"attachment","attachment":{"type":"queued_command","prompt":[{"type":"text","text":"Stop it."}],"source_uuid":"u2","origin":{"kind":"human"}},"uuid":"q1","timestamp":"2026-12-27T07:12:10.000Z"}`,
		`{"type":"user","message":{"role":"user","content":"From before."},"uuid":"u3","origin":{"kind":"human"}}`,
	)
	got, err := claude.Times(conversation)
	if err != nil {
		t.Fatal(err)
	}
	span := func(first, last int) agentrun.Span {
		second := func(second int) time.Time { return time.Date(2026, 12, 27, 7, 12, second, 0, time.UTC) }
		return agentrun.Span{First: second(first), Last: second(last)}
	}
	if want := (agentrun.Times{
		"u1": span(0, 0), "msg_1": span(1, 3), "a1": span(1, 1), "a2": span(2, 2), "a3": span(3, 3),
		"toolu_1": span(2, 9), "toolu_2": span(3, 3), "r1": span(9, 9), "u2": span(10, 10), "q1": span(10, 10),
	}); !maps.Equal(got, want) {
		t.Fatalf("the conversation has the times\n%v\nwant\n%v", got, want)
	}
}
