package migrations

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// kindCheckWriters are the migrations whose statements write outbox_kind_check at the base of the
// outbox kinds' slice: the thirty-three from 0020_hold_reason_and_controller_notice, the first, up
// to the task copies' 20261202072600_task_copies, the last, and the outbox kinds' own
// 20261203030347_outbox_kinds, which replaces the check with a foreign key to outbox_kinds. They
// are the only migrations that may write it.
var kindCheckWriters = []string{
	"0020_hold_reason_and_controller_notice.up.sql",
	"0021_merge_queue_publish_kind.up.sql",
	"0030_issue_branch_kind.up.sql",
	"0034_issue_suspend.up.sql",
	"0039_disarm_and_by_hand_note.up.sql",
	"0043_ready_merge.up.sql",
	"0049_accepting_and_production_checks.up.sql",
	"0066_phase_ended_kind.up.sql",
	"20261101222956_issue_idle_release.up.sql",
	"20261105081500_outbox_kinds_of_both_releases.up.sql",
	"20261105231916_production_check_role_and_wake.up.sql",
	"20261106041346_gated_steps_publish.up.sql",
	"20261107095842_outbox_kinds_without_the_merge_lane.up.sql",
	"20261108000545_claim_release.up.sql",
	"20261108152000_outbox_kinds_with_the_claim_release.up.sql",
	"20261110225246_backward_moves_and_cap_told.up.sql",
	"20261110235320_design_gates_publish.up.sql",
	"20261113082214_outbox_kinds_with_the_update_ask.up.sql",
	"20261114031356_merge_queue_removal.up.sql",
	"20261116165926_role_holders_publish.up.sql",
	"20261117000528_outbox_kinds_with_the_step_record.up.sql",
	"20261117023932_outbox_kinds_with_the_plan_record.up.sql",
	"20261119003157_conflict_reads_and_merge_forward.up.sql",
	"20261119203047_design_news.up.sql",
	"20261122154643_outbox_kinds_with_the_basis_seeds.up.sql",
	"20261126110259_merge_holds_changed.up.sql",
	"20261126163320_state_events.up.sql",
	"20261126164240_run_retros.up.sql",
	"20261129041016_drop_merge_holds.up.sql",
	"20261201022639_project_controller_publish.up.sql",
	"20261201223437_done_by_checks.up.sql",
	"20261201223438_merged_new_work.up.sql",
	"20261202072600_task_copies.up.sql",
	"20261203030347_outbox_kinds.up.sql",
}

// insertAKind is the statement a migration that adds an outbox kind runs in place of writing
// outbox_kind_check again.
const insertAKind = "insert into outbox_kinds (kind) values ('<kind>') on conflict do nothing"

// refusedKindCheckWriters is a refusal for each migration of all that kindCheckWriters does not name
// and whose statements write outbox_kind_check, which names the migration and the insert to use.
func refusedKindCheckWriters(all []Migration) []error {
	var refused []error
	for _, migration := range all {
		if slices.Contains(kindCheckWriters, migration.Name) || !strings.Contains(statements(migration.SQL), "outbox_kind_check") {
			continue
		}
		refused = append(refused, fmt.Errorf("%s writes outbox_kind_check, which %d replaced with a foreign key to outbox_kinds,"+
			" and a store that recorded %d still applies it, whatever its version: a migration that adds a kind inserts its row instead, %s",
			migration.Name, OutboxKinds, OutboxKinds, insertAKind))
	}
	return refused
}

// No migration writes outbox_kind_check, whatever its version, but the ones kindCheckWriters names,
// which wrote it at the base of the outbox kinds' slice. The outbox kinds' OutboxKinds replaced the
// check with a foreign key to the table outbox_kinds, so a migration that adds a kind inserts its
// one row into that table (insertAKind). One that wrote the check again would stand it beside the
// foreign key. A version below OutboxKinds, or below the task copies' TaskCopies, is refused too: a
// branch opened before OutboxKinds landed can carry one, and a store that recorded OutboxKinds still
// applies it when it lands later, since Migrate applies every unrecorded migration. Over a pending
// row of a kind its list leaves out, that upgrade fails (23514), and over none, the store ends with
// the check and the key both standing. What a migration writes is read from its statements alone:
// its header and every other "--" comment line are stripped first.
//
// The control is the embedded set and one migration more, 20261201000000, below TaskCopies, whose
// statements write the check: it is refused, by its name and with the insert to use.
func TestNoMigrationButTheBasesWritersWritesTheKindCheck(t *testing.T) {
	all, err := All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	t.Run("the embedded set", func(t *testing.T) {
		for _, refusal := range refusedKindCheckWriters(all) {
			t.Error(refusal)
		}
	})
	t.Run("the embedded set and a migration below the task copies that writes the check", func(t *testing.T) {
		const name = "20261201000000_an_older_branchs_kind_list.up.sql"
		older := Migration{Version: 20261201000000, Name: name, SQL: "alter table outbox drop constraint if exists outbox_kind_check;\n" +
			"alter table outbox add constraint outbox_kind_check check (kind in ('notice'));\n"}
		var named []error
		for _, refusal := range refusedKindCheckWriters(append(slices.Clone(all), older)) {
			if strings.Contains(refusal.Error(), name) {
				named = append(named, refusal)
			}
		}
		if len(named) != 1 || !strings.Contains(named[0].Error(), insertAKind) {
			t.Fatalf("the set with %s, below TaskCopies (%d), refused it with %v, want one refusal that names it and the insert to use, %s",
				name, TaskCopies, named, insertAKind)
		}
	})
}

// statements is sql without its comment lines, the header's among them.
func statements(sql string) string {
	var kept []string
	for _, line := range strings.Split(sql, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}
