//go:build !race

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// priorityMembersReadIndexes are the partial indexes of priority_members that the statements over
// the stored membership and its fields read the table through (migrations 20261207124300 to
// 20261207124304), one for each part of them: the open rows, the rows closed by their close, the
// rows whose newest-event pair names their last_seq by project, the rows whose pair does not, and
// the parked origins.
var priorityMembersReadIndexes = []string{
	"priority_members_open", "priority_members_closed", "priority_members_newest",
	"priority_members_unpaired", "priority_members_origins",
}

// TestThePrioritiesReadCountsPriorityMembersThroughItsPartialIndexes holds the two statements over
// the stored membership and its fields (priorityReadQuery, prioritySummaryQuery) to reading
// priority_members through priorityMembersReadIndexes alone, each read under one live priority.
// Postgres reads a partial index only for a query whose conditions imply its predicate, so a
// condition of the read that stops implying its index's predicate, as a change to
// model.IssueStatusesParked that priority_members_origins does not follow would, turns that part
// into a read of every row of the priority, which the plans of the corpus at ten times its members
// show in time (TestThePrioritiesReadAtTenTimesTheMembers) and which a build Job alone runs.
//
// On the small fixture of TestThePrioritiesReadAnswersAsTheMergeBaseAnswersAfterEachWrite with its
// fills done, each statement is planned with sequential scans off, under the generic plan a
// prepared statement settles on (explaintest.AnalyzedGenericPlan) and under the plan made for its
// values (explaintest.AnalyzedPlanUnder), with no project named and with one. The fixture's
// priority_members is one page, which the planner reads whole with sequential scans on whatever
// indexes exist, so with them off the plan shows which index each part's conditions reach
// (explaintest.AnalyzedPlan says the same of every small fixture). Every read of priority_members
// must be an index scan of one of priorityMembersReadIndexes whose Index Cond names priority_id,
// and the two statements must read each of them.
//
// Negative control: the read over the fields from issues (priorityReadIssuesQuery), whose
// `members` reads every row of the live priorities through priority_members_pkey, fails the check.
func TestThePrioritiesReadCountsPriorityMembersThroughItsPartialIndexes(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedSmallPriorityWriteFixture(t, handler, database)
	fillPriorityMembers(t, database)
	settleSpeedCorpus(t, database)
	ctx := context.Background()
	ids := livePriorityIDs(t, database)
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()

	read := map[string]bool{}
	for textNumber, text := range []struct {
		name, sql string
		control   bool
	}{
		{"priorityReadQuery", priorityReadQuery, false},
		{"prioritySummaryQuery", prioritySummaryQuery, false},
		{"priorityReadIssuesQuery", priorityReadIssuesQuery, true},
	} {
		for scopeNumber, projects := range [][]string{{}, {"CORE"}} {
			arguments := []any{ids, projects}
			parameters, literals := benchtime.PreparedArguments(t, text.name, arguments...)
			for _, plan := range []struct {
				name string
				plan json.RawMessage
			}{
				{"the generic plan", explaintest.AnalyzedGenericPlan(t, ctx, connection,
					fmt.Sprintf("members_indexes_%d_%d", textNumber, scopeNumber), text.sql, parameters, literals,
					"set local enable_seqscan = off")},
				{"the plan for its values", explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, text.sql,
					[]string{"set local enable_seqscan = off"}, arguments...)},
			} {
				subject := fmt.Sprintf("%s under %s with the projects %v", text.name, plan.name, projects)
				if text.control {
					explaintest.RequireControlFails(t, subject, "the control",
						"a read of every row of the live priorities from a read of each part's rows through its partial index", plan.plan,
						func(t testing.TB) {
							requirePriorityMembersReadThroughItsIndexes(t, plan.plan, subject, map[string]bool{})
						})
					continue
				}
				requirePriorityMembersReadThroughItsIndexes(t, plan.plan, subject, read)
			}
		}
	}
	for _, index := range priorityMembersReadIndexes {
		if !read[index] {
			t.Errorf("no plan of priorityReadQuery or prioritySummaryQuery reads %s, so the read does not use the index its migration builds for it", index)
		}
	}
}

// requirePriorityMembersReadThroughItsIndexes holds plan, an analyzed plan of subject, to reading
// priority_members through priorityMembersReadIndexes alone: each node that reads the table
// (explaintest.ScanReads, which reads a Bitmap Index Scan as a read of its bitmap heap scan's
// relation) is an Index Scan or Index Only Scan of one of them, or a Bitmap Heap Scan over such a
// bitmap, whose Index Cond names priority_id, the key each read is bounded by. It records each
// index it finds in read. Each failure names subject and prints the plan through t.Errorf, which is
// what a control reads (explaintest.RequireControlFails).
func requirePriorityMembersReadThroughItsIndexes(t testing.TB, plan json.RawMessage, subject string, read map[string]bool) {
	t.Helper()
	reads := 0
	for _, scan := range explaintest.ScanReads(t, plan) {
		if scan.Relation != "priority_members" {
			continue
		}
		node := scan.Node
		reads++
		if node.Type == "Bitmap Heap Scan" {
			continue
		}
		if !slices.Contains(priorityMembersReadIndexes, node.Index) {
			t.Errorf("%s reads priority_members by %s, want only a scan of one of %v:\n%s", subject, node, priorityMembersReadIndexes, plan)
			continue
		}
		if !strings.Contains(node.IndexCond, "priority_id") {
			t.Errorf("%s reads %s on `%s`, which names no priority_id, so it reads the rows of every priority, want the rows of the live ones:\n%s",
				subject, node, node.IndexCond, plan)
		}
		read[node.Index] = true
	}
	if reads == 0 {
		t.Errorf("%s reads priority_members in no node, so its plan shows nothing of how it reads the table:\n%s", subject, plan)
	}
}
