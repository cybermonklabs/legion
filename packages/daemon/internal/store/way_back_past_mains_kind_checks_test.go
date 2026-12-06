package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// The tester's red test of INFRA-4730 for question C of
// dispatch://INFRA-4730/comment/b3757738-1eff-4cd1-b134-89bd4c37f642, on the model of main's
// 20261203030347_outbox_kinds (ruling dispatch://INFRA-4730/comment/7297ef85-bd60-4131-9b31-48403124b484):
// after the documented ways back to an earlier release of main, 20261203030347 among them, and a
// roll forward, the boot succeeds (record.RetainLingers over a linger the release before left) and
// the store admits every kind this release writes, retention_end among them, as a fresh head does.
// The ways back run this release's own steps first (the way back of 20261203194500_retention_end,
// then the per-project way back of 20261122154645_issue_facts), then main's own, newest first, for
// each version the main build lacks.
func TestTheWayBackPastMainsKindCheckMigrationsAndTheRollForward(t *testing.T) {
	t.Parallel()
	const stepOwnerTold, controllerPub, fleetAlerts = 20261128211638, 20261201022639, 20261201074923
	ctx := context.Background()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	// kindsOf is the kinds st admits: the rows of outbox_kinds where the table stands, and the
	// list of outbox_kind_check below 20261203030347, sorted.
	kindsOf := func(t *testing.T, st *Store) []string {
		t.Helper()
		var table *string
		if err := st.Pool().QueryRow(ctx, `select to_regclass('public.outbox_kinds')::text`).Scan(&table); err != nil {
			t.Fatal(err)
		}
		var kinds []string
		if table != nil {
			kinds = rowsAsText(t, st, `select kind from public.outbox_kinds order by kind`)
		} else {
			kinds = admittedOutboxKinds(t, st)
		}
		slices.Sort(kinds)
		return kinds
	}
	sqlState := func(err error) string {
		var pg *pgconn.PgError
		if errors.As(err, &pg) {
			return pg.Code
		}
		return ""
	}
	queue := func(st *Store, kind, issue string) error {
		_, err := st.Pool().Exec(ctx, `insert into outbox (kind,issue,payload,attempts,next_at,last_error) values ($1,$2,'{}',0,now(),'')`, kind, issue)
		return err
	}
	fresh := emptyStore(t)
	if _, err := fresh.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	freshKinds := kindsOf(t, fresh)
	if !slices.Contains(freshKinds, "retention_end") {
		t.Fatalf("premise: a fresh head admits %v, want retention_end among them", freshKinds)
	}
	// bLacks is what every main build below lacks: this release's own versions, main's
	// 20261121103000_slots_reading_times, which #6728 brought to main under a number below each
	// build's newest after all five of them, main's 20261201160224_outbox_awaits_pod, which came
	// to main after all five under a number below the newest of three, main's
	// 20261201135504_slot_binding, which #6706 brought to main after all five under a number below
	// the newest of three, and main's 20261201090000_run_retro_beside_merge and
	// 20261204085751_cap_prompt, which #6689 brought to main after all five, the first under a
	// number below the newest of three. All five also predate 20261205154717_claim_starting_since.
	bLacks := []int{holdsGateVersion, issueFactsVersion, claimsIssueVersion, declineWorkKeyVersion, slotsReadingVersion, outboxAwaitsPodVersion, slotBindingVersion,
		retroBesideMergeVersion, capPromptVersion, claimStartingSinceVersion}
	ownSteps := []string{wayBackOf(t, retentionEndVersion, conversionRelease)}
	// The ways back of the migrations above 20261203194500_retention_end, newest first, as a
	// rollback runs them (docs/kubernetes.md): this release's 20261206050310_gate_run, main's
	// 20261205174728_release_cyber_policy_holds, 20261205154717_claim_starting_since,
	// 20261204085751_cap_prompt, 20261204000500_stacked_merge_snapshots and
	// 20261204000400_tree_run, and main's four task migrations. Each main build below lacks all of them.
	newerSteps := []string{wayBackOf(t, gateRunVersion, gateRunRelease), wayBackOf(t, releaseHoldsVersion, releaseHoldsRelease),
		wayBackOf(t, claimStartingSinceVersion, claimStartingSinceRelease),
		wayBackOf(t, capPromptVersion, "the cap prompt migration"),
		wayBackOf(t, stackedMergeSnapshotsVersion, stackedMergeSnapshotsRelease), wayBackOf(t, treeRunVersion, treeRunRelease)}
	for _, version := range []int{deliveryBranchVersion, waitedStartsVersion, stepWaitVersion, taskHeldVersion} {
		newerSteps = append(newerSteps, wayBackOf(t, version, "the task migrations"))
	}
	bStep := wayBackOf(t, issueFactsVersion, conversionRelease)
	doneA, doneB := doneByChecksWayBack(t)
	type wbStep struct {
		v          int
		perProject bool
		sql        string
	}
	wb := func(v int) wbStep { return wbStep{v, false, wayBackOf(t, v, fmt.Sprint(v))} }
	steps := []wbStep{
		wb(claimSessionAgentVersion), wb(phaseStepKeyVersion), wb(migrations.OutboxKinds), wb(mergedIntoIssueBaseVersion),
		wb(branchRefusalsVersion), wb(pullRequestsByTaskVersion), wb(migrations.TaskCopies), wb(mergedNewWorkVersion),
		{doneByChecksVersion, true, doneA}, {doneByChecksVersion, false, doneB}, wb(outboxAwaitsPodVersion),
		{slotBindingVersion, true, wayBackOf(t, slotBindingVersion, "the slot binding migration")},
		{retroBesideMergeVersion, false, wayBackOf(t, retroBesideMergeVersion, retroBesideMergeRelease)},
		wb(designNewsAgentsVersion),
		{controllerPub, false, "delete from outbox where kind='project_controller_publish';"},
		wb(observedStepRoleVersion), {deploymentRolesVersion, false, headerWayBack(t, deploymentRolesVersion)},
		wb(claimStartWorkVersion), wb(stackedCheckWaitsVersion), wb(podReplacementHoldVersion),
		wb(dropMergeHoldsVersion), wb(stepOwnerTold), wb(planStepAgentVersion),
		{slotsReadingVersion, false, wayBackOf(t, slotsReadingVersion, slotsReadingRelease)},
	}
	// Each main's migration set is the embedded set up to its newest less what it lacks: this
	// release's own versions, and each main version a later merge of main brought in under a
	// number at or below that main's newest (20261201070351_design_news_agents came to main after
	// e95fb04f and 4e9b03a4, and 20261121103000_slots_reading_times, 20261201160224_outbox_awaits_pod,
	// 20261201135504_slot_binding, 20261201090000_run_retro_beside_merge,
	// 20261204085751_cap_prompt and 20261205154717_claim_starting_since after all five).
	// Each count is the number of migration files main's tree holds at that
	// commit. e6bc1bf8 is main's commit that added 20261203030347; ab9c434a, its first parent, is the
	// newest main build below 20261203030347; 3a202333 is the first parent of
	// 71ad531c, which added 20261129041016_drop_merge_holds.
	for _, m := range []struct {
		name          string
		newest, count int
		lacks         []int
	}{
		{"main_at_e6bc1bf8", migrations.OutboxKinds, 227, bLacks},
		{"main_at_ab9c434a", mergedIntoIssueBaseVersion, 226, bLacks},
		{"main_at_e95fb04f", mergedNewWorkVersion, 221, append(slices.Clone(bLacks), designNewsAgentsVersion)},
		{"main_at_4e9b03a4", fleetAlerts, 218, append(slices.Clone(bLacks), stackedCheckWaitsVersion, designNewsAgentsVersion)},
		{"main_at_3a202333", conflictNoticeVersion, 207, append(slices.Clone(bLacks), planStepAgentVersion, stepOwnerTold, dropMergeHoldsVersion)},
	} {
		t.Run(m.name, func(t *testing.T) {
			t.Parallel()
			lacks := func(v int) bool { return v > m.newest || slices.Contains(m.lacks, v) }
			var mainSet []migrations.Migration
			for _, mig := range all {
				if !lacks(mig.Version) {
					mainSet = append(mainSet, mig)
				}
			}
			if len(mainSet) != m.count {
				t.Fatalf("%s: %d migrations, want %d", m.name, len(mainSet), m.count)
			}
			st := emptyStore(t)
			if _, err := st.migrate(ctx, mainSet); err != nil {
				t.Fatal(err)
			}
			mainKinds := kindsOf(t, st)
			if _, err := st.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			projects := []string{"LEGION", "OTHER"}
			for _, p := range projects {
				if _, err := st.Pool().Exec(ctx, `insert into issues (key,tree,project,title,phase,generation,status,rank,last_dispatch_seq) values ($1,$1,$2,$1,'implementing',1,'in_progress','B',1)`, p+"-208", p); err != nil {
					t.Fatal(err)
				}
				for _, k := range freshKinds {
					if err := queue(st, k, p+"-208"); err != nil {
						t.Fatal(err)
					}
				}
			}
			conn := openWayBackConn(t, st)
			for _, block := range newerSteps {
				if _, err := conn.run(t, block, ""); err != nil {
					t.Fatalf("the way back of a migration above 20261203194500_retention_end: %v", err)
				}
			}
			for _, block := range ownSteps {
				if _, err := conn.run(t, block, ""); err != nil {
					t.Fatalf("this release's way back of 20261203194500_retention_end: %v", err)
				}
			}
			for _, p := range projects {
				if _, err := conn.run(t, strings.ReplaceAll(bStep, rollingBackProject, p), ""); err != nil {
					t.Fatalf("branch step %s: %v", p, err)
				}
			}
			for _, s := range steps {
				if !lacks(s.v) {
					continue
				}
				targets := []string{""}
				if s.perProject {
					targets = projects
				}
				for _, p := range targets {
					if _, err := conn.run(t, s.sql, p); err != nil {
						t.Fatalf("way back %d (%q): %v", s.v, p, err)
					}
				}
			}
			if n, err := st.migrate(ctx, mainSet); err != nil || n != 0 {
				t.Fatalf("%s Migrate=%d (%v), want 0", m.name, n, err)
			}
			if got := kindsOf(t, st); !slices.Equal(got, mainKinds) {
				t.Errorf("%s: after the ways back the store admits %v, want %v as that main build does", m.name, got, mainKinds)
			}
			for _, k := range mainKinds {
				if err := queue(st, k, "LEGION-208"); err != nil && sqlState(err) != "23505" {
					t.Errorf("%s queue %s: %v", m.name, k, err)
				}
			}
			if _, err := st.Pool().Exec(ctx, `insert into issues (key,tree,project,title,phase,generation,status,rank,last_dispatch_seq,linger_until) values ('LEGION-500','LEGION-500','LEGION','LEGION-500','done',1,'done','B',1,now()+interval '1 hour')`); err != nil {
				t.Fatal(err)
			}
			if _, err := st.Migrate(ctx); err != nil {
				t.Fatalf("roll forward: %v", err)
			}
			if got := kindsOf(t, st); !slices.Equal(got, freshKinds) {
				t.Errorf("%s: after the roll forward the store admits %v, want %v as a fresh head does", m.name, got, freshKinds)
			}
			for _, k := range freshKinds {
				if err := queue(st, k, "LEGION-400"); err != nil && sqlState(err) != "23505" {
					t.Errorf("queue %s (%s) after the roll forward: SQLSTATE %q: %v", k, m.name, sqlState(err), err)
				}
			}
			if err := queue(st, "merge_holds_changed", "LEGION-401"); err == nil || !refusedForItsKind(err) {
				t.Errorf("queue merge_holds_changed (%s) = %v, want refused by %s", m.name, err, outboxKindKey)
			}
			if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				_, err := record.RetainLingers(ctx, tx, record.NewStore(), "LEGION", time.Now())
				return err
			}); err != nil {
				t.Errorf("RetainLingers (%s): SQLSTATE %q: %v", m.name, sqlState(err), err)
			} else if got := rowsAsText(t, st, `select kind||' '||issue from outbox where issue='LEGION-500'`); !slices.Equal(got, []string{"retention_end LEGION-500"}) {
				t.Errorf("LEGION-500 outbox=%q, want [retention_end LEGION-500]", got)
			}
		})
	}
}
