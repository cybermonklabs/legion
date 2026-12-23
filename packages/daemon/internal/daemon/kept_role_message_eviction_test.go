package daemon

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/logtest"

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

// capPromptUndeliveredLine is the log line a cap prompt's row ends with when no session of its role
// will be handed the prompt (capPrompt).
const capPromptUndeliveredLine = "outbox cap prompt finished undelivered: no live session holds the role"

// The review round cap's prompt to a role whose claim was retired ends at once, inside the hour,
// before anything publishes, with its log line naming the retirement: no session of a retired claim
// holds the role again. It ends so whether the daemon still holds the claim's machine or evicted it
// and reads the stored claim. The listener keeps nothing for the role, so a prompt that were
// published would leave its row waiting.
func TestACapPromptToARetiredRoleEndsAtOnceHeldOrEvicted(t *testing.T) {
	t.Parallel()
	for _, evicted := range []bool{false, true} {
		t.Run(map[bool]string{false: "held", true: "evicted"}[evicted], func(t *testing.T) {
			t.Parallel()
			publisher := &holderPublisher{}
			logs := &logtest.Buffer{}
			runner, sup, pool := runnerIn(t, phase.Reviewing, "in_progress", publisher, slog.New(slog.NewJSONHandler(logs, nil)))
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

			drainAt(t, runner, 0, "the cap prompt's first attempt")
			if attempts, _ := publisher.snapshot(); attempts != 0 {
				t.Fatalf("publish attempts = %d, want none to a role whose claim is retired", attempts)
			}
			if left := rowsOf(t, pool, record.OutboxKindCapPrompt); left != 0 {
				t.Fatalf("cap prompt rows left = %d, want the row ended at once", left)
			}
			var ended []string
			for _, line := range strings.Split(logs.String(), "\n") {
				if strings.Contains(line, capPromptUndeliveredLine) {
					ended = append(ended, line)
				}
			}
			if len(ended) != 1 || !strings.Contains(ended[0], "the tester's claim is retired, so no session of it will hold the role again") {
				t.Fatalf("the row's end lines are %q, want one naming the retired claim", ended)
			}
		})
	}
}
