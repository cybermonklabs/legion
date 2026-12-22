package daemon

import (
	"log/slog"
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

// overClaim puts sup on a claims store over pool and stores token's claim of LEGION-208 at
// generation 1, queued once LEGION-208 is done, so the store marks it over (putOverClaim). It then
// has sup build the claim's machine from its row, as a lookup does, and requires that sup keeps
// that machine where keep holds (keepOverMachines) and holds none of it otherwise: an over claim
// whose machine the supervisor holds, or one whose machine it evicted.
func overClaim(t *testing.T, sup *supervisor, pool *store.Pool, token claim.Token, role claim.Role, keep bool) {
	t.Helper()
	st := openClaimsStore(t, pool)
	onTheClaimsStore(sup, st, keep)
	putOverClaim(t, st, pool, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: role, Generation: 1, ServingGeneration: 1})
	loadOverMachine(t, sup, token)
	requireOverMachines(t, sup, keep)
}

// capPromptUndeliveredLine is the log line a cap prompt's row ends with when no session of its role
// will be handed the prompt (capPrompt).
const capPromptUndeliveredLine = "outbox cap prompt finished undelivered: no live session holds the role"

// The review round cap's prompt to a role whose claim is over (queued on an issue that left the
// workflow for good, the store's mark claims.over) ends at once, inside the hour, before anything
// publishes, with its log line saying the claim is over: no session of an over claim holds the role
// again. It ends so whether the daemon holds the claim's machine or evicted it and reads the stored
// claim (keptRoleMessageEnded). The listener keeps nothing for the role, so a prompt that were
// published would leave its row waiting, as the prompt to a queued claim of an issue still in the
// workflow does: that claim holds its role, and its next start brings a session of it back. Each
// row is the others' control: a rule that ended no queued claim's prompt fails the over rows, and
// one that ended every queued claim's prompt fails the queued row.
func TestACapPromptToAnOverClaimEndsAtOnceHeldOrEvicted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// claim makes the tester's claim on the runner's issue.
		claim func(t *testing.T, runner *outbox, sup *supervisor, pool *store.Pool, token claim.Token)
		// over is whether the row ends at once for an over claim, rather than waits.
		over bool
	}{
		{name: "held", over: true, claim: func(t *testing.T, _ *outbox, sup *supervisor, pool *store.Pool, token claim.Token) {
			overClaim(t, sup, pool, token, claim.RoleTester, true)
		}},
		{name: "evicted", over: true, claim: func(t *testing.T, _ *outbox, sup *supervisor, pool *store.Pool, token claim.Token) {
			overClaim(t, sup, pool, token, claim.RoleTester, false)
		}},
		{name: "queued, its issue in the workflow", claim: func(t *testing.T, runner *outbox, _ *supervisor, _ *store.Pool, _ claim.Token) {
			recordedQueuedClaim(t, runner, claim.RoleTester)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			publisher := &holderPublisher{}
			logs := &syncBuffer{}
			runner, sup, pool := runnerIn(t, phase.Reviewing, "in_progress", publisher, slog.New(slog.NewJSONHandler(logs, nil)))
			holdSlot(t, pool, "LEGION-208")
			token := mustClaimToken(t, "LEGION-208", claim.RoleTester)
			publisher.setAbsent(notify.RoleTopicPrefix + string(token))
			tc.claim(t, runner, sup, pool, token)
			row := mustOutboxRow(t, "LEGION-208", record.CapPrompt{Role: claim.RoleTester, Claim: token, Body: "The review round cap is reached."}, time.Now())
			row.CreatedAt = time.Now().Add(-time.Minute)
			enqueueOutbox(t, pool, runner.records, row)

			drainAt(t, runner, 0, "the cap prompt's first attempt")
			attempts, _ := publisher.snapshot()
			left := rowsOf(t, pool, record.OutboxKindCapPrompt)
			var ended []string
			for _, line := range strings.Split(logs.String(), "\n") {
				if strings.Contains(line, capPromptUndeliveredLine) {
					ended = append(ended, line)
				}
			}
			if !tc.over {
				if attempts != 1 || left != 1 || len(ended) != 0 {
					t.Fatalf("publish attempts = %d, rows left = %d, end lines %q; want one publish and the row waiting for a session to hold the role",
						attempts, left, ended)
				}
				return
			}
			if attempts != 0 {
				t.Fatalf("publish attempts = %d, want none to a role whose claim is over", attempts)
			}
			if left != 0 {
				t.Fatalf("cap prompt rows left = %d, want the row ended at once", left)
			}
			if len(ended) != 1 || !strings.Contains(ended[0], "the tester's claim is over, so no session of it will hold the role again") {
				t.Fatalf("the row's end lines are %q, want one naming the over claim", ended)
			}
		})
	}
}
