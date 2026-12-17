package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/checkstatetest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// ciFailureTold is the line the workflow writes where it queues the implementer's message of a
// failed CI job (workflow's tellCIFailure).
const ciFailureTold = "workflow: the implementer is told of a failed CI job"

// ciStateAt is the state event at seq of ACME-1's check, from CI at statesHeadOne, at serial: no
// for fail with the CI case failure where failed, else yes with the case success, the head's set
// being k3 and k4 (checkstatetest.Event).
func ciStateAt(t *testing.T, seq, serial int64, check string, failed bool) json.RawMessage {
	t.Helper()
	state := intake.DispatchCheckState{Check: check, State: "yes", Roles: []string{"ci"}, CICase: "success", Checks: []string{"k3", "k4"}, Serial: serial}
	if failed {
		state.State, state.Reason, state.CICase = "no", "fail", "failure"
	}
	return checkstatetest.Event(t, "ACME-1", "acme/widgets", statesHeadOne, seq, state)
}

// The boot's catch-up of check states tells the implementer a failure only once it has applied
// the events it read, and only where the state they leave is a failure the daemon did not hold
// before the catch-up. ACME-1 is in reviewing, its pull request #7 open at statesHeadOne. While
// the daemon is down, Dispatch appends to ACME-1's log a failure of k3 (seq 10), a failure of k4
// (11) and a pass of k3 (12), all at that head. The first boot's catch-up holds all three and
// tells the implementer of k4 alone, in one message and one line: k3's failure was replaced in the
// same catch-up, and a live event of it would have told the implementer of a failure at a head
// where k3 passes. The cursor is then reset to 0, as a way back of the check states' migrations
// leaves it, and the next boot reads the whole log again: it holds every state already, so it
// tells nobody again. Dispatch then appends a second failure of k3 (13), which stays, and the
// boot after that tells the implementer of k3 once.
func TestTheCheckStatesCatchUpTellsOnlyTheFailuresItLeavesStanding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client := &stateLogs{logs: map[string][]json.RawMessage{"ACME-1": {
		ciStateAt(t, 10, 1, "k3", true), ciStateAt(t, 11, 2, "k4", true), ciStateAt(t, 12, 3, "k3", false),
	}}}
	pool, w := checkStatesRig(t, client)
	logged := &testlog.Buffer{}
	w.engine = workflow.New(record.NewStore(), workflow.Config{Project: "ACME", Repositories: testRepositories, Clock: catchUpClock},
		slog.New(slog.NewJSONHandler(logged, nil)))
	w.handlers = []intake.Handler{w.engine}
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := seedCheckStateIssue(ctx, tx, records, acmeIssue("ACME-1", phase.Reviewing, workflow.PhaseStatus(phase.Reviewing))); err != nil {
			return err
		}
		return openAt(ctx, tx, records, "ACME-1", 7, statesHeadOne)
	})
	implementer, err := claim.NewToken("acme", "ACME-1", claim.RoleImplementer)
	if err != nil {
		t.Fatalf("the implementer's token: %v", err)
	}
	told := func(when string, checks ...string) {
		t.Helper()
		var roles []string
		for range checks {
			roles = append(roles, string(implementer))
		}
		if got := textRows(t, pool, `select payload->>'role' from outbox where kind = 'role_message' and issue = 'ACME-1' order by id`); !slices.Equal(got, roles) {
			t.Fatalf("the role messages of ACME-1 %s are to %v, want %v: one to the implementer for each failure of %v", when, got, roles, checks)
		}
		var named []string
		for line := range strings.SplitSeq(strings.TrimSpace(logged.String()), "\n") {
			var entry map[string]any
			if err := json.Unmarshal([]byte(line), &entry); err != nil {
				t.Fatalf("decode the log line %q: %v", line, err)
			}
			if entry["msg"] != ciFailureTold {
				continue
			}
			if entry["issue"] != "ACME-1" || entry["head"] != statesHeadOne || entry["ci_case"] != "failure" {
				t.Fatalf("the line %q %s is %v, want one of ACME-1 at %s with the case failure", ciFailureTold, when, entry, statesHeadOne)
			}
			check, _ := entry["check"].(string)
			named = append(named, check)
		}
		if !slices.Equal(named, checks) {
			t.Fatalf("the lines %q %s name %v, want %v", ciFailureTold, when, named, checks)
		}
	}

	if err := w.catchUpCheckStates(ctx); err != nil {
		t.Fatalf("the first boot's catch-up: %v", err)
	}
	if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k3=yes", "k4=no"}; !slices.Equal(got, want) {
		t.Fatalf("the states after the first boot = %v, want %v", got, want)
	}
	told("after the first boot", "k4")

	if _, err := pool.Exec(ctx, `update issues set check_states_seq = 0 where key = 'ACME-1'`); err != nil {
		t.Fatalf("reset the cursor: %v", err)
	}
	w.checkStatesRead, w.bootID = nil, "boot-2"
	if err := w.catchUpCheckStates(ctx); err != nil {
		t.Fatalf("the second boot's catch-up: %v", err)
	}
	told("after the boot that read the whole log again", "k4")

	client.logs["ACME-1"] = append(client.logs["ACME-1"], ciStateAt(t, 13, 4, "k3", true))
	w.checkStatesRead, w.bootID = nil, "boot-3"
	if err := w.catchUpCheckStates(ctx); err != nil {
		t.Fatalf("the third boot's catch-up: %v", err)
	}
	if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k3=no", "k4=no"}; !slices.Equal(got, want) {
		t.Fatalf("the states after the third boot = %v, want %v", got, want)
	}
	told("after k3 failed again and stayed", "k4", "k3")
	if got := statesCursor(t, pool, "ACME-1"); got != 13 {
		t.Fatalf("the cursor after the third boot = %d, want 13", got)
	}
}
