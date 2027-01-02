package goingkit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAnIssueWriteThatRunsAgainKeepsOnlyWhatItsLastRunDidBesideItsFields(t *testing.T) {
	t.Parallel()
	var kept []GoingKept
	mutation := &GoingRouteMutation{Item: "KEEP-1", Fields: []string{"status"}, Keep: func(_ context.Context, _ pgx.Tx, got GoingKept) error {
		kept = append(kept, got)
		return nil
	}}
	before, after := model.Issue{Key: "KEEP-1", Status: "todo"}, model.Issue{Key: "KEEP-1", Status: "done", LastSeq: 2}
	run := func(beside func()) {
		t.Helper()
		if err := mutation.PrepareIssueWrite(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		beside()
		if err := mutation.KeepIssue(t.Context(), nil, "field", before, after, 200); err != nil {
			t.Fatal(err)
		}
	}
	run(func() {
		mutation.Withdrew("KEEP-1", []string{"ask-1"})
		mutation.Stopped("KEEP-1", []string{"KEEP-2", "KEEP-3"})
	})
	if len(kept) != 1 || kept[0].Effect == nil || kept[0].Effect.Beside == nil ||
		len(kept[0].Effect.Beside.Withdrawn) != 1 || len(kept[0].Effect.Beside.Stopped) != 2 {
		t.Fatalf("the first run kept %+v, want its withdrawn question and its two stops beside the status, or the repeat below proves nothing", kept)
	}
	run(func() {})
	if beside := kept[1].Effect.Beside; beside != nil {
		t.Errorf("the run that met another write and ran again kept %+v beside the status, want nothing: that run withdrew and stopped nothing", *beside)
	}
}
