package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	conflictNoticeVersion                = 20261129140936
	claimReviewLaunchVersion             = 20261130050204
	controllerPublicationRevisionVersion = 20261201022640
	retentionEndVersion                  = 20261203194500
	statusCountOwnersVersion             = 20261203194600
)

// Rolling back the kind removes its queued rows before deleting the referenced kind, and re-arms
// the insert for the next boot. Exercise that both with main's table left in place and when
// main's way back takes the table and foreign key away.
func TestTheRetentionEndWayBackAndRollForward(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		versionBelowOwners int
		keepTaskMigrations bool
	}{
		{"to main with task migrations", claimSessionAgentVersion, true},
		{"to main's session agent", claimSessionAgentVersion, false},
		{"to main's phase step key", phaseStepKeyVersion, false},
		{"past main's outbox kinds table", mergedIntoIssueBaseVersion, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := emptyStore(t)
			migrateThrough(t, st, claimSessionAgentVersion)
			// In byte order, as slices.Sort orders want: the database's own collation can order
			// gate_seed after gated_steps_publish.
			const kinds = `select kind from outbox_kinds order by kind collate "C"`
			mainKinds := rowsAsText(t, st, kinds)
			// The head adds two kinds to that baseline: this release's retention_end, and main's
			// cap_prompt (20261204085751), which #6689 brought to main above every version the
			// baseline holds. The foreign key refuses a row of either before the migrate.
			for _, kind := range []string{"retention_end", "cap_prompt"} {
				if err := queueRowOfKind(st, kind); !refusedForItsKind(err) {
					t.Fatalf("queue %s before the insert: %v, want a foreign-key refusal", kind, err)
				}
			}
			if _, err := st.Migrate(ctx); err != nil {
				t.Fatalf("migrate to the release that adds retention_end: %v", err)
			}
			want := append(slices.Clone(mainKinds), "retention_end", "cap_prompt")
			slices.Sort(want)
			if got := rowsAsText(t, st, kinds); !slices.Equal(got, want) {
				t.Fatalf("admitted kinds after migrate = %v, want %v", got, want)
			}
			for _, kind := range []string{"issue_branch", "retention_end"} {
				if err := queueRowOfKind(st, kind); err != nil {
					t.Fatalf("queue %s: %v", kind, err)
				}
			}
			conn := openWayBackConn(t, st)
			// A rollback runs the ways back newest first: gate run, release of the cyber-policy
			// holds, claim starting time, cap prompt and the two above the task migrations.
			// Each destination predates gate run and the main migrations listed after it, so
			// their ways back run before the task and retention-end ways back.
			if _, err := conn.run(t, wayBackOf(t, gateRunVersion, gateRunRelease), ""); err != nil {
				t.Fatalf("way back of %d: %v", gateRunVersion, err)
			}
			runTheReleaseHoldsWayBack(t, conn)
			if _, err := conn.run(t, wayBackOf(t, claimStartingSinceVersion, claimStartingSinceRelease), ""); err != nil {
				t.Fatalf("way back of %d: %v", claimStartingSinceVersion, err)
			}
			if _, err := conn.run(t, wayBackOf(t, capPromptVersion, capPromptRelease), ""); err != nil {
				t.Fatalf("way back of %d: %v", capPromptVersion, err)
			}
			runTheStackedMergeSnapshotsWayBack(t, conn)
			if _, err := conn.run(t, wayBackOf(t, treeRunVersion, treeRunRelease), ""); err != nil {
				t.Fatalf("way back of %d: %v", treeRunVersion, err)
			}
			if !tc.keepTaskMigrations {
				for _, version := range []int{deliveryBranchVersion, waitedStartsVersion, stepWaitVersion, taskHeldVersion} {
					if _, err := conn.run(t, wayBackOf(t, version, "the task migrations"), ""); err != nil {
						t.Fatalf("way back of %d: %v", version, err)
					}
				}
			}
			back := wayBackOf(t, retentionEndVersion, conversionRelease)
			for run := range 2 {
				if _, err := conn.run(t, back, ""); err != nil {
					t.Fatalf("way back of retention_end, run %d: %v", run+1, err)
				}
			}
			const queued = `select kind from outbox order by id`
			if got := rowsAsText(t, st, queued); !slices.Equal(got, []string{"issue_branch"}) {
				t.Fatalf("queued after rollback = %v, want only issue_branch", got)
			}
			if got := rowsAsText(t, st, kinds); !slices.Equal(got, mainKinds) {
				t.Fatalf("admitted kinds after rollback = %v, want %v", got, mainKinds)
			}
			if tc.versionBelowOwners < claimSessionAgentVersion {
				if _, err := conn.run(t, wayBackOf(t, claimSessionAgentVersion, claimSessionAgentRelease), ""); err != nil {
					t.Fatalf("way back of the session agent: %v", err)
				}
			}
			if tc.versionBelowOwners < phaseStepKeyVersion {
				if _, err := conn.run(t, wayBackOf(t, phaseStepKeyVersion, phaseStepKeyRelease), ""); err != nil {
					t.Fatalf("way back of the phase step key: %v", err)
				}
				runTheOutboxKindsWayBack(t, conn)
				if tableExists(t, st, "outbox_kinds") {
					t.Fatal("the outbox_kinds table survived its way back")
				}
				if err := queueRowOfKind(st, "retention_end"); !refusedBy(err, "23514", "outbox_kind_check") {
					t.Fatalf("queue retention_end under the old check: %v, want a check refusal", err)
				}
			}
			wantVersion := statusCountOwnersVersion
			if tc.keepTaskMigrations {
				wantVersion = deliveryBranchVersion
			}
			if version, err := st.SchemaVersion(ctx); err != nil || version != wantVersion {
				t.Fatalf("schema version after rollback = %d (%v), want %d", version, err, wantVersion)
			}
			var versionBelowOwners int
			if err := st.pool.QueryRow(ctx, `select max(version) from schema_version where version < $1::bigint`, statusCountOwnersVersion).Scan(&versionBelowOwners); err != nil || versionBelowOwners != tc.versionBelowOwners {
				t.Fatalf("highest version below status-count owners after rollback = %d (%v), want %d", versionBelowOwners, err, tc.versionBelowOwners)
			}
			execAll(t, st, `insert into issues (key,tree,project,title,phase,generation,status,rank,last_dispatch_seq,linger_until)
				values ('LEGION-500','LEGION-500','LEGION','retained','done',1,'done','B',1,now()+interval '1 hour')`)
			if _, err := st.Migrate(ctx); err != nil {
				t.Fatalf("roll forward: %v", err)
			}
			if version, err := st.SchemaVersion(ctx); err != nil || version != gateRunVersion {
				t.Fatalf("schema version after roll forward = %d (%v), want %d", version, err, gateRunVersion)
			}
			var inserted bool
			if err := st.pool.QueryRow(ctx, `select exists (select 1 from schema_version where version = $1::bigint)`, retentionEndVersion).Scan(&inserted); err != nil || !inserted {
				t.Fatalf("retention_end migration recorded after roll forward = %t (%v), want true", inserted, err)
			}
			if got := rowsAsText(t, st, kinds); !slices.Equal(got, want) {
				t.Fatalf("admitted kinds after roll forward = %v, want %v", got, want)
			}
			if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				_, err := record.RetainLingers(ctx, tx, record.NewStore(), "LEGION", time.Now())
				return err
			}); err != nil {
				t.Fatalf("convert lingers on boot: %v", err)
			}
			if got := rowsAsText(t, st, queued); !slices.Equal(got, []string{"issue_branch", "retention_end"}) {
				t.Fatalf("queued on roll-forward boot = %v, want the old branch row and the converted retention end", got)
			}
			if err := queueRowOfKind(st, "merge_holds_changed"); !refusedForItsKind(err) {
				t.Fatalf("queue merge_holds_changed after roll forward: %v, want a foreign-key refusal", err)
			}
		})
	}
}
