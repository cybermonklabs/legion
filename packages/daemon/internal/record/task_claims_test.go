package record_test

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTaskClaimTracksOnlyLiveReservationsOfItsGeneration(t *testing.T) {
	t.Parallel()
	ctx, st, records := t.Context(), migratedStore(t), record.NewStore()
	first := record.TaskClaim{Operation: "840d71c8-24e5-49ba-bfe0-cb361505930a", Issue: "LEGION-208", Tree: "LEGION-209",
		Session: "claiming-session", Architect: "legion-legion-legion-209-architect", Tasks: []string{"b", "a"},
		BlockIDs: []string{"block-b", "block-a"}, Generation: 2, State: record.TakeInPending}
	other := first
	other.Operation, other.Generation = "aef792e4-f85c-4e37-a741-1c37ddc25902", 1
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutTaskClaim(ctx, tx, first))
		must(t, records.PutTaskClaim(ctx, tx, other))
		assertLive := func(want ...record.TaskClaim) {
			t.Helper()
			got, err := records.LiveTaskClaims(ctx, tx, first.Issue, first.Generation)
			must(t, err)
			if len(got) != len(want) || len(want) != 0 && !reflect.DeepEqual(got, want) {
				t.Fatalf("live task claims = %+v, want %+v", got, want)
			}
		}
		assertLive(first)
		first.State, first.RefusalCode, first.RefusalMessage = record.TakeInRefused, "TAKE_IN_HELD", "block-b is already held"
		must(t, records.SettleTaskClaim(ctx, tx, first))
		assertLive()
		got, err := records.TaskClaim(ctx, tx, first.Operation)
		must(t, err)
		if !reflect.DeepEqual(got, &first) {
			t.Fatalf("the stored refusal = %+v, want %+v", got, first)
		}

		other.State = record.TakeInTaken
		must(t, records.SettleTaskClaim(ctx, tx, other))
		live, err := records.LiveTaskClaims(ctx, tx, other.Issue, other.Generation)
		must(t, err)
		if !reflect.DeepEqual(live, []record.TaskClaim{other}) {
			t.Fatalf("taken claims = %+v, want %+v", live, other)
		}
	})
}

func TestClaimAgentKeysSeparateBlocksAndRolesAndKeepTheOwner(t *testing.T) {
	t.Parallel()
	const operation = "840d71c8-24e5-49ba-bfe0-cb361505930a"
	for _, tc := range []struct {
		block string
		step  record.PlanStep
		want  string
	}{
		{"block-a", record.PlanStep{Role: "tester", Position: 1}, "claim/" + operation + "/tester/block/block-a/1"},
		{"block-b", record.PlanStep{Role: "tester", Position: 1}, "claim/" + operation + "/tester/block/block-b/1"},
		{"block-b", record.PlanStep{Role: "acceptance", Position: 2, AgentKey: "owner"}, "owner"},
		{"block-a", record.PlanStep{Role: "tester", Position: 2, AgentKey: "checks"}, "claim/" + operation + "/tester/key/checks"},
		{"block-b", record.PlanStep{Role: "tester", Position: 3, AgentKey: "checks"}, "claim/" + operation + "/tester/key/checks"},
		{"block-b", record.PlanStep{Role: "reviewer", Position: 3, AgentKey: "checks"}, "claim/" + operation + "/reviewer/key/checks"},
	} {
		if got := record.ClaimAgentKey(operation, tc.block, tc.step); got != tc.want {
			t.Errorf("key for %+v = %q, want %q", tc.step, got, tc.want)
		}
		if got := record.AuthoredClaimKey(tc.want); got != tc.step.AgentKey {
			t.Errorf("authored key for %q = %q, want %q", tc.want, got, tc.step.AgentKey)
		}
	}
}

func TestAClaimOnACarriedBlockUsesTheNewOperation(t *testing.T) {
	t.Parallel()
	const operation = "840d71c8-a711-49ba-bfe0-cb361505930b"
	step := record.PlanStep{Role: "tester", Position: 1, AgentKey: "claim/840d71c8-24e5-49ba-bfe0-cb361505930a/tester/key/checks"}
	if got, want := record.ClaimAgentKey(operation, "block-a", step), "claim/"+operation+"/tester/key/checks"; got != want {
		t.Errorf("key for the new operation = %q, want %q", got, want)
	}
}
