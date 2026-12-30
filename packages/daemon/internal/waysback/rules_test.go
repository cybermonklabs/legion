package waysback

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func TestOutboxRulesGiveEachKindOfTheStoreARule(t *testing.T) {
	t.Parallel()
	kinds := map[string]bool{}
	for _, lane := range record.OutboxLanes() {
		for _, kind := range record.LaneKinds(lane) {
			kinds[string(kind)] = true
		}
	}
	if len(kinds) == 0 {
		t.Fatal("UNKNOWN: record holds no outbox lane, so the test compared no kind")
	}
	for kind := range kinds {
		if _, ok := OutboxRules[kind]; !ok {
			t.Errorf("record.OutboxKind %q has no rule in OutboxRules: a run past a target that does not decode it refuses", kind)
		}
	}
	for kind, rule := range OutboxRules {
		if rule.Procedure != "" {
			if _, ok := featureOf(rule.Procedure); !ok {
				t.Errorf("the rule of %s names the procedure %s, which Features does not name", kind, rule.Procedure)
			}
		}
		if !kinds[kind] && rule.Procedure == "" {
			t.Errorf("OutboxRules names %s, which no lane of record holds: a retired kind keeps a rule only through the procedure that takes it back", kind)
		}
	}
	for kind, procedure := range map[string]string{
		"attestation_record": "attestation_record_way_back.sql",
		"stacked_carry_read": "stacked_carry_read_way_back.sql",
	} {
		if got := OutboxRules[kind].Procedure; got != procedure {
			t.Errorf("the rule of %s runs the procedure %q, want %s", kind, got, procedure)
		}
	}
}

func TestTheWayBackOfDropOutboxKindsPutsAgentMessageBackOnlyWhereItsMigrationIsRecorded(t *testing.T) {
	t.Parallel()
	block, err := migrations.WayBack(dropOutboxKinds)
	if err != nil {
		t.Fatal(err)
	}
	statements, refusal := checkBlock(block)
	if refusal != "" {
		t.Fatalf("the way back of %d is refused: %s", dropOutboxKinds, refusal)
	}
	recorded := restoredKinds(statements, func(int) bool { return true })
	if !slices.Contains(recorded, "notice") || !slices.Contains(recorded, "agent_message") {
		t.Fatalf("with 20261203093000 recorded the way back puts back %q, want notice and agent_message", recorded)
	}
	absent := restoredKinds(statements, func(version int) bool { return version != 20261203093000 })
	if !slices.Contains(absent, "notice") || slices.Contains(absent, "agent_message") {
		t.Fatalf("without 20261203093000 the way back puts back %q, want notice and no agent_message", absent)
	}
}
