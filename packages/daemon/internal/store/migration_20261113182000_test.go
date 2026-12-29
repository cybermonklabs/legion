package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const architectUpgradeVersion = 20261113182000

func TestTheArchitectUpgradeSettlesEveryRootArchitectWith20261113182000(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, architectUpgradeVersion-1)

	for _, seed := range []string{
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'admitted', 3, 'in_progress', 'A', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation)
			values ('legion-LEGION-208-architect', 'legion', 'LEGION-208', 'LEGION-208', 'architect', 3, 'ses_a', '',
				'working', 0, 0, 0, 0, 3)`,
		`insert into phases (issue, role, claim, handoff_commit, rounds, verdict, entry, entry_task)
			values ('LEGION-208', 'implementer', 'legion-LEGION-208-implementer', '', 0, '', 4, 'Implement the change.')`,
		`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, given_entry, served_entry)
			values ('legion-LEGION-208-implementer', 'legion', 'LEGION-208', 'LEGION-208', 'implementer', 3, 'ses_i', '',
				'working', 0, 0, 0, 0, 3, 4, 4)`,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, parent)
			values ('LEGION-209', 'LEGION-208', 'LEGION', 'child', 'admitted', 3, 'in_progress', 'B', 1, 'LEGION-208')`,
		`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation)
			values ('legion-LEGION-209-architect', 'legion', 'LEGION-208', 'LEGION-209', 'architect', 3, 'ses_c', '',
				'working', 0, 0, 0, 0, 3)`,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-210', 'LEGION-210', 'LEGION', 'unstarted root', 'admitted', 1, 'in_progress', 'C', 1)`,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-211', 'LEGION-211', 'LEGION', 'queued root', 'admitted', 4, 'todo', 'D', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation)
			values ('legion-LEGION-211-architect', 'legion', 'LEGION-211', 'LEGION-211', 'architect', 4, 'ses_q', '',
				'retired', 0, 0, 0, 0, 3)`,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-212', 'LEGION-212', 'LEGION', 'promoted root', 'admitted', 5, 'in_progress', 'E', 1)`,
		`insert into slots (issue, index, admitted_at) values ('LEGION-212', 0, now())`,
		`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation)
			values ('legion-LEGION-212-architect', 'legion', 'LEGION-212', 'LEGION-212', 'architect', 4, 'ses_p', '',
				'retired', 0, 0, 0, 0, 4)`,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
				handed_over, handed_over_from)
			values ('LEGION-213', 'LEGION-213', 'LEGION', 'carried root', 'implementing', 2, 'todo', 'F', 1, true, 'LEGION-214')`,
		`insert into slots (issue, index, admitted_at) values ('LEGION-213', 1, now())`,
		`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation)
			values ('legion-LEGION-213-architect', 'legion', 'LEGION-214', 'LEGION-213', 'architect', 1, 'ses_h', '',
				'retired', 0, 0, 0, 0, 1)`,
	} {
		if _, err := store.Pool().Exec(ctx, seed); err != nil {
			t.Fatalf("record before the migration: %v", err)
		}
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the architect upgrade: %v", err)
	}

	var entry int64
	var entryTask string
	var raisedAt *time.Time
	if err := store.Pool().QueryRow(ctx, `select entry, entry_task, entry_raised_at from phases
		where issue = 'LEGION-208' and role = 'architect'`).Scan(&entry, &entryTask, &raisedAt); err != nil {
		t.Fatalf("read the architect's phases row after the migration: %v", err)
	}
	if entry != 1 || entryTask != "" || raisedAt != nil {
		t.Fatalf("the architect's phases row = entry %d raised at %v carrying %q; want entry 1 with no task and no moment: "+
			"the fill settles the entry it finds running and claims no work of its own", entry, raisedAt, entryTask)
	}
	var given, served int64
	if err := store.Pool().QueryRow(ctx, `select given_entry, served_entry from claims
		where token = 'legion-LEGION-208-architect'`).Scan(&given, &served); err != nil {
		t.Fatalf("read the architect's claim after the migration: %v", err)
	}
	if given != 1 || served != 1 {
		t.Fatalf("the architect's claim was given entry %d and served entry %d, want 1 and 1: a claim at the entry its row names is owed nothing",
			given, served)
	}
	var queued int64
	if err := store.Pool().QueryRow(ctx, `select count(*) from pending_task_deliveries
		where claim_token = 'legion-LEGION-208-architect'`).Scan(&queued); err != nil {
		t.Fatalf("count the tasks queued to the architect's claim: %v", err)
	}
	if queued != 0 {
		t.Fatalf("the architect's claim holds %d queued tasks, want none: the two numbers with no times beside them are how a reader "+
			"tells a root of the older release from one this release served", queued)
	}

	if arms := architectUpgradeMarks(t, store, "LEGION-208", 3); !slices.Equal(arms,
		[]record.ArchitectStallArm{record.ArchitectSlowBeforeGate, record.ArchitectTookNothing}) {
		t.Fatalf("the arms LEGION-208 is marked told for = %v, want the first and the third: the second reports a claim that is failed "+
			"or retired with no start queued to relaunch it, which no send of the sweep cures", arms)
	}

	if arms := architectUpgradeMarks(t, store, "LEGION-212", 5); !slices.Equal(arms,
		[]record.ArchitectStallArm{record.ArchitectSlowBeforeGate, record.ArchitectTookNothing}) {
		t.Fatalf("the arms the promoted LEGION-212 is marked told for = %v, want the first and the third: its run started under "+
			"the older release, as every root the fill marks did", arms)
	}
	for _, waiting := range []struct {
		issue, why string
		generation uint64
	}{
		{issue: "LEGION-211", generation: 4, why: "its architect claim's launch count equals its generation, and a launch count is not a run"},
		{issue: "LEGION-213", generation: 2, why: "the slot it holds is the one of the tree it left"},
	} {
		if arms := architectUpgradeMarks(t, store, waiting.issue, waiting.generation); len(arms) != 0 {
			t.Errorf("%s, waiting in the line, is marked told for %v at generation %d after the migration, want no arm: %s, and its "+
				"next run has not started, so a mark would keep that run's first and third arms from waking anybody",
				waiting.issue, arms, waiting.generation, waiting.why)
		}
	}

	for _, quiet := range []struct {
		issue, why string
		generation uint64
	}{
		{issue: "LEGION-209", generation: 3, why: "a child's own sub-architect claim is outside the rule, since a child's architect is owed no entry"},
		{issue: "LEGION-210", generation: 1, why: "the daemon holds no architect claim of that root, so it started nothing there"},
	} {
		var rows int64
		if err := store.Pool().QueryRow(ctx, `select count(*) from phases where issue = $1 and role = 'architect'`,
			quiet.issue).Scan(&rows); err != nil {
			t.Fatalf("count the architect phases rows of %s: %v", quiet.issue, err)
		}
		if rows != 0 {
			t.Fatalf("%s holds %d architect phases rows after the migration, want none: %s", quiet.issue, rows, quiet.why)
		}
		if arms := architectUpgradeMarks(t, store, quiet.issue, quiet.generation); len(arms) != 0 {
			t.Fatalf("%s is marked told for %v after the migration, want no arm: %s", quiet.issue, arms, quiet.why)
		}
	}
	var childGiven int64
	if err := store.Pool().QueryRow(ctx, `select given_entry from claims
		where token = 'legion-LEGION-209-architect'`).Scan(&childGiven); err != nil {
		t.Fatalf("read the child's sub-architect claim after the migration: %v", err)
	}
	if childGiven != 0 {
		t.Fatalf("the child's sub-architect claim was given entry %d, want 0: the fill reaches an architect claim whose issue is its own tree's root",
			childGiven)
	}

	var workerEntry, workerGiven int64
	if err := store.Pool().QueryRow(ctx, `select p.entry, c.given_entry from phases p, claims c
		where p.issue = 'LEGION-208' and p.role = 'implementer' and c.token = 'legion-LEGION-208-implementer'`).
		Scan(&workerEntry, &workerGiven); err != nil {
		t.Fatalf("read the implementer's row and claim after the migration: %v", err)
	}
	if workerEntry != 4 || workerGiven != 4 {
		t.Fatalf("the implementer stands at entry %d with its claim given %d, want both at the 4 they stood at: this fill is the architect's alone",
			workerEntry, workerGiven)
	}
}

func architectUpgradeMarks(t *testing.T, store *Store, issue string, generation uint64) []record.ArchitectStallArm {
	t.Helper()
	rows, err := store.Pool().Query(context.Background(), `select arm from architect_stalled_notices
		where issue = $1 and generation = $2 order by arm`, issue, int64(generation))
	if err != nil {
		t.Fatalf("list the arms %s is marked told for: %v", issue, err)
	}
	defer rows.Close()
	var arms []record.ArchitectStallArm
	for rows.Next() {
		var arm string
		if err := rows.Scan(&arm); err != nil {
			t.Fatalf("read an arm %s is marked told for: %v", issue, err)
		}
		arms = append(arms, record.ArchitectStallArm(arm))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list the arms %s is marked told for: %v", issue, err)
	}
	return arms
}
