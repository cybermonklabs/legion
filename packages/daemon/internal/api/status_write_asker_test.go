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

func askerRowsWhole(t *testing.T, h *harness, issue string) []string {
	t.Helper()
	rows, err := h.store.Pool().Query(t.Context(), `select row(reading_seq, status, requester, person, operation)::text from own_write_askers where issue = $1 order by reading_seq`, issue)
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
	const issue = "LEGION-208"
	h, _, statuses := newAcceptanceHarness(t, nil, nil)
	architect := newLiveClaim(t, h, issue, claim.RoleArchitect)
	var during []string
	var sent string
	statuses.beforeAcceptance = func(write dispatch.AcceptanceWrite, _ int) (dispatch.Issue, bool, error) {
		during, sent = askerRowsWhole(t, h, issue), write.Key
		return dispatch.Issue{}, false, nil
	}
	if answer := h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": issue}, nil); answer.Code != http.StatusOK {
		t.Fatalf("the sign-off = %d %s, want 200", answer.Code, answer.Body)
	}
	if want := []string{fmt.Sprintf(`(7,retro,"","",%s)`, sent)}; !slices.Equal(during, want) {
		t.Fatalf("the rows of %s while the acceptance went = %q, want its own under its key, %q", issue, during, want)
	}
	seen := &factRecorder{}
	event := intake.DispatchIssue{Key: issue, Seq: 8, Type: "issue.updated", Status: "retro", DaemonActor: true}
	if _, err := intake.ApplyFact(t.Context(), h.store.Pool(), "dispatch", "acceptance-echo", event, seen); err != nil {
		t.Fatalf("apply the acceptance event: %v", err)
	}
	if facts := seen.recorded(); len(facts) != 1 || facts[0].(intake.DispatchIssue).Requester != "" {
		t.Fatalf("the acceptance's event reached the handlers as %+v, want it with no asker", facts)
	}
	if left := askerRowsWhole(t, h, issue); len(left) != 0 {
		t.Fatalf("the rows of %s after its event = %q, want none", issue, left)
	}

	h, _, statuses = newAcceptanceHarness(t, nil, nil)
	architect = newLiveClaim(t, h, issue, claim.RoleArchitect)
	statuses.foreignOpen = map[string][]dispatch.ForeignChild{issue: {{Key: "OTHR-5", Project: "OTHR", Status: "triage"}}}
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": issue}, nil),
		http.StatusConflict, "SIGNOFF_CHILD_OPEN")
	if left := askerRowsWhole(t, h, issue); len(left) != 0 {
		t.Fatalf("the rows of %s after Dispatch refused the acceptance = %q, want none", issue, left)
	}
}
