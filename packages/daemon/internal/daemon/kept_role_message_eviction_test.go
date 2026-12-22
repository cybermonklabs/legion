package daemon

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// evictedRetiredClaim puts sup on a claims store over pool, writes token's claim of LEGION-208 as
// retired at generation 1, has sup build its machine from the row as a lookup does, and requires
// that sup then holds no machine of it: a retired claim whose machine the supervisor evicted.
func evictedRetiredClaim(t *testing.T, sup *supervisor, pool *store.Pool, token claim.Token, role claim.Role) {
	t.Helper()
	st := openClaimsStore(t, pool)
	onTheClaimsStore(sup, st, false)
	if err := st.PutClaim(context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: role, Generation: 1, ServingGeneration: 1, State: supervise.StateRetired}); err != nil {
		t.Fatal(err)
	}
	loadRetiredMachine(t, sup, token)
	requireRetiredMachines(t, sup, false)
}

// A cap prompt to a retired claim cannot be published, even if Envoy offers to
// keep it. Both an evicted claim and one still supervised fall back immediately.
func TestACapPromptToARetiredRoleEndsAtOnceHeldOrEvicted(t *testing.T) {
	t.Parallel()
	for _, evicted := range []bool{false, true} {
		t.Run(map[bool]string{false: "held", true: "evicted"}[evicted], func(t *testing.T) {
			t.Parallel()
			publisher := &holderPublisher{}
			runner, sup, pool := runnerIn(t, phase.Reviewing, "in_progress", publisher, quietLogger())
			board := &noticeDispatch{}
			alerts := &pubsubStandin{}
			runner.dispatch, runner.alerts = board, alertRouteTo(t, &bytes.Buffer{}, alerts)
			holdSlot(t, pool, "LEGION-208")
			token := mustClaimToken(t, "LEGION-208", claim.RoleTester)
			publisher.setAbsent(notify.RoleTopicPrefix + string(token))
			if evicted {
				evictedRetiredClaim(t, sup, pool, token, claim.RoleTester)
			} else if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion",
				Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleTester, Generation: 1, ServingGeneration: 1,
				State: supervise.StateRetired}, ""); err != nil {
				t.Fatalf("create the retired tester's claim: %v", err)
			}
			row := mustOutboxRow(t, "LEGION-208", record.CapPrompt{Role: claim.RoleTester, Claim: token, Body: "The review round cap is reached."}, time.Now())
			row.CreatedAt = time.Now().Add(-time.Minute)
			enqueueOutbox(t, pool, runner.records, row)
			id := noticeRowID(t, pool)

			drainAt(t, runner, 0, "the cap prompt's first attempt")
			if attempts, _ := publisher.snapshot(); attempts != 0 {
				t.Fatalf("publish attempts = %d, want none to a role whose claim is retired", attempts)
			}
			if left := rowsOf(t, pool, record.OutboxKindCapPrompt); left != 0 {
				t.Fatalf("cap prompt rows left = %d, want the row ended at once", left)
			}
			posts := board.postsOn(row.Issue)
			if len(posts) != 1 || !strings.Contains(posts[0], record.MessageMarker(id)) ||
				!strings.Contains(posts[0], "The review round cap is reached.") || alertsKeyed(alerts, id) != 1 {
				t.Fatalf("fallback posts %q and %d keyed alerts, want the cap prompt on its issue and one alert", posts, alertsKeyed(alerts, id))
			}
		})
	}
}
