package main

import (
	"bytes"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

//nolint:paralleltest // it installs pmdoc's process-wide block schema (the command's openMigrated).
func TestRecountSearchWordsListsTheProjectWithNoCounts(t *testing.T) {
	ctx := t.Context()
	database := storetest.Open(t)
	env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()})
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('WID', 'Widgets', 'olga@example.com'), ('GAD', 'Gadgets', 'olga@example.com');
		insert into search_word_projects (project_key, items, listed) values ('WID', 3, false), ('GAD', 2, false);
		insert into search_word_counts (project_key, word, items) values ('WID', 'gnomon', 3), ('GAD', 'gnomon', 2);
	`); err != nil {
		t.Fatalf("seed two counted projects: %v", err)
	}
	for _, row := range []struct {
		args []string
		exit int
	}{{nil, 2}, {[]string{"WID", "GAD"}, 2}, {[]string{"NONE"}, 2}, {[]string{"WID"}, 0}} {
		var stdout, stderr bytes.Buffer
		if code := runSubcommand(ctx, append([]string{"recount-search-words"}, row.args...), env, &stdout, &stderr); code != row.exit {
			t.Fatalf("recount-search-words %v: exit %d, want %d:\n%s%s", row.args, code, row.exit, stdout.String(), stderr.String())
		}
	}
	var counts string
	if err := database.Pool.QueryRow(ctx, `
		select string_agg(p.project_key || ' listed ' || p.listed || ' items ' || p.items || ' words ' ||
		                  (select count(*) from search_word_counts c where c.project_key = p.project_key), ', ' order by p.project_key)
		  from search_word_projects p`).Scan(&counts); err != nil {
		t.Fatalf("read the counts: %v", err)
	}
	if want := "GAD listed false items 2 words 1, WID listed true items 0 words 0"; counts != want {
		t.Errorf("after the recount of WID: %s, want %s", counts, want)
	}
}
