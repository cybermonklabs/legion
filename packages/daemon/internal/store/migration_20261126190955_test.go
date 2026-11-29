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
// (20261126164240), which this version stands above. After it the row is queued, and so is every
// kind the constraint already named, thirty-eight in all, retro_bound, the three state kinds,
// merge_holds_changed, pending_basis_seed and reparent_seed among them, since the migration
// rewrites the list whole and a kind left out would stop its own effect. A kind that is none is
// still refused, and so is a kind of the merge the daemon no longer submits.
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
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the queue timeline read kind: %v", err)
	}
	kinds := []string{
		"dispatch_status", "dispatch_message", "notice", "controller_notice", "supervise", "gate_seed",
		"linger_close", "workspace_remove", "issue_branch", "issue_suspend", "check_wake",
		"check_look", "check_bound", "role_message", "phase_ended", "issue_bundle", "issue_release",
		"gated_steps_publish", "claim_release", "hook_prompt", "design_gates_publish", "update_ask",
		"merge_queue_read", "merge_queue_removal", "role_holders_publish", "step_record", "plan_record",
		"conflict_confirm", "merge_forward", "design_changes", "pending_basis_seed", "reparent_seed",
		"merge_holds_changed", "state_change", "state_admission", "state_boot", "retro_bound",
		"queue_timeline_read",
	}
	if len(kinds) != 38 {
		t.Fatalf("the list names %d kinds, want the 38 the migration writes", len(kinds))
	}
	for _, kind := range kinds {
		if err := queue(kind); err != nil {
			t.Fatalf("queue a %s row after the migration: %v", kind, err)
		}
	}
	t.Logf("after the migration the outbox takes all %d kinds, queue_timeline_read among them", len(kinds))
	if err := queue("quiesce"); err == nil || !strings.Contains(err.Error(), "outbox_kind_check") {
		t.Fatalf("queueing a row of a kind that is none = %v, want the constraint to refuse it", err)
	}
	if err := queue("ready_merge"); err == nil || !strings.Contains(err.Error(), "outbox_kind_check") {
		t.Fatalf("queueing a ready_merge row = %v, want the constraint to refuse it: the merge lane's kinds went with the merge the daemon no longer submits", err)
	}
}

