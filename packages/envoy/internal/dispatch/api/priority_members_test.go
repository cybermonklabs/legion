package api

import (
	"errors"
	"regexp"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestThePriorityMembersTriggersKeepEveryColumnTheyCopy holds the writes the projection
// listens to and the exact status set covered by its in-flight index.
func TestThePriorityMembersTriggersKeepEveryColumnTheyCopy(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	// pg_trigger.tgtype stores the row, timing and event flags as a bit mask.
	const (
		row       = 1
		insert    = 4
		deleteRow = 8
		update    = 16
	)
	for _, want := range []struct {
		name, table string
		flags       int16
		columns     []string
	}{
		{"priority_members_issue_insert", "issues", row | insert, nil},
		{"priority_members_issue_parent", "issues", row | update, []string{"parent_key"}},
		{"priority_members_tuple", "priority_tuples", row | insert, nil},
		{"priority_members_issue_facts", "issues", row | update, []string{"claimed_by", "closed_at", "last_event_at", "last_event_at_seq", "last_seq", "project_key", "status"}},
		{"priority_members_issue_delete", "issues", row | deleteRow, nil},
	} {
		var flags int16
		var enabled string
		var columns []string
		err := database.Pool.QueryRow(ctx, `
			select t.tgtype, t.tgenabled::text, array(
				select a.attname::text from pg_attribute a
				where a.attrelid = t.tgrelid and a.attnum = any(t.tgattr)
				order by a.attname::text collate "C"
			)
			from pg_trigger t
			where t.tgrelid = $1::text::regclass and t.tgname = $2 and not t.tgisinternal
		`, want.table, want.name).Scan(&flags, &enabled, &columns)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			t.Errorf("missing trigger %s on %s", want.name, want.table)
		case err != nil:
			t.Errorf("read trigger %s on %s: %v", want.name, want.table, err)
		default:
			if flags != want.flags || (enabled != "O" && enabled != "A") {
				t.Errorf("trigger %s on %s: flags=%d enabled=%q, want an enabled AFTER ROW trigger with flags=%d", want.name, want.table, flags, enabled, want.flags)
			}
			if !slices.Equal(columns, want.columns) {
				t.Errorf("trigger %s on %s fires on columns %v, want %v", want.name, want.table, columns, want.columns)
			}
		}
	}

	var predicate *string
	err := database.Pool.QueryRow(ctx, `
		select pg_get_expr(indpred, indrelid) from pg_index
		where indrelid = 'issues'::regclass and indexrelid = to_regclass('issues_open_in_flight')
	`).Scan(&predicate)
	if errors.Is(err, pgx.ErrNoRows) {
		t.Error("missing index issues_open_in_flight on issues")
		return
	}
	if err != nil {
		t.Fatalf("read index issues_open_in_flight: %v", err)
	}
	if predicate == nil {
		t.Fatal("index issues_open_in_flight has no predicate")
	}
	// PostgreSQL deparses IN on text as = ANY over an array of text literals.
	match := regexp.MustCompile(`^\(\(closed_at IS NULL\) AND \(status = ANY \(ARRAY\[(.*)\]\)\)\)$`).FindStringSubmatch(*predicate)
	if match == nil {
		t.Fatalf("index issues_open_in_flight predicate = %s, want open issues in exactly %v", *predicate, model.IssueStatusesInFlight)
	}
	var statuses []string
	for _, literal := range regexp.MustCompile(`'([^']+)'::text`).FindAllStringSubmatch(match[1], -1) {
		statuses = append(statuses, literal[1])
	}
	slices.Sort(statuses)
	wantStatuses := slices.Clone(model.IssueStatusesInFlight)
	slices.Sort(wantStatuses)
	if !slices.Equal(statuses, wantStatuses) {
		t.Errorf("index issues_open_in_flight predicate = %s, want exactly the statuses %v", *predicate, wantStatuses)
	}
}
