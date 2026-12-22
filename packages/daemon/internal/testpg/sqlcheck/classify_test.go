//go:build cgo

package sqlcheck

import "testing"

func TestMutationDoesNotHideAnIndependentRead(t *testing.T) {
	t.Parallel()
	s := &schema{
		tables: map[string]bool{"core_events": true, "issues": true},
		relationColumns: map[string][]string{
			"core_events": {"core", "subject", "key"},
			"issues":      {"key", "project", "title"},
		},
	}
	for _, tc := range []struct {
		name, query string
		projectWide bool
	}{
		{"select", `select key from core_events where core = $1`, true},
		{"select one subject", `select key from core_events where subject = $1`, false},
		{"recover the project's spent point IDs", `insert into core_obligation_tables (core, project, state)
			select $1, $2, jsonb_build_object('Table', jsonb_build_object('LastEffect', coalesce(max(substr(key, length($3) + 1)::bigint), 0)))
			from core_events where core = $1 and left(key, length($3)) = $3 and substr(key, length($3) + 1) ~ '^[0-9]+$'
			on conflict (core, project) do nothing`, true},
		{"insert from one subject", `insert into core_obligation_tables (core, project, state)
			select $1, $2, jsonb_agg(key) from core_events where subject = $3`, false},
		{"update from other issues", `update issues i set title = other.title from issues other where i.key = $1`, true},
		{"update from one issue", `update issues i set title = other.title from issues other where i.key = $1 and other.key = $2`, false},
		{"delete using other subjects", `delete from issues i using core_events e where i.key = $1 and e.core = $2`, true},
		{"delete using one subject", `delete from issues i using core_events e where i.key = $1 and e.subject = $2`, false},
		{"merge can act on an unmatched source", `merge into issues i using issues other on i.key = other.key and other.key = $1
			when not matched then insert (key, title) values (other.key, other.title)`, true},
		{"merge from one issue", `merge into issues i using (select key, title from issues where key = $1) other
			on i.key = other.key when matched then update set title = other.title`, false},
		{"mutation target alone", `update issues set title = $2 where project = $1 returning key`, false},
		{"read returned mutations", `with held as (update issues set title = $2 where project = $1 returning key) select * from held`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := classify(tc.query, nil, "", s, nil); err != nil || got != tc.projectWide {
				t.Fatalf("classify project-wide = %t, %v; want %t and no error", got, err, tc.projectWide)
			}
		})
	}
}

func TestRetroWakeRecipientKeysOnlyItsOwnRelation(t *testing.T) {
	t.Parallel()
	s := &schema{
		tables:          map[string]bool{"run_retros": true, "other_retros": true},
		relationColumns: map[string][]string{"run_retros": {"issue", "recipient_root", "tree"}, "other_retros": {"issue", "recipient_root", "tree"}},
	}
	for _, tc := range []struct {
		name, query string
		projectWide bool
	}{
		{"indexed recipient", `select exists (select 1 from run_retros rw where coalesce(rw.recipient_root, rw.tree) = $1)`, false},
		{"renamed alias and reversed equality", `select 1 from run_retros saved where $1 = coalesce(saved.recipient_root, saved.tree)`, false},
		{"unqualified recipient", `select 1 from run_retros where coalesce(recipient_root, tree) = $1`, false},
		{"not a bound recipient", `select 1 from run_retros rw where coalesce(rw.recipient_root, rw.tree) = 'A'`, true},
		{"unbounded alternative", `select 1 from run_retros rw where $1 is null or coalesce(rw.recipient_root, rw.tree) = $1`, true},
		{"wrong fallback", `select 1 from run_retros rw where coalesce(rw.recipient_root, rw.issue) = $1`, true},
		{"wrapped fallback", `select 1 from run_retros rw where coalesce(rw.recipient_root, lower(rw.tree)) = $1`, true},
		{"wrong relation", `select 1 from other_retros rw where coalesce(rw.recipient_root, rw.tree) = $1`, true},
		{"mixed aliases", `select 1 from run_retros rw, run_retros other
			where other.issue = $2 and coalesce(rw.recipient_root, other.tree) = $1`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := classify(tc.query, nil, "", s, nil); err != nil || got != tc.projectWide {
				t.Fatalf("classify project-wide = %t, %v; want %t and no error", got, err, tc.projectWide)
			}
		})
	}
}
