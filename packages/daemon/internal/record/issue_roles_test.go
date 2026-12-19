package record_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

// A role of the deployment that stands at two steps of a task has a row for each under the key by
// step, and IssueRoles names it once, so each walk of the roles (a close, a tree's leave from the
// workflow and the tree's close) reaches its claim once.
func TestIssueRolesNameARoleAtTwoStepsOnce(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-296")
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issue, issue.Phase)
		for _, place := range []int{2, 4} {
			must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: issue.Key, Role: "checker", Claim: "legion-legion-legion-296-checker",
				StepTask: "a", StepPlace: place}))
		}
		rows, err := records.Phases(ctx, tx, issue.Key)
		must(t, err)
		roles := IssueRoles(rows)
		if want := append(append([]claim.Role{}, claim.Roles...), "checker"); !reflect.DeepEqual(roles, want) {
			t.Fatalf("IssueRoles = %v, want %v: the checker named once for its two rows", roles, want)
		}
	})
}
