package proxy

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/hold"
)

func TestCarryHoldLogsAnUncheckableSourceAndLeavesTheCallOpen(t *testing.T) {
	const person = "ada@example.com"
	unavailable := errors.New("hold source unavailable")
	for _, row := range []struct {
		name    string
		verdict hold.Verdict
	}{
		{"a served person", hold.Verdict{Kind: hold.Served}},
		{"the source is uncheckable", hold.Verdict{Kind: hold.Uncheckable, Err: unavailable}},
	} {
		t.Run(row.name, func(t *testing.T) {
			gate := hold.New(func(context.Context, string) hold.Verdict { return row.verdict })
			logs := newLogCapture()
			s := &Server{hold: gate, log: slog.New(logs)}
			if cut := s.carryHold(t.Context(), person); cut != nil {
				t.Fatalf("carryHold(%s) = %+v; want the call left open", person, cut)
			}
			lines := append(logs.lines(holdUnreadable), logs.lines(holdCallerEnded)...)
			if row.verdict.Kind == hold.Uncheckable {
				wantOneLine(t, lines, holdUnreadable, slog.LevelError, unavailable, "person", person)
			} else if len(lines) != 0 {
				t.Fatalf("carryHold(%s) wrote %v; want no hold error for a served person", person, lines)
			}
		})
	}
}
