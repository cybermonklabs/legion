package store

import (
	"slices"
	"testing"
)

const AttestationPullsVersion = 20261221103934
const AttestationBlockIdentityVersion = 20261221105704

func TestTheAttestationPullsMigrationLeavesEarlierRunsUnrecorded(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, AttestationPullsVersion-1)
	execAll(t, st, `insert into step_starts (issue, generation, task, kind, place, starts, claim, run, entry, entry_task, branch, role)
		values ('LEGION-208', 1, 'default', 'step', 3, 1, 'legion-legion-legion-208-tester', 'ended', 3, 'Kept work.', 'legion/LEGION-208', 'tester')`)
	if applied := migrateThrough(t, st, AttestationPullsVersion); applied != 1 {
		t.Fatalf("upgrade applied %d migrations, want one", applied)
	}
	const snapshot = `select coalesce(attestation_pulls::text, 'unrecorded') from step_starts where issue = 'LEGION-208'`
	if got := rowsAsText(t, st, snapshot); !slices.Equal(got, []string{"unrecorded"}) {
		t.Fatalf("snapshot of an earlier run = %q, want SQL null", got)
	}
	execAll(t, st, `update step_starts set attestation_pulls = '[]' where issue = 'LEGION-208'`)
	if got := rowsAsText(t, st, snapshot); !slices.Equal(got, []string{"[]"}) {
		t.Fatalf("snapshot of a run that names no heads = %q, want []", got)
	}
	back := wayBackOf(t, AttestationPullsVersion, "the release that freezes attestation heads at launch")
	execAll(t, st, back, back)
	if got := columnShape(t, st, "step_starts", "attestation_pulls"); got != "" {
		t.Fatalf("attestation_pulls after the way back = %q, want no column", got)
	}
	if got := rowsAsText(t, st, `select entry_task from step_starts where issue = 'LEGION-208'`); !slices.Equal(got, []string{"Kept work."}) {
		t.Fatalf("work after the way back = %q, want the earlier run's work", got)
	}
	if applied := migrateThrough(t, st, AttestationPullsVersion); applied != 1 {
		t.Fatalf("roll forward applied %d migrations, want one", applied)
	}
	if got := rowsAsText(t, st, snapshot); !slices.Equal(got, []string{"unrecorded"}) {
		t.Fatalf("snapshot after roll forward = %q, want SQL null", got)
	}
}

func TestTheWayBackRemovesPublicationHistoryButKeepsTheVerdict(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, AttestationPullsVersion)
	execAll(t, st,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		 values ('LEGION-1', 1, 1, 'owner', 'plan-md', 'architect', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
		 values ('LEGION-1', 1, 'a', 1, 'Work', 'waiting'), ('LEGION-1', 1, 'c', 1, 'Check', 'waiting')`,
		`insert into task_attestations (issue, generation, task, attester, position, entry, attempt,
		 source_head, read_head, verdict, report, publication_pulls)
		 values ('LEGION-1', 1, 'a', 'c', 1, 2, 3, 'source', 'read', 'fail', '',
		 '[{"repo":"acme/widgets","pull_request":42,"head":"read"}]')`)
	back := wayBackOf(t, AttestationPullsVersion, "the release that freezes attestation heads at launch")
	execAll(t, st, back, back)
	if got := columnShape(t, st, "task_attestations", "publication_pulls"); got != "" {
		t.Fatalf("publication_pulls after the way back = %q, want no column", got)
	}
	if got := rowsAsText(t, st, `select verdict from task_attestations where issue = 'LEGION-1'`); !slices.Equal(got, []string{"fail"}) {
		t.Fatalf("verdict after the way back = %q, want the unaltered verdict", got)
	}
	if applied := migrateThrough(t, st, AttestationPullsVersion); applied != 1 {
		t.Fatalf("roll forward applied %d migrations, want one", applied)
	}
	if got := rowsAsText(t, st, `select coalesce(publication_pulls::text, 'unrecorded') from task_attestations where issue = 'LEGION-1'`); !slices.Equal(got, []string{"unrecorded"}) {
		t.Fatalf("publication history after roll forward = %q, want SQL null", got)
	}
}