// A rollback of a store that the release that admits by signals migrated runs the ways back in the
// headers of that release's migrations, newest first, then the way back of the release that counts
// each step's models, then, where the rollback goes past the release that runs a closed issue's
// retro after its close, that release's own, as docs/kubernetes.md orders them in one rollback.
// Each deletes its own version row, so the roll forward's Migrate applies each of them again, and
// the run retros' 20261126164240 writes the outbox's kind check whole with its own list, which
// names no queue_timeline_read. After that roll forward the check must still take a
// queue_timeline_read row, since every merge-queue fact of the queue signal queues one in the
// fact's own transaction: a refused row rolls the fact back.
func TestTheOutboxTakesTheQueueTimelineReadAfterARollbackPastTheRunRetrosAndItsRollForward(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	queue := func(kind string) error {
		_, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, 'LEGION-208', '{}', 0, now(), '')`, kind)
		return err
	}
	if err := queue("queue_timeline_read"); err != nil {
		t.Fatalf("queue a queue_timeline_read row before the rollback: %v", err)
	}
	for _, step := range []struct {
		version int
		what    string
	}{
		{queueTimelineReadVersion, "the release that reads each pull request's merge-queue timeline"},
		{signalSettingsVersion, signalSettingsRelease},
		{signalDeadlinesVersion, signalDeadlinesRelease},
		{modelRequestsVersion, modelRequestsRelease},
		{approvalAsksVersion, approvalAsksRelease},
		{queueEventsVersion, queueEventsRelease},
		{memoryKillsVersion, memoryKillsRelease},
		{launchTotalsVersion, launchTotalsRelease},
		{runRetrosVersion, runRetrosRelease},
	} {
		if _, err := store.Pool().Exec(ctx, wayBackOf(t, step.version, step.what)); err != nil {
			t.Fatalf("the way back of %s: %v", step.what, err)
		}
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the rollback: %v", err)
	}
	for _, kind := range []string{"queue_timeline_read", "retro_bound", "merge_holds_changed", "state_change"} {
		if err := queue(kind); err != nil {
			t.Errorf("queue a %s row after the rollback and its roll forward: %v", kind, err)
		}
	}
}

// messageWakePacingVersion is the version of the migration of the release that lets a message
// wake go ahead of the other paced wakes, whose way back deletes no version row.
const messageWakePacingVersion = 20261125163328

// A rollback of a store that the release that admits by signals migrated stops after one of the
// chains docs/kubernetes.md gives, and Migrate then rolls it forward. After each of them the
// outbox's kind check must take a row of every kind the daemon queues, every kind of every lane,
// read from the lanes (record.OutboxLanes, record.LaneKinds) as
// TestTheOutboxCheckAdmitsEveryKindWhicheverOrderTheMigrationsRan reads them: a way back that keeps
// its version row lets the roll forward skip that list, and leaves the lower list another way back
// made it run again.
//
// The chains, in the doc's order:
//
//   - "Rolling back the release that admits by signals" runs its seven ways back newest first, so
//     its steps 1 to k, for each k from 1 to 7;
//   - the seven whole and then, one chain for each way back it ends on, the ways back the order
//     lines ("A rollback of a store that ... migrated runs ...") run after them: that of the release
//     that counts each step's models, "after the seven of the line above where the store carries
//     the release that admits by signals"; then, as the line of the release that runs a closed
//     issue's retro after its close orders them, that release's own, that of the release that
//     releases a left session's claim, and the steps of #5285's line, which are the way back of the
//     release that lets a message wake go ahead of the other paced wakes, those of
//     20261125023100_pod_replacements and 20261125023041_idle_release_declines_told_pod, newest
//     first, and the steps of the line of the release that backs a production check off a checking
//     role that keeps failing, its own way back and then #5303's.
//
// Each store queues a row of every kind before its chain and keeps it through the chain, so the
// roll forward's writes of the check validate them as a deployment's would.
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
// too, since #5285's line names the other two alone, and so are the lines of #4903's, #4590's and
// #5310's releases, since no line of this rollback names them.
func TestTheOutboxTakesEveryKindAfterEachRollbackChainOfTheReleaseThatAdmitsBySignalsAndItsRollForward(t *testing.T) {
	t.Parallel()
	type wayBack struct {
		version int
		what    string
	}
	// "Rolling back the release that admits by signals", steps 1 to 7, newest first.
	signals := []wayBack{
		{queueTimelineReadVersion, "the release that reads each pull request's merge-queue timeline"},
		{signalSettingsVersion, signalSettingsRelease},
		{signalDeadlinesVersion, signalDeadlinesRelease},
		{modelRequestsVersion, modelRequestsRelease},
		{approvalAsksVersion, approvalAsksRelease},
		{queueEventsVersion, queueEventsRelease},
		{memoryKillsVersion, memoryKillsRelease},
	}
	// The ways back the order lines run after the seven, in their order, each with the words of
	// the chain that ends on it.
	after := []struct {
		through string
		step    wayBack
	}{
		// "runs its way back ... after the seven of the line above where the store carries the
		// release that admits by signals".
		{"the release that counts each step's models", wayBack{launchTotalsVersion, launchTotalsRelease}},
		// The run retros' line: "then the way back of its own section".
		{"the release that runs a closed issue's retro after its close", wayBack{runRetrosVersion, runRetrosRelease}},
		// "then the way back of the line above for the release that releases a left session's claim".
		{"the release that releases a left session's claim", wayBack{claimLeftVersion, claimLeftRelease}},
		// "and then the steps of #5285's line above", which "runs the way back of the line above
		// first", that of the release that lets a message wake go ahead.
		{"the release that lets a message wake go ahead of the other paced wakes", wayBack{messageWakePacingVersion, "the release that lets a message wake go ahead of the other paced wakes"}},
		// "then the ways back in the headers of 20261125023100_pod_replacements.up.sql and
		// 20261125023041_idle_release_declines_told_pod.up.sql, newest first".
		{"#5285's 20261125023100_pod_replacements", wayBack{podReplacementsVersion, "the records of pod replacements"}},
		{"#5285's 20261125023041_idle_release_declines_told_pod", wayBack{toldPodVersion, "the told pod of a decline"}},
		// "and then the steps of the line for the release that backs a production check off",
		// which runs its own way back "first ... and then #5303's".
		{"the release that backs a production check off a checking role that keeps failing", wayBack{failedLooksVersion, failedLooksRelease}},
		{"#5303's release", wayBack{membersOwedVersion, membersOwedRelease}},
	}
	type chain struct {
		name  string
		steps []wayBack
	}
	var chains []chain
	for k := range len(signals) {
		chains = append(chains, chain{fmt.Sprintf("the release that admits by signals, steps 1 to %d", k+1), signals[:k+1]})
	}
	steps := signals
	for _, next := range after {
		steps = append(slices.Clone(steps), next.step)
		chains = append(chains, chain{"the release that admits by signals, its seven ways back, then the order lines through " + next.through, steps})
	}
	var kinds []record.OutboxKind
	for _, lane := range record.OutboxLanes() {
		kinds = append(kinds, record.LaneKinds(lane)...)
	}
	if !slices.Contains(kinds, record.OutboxKindQueueTimelineRead) {
		t.Fatalf("no lane runs %s, so no chain here holds the kind a rollback past the run retros can lose", record.OutboxKindQueueTimelineRead)
	}
	const insert = "insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ($1, 'LEGION-208', '{}', 0, now(), '')"
	for _, c := range chains {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			store := emptyStore(t)
			if _, err := store.Migrate(ctx); err != nil {
				t.Fatalf("%s: migrate before the rollback: %v", c.name, err)
			}
			for _, kind := range kinds {
				if _, err := store.Pool().Exec(ctx, insert, string(kind)); err != nil {
					t.Errorf("%s: before the rollback, an outbox row of kind %s: %v", c.name, kind, err)
				}
			}
			var at string
			for i, step := range c.steps {
				at = fmt.Sprintf("%s (%d), step %d of the chain %q", step.what, step.version, i+1, c.name)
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
				t.Fatalf("clear the rows queued before the rollback of the chain %q: %v", c.name, err)
			}
			for _, kind := range kinds {
				if _, err := store.Pool().Exec(ctx, insert, string(kind)); err != nil {
					t.Errorf("after the way back of %s and the roll forward, an outbox row of kind %s: %v", at, kind, err)
				}
			}
		})
	}
}
