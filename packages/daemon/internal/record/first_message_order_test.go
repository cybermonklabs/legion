package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// TestAPhaseStartWaitsForTheEarlierFirstMessageOfItsClaim holds the order rule a first-message
// start sets (SuperviseRequest.FirstMessage, outboxInOrder): a start of the same claim and
// generation that carries work waits while the marked row stands, a start of another role does
// not, and a role message's wake start of the same shape that is not marked holds nothing.
func TestAPhaseStartWaitsForTheEarlierFirstMessageOfItsClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	now := time.Now().UTC()
	const issue = "LEGION-208"
	token, err := claim.NewToken("legion", issue, claim.RoleTester)
	must(t, err)
	var first, phaseStart, other int64
	inTx(t, st, func(tx pgx.Tx) {
		put := func(payload SuperviseRequest) int64 {
			t.Helper()
			row, err := NewOutboxRow(issue, payload, now)
			must(t, err)
			id, err := records.EnqueueID(ctx, tx, row)
			must(t, err)
			return id
		}
		first = put(SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleTester, Claim: token,
			Generation: 1, WakeKind: pods.WakeRoleMessage, WakeDetail: string(token), FirstMessage: true})
		phaseStart = put(SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleTester,
			Generation: 1, Phase: phase.Testing, Entry: 1, Task: "Run the tests."})
		other = put(SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleReviewer,
			Generation: 1, Phase: phase.Reviewing, Entry: 1, Task: "Review the change."})
	})
	read := func() map[int64]bool {
		t.Helper()
		var rows []OutboxRow
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			rows, err = records.DueRows(ctx, tx, "LEGION", issue, "", nil, now.Add(time.Minute))
			must(t, err)
		})
		ids := make(map[int64]bool, len(rows))
		for _, row := range rows {
			ids[row.ID] = true
		}
		return ids
	}
	if due := read(); !due[first] || due[phaseStart] || !due[other] {
		t.Fatalf("due rows = %v, want first-message row %d and other role %d, but not phase start %d", due, first, other, phaseStart)
	}
	// A later build or a corrupt write can leave a mark that is not a JSON boolean. It must
	// not make the due query fail before the lane can apply the unreadable-row verdict.
	_, err = st.Pool().Exec(ctx, `update outbox
		set payload = jsonb_set(payload, '{firstMessage}', '"future-mark"') where id = $1`, first)
	must(t, err)
	if due := read(); !due[first] || !due[phaseStart] || !due[other] {
		t.Fatalf("due rows with a malformed mark = %v, want all three rows for the lane to judge", due)
	}
	if _, err := st.Pool().Exec(ctx, `delete from outbox where id = $1`, first); err != nil {
		t.Fatalf("finish the first-message start: %v", err)
	}
	if due := read(); !due[phaseStart] || !due[other] {
		t.Fatalf("due rows after first message = %v, want phase start %d and other role %d", due, phaseStart, other)
	}
	var ordinary, ordinaryPhase int64
	inTx(t, st, func(tx pgx.Tx) {
		row, err := NewOutboxRow(issue, SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleTester, Generation: 1,
			WakeKind: pods.WakeRoleMessage, WakeDetail: string(token)}, now)
		must(t, err)
		ordinary, err = records.EnqueueID(ctx, tx, row)
		must(t, err)
		row, err = NewOutboxRow(issue, SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleTester,
			Generation: 1, Phase: phase.Testing, Entry: 2, Task: "Run the next tests."}, now)
		must(t, err)
		ordinaryPhase, err = records.EnqueueID(ctx, tx, row)
		must(t, err)
	})
	if due := read(); !due[ordinary] || !due[ordinaryPhase] {
		t.Fatalf("due rows = %v, want the unmarked wake start %d and phase start %d", due, ordinary, ordinaryPhase)
	}
}
