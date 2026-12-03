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

// Defect C (dispatch://INFRA-4730/comment/b3757738-1eff-4cd1-b134-89bd4c37f642): after the
// documented ways back to an earlier main release past main's outbox_kind_check migrations and a
// roll forward, boot (record.RetainLingers) must succeed and outbox_kind_check must equal fresh
// head's (admitting retention_end).
func TestTheWayBackPastMainsKindCheckMigrationsAndTheRollForward(t *testing.T) {
	t.Parallel()
	const stepOwnerTold, controllerPub, fleetAlerts = 20261128211638, 20261201022639, 20261201074923
	ctx := context.Background()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	kindCheck := func(st *Store) string {
		var def string
		if err := st.Pool().QueryRow(ctx, `select pg_get_constraintdef(oid) from pg_constraint where conrelid='outbox'::regclass and conname='outbox_kind_check'`).Scan(&def); err != nil {
			t.Fatal(err)
		}
		return def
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
	freshCheck, freshKinds := kindCheck(fresh), admittedOutboxKinds(t, fresh)
	bLacks := []int{holdsGateVersion, issueFactsVersion, claimsIssueVersion, kindsAfterTheStateEventsVersion, declineWorkKeyVersion}
	bStep := wayBackOf(t, issueFactsVersion, conversionRelease)
	doneA, doneB := doneByChecksWayBack(t)
	type wbStep struct {
		v          int
		perProject bool
		sql        string
	}
	wb := func(v int) wbStep { return wbStep{v, false, wayBackOf(t, v, fmt.Sprint(v))} }
	steps := []wbStep{
		wb(branchRefusalsVersion), wb(pullRequestsByTaskVersion), wb(migrations.TaskCopies), wb(mergedNewWorkVersion),
		{doneByChecksVersion, true, doneA}, {doneByChecksVersion, false, doneB}, wb(designNewsAgentsVersion),
		{controllerPub, false, "delete from outbox where kind='project_controller_publish';"},
		wb(observedStepRoleVersion), {deploymentRolesVersion, false, headerWayBack(t, deploymentRolesVersion)},
		wb(claimStartWorkVersion), wb(stackedCheckWaitsVersion), wb(podReplacementHoldVersion),
		wb(dropMergeHoldsVersion), wb(stepOwnerTold), wb(planStepAgentVersion),
	}
	// Each main's migration SQL matches the embedded set up to newest minus lacks: the branch's own
	// versions, and each main version a later merge of main brought in under a number at or below
	// that main's newest (20261201070351_design_news_agents came to main after e95fb04f and 4e9b03a4).
	// The ways back run newest first and undo each version a main lacks, main's
	// 20261202160500_branch_refusals among them for every arm.
	// 3a202333 is first parent of 71ad531c (added 20261129041016_drop_merge_holds.up.sql).
	for _, m := range []struct {
		name          string
		newest, count int
		lacks         []int
	}{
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
			mainKinds := admittedOutboxKinds(t, st)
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
			if kindCheck(st) != freshCheck {
				t.Errorf("outbox_kind_check (%s) != fresh head's", m.name)
			}
			if err := queue(st, "retention_end", "LEGION-400"); err != nil {
				t.Errorf("queue retention_end (%s): SQLSTATE %q: %v", m.name, sqlState(err), err)
			}
			if err := queue(st, "merge_holds_changed", "LEGION-400"); sqlState(err) != "23514" {
				t.Errorf("queue merge_holds_changed (%s) = %v, want 23514", m.name, err)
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
