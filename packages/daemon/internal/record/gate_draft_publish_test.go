package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestADraftOrAnUnrelatedApprovalChangeLeavesThePublishedGateOpen(t *testing.T) {
	t.Parallel()
	steps := []DesignStep{DesignStepCriteria, DesignStepSpec}
	version := func(v int) *int { return &v }
	approvedAt := func(step DesignStep, latest int, approved *int) DesignGate {
		return DesignGate{Step: step, ArtifactID: "artifact-" + string(step), LatestVersion: latest, ApprovedVersion: approved, EverOpened: true}
	}
	judged := func(gate DesignGate, current bool) DesignGate {
		gate.Verdict = &GateVerdict{Version: gate.LatestVersion, Current: current}
		return gate
	}
	carried := func(gate DesignGate) DesignGate {
		gate.Carried = true
		return gate
	}
	for i, tc := range []struct {
		name     string
		criteria DesignGate
		spec     DesignGate
		want     bool
	}{
		{name: "a draft of the spec", criteria: approvedAt(DesignStepCriteria, 1, version(1)), spec: approvedAt(DesignStepSpec, 2, version(1)), want: true},
		{name: "a draft of the verification beside a draft of the spec",
			criteria: approvedAt(DesignStepCriteria, 2, version(1)), spec: approvedAt(DesignStepSpec, 2, version(1)), want: true},
		{name: "an approval of the verification's draft beside a draft of the spec",
			criteria: approvedAt(DesignStepCriteria, 2, version(2)), spec: approvedAt(DesignStepSpec, 3, version(1)), want: true},
		{name: "the spec's approval withdrawn", criteria: approvedAt(DesignStepCriteria, 1, version(1)), spec: approvedAt(DesignStepSpec, 1, nil)},
		{name: "a draft of the spec after its approval was withdrawn",
			criteria: approvedAt(DesignStepCriteria, 1, version(1)), spec: approvedAt(DesignStepSpec, 2, nil)},
		{name: "a draft of the spec whose verdict says the approval no longer stands",
			criteria: approvedAt(DesignStepCriteria, 1, version(1)), spec: judged(approvedAt(DesignStepSpec, 2, version(1)), false)},
		{name: "a draft of the spec whose verdict says the approval stands",
			criteria: approvedAt(DesignStepCriteria, 1, version(1)), spec: judged(approvedAt(DesignStepSpec, 2, version(1)), true), want: true},
		{name: "a carried copy of a drafted spec",
			criteria: approvedAt(DesignStepCriteria, 1, version(1)), spec: carried(approvedAt(DesignStepSpec, 2, version(1)))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := migratedStore(t)
			records := NewStore()
			key := "LEGION-" + string(rune('A'+i))
			now := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
			put := func(tx pgx.Tx, gates ...DesignGate) map[DesignStep]DesignGate {
				t.Helper()
				for _, gate := range gates {
					gate.Issue = key
					must(t, records.PutGate(ctx, tx, gate))
				}
				stored, err := records.GatesOf(ctx, tx, key)
				must(t, err)
				return stored
			}
			var approved map[DesignStep]DesignGate
			inTx(t, st, func(tx pgx.Tx) {
				seedAt(t, tx, Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
					Title: key, Tree: key, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: key, HandedOver: true}, phase.Implementing)
				approved = put(tx, approvedAt(DesignStepCriteria, 1, version(1)), approvedAt(DesignStepSpec, 1, version(1)))
				must(t, PublishChangedGates(ctx, records, tx, steps, key, map[DesignStep]DesignGate{}, now))
			})
			if _, published, _ := gatePublication(t, st, key); published.Open == nil || !*published.Open {
				t.Fatalf("premise: the approved gates of %s published open %v, want true", key, published.Open)
			}
			inTx(t, st, func(tx pgx.Tx) {
				put(tx, tc.criteria, tc.spec)
				must(t, PublishChangedGates(ctx, records, tx, steps, key, approved, now.Add(time.Minute)))
			})
			_, published, rows := gatePublication(t, st, key)
			if rows != 1 || published.Open == nil || *published.Open != tc.want {
				t.Fatalf("after %s the publication of %s = %d rows, open %v; want one row, open %t", tc.name, key, rows, published.Open, tc.want)
			}
		})
	}
}
