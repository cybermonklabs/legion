package record

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A role of the deployment that stands at two steps of a task has a row for each under the key by
// step, and the issue's roles name it once: each walk of them (a close, a linger and its end)
// reaches its claim once. Before the dedupe the role was listed once for each of its rows. The
// control is the dedupe removed, where this test reads the checker twice.
func TestIssueRolesNameARoleAtTwoStepsOnce(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-296")
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, issue))
		for _, place := range []int{2, 4} {
			must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: issue.Key, Role: "checker", Claim: "legion-legion-legion-296-checker",
				StepTask: "a", StepPlace: place, Entry: int64(place)}))
		}
		rows, err := records.Phases(ctx, tx, issue.Key)
		must(t, err)
		roles := IssueRoles(rows)
		if want := append(append([]claim.Role{}, claim.Roles...), "checker"); !reflect.DeepEqual(roles, want) {
			t.Fatalf("IssueRoles = %v, want %v: the checker named once for its two rows", roles, want)
		}
	})
}
