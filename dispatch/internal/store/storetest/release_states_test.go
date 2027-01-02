//go:build testhooks

package storetest

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

// TestEachStateOfAReleaseIsWhatItSays takes one database through the states in the order of production. Each state's
// control is the role of another one.
func TestEachStateOfAReleaseIsWhatItSays(t *testing.T) {
	t.Parallel()
	database := Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('STATE', 'State', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values ('STATE-1', 'STATE', 1, 'State', '{"kind":"user","id":"alice"}', 'A');
		insert into handoffs (issue_key, phase, version, body, author) values ('STATE-1', 'plan', 1, 'Before the release.', '{"kind":"user","id":"alice"}')`); err != nil {
		t.Fatal(err)
	}
	requests := RequestAsReleased(t, database)
	for _, state := range []struct {
		name         string
		enter        func(testing.TB, *store.Store)
		role, other  string
		paused, held bool
	}{
		{"as released", AsReleased, store.OpenRole, store.RequestRole, true, false},
		{"as the key fill begins", AsTheKeyFillBegins, store.RequestRole, store.OpenRole, false, false},
		{"as filled", AsFilled, store.RequestRole, store.OpenRole, false, true},
	} {
		state.enter(t, database)
		var body string
		var project *string
		var paused bool
		if err := database.Pool.QueryRow(t.Context(), `select h.body, h.project_key, c.paused from handoffs h, key_fill_control c`).Scan(&body, &project, &paused); err != nil {
			t.Fatal(err)
		}
		if body != "Before the release." || paused != state.paused || (project != nil) != state.held || project != nil && *project != "STATE" {
			t.Errorf("%s the handoff reads %q with the key %v and the key fill is paused: %t; want its words, a key: %t, and paused: %t",
				state.name, body, project, paused, state.held, state.paused)
		}
		RequireRoleOf(t, requests, state.name, state.role)
		var roles RequestRoles
		if _, err := requests.Pool.Exec(roles.Watch(store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true}), "a read"), `select 1`); err != nil {
			t.Fatal(err)
		}
		if faults := roles.faults(state.other); len(faults) != 2 || !strings.HasPrefix(faults[0], "a read ran as "+state.role) {
			t.Errorf("control: %s the read counts as one of %s: %q", state.name, state.other, faults)
		}
	}
}

// TestARoleIsProvenByAReaderAlone: a request without a reader works as store.RequestRole in every state, so it neither
// proves nor refutes one, and a test whose requests all lack a reader has proven nothing.
func TestARoleIsProvenByAReaderAlone(t *testing.T) {
	t.Parallel()
	database := Open(t)
	requests := RequestAsReleased(t, database)
	var roles RequestRoles
	read := func(viewer store.Viewer) {
		t.Helper()
		if _, err := requests.Pool.Exec(roles.Watch(store.WithViewer(t.Context(), viewer), "a read"), `select 1`); err != nil {
			t.Fatal(err)
		}
	}
	read(store.Viewer{})
	for _, role := range []string{store.OpenRole, store.RequestRole} {
		if faults := roles.faults(role); len(faults) != 1 || !strings.HasPrefix(faults[0], "no request with a reader") {
			t.Errorf("after a read without a reader, %s has the faults %q, want that nothing is proven", role, faults)
		}
	}
	read(store.Viewer{Person: "alice", Open: true})
	if faults := roles.faults(store.OpenRole); len(faults) != 0 {
		t.Errorf("after a full member's read, %s has the faults %q, want none", store.OpenRole, faults)
	}
}

// keysBeforeRowSecurity are the columns with the name of a stored key that stood in the schema before row security, as
// the migrations of commit a1e28d8b4f2ccc2dbd8b499c16e89eaff108e5e7 made it. No later migration changes what stood then.
var keysBeforeRowSecurity = strings.Fields(`
	access_groups.owner agent_read_tokens.owner agent_tokens.owner agent_tokens.projects
	architecture_snapshots.project_key architecture_sources.project_key artifacts.project_key
	component_depends.project_key component_facts.project_key components.project_key core_outage_effects.project
	core_outage_items.project definitions.project delivery_rank_project_revisions.project_key
	embeddings.project_key events.project_key going_requests.project graph_nodes.parties graph_nodes.project_key
	issue_component_members.project_key issue_facts.project_key issue_facts_computed.project_key
	issue_filings.project_key issues.project_key legion_current.project legion_event_cursors.project
	legion_event_parts.project legion_observations.project legion_reads.project legion_settings.project
	meaning_vectors.project_key near_copy_checks.project_key priority_members.project_key
	project_access.project_key project_access_changes.owner project_controllers.project_key
	project_privacy_acks.project_key project_privacy_preparations.project_key project_rank_orders.project_key
	project_role_holder_marks.project_key projects.owner question_project_revisions.project_key
	related_checks.project_key repo_projects.project route_roster_session_projects.projects
	search_items.project_key search_term_stats.project_key search_term_totals.project_key
	search_text_versions.project_key session_projects.project_key session_reached_projects.project_key
	spec_check_results.project_key spec_check_run_reads.project_key spec_sources.project_key
	user_threads.project_key word_questions.project writing_check_events.project`)

// TestTheKeysTakenAwayAreThoseThatTheReleaseAdds holds TakeKeysAway to columns that the schema before row security
// lacks. A column that it has holds what the release before wrote, and an emptied one would be no state of production.
func TestTheKeysTakenAwayAreThoseThatTheReleaseAdds(t *testing.T) {
	t.Parallel()
	tables, err := emptiedKeys(context.Background(), Open(t).Pool)
	if err != nil {
		t.Fatal(err)
	}
	var emptied []string
	for _, table := range tables {
		for _, column := range table.columns {
			emptied = append(emptied, table.name+"."+column)
		}
	}
	for _, column := range emptied {
		if slices.Contains(keysBeforeRowSecurity, column) {
			t.Errorf("%s stands in the schema before row security, so TakeKeysAway may not empty it (keysHeldBefore)", column)
		}
	}
	for table, column := range keysHeldBefore {
		if !slices.Contains(keysBeforeRowSecurity, table+"."+column) {
			t.Errorf("keysHeldBefore names %s.%s, which the schema before row security lacks", table, column)
		}
	}
	for _, column := range []string{"comments.project_key", "messages.writer_project", "messages.recipient_decided", "search_records.maker_key"} {
		if !slices.Contains(emptied, column) {
			t.Errorf("TakeKeysAway leaves %s, a key of this release", column)
		}
	}
}
