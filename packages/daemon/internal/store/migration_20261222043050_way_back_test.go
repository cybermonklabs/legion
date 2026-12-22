package store

import (
	"slices"
	"testing"
)

func TestCheckVersionWayBackKeepsTheEarlierPass(t *testing.T) {
	t.Parallel()
	const version = 20261222043050
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, check_states_seq)
		 values ('ACME-1', 'ACME-1', 'ACME', 'root', 'merging', 1, 'in_progress', 'A', 7, 7)`,
		`insert into check_states (issue, repo, head, check_id, state, roles, dispatch_seq)
		 values ('ACME-1', 'acme/widgets', repeat('1', 40), 'receipt', 'yes', '{tester}', 7)`,
		`insert into check_state_sets (issue, repo, head, checks, dispatch_seq)
		 values ('ACME-1', 'acme/widgets', repeat('1', 40), '{receipt}', 7)`)
	assertPass := func(when, cursor string) {
		t.Helper()
		const pass = `select concat_ws(' ', issue, repo, head, check_id, state, roles, dispatch_seq) from check_states`
		wantPass := []string{"ACME-1 acme/widgets 1111111111111111111111111111111111111111 receipt yes {tester} 7"}
		if got := rowsAsText(t, st, pass); !slices.Equal(got, wantPass) {
			t.Fatalf("%s: stored pass = %q, want %q", when, got, wantPass)
		}
		const seqs = `select concat_ws(' ', checks, dispatch_seq, check_states_seq)
			from check_state_sets join issues on issues.key = check_state_sets.issue`
		if got := rowsAsText(t, st, seqs); !slices.Equal(got, []string{"{receipt} 7 " + cursor}) {
			t.Fatalf("%s: held check set and history cursor = %q, want {receipt} at sequence 7 with the cursor at %s", when, got, cursor)
		}
	}
	if n := migrateThrough(t, st, version); n != 1 {
		t.Fatalf("upgrade applied %d migrations, want one", n)
	}
	assertPass("after upgrade", "6")
	const storedVersion = `select check_version::text from check_states`
	if got := rowsAsText(t, st, storedVersion); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("existing pass version = %q, want unknown (0)", got)
	}
	execAll(t, st, `update check_states set check_version = 3`, `update issues set check_states_seq = 7`)
	if got := rowsAsText(t, st, storedVersion); !slices.Equal(got, []string{"3"}) {
		t.Fatalf("known version before rollback = %q, want 3", got)
	}
	back := wayBackOf(t, version, "the release that records effective check versions")
	execAll(t, st, back, back)
	if got := columnShape(t, st, "check_states", "check_version"); got != "" {
		t.Fatalf("after rollback the version has shape %q, want no column", got)
	}
	assertPass("after rollback", "7")
	if n := migrateThrough(t, st, version); n != 1 {
		t.Fatalf("roll forward applied %d migrations, want one", n)
	}
	assertPass("after roll forward", "6")
	if got := rowsAsText(t, st, storedVersion); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("version after roll forward = %q, want unknown (0)", got)
	}
}
