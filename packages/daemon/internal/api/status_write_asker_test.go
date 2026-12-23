package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func askerRowsOf(t *testing.T, h *harness, issue, selected string) []string {
	t.Helper()
	rows, err := h.store.Pool().Query(t.Context(), `select `+selected+` from own_write_askers where issue = $1 order by reading_seq`, issue)
	if err != nil {
		t.Fatalf("read the askers of %s: %v", issue, err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the askers of %s: %v", issue, err)
	}
	return held
}

func standingAsker(t *testing.T, h *harness, asker record.OwnWriteAsker) {
	t.Helper()
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, recorded, err := record.NewStore().RecordOwnWriteAsker(ctx, tx, asker)
		if err == nil && !recorded {
			err = fmt.Errorf("an asker of %s already stands at sequence %d", asker.Issue, asker.ReadingSeq)
		}
		return err
	}); err != nil {
		t.Fatalf("record the asker of another write: %v", err)
	}
}

func TestAnAcceptanceRecordsItsRequestWithNoAsker(t *testing.T) {
	h, _, statuses := newAcceptanceHarness(t, nil, nil)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	var during []string
	var sent string
	statuses.beforeAcceptance = func(write dispatch.AcceptanceWrite, _ int) (dispatch.Issue, bool, error) {
		during, sent = askerRowsOf(t, h, "LEGION-208", `row(reading_seq, status, requester, person, operation)::text`), write.Key
		return dispatch.Issue{}, false, nil
	}
	if answer := h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil); answer.Code != http.StatusOK {
		t.Fatalf("the sign-off = %d %s, want 200", answer.Code, answer.Body)
	}
	if want := []string{fmt.Sprintf(`(7,retro,"","",%s)`, sent)}; !slices.Equal(during, want) {
		t.Fatalf("the rows of LEGION-208 while the acceptance went = %q, want its own under its key, %q", during, want)
	}
	seen := &factRecorder{}
	if _, err := intake.ApplyFact(t.Context(), h.store.Pool(), "dispatch", "acceptance-echo",
		intake.DispatchIssue{Key: "LEGION-208", Seq: 8, Type: "issue.updated", Status: "retro", DaemonActor: true}, seen); err != nil {
		t.Fatalf("apply the acceptance's Dispatch event: %v", err)
	}
	if facts := seen.recorded(); len(facts) != 1 || facts[0].(intake.DispatchIssue).Requester != "" {
		t.Fatalf("the acceptance's Dispatch event reached the handlers as %+v, want one event with no asker", facts)
	}
	if left := askerRowsOf(t, h, "LEGION-208", `row(reading_seq)::text`); len(left) != 0 {
		t.Fatalf("the rows of LEGION-208 after its event = %q, want none", left)
	}

	h, _, statuses = newAcceptanceHarness(t, nil, nil)
	architect = newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	statuses.foreignOpen = map[string][]dispatch.ForeignChild{"LEGION-208": {{Key: "OTHR-5", Project: "OTHR", Status: "triage"}}}
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil),
		http.StatusConflict, "SIGNOFF_CHILD_OPEN")
	if left := askerRowsOf(t, h, "LEGION-208", `row(reading_seq)::text`); len(left) != 0 {
		t.Fatalf("the rows of LEGION-208 after Dispatch refused the acceptance = %q, want none", left)
	}
}
