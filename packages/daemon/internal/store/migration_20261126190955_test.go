package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// queueTimelineReadVersion is the version of the migration this file tests, so the test can
// migrate through everything before it whatever lands beside it.
const queueTimelineReadVersion = 20261126190955

// A queue timeline read is the row that reads one pull request's merge-queue timeline for the
// queue signal (record.QueueTimelineRead). The outbox refuses a kind its constraint does not name,
// so the row could not be queued before this migration: the negative control is that refusal,
// read before the migration, on a database that already carries the run retros' list
// (20261126164240), which this version stands above, and so is the refusal of a
// project_controller_publish row, the kind of main's 20261201022639 that this list names too,
// since a store main migrated through 20261201022639 can hold one when Migrate applies this file.
// After it both rows are queued, and so is every kind the constraint already named, thirty-nine in
// all, retro_bound, the three state kinds, merge_holds_changed, pending_basis_seed and
// reparent_seed among them, since the migration rewrites the list whole and a kind left out would
// stop its own effect. A kind that is none is still refused, and so is a kind of the merge the
// daemon no longer submits.
func TestTheOutboxTakesTheQueueTimelineReadWith20261126190955(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, queueTimelineReadVersion-1)
	queue := func(kind string) error {
		_, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, 'LEGION-208', '{}', 0, now(), '')`, kind)
		return err
	}
	err := queue("queue_timeline_read")
	if err == nil || !strings.Contains(err.Error(), "outbox_kind_check") {
		t.Fatalf("queueing a queue_timeline_read row before the migration = %v, want the kind constraint to refuse it: it is the row the migration exists for", err)
	}
	t.Logf("before the migration a queue_timeline_read row is refused: %v", err)
	err = queue("project_controller_publish")
	if err == nil || !strings.Contains(err.Error(), "outbox_kind_check") {
		t.Fatalf("queueing a project_controller_publish row before the migration = %v, want the kind constraint to refuse it: the run retros' list names no such kind", err)
	}
	// Through this version alone: the removal of the merge holds' 20261129041016, above it, takes
	// merge_holds_changed out of the list, and 20261201195152 writes the list the head holds
	// (TestTheOutboxCheckAdmitsEveryKindWhicheverOrderTheMigrationsRan).
	migrateThrough(t, store, queueTimelineReadVersion)
	kinds := []string{
		"dispatch_status", "dispatch_message", "notice", "controller_notice", "supervise", "gate_seed",
		"linger_close", "workspace_remove", "issue_branch", "issue_suspend", "check_wake",
		"check_look", "check_bound", "role_message", "phase_ended", "issue_bundle", "issue_release",
		"gated_steps_publish", "claim_release", "hook_prompt", "design_gates_publish", "update_ask",
		"merge_queue_read", "merge_queue_removal", "role_holders_publish", "step_record", "plan_record",
		"conflict_confirm", "merge_forward", "design_changes", "pending_basis_seed", "reparent_seed",
		"merge_holds_changed", "state_change", "state_admission", "state_boot", "retro_bound",
		"queue_timeline_read", "project_controller_publish",
	}
	if len(kinds) != 39 {
		t.Fatalf("the list names %d kinds, want the 39 the migration writes", len(kinds))
	}
	for _, kind := range kinds {
		if err := queue(kind); err != nil {
			t.Fatalf("queue a %s row after the migration: %v", kind, err)
		}
	}
	t.Logf("after the migration the outbox takes all %d kinds, queue_timeline_read and project_controller_publish among them", len(kinds))
	if err := queue("quiesce"); err == nil || !strings.Contains(err.Error(), "outbox_kind_check") {
		t.Fatalf("queueing a row of a kind that is none = %v, want the constraint to refuse it", err)
	}
	if err := queue("ready_merge"); err == nil || !strings.Contains(err.Error(), "outbox_kind_check") {
		t.Fatalf("queueing a ready_merge row = %v, want the constraint to refuse it: the merge lane's kinds went with the merge the daemon no longer submits", err)
	}
}

// messageWakePacingVersion is the version of the migration of the release that lets a message
// wake go ahead of the other paced wakes, whose way back deletes no version row.
const messageWakePacingVersion = 20261125163328

// queueTimelineReadAgainVersion is the version of the migration that writes the kind check again,
// with queue_timeline_read, after the removal of the merge holds' list
// (20261201195152_outbox_kinds_with_the_queue_timeline_read_again), whose way back the rollback of
// the release that admits by signals runs first.
const queueTimelineReadAgainVersion = 20261201195152

// A rollback of a store that the release that admits by signals migrated stops after one of the
// chains docs/kubernetes.md gives, and Migrate then rolls it forward. After each of them the
// outbox's kind check must take a row of every kind the daemon queues, every kind of every lane,
// read from the lanes (record.OutboxLanes, record.LaneKinds) as
// TestTheOutboxCheckAdmitsEveryKindWhicheverOrderTheMigrationsRan reads them: a way back that keeps
// its version row lets the roll forward skip that list, and leaves the lower list another way back
// made it run again. A chain that goes past the run retros' release has the roll forward apply
// 20261126164240 again, which writes the check whole with its own list, naming no
// queue_timeline_read; the check must take that kind after it all the same, since every
// merge-queue fact of the queue signal queues a queue_timeline_read row in the fact's own
// transaction, and a refused row rolls the fact back.
//
// Each store is migrated to the head and queues a row of every kind before its chain, so a store
// at the head must take a queue_timeline_read row: a list at the head that leaves the kind out,
// as the removal of the merge holds' 20261129041016 does where no later list names it, refuses it
// there. A chain's own deletes remove some of those rows, the way back of 20261126020201 the
// queue_timeline_read rows and the run retros' the retro_bound rows among others, and the roll
// forward's rewrites of the check validate the rest as a deployment's would.
//
// Main's release of 20261201022639_project_controller_publish (cybermonklabs/legion#6622) is newer
// than every release the order lines past the eight name, so a chain that goes past this release's
// eight ways back rolls that release back next, and runs its documented step first: with every
// publisher stopped, it deletes every project_controller_publish row before any way back restores
// a list without the kind (that migration's header; docs/kubernetes.md, "Rolling back or
// recovering controller publication"), as the run retros' 20261126164240, which the roll forward
// applies again, and the merge holds' way back do. That release keeps its version rows, so the
// step is no way back. A chain of this release's eight alone keeps the row queued at the head, so
// the lists of 20261126190955 and 20261201195152, which its roll forward writes again, must take
// it. The control is the step's absence: the chain through the run retros' way back and each
// longer one then fail on that row (SQLSTATE 23514), at the roll forward's 20261126164240 or at
// the merge holds' way back, while the chain through the step models' way back still passes.
//
// The steps of that rollback that are no migration header's way back are left out, since none
// deletes a schema_version row or touches outbox_kind_check: the edit that takes
// signal_token_limit_per_minute and signal_token_model_pattern out of legion.yaml is no statement
// on the store; #4194's statement takes wakeDetail off the payloads of queued starts alone; the
// delete of the unsent workspace-kept and workspace-taken notices of "Rolling back the release
// that keeps no saved workspace" deletes outbox rows of the notice kinds alone; that section's
// reads of idle_release_declines, pod_replacements and the outbox write nothing; and the stop and
// the start of each daemon are no statements. The way back of
// 20261123050533_idle_release_keeps_no_workspace, the third of that section's block, is left out
// too, since #5285's line names the other two alone. So are the ways back the doc gives for a
// store that #4903's, #4590's or #5310's release migrated, as a later release's store is, since
// none touches outbox_kind_check or deletes the version row of a migration that writes it:
// #4903's deletes the version row of 20261121170714_dispatch_issue_applied_seq, and #5310's those
// of 20261124033010_plan_earlier_givers and, with the steps of "Rolling back the release whose
// owner's plan picks the steps", of 20261117034837_issue_plans and
// 20261124022547_plan_tasks_parent_ref, none of which writes the check, and #4590's steps delete
// rows alone and keep the version row of 20261120144241_intake_failures.
func TestTheOutboxTakesEveryKindAfterEachRollbackChainOfTheReleaseThatAdmitsBySignalsAndItsRollForward(t *testing.T) {
	t.Parallel()
	type wayBack struct {
		version int
		what    string
	}
	// The ways back in the doc's order, each chain a prefix of them; the first signalsWaysBack are
	// this release's own.
	const signalsWaysBack = 8
	order := []wayBack{
		// "Rolling back the release that admits by signals", steps 1 to 8, newest first.
		{queueTimelineReadAgainVersion, "the release that reads each pull request's merge-queue timeline, its list after the merge holds' removal"},
		{queueTimelineReadVersion, "the release that reads each pull request's merge-queue timeline"},
		{signalSettingsVersion, signalSettingsRelease},
		{signalDeadlinesVersion, signalDeadlinesRelease},
		{modelRequestsVersion, modelRequestsRelease},
		{approvalAsksVersion, approvalAsksRelease},
		{queueEventsVersion, queueEventsRelease},
		{memoryKillsVersion, memoryKillsRelease},
		// "runs its way back ... after the eight of the line above where the store carries the
		// release that admits by signals".
		{launchTotalsVersion, launchTotalsRelease},
		// The run retros' line: "then the way back of its own section".
		{runRetrosVersion, runRetrosRelease},
		// "then the way back of the line above for the release that releases a left session's claim".
		{claimLeftVersion, claimLeftRelease},
		// The merge holds' line: "runs the way back in the header of
		// 20261129041016_drop_merge_holds.up.sql too, ... before or after the line above's", whose
		// list names no queue_timeline_read; the roll forward writes the list of step 1 after it.
		{dropMergeHoldsVersion, dropMergeHoldsRelease},
		// "and then the steps of #5285's line above", which "runs the way back of the line above
		// first", that of the release that lets a message wake go ahead.
		{messageWakePacingVersion, "the release that lets a message wake go ahead of the other paced wakes"},
		// "then the ways back in the headers of 20261125023100_pod_replacements.up.sql and
		// 20261125023041_idle_release_declines_told_pod.up.sql, newest first".
		{podReplacementsVersion, "the records of pod replacements"},
		{toldPodVersion, "the told pod of a decline"},
		// "and then the steps of the line for the release that backs a production check off",
		// which runs its own way back "first ... and then #5303's".
		{failedLooksVersion, failedLooksRelease},
		{membersOwedVersion, membersOwedRelease},
	}
	if order[signalsWaysBack-1].version != memoryKillsVersion {
		t.Fatalf("way back %d of the order is %d, want %d, the last of this release's own", signalsWaysBack, order[signalsWaysBack-1].version, memoryKillsVersion)
	}
	// deleteControllerPublications is the step of the rollback of the release of 20261201022639
	// that each chain past this release's eight runs before the next way back.
	const deleteControllerPublications = "delete from outbox where kind = 'project_controller_publish'"
	var kinds []record.OutboxKind
	for _, lane := range record.OutboxLanes() {
		kinds = append(kinds, record.LaneKinds(lane)...)
	}
	if !slices.Contains(kinds, record.OutboxKindQueueTimelineRead) {
		t.Fatalf("no lane runs %s, so no chain here holds the kind a rollback past the run retros can lose", record.OutboxKindQueueTimelineRead)
	}
	if !slices.Contains(kinds, record.OutboxKindProjectControllerPublish) {
		t.Fatalf("no lane runs %s, so no chain here holds the row a list without the kind refuses", record.OutboxKindProjectControllerPublish)
	}
	const insert = "insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ($1, 'LEGION-208', '{}', 0, now(), '')"
	for n := range order {
		chain := order[:n+1]
		name := fmt.Sprintf("ways back 1 to %d, through %s", n+1, chain[n].what)
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store := migratedStore(t)
			for _, kind := range kinds {
				if _, err := store.Pool().Exec(ctx, insert, string(kind)); err != nil {
					t.Errorf("%s: before the rollback, an outbox row of kind %s: %v", name, kind, err)
				}
			}
			var at string
			for i, step := range chain {
				if i == signalsWaysBack {
					if _, err := store.Pool().Exec(ctx, deleteControllerPublications); err != nil {
						t.Fatalf("delete the project_controller_publish rows before step %d of the chain %q: %v", i+1, name, err)
					}
				}
				at = fmt.Sprintf("%s (%d), step %d of the chain %q", step.what, step.version, i+1, name)
				if _, err := store.Pool().Exec(ctx, wayBackOf(t, step.version, at)); err != nil {
					t.Fatalf("the way back of %s: %v", at, err)
				}
			}
			if _, err := store.Migrate(ctx); err != nil {
				t.Fatalf("the roll forward after the way back of %s: %v", at, err)
			}
			// gated_steps_publish holds one row for each project, so the rows queued before the
			// rollback go before a row of every kind is queued again.
			if _, err := store.Pool().Exec(ctx, "delete from outbox"); err != nil {
				t.Fatalf("clear the rows queued before the rollback of the chain %q: %v", name, err)
			}
			for _, kind := range kinds {
				if _, err := store.Pool().Exec(ctx, insert, string(kind)); err != nil {
					t.Errorf("after the way back of %s and the roll forward, an outbox row of kind %s: %v", at, kind, err)
				}
			}
		})
	}
}
