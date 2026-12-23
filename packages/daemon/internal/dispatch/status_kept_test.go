package dispatch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
)

// A status write that Dispatch answers at the sequence it was fenced on, with another status than
// it asked for, is a *StatusKept: Dispatch kept the issue as it stands and wrote nothing, so the
// write never lands. An answer past that sequence is a write that landed, whatever status it
// names, and an answer that names no status is no kept issue either.
func TestAStatusWriteAnsweredAtItsFenceWithAnotherStatusIsKept(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		answer map[string]any
		kept   bool
	}{
		{"another status at the fence", map[string]any{"key": "LEGION-4", "status": "done", "last_seq": 11}, true},
		{"the asked status past the fence", map[string]any{"key": "LEGION-4", "status": "in_progress", "last_seq": 12}, false},
		{"another status past the fence", map[string]any{"key": "LEGION-4", "status": "done", "last_seq": 12}, false},
		{"no status", map[string]any{}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writeJSON(t, w, c.answer)
			}))
			defer server.Close()
			client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))
			answered, err := client.SetStatusAt(context.Background(), Issue{Key: "LEGION-4", LastSeq: 11}, "in_progress")
			var kept *StatusKept
			if errors.As(err, &kept) != c.kept || Kept(err) != c.kept || Unlanded(err) != c.kept {
				t.Fatalf("SetStatusAt answered %+v, %v; want kept %t, unlanded %t", answered, err, c.kept, c.kept)
			}
			if c.kept && (kept.Asked != "in_progress" || kept.Issue.Status != "done" || answered.Status != "done") {
				t.Errorf("the kept answer = %+v beside %+v, want in_progress asked and done kept", kept, answered)
			}
			if !c.kept && err != nil {
				t.Errorf("SetStatusAt answered %v, want no error", err)
			}
		})
	}
}
