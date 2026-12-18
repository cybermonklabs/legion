//go:build twobuild

// The stored priority membership half of the two-build suite: priority_members, which this tree's
// migrations add with the triggers on its two sources and the fill's progress row, while the
// previous build, which holds no code that knows the table, writes those sources beside this build
// (twobuild_harness_test.go holds the harness every half starts its builds with).

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The previous build serves on this tree's schema, so its writes of an `advances` relation, of an
// issue's parent and of an issue's status and claim fire the triggers this tree's migrations put on
// priority_tuples and issues, in that build's own transactions, and priority_members follows them,
// the issue fields (20261206010100) and the chain of projects (20261218171509) it stores on each
// row included, although that build reads and writes no row of it. Through the previous build's
// routes the test asserts, retracts and asserts again, makes a child under a parent, moves an issue
// and its child down into a priority's tree and up out of it, and moves an issue's status, closes
// and reopens it, and claims and releases it. After each write the census
// (graphcensus.CensusPriorityMembers) reads zero differences, the fields and the chain each row
// stores included, the table holds the pairs the write leaves, and this build's
// GET /api/v1/priorities answers byte for byte what its walking text answers over the same
// database.
//
// Three processes of this build serve beside the previous build's. The first read the records of
// the membership's, the chains' and the fields' fills done at its first read of the priorities, and
// so reads the stored membership and its fields for its life (priorityMembersFilled,
// priorityMembersChainFilled, priorityMembersFieldsFilled). The second starts once the fields'
// record reads not done again and names as its migration's the id of a transaction the test holds
// open, which holds the second's boot fill of the fields back before its first batch, so that
// process reads the fields from issues for as long as the transaction is open. The third starts
// once the membership's record reads not done too, behind the same transaction, so it walks. The
// chains' record reads done throughout the writes, so each census compares every row's chain. A row
// the test writes into the table and no source holds moves the first two processes' answers and not
// the third's, and a status the test writes on a row and its issue does not hold moves the first's
// and not the second's: that is what says the three send the three texts.
//
// Last of the writes, the previous build appends to a member issue with nothing else, the case of
// a roll and of a rollback: an older build's append, then this build's read. The test holds that
// the appended event is the newest under its priority as the events give it, and that this build's
// read over the stored membership and its fields and its read that sends main's text both answer
// its created_at as the priority's newest_event_at, and prints
// `c-members-rollback: the previous build (<commit>) appended event <seq> to <issue> at <time>, …`.
//
// Then the fills: the previous build makes enough issues under the tree that a fill takes several
// batches, and a fourth process starts once the chains' record reads not done behind the same
// transaction, so that its boot fill of the chains waits for it, where the three others' ended at
// their boot on a record that read done. The test empties the table and sets the four fills'
// records (priority_members_fill, priority_members_fields_fill, priority_members_order_fill,
// priority_members_chain_fill) back to their start, which is what this tree's migrations leave over
// sources written before the triggers, and ends the transaction while the previous build writes
// each kind of source change in turn. The boot fills of the second, the third and the fourth
// process then run their batches, each of which the triggers of those writes wait for or go before,
// and once the four records read done with their cursors at or past the greatest key the store held
// when the fills could begin, so that each recomputed every issue, the census reads zero
// differences. The test logs how many of those writes were answered between the end of the
// transaction and the time the last record says its fill finished, and requires no count of them,
// since a fill can run all its batches between two writes.
//
// Its controls are this tree's migrations without the trigger that follows an update of issues'
// parent_key: the previous build's move of an issue down into the tree leaves the table without the
// issue and its child, and the census refuses it:
// `census: priority_members REFUSED (2 difference(s))`; and without the trigger that follows an
// update of an issue's fields (20261206010101): the previous build's status move of an issue under
// the first priority leaves its row with the status it had, and the census refuses it:
// `census: priority_members REFUSED (1 difference(s))`; and without the trigger that writes an
// append's newest-event pair onto its issue's rows (issues_priority_members_pair, 20261206010101):
// the previous build's first append to a member issue that no recompute of its transaction
// rewrites leaves the issue's rows with the pair they held, and the census refuses them, so the
// case of the append to a member issue is never reached.
func TestTwoBuildsKeepThePriorityMembersEqualToTheWalk(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 5)
	previous := builds.startPrevious(t, nil)
	stored := builds.startCurrent(t, nil)
	testwait.Until(t, "this build's boot fills of priority_members, of its fields, of its order and of its chains to record themselves done", func() (bool, bool) {
		done := priorityMembersFillDone(t, builds) && priorityMembersFieldsFillDone(t, builds) && priorityMembersOrderFillDone(t, builds) &&
			priorityMembersChainFillDone(t, builds)
		return done, done
	})
	// No request reached this process before this one, so this read is its first read of the
	// fills' records, which read done, and it keeps that answer for its life.
	getJSON(t, stored, "/api/v1/priorities", nil)

	older, olderID := olderTransaction(t, builds)
	// The order's record reads not done behind the open transaction too, so the boot fill of it in
	// each process started below waits for that transaction, and runs once the fills below begin.
	holdBehind(t, builds, olderID, "priority_members_order_fill")
	// The fields' record reads not done behind the open transaction and the membership's done, so
	// the second process reads the stored membership with the fields from issues.
	fromIssues := startBehind(t, builds, olderID, "priority_members_fields_fill", "/api/v1/priorities", priorityMembersFieldsFillDone)
	// The membership's record reads not done too, so the third process walks.
	walking := startBehind(t, builds, olderID, "priority_members_fill", "/api/v1/priorities", priorityMembersFillDone)
	t.Logf("three processes of the %s serve beside the %s: one reads the stored membership and its fields, one the stored membership with the fields from issues, and one walks, while transaction %s holds their fills back",
		builds.currentName(), builds.previousName(), olderID)

	project := uniqueProjectKey(t, "MEMB")
	previous.createProject(t, project, "Two builds' priority members")
	first, second := strings.ToLower(project)+"-first", strings.ToLower(project)+"-second"
	for _, id := range []string{first, second} {
		previous.call(t, http.MethodPost, "/api/v1/priorities", jsonBody(t, map[string]string{"id": id, "title": "Priority " + id}), http.StatusCreated)
	}
	write := func(w sourceWrite) []byte {
		t.Helper()
		answer, err := w.send(previous)
		if err != nil {
			t.Fatalf("through the %s: %v", builds.previousName(), err)
		}
		return answer
	}
	issue := func(title, parent string) string {
		t.Helper()
		return issueKeyOf(t, write(newIssue(project, title, parent)))
	}
	a := issue("The root", "")
	b := issue("The root's child", a)
	c := issue("The root's grandchild", b)
	d := issue("The root that moves", "")
	e := issue("The child of the root that moves", d)
	q := issue("Work in flight under no priority", "")
	for _, key := range []string{b, q} {
		write(sourceWrite{what: "move " + key + " in flight", method: http.MethodPatch, path: "/api/v1/issues/" + key,
			body: map[string]string{"status": "in_progress"}, status: http.StatusOK})
	}

	targets := []string{"", "project=" + project, "summary=true"}
	priorities := []string{first, second}
	check := func(after string, want ...string) {
		t.Helper()
		requirePriorityMembersEqualTheWalk(t, builds, after)
		requirePriorityMemberRows(t, builds, after, priorities, want...)
		requireTheStoredReadAnswersAsTheWalk(t, stored, walking, after, targets)
		requireTheStoredReadAnswersAsTheWalk(t, fromIssues, walking, after, targets)
	}

	// The three processes send the three texts: a pair the table holds and no source does counts q
	// under the first priority in both stored reads and not in the walk.
	if _, err := builds.database.Pool.Exec(ctx,
		`insert into priority_members (priority_id, issue_key, own, inherited) values ($1, $2, true, false)`, first, q); err != nil {
		t.Fatalf("write a pair no source holds into priority_members: %v", err)
	}
	for _, target := range []string{"", "summary=true"} {
		path := "/api/v1/priorities?" + target
		for _, read := range []*dispatchProcess{stored, fromIssues} {
			if read := readStoredAndWalked(t, read, walking, path, "the test wrote a pair no source holds"); read.stored == read.walked {
				t.Fatalf("with (%s, %s) in priority_members and in no source, GET %s answers the same from a stored read and the walk of the %s, so neither the stored read nor the walk is shown:\n%.800s",
					first, q, path, builds.currentName(), read.stored)
			}
		}
	}
	if _, err := builds.database.Pool.Exec(ctx, `delete from priority_members where priority_id = $1 and issue_key = $2`, first, q); err != nil {
		t.Fatalf("take the pair no source holds out of priority_members: %v", err)
	}

	check("the previous build's creates")
	write(stateAdvances(a, first))
	check("the previous build asserts "+first+" on "+a,
		member(first, a, true, false), member(first, b, false, true), member(first, c, false, true))
	n := issue("A child made under the grandchild", c)
	check("the previous build makes "+n+" under "+c,
		member(first, a, true, false), member(first, b, false, true), member(first, c, false, true), member(first, n, false, true))
	write(moveUnder(d, c))
	check("the previous build moves "+d+" down under "+c,
		member(first, a, true, false), member(first, b, false, true), member(first, c, false, true), member(first, n, false, true),
		member(first, d, false, true), member(first, e, false, true))
	write(stateAdvances(b, first))
	check("the previous build asserts "+first+" on "+b+" below "+a+"'s",
		member(first, a, true, false), member(first, b, true, true), member(first, c, false, true), member(first, n, false, true),
		member(first, d, false, true), member(first, e, false, true))
	write(stateAdvances(e, second))
	check("the previous build asserts "+second+" on "+e,
		member(first, a, true, false), member(first, b, true, true), member(first, c, false, true), member(first, n, false, true),
		member(first, d, false, true), member(first, e, false, true), member(second, e, true, false))
	write(moveUnder(d, ""))
	check("the previous build moves "+d+" up to the root",
		member(first, a, true, false), member(first, b, true, true), member(first, c, false, true), member(first, n, false, true),
		member(second, e, true, false))
	write(stateAdvances(a))
	check("the previous build retracts "+first+" on "+a,
		member(first, b, true, false), member(first, c, false, true), member(first, n, false, true), member(second, e, true, false))
	write(stateAdvances(b))
	check("the previous build retracts "+first+" on "+b, member(second, e, true, false))
	write(stateAdvances(a, first))
	held := []string{member(first, a, true, false), member(first, b, false, true), member(first, c, false, true), member(first, n, false, true),
		member(second, e, true, false)}
	check("the previous build asserts "+first+" on "+a+" again", held...)

	// The first and the second process send two texts: a status that b's row stores and b does not
	// hold moves the read over the stored fields, which counts b in that status, and not the read
	// over the fields from issues.
	if _, err := builds.database.Pool.Exec(ctx,
		`update priority_members set status = 'icebox' where priority_id = $1 and issue_key = $2`, first, b); err != nil {
		t.Fatalf("write a status b does not hold on its row of priority_members: %v", err)
	}
	if read := readStoredAndWalked(t, stored, fromIssues, "/api/v1/priorities", "the test wrote a status b does not hold on its row"); read.stored == read.walked {
		t.Fatalf("with (%s, %s) stored as icebox and %s in progress, GET /api/v1/priorities answers the same from the read over the stored fields and the read over the fields from issues, so neither is shown:\n%.800s",
			first, b, b, read.stored)
	}
	if _, err := builds.database.Pool.Exec(ctx, `
		update priority_members m set status = i.status from issues i
		where m.priority_id = $1 and m.issue_key = $2 and i.key = m.issue_key`, first, b); err != nil {
		t.Fatalf("write b's own status back on its row of priority_members: %v", err)
	}
	check("the test wrote b's own status back on its row", held...)

	// The previous build moves the fields of c, under the first priority, in each way a person or
	// a session does, and the trigger of 20261206010101 keeps its row in each of its transactions.
	// Each write appends an event to c, whose newest-event pair the previous build writes on c's
	// issues row alone, and the pair's trigger writes it on c's row too.
	for _, w := range []sourceWrite{
		moveStatus(c, "in_progress"),
		moveStatus(c, "done"),
		moveStatus(c, "todo"),
		{what: "claim " + c, method: http.MethodPost, path: "/api/v1/issues/" + c + "/claim", body: map[string]any{}, status: http.StatusOK},
		{what: "release " + c, method: http.MethodDelete, path: "/api/v1/issues/" + c + "/claim", body: map[string]any{}, status: http.StatusOK},
	} {
		write(w)
		check("the previous build's "+w.what, held...)
	}

	// The case of a roll and of a rollback: the previous build appends to an issue under a
	// priority, as it does beside this build in a roll and alone after a rollback. It appends to n
	// with nothing else, a new title, which writes n's last_seq and newest-event pair on its issues
	// row and nothing of priority_members, and the pair's trigger writes them onto n's row. So this
	// build's read over the stored membership and its fields answers that event as the newest under
	// the first priority, byte for byte as main's text, which the second process sends, and the walk
	// answer (check), and as the events give it (requireTheNewestEventIsTheAppended).
	appendToN := sourceWrite{what: "append to " + n, method: http.MethodPatch, path: "/api/v1/issues/" + n,
		body: map[string]string{"title": "A child made under the grandchild, retitled"}, status: http.StatusOK}
	write(appendToN)
	check("the previous build's "+appendToN.what, held...)
	requireTheNewestEventIsTheAppended(t, builds, stored, fromIssues, first, n)

	// Enough issues that the fill takes several batches (store.PriorityMembersBatch), so the
	// previous build's writes can land between them: the previous build makes them under c, which
	// advances the first priority through a, and under e, which states the second itself.
	seeded := 2*store.PriorityMembersBatch + store.PriorityMembersBatch/2
	makeIssuesForTheFill(t, builds, previous, project, seeded, [2]string{c, e})
	madeMany := fmt.Sprintf("the previous build makes %d issues under %s and %s", seeded, c, e)
	requirePriorityMembersEqualTheWalk(t, builds, madeMany)
	requireTheStoredReadAnswersAsTheWalk(t, stored, walking, madeMany, targets)
	requireTheStoredReadAnswersAsTheWalk(t, fromIssues, walking, madeMany, targets)

	// The fills, over sources the table holds nothing of, while the previous build writes: the
	// fourth process starts behind the open transaction with the chains' record not done, so its
	// boot fill of the chains waits for that transaction, and the four records are set back to
	// their start, behind it, as this tree's migrations leave them over sources and rows written
	// before the triggers.
	startBehind(t, builds, olderID, "priority_members_chain_fill", "/api/v1/priorities", priorityMembersChainFillDone)
	fills := []string{"priority_members_fill", "priority_members_fields_fill", "priority_members_order_fill", "priority_members_chain_fill"}
	emptyForTheFill(t, builds, "priority_members", fills, graphcensus.CensusPriorityMembers)
	fillWhilePreviousWrites(t, builds, previous, []sourceWrite{
		stateAdvances(a, first, second),
		moveUnder(d, c),
		moveStatus(c, "in_progress"),
		newIssue(project, "A child made while the fill runs", b),
		moveStatus(c, "todo"),
		moveUnder(d, ""),
		stateAdvances(a, first),
	}, older, olderID, fills, func(t *testing.T, builds *twoBuilds) bool {
		return priorityMembersFillDone(t, builds) && priorityMembersFieldsFillDone(t, builds) && priorityMembersOrderFillDone(t, builds) &&
			priorityMembersChainFillDone(t, builds)
	})
	requirePriorityMembersEqualTheWalk(t, builds, "the fill, while the previous build wrote")
}

// sourceWrite is one write through a build's routes: what it is, the request, and the status it is
// answered with.
type sourceWrite struct {
	what         string
	method, path string
	body         any
	status       int
}

// send sends the write to p as the test's login and answers the body p answers it with, or why it
// was not answered with its status. It does not fail the test, so a goroutine may call it.
func (w sourceWrite) send(p *dispatchProcess) ([]byte, error) {
	body, err := json.Marshal(w.body)
	if err != nil {
		return nil, fmt.Errorf("%s: encode the body: %w", w.what, err)
	}
	answer, err := p.trySend(w.method, w.path, string(body), asUser(dispatchTestLogin))
	if err != nil {
		return nil, fmt.Errorf("%s: %s %s: %w", w.what, w.method, w.path, err)
	}
	if answer.status != w.status {
		return nil, fmt.Errorf("%s: %s %s: status %d, want %d: %s", w.what, w.method, w.path, answer.status, w.status, answer.body)
	}
	return answer.body, nil
}

// newIssue makes an issue of project titled title, under parent where parent is not empty, that
// states each of advances as its own where any is given (POST /api/v1/issues).
func newIssue(project, title, parent string, advances ...string) sourceWrite {
	body := map[string]any{"project": project, "title": title, "force": true}
	if parent != "" {
		body["parent"] = parent
	}
	if len(advances) > 0 {
		body["advances"] = advances
	}
	return sourceWrite{what: "make " + title, method: http.MethodPost, path: "/api/v1/issues", body: body, status: http.StatusCreated}
}

// stateAdvances writes the issue's own `advances` relations as priorities (PATCH
// /api/v1/issues/{key}). It carries no revision, so it asserts or retracts one relation.
func stateAdvances(issue string, priorities ...string) sourceWrite {
	return sourceWrite{what: fmt.Sprintf("state %s's own advances as %q", issue, priorities), method: http.MethodPatch,
		path: "/api/v1/issues/" + issue, body: map[string][]string{"advances": append([]string{}, priorities...)}, status: http.StatusOK}
}

// moveUnder moves the issue under parent, or to the root where parent is empty (PATCH
// /api/v1/issues/{key}).
func moveUnder(issue, parent string) sourceWrite {
	var to any
	if parent != "" {
		to = parent
	}
	return sourceWrite{what: fmt.Sprintf("move %s under %q", issue, parent), method: http.MethodPatch,
		path: "/api/v1/issues/" + issue, body: map[string]any{"parent": to}, status: http.StatusOK}
}

// issueKeyOf is the key of the issue a create answered.
func issueKeyOf(t *testing.T, created []byte) string {
	t.Helper()
	var issue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(created, &issue); err != nil || issue.Key == "" {
		t.Fatalf("read the key of a created issue: %v: %s", err, created)
	}
	return issue.Key
}

// member is a row of priority_members as requirePriorityMemberRows prints it.
func member(priority, issue string, own, inherited bool) string {
	return fmt.Sprintf("%s %s own=%t inherited=%t", priority, issue, own, inherited)
}

// priorityMembersFillDone is whether the fill's record reads done (store.PriorityMembersFillDone).
func priorityMembersFillDone(t *testing.T, builds *twoBuilds) bool {
	t.Helper()
	done, err := builds.database.PriorityMembersFillDone(context.Background())
	if err != nil {
		t.Fatalf("read the fill of priority_members: %v", err)
	}
	return done
}

// priorityMembersFieldsFillDone is whether the record of the fill of the values priority_members
// stores reads done (store.PriorityMembersFieldsFillDone).
func priorityMembersFieldsFillDone(t *testing.T, builds *twoBuilds) bool {
	t.Helper()
	done, err := builds.database.PriorityMembersFieldsFillDone(context.Background())
	if err != nil {
		t.Fatalf("read the fill of the fields of priority_members: %v", err)
	}
	return done
}

// priorityMembersOrderFillDone is whether the record of the fill of the rank and the creation time
// priority_members stores reads done (store.PriorityMembersOrderFillDone).
func priorityMembersOrderFillDone(t *testing.T, builds *twoBuilds) bool {
	t.Helper()
	done, err := builds.database.PriorityMembersOrderFillDone(context.Background())
	if err != nil {
		t.Fatalf("read the fill of the order of priority_members: %v", err)
	}
	return done
}

// priorityMembersChainFillDone is whether the record of the fill of the chains of projects
// priority_members stores reads done (store.PriorityMembersChainFillDone).
func priorityMembersChainFillDone(t *testing.T, builds *twoBuilds) bool {
	t.Helper()
	done, err := builds.database.PriorityMembersChainFillDone(context.Background())
	if err != nil {
		t.Fatalf("read the fill of the chains of priority_members: %v", err)
	}
	return done
}

// moveStatus moves the issue to status (PATCH /api/v1/issues/{key}).
func moveStatus(issue, status string) sourceWrite {
	return sourceWrite{what: fmt.Sprintf("move %s to %s", issue, status), method: http.MethodPatch,
		path: "/api/v1/issues/" + issue, body: map[string]string{"status": status}, status: http.StatusOK}
}

// olderTransaction opens a transaction on a connection of its own and takes a transaction id in
// it, and answers the transaction and that id. The fills of priority_members, of the fields it
// stores, of the order it stores, of the chains it stores and of issue_resolved each wait, before
// their first batch, for every transaction at or below the id their record names as the
// migration's (store.CursorFill.Run), so with this id in a record that fill waits until this
// transaction ends. The test's end closes the connection, which ends the transaction.
func olderTransaction(t *testing.T, builds *twoBuilds) (pgx.Tx, string) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, builds.database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect for a transaction older than the fill's record: %v", err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a transaction older than the fill's record: %v", err)
	}
	var id string
	if err := tx.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&id); err != nil {
		t.Fatalf("take a transaction id: %v", err)
	}
	return tx, id
}

// censusReport is a census of a stored projection against the walk over its sources, as
// graphcensus answers it (graphcensus.PriorityMembersReport, graphcensus.IssueResolvedReport).
type censusReport interface {
	Equal() bool
	Write(io.Writer)
}

// takeCensus takes census over builds' database and answers whether the table equals its walk,
// and the census's lines. what names the table, for a failure to take it.
func takeCensus[P censusReport](t *testing.T, builds *twoBuilds, what string, census func(context.Context, *store.Store) (P, error)) (bool, string) {
	t.Helper()
	report, err := census(context.Background(), builds.database)
	if err != nil {
		t.Fatalf("take the census of %s: %v", what, err)
	}
	var lines strings.Builder
	report.Write(&lines)
	return report.Equal(), lines.String()
}

// requireCensusEqualTheWalk answers a helper that takes census, the census of table against the
// walk over its sources, and fails the test with the census's lines unless it reads zero
// differences.
func requireCensusEqualTheWalk[P censusReport](table string, census func(context.Context, *store.Store) (P, error)) func(*testing.T, *twoBuilds, string) {
	return func(t *testing.T, builds *twoBuilds, after string) {
		t.Helper()
		equal, lines := takeCensus(t, builds, table+" after "+after, census)
		if !equal {
			t.Fatalf("after %s, %s is not the walk over its sources:\n%s", after, table, lines)
		}
		t.Logf("after %s:\n%s", after, lines)
	}
}

// requirePriorityMembersEqualTheWalk holds priority_members to its walk
// (graphcensus.CensusPriorityMembers), and requireIssueResolvedEqualTheWalk issue_resolved to its
// walks (graphcensus.CensusIssueResolved).
var (
	requirePriorityMembersEqualTheWalk = requireCensusEqualTheWalk("priority_members", graphcensus.CensusPriorityMembers)
	requireIssueResolvedEqualTheWalk   = requireCensusEqualTheWalk("issue_resolved", graphcensus.CensusIssueResolved)
)

// startWalkingBeside sets the record of a projection's fill (table) back to not done, behind a
// transaction the test holds open (olderTransaction), and starts a second process of this build,
// which then walks for as long as that transaction is open (startBehind). It answers the process,
// the transaction and its id. done reads whether the record reads done.
func startWalkingBeside(t *testing.T, builds *twoBuilds, table, path string, done func(*testing.T, *twoBuilds) bool) (*dispatchProcess, pgx.Tx, string) {
	t.Helper()
	older, olderID := olderTransaction(t, builds)
	return startBehind(t, builds, olderID, table, path, done), older, olderID
}

// startBehind sets the record of a fill (table) back to not done, behind the transaction whose id
// is olderID (olderTransaction, holdBehind), and starts another process of this build, whose boot
// fill of that record then waits for the transaction, so the process reads as it does before that
// fill for as long as the transaction is open. It answers the process once its first read of path
// has read the record. done reads whether the record reads done.
func startBehind(t *testing.T, builds *twoBuilds, olderID, table, path string, done func(*testing.T, *twoBuilds) bool) *dispatchProcess {
	t.Helper()
	holdBehind(t, builds, olderID, table)
	process := builds.executable.start(t, builds.databaseURL(t), builds.options(nil))
	waitTwoBuildHealthy(t, process)
	// The fill's record reads not done behind the open transaction. No request reached the process
	// before the read below, so that read is its first read of the record; the record still reads
	// not done after it, so it answered not done.
	getJSON(t, process, path, nil)
	if done(t, builds) {
		t.Fatalf("the %s record reads done after the new process's first read of %s, while transaction %s holds the fill back, so that process may read what that fill writes", table, path, olderID)
	}
	return process
}

// holdBehind sets the record of a fill (table) back to not done, behind the transaction whose id is
// olderID (olderTransaction): the boot fill of that record in every process started after it waits
// for the transaction.
func holdBehind(t *testing.T, builds *twoBuilds, olderID, table string) {
	t.Helper()
	if _, err := builds.database.Pool.Exec(context.Background(),
		`update `+table+` set done = false, completed_at = null, migration_xid = $1::xid8`, olderID); err != nil {
		t.Fatalf("set the %s record back to not done, behind transaction %s: %v", table, olderID, err)
	}
}

// makeIssuesForTheFill makes seeded issues of project through the previous build, eight at a time,
// the even ones under parents[0] and the odd ones under parents[1], so that the fill takes several
// batches and the previous build's writes can land between them.
func makeIssuesForTheFill(t *testing.T, builds *twoBuilds, previous *dispatchProcess, project string, seeded int, parents [2]string) {
	t.Helper()
	const makers = 8
	made := make(chan error, makers)
	for maker := range makers {
		go func() {
			for i := maker; i < seeded; i += makers {
				if _, err := newIssue(project, fmt.Sprintf("Made for the fill %d", i), parents[i%2]).send(previous); err != nil {
					made <- err
					return
				}
			}
			made <- nil
		}()
	}
	for range makers {
		if err := testwait.Receive(t, "the previous build's creates of the issues the fill reads", made); err != nil {
			t.Fatalf("through the %s: %v", builds.previousName(), err)
		}
	}
}

// emptyForTheFill empties table, sets the records of its fills (fillTables) back to their start,
// which is what this tree's migrations leave over sources written before the triggers, and fails
// the test unless the emptied table then differs from its walk (census), so that the fills have
// rows to write.
func emptyForTheFill[P censusReport](t *testing.T, builds *twoBuilds, table string, fillTables []string, census func(context.Context, *store.Store) (P, error)) {
	t.Helper()
	ctx := context.Background()
	if _, err := builds.database.Pool.Exec(ctx, `delete from `+table); err != nil {
		t.Fatalf("empty %s: %v", table, err)
	}
	for _, fillTable := range fillTables {
		if _, err := builds.database.Pool.Exec(ctx, `update `+fillTable+` set cursor = '', done = false, completed_at = null`); err != nil {
			t.Fatalf("set the %s record back to its start: %v", fillTable, err)
		}
	}
	equal, emptied := takeCensus(t, builds, "the emptied "+table, census)
	if equal {
		t.Fatalf("the emptied %s already equals the walk, so the fill has nothing to write:\n%s", table, emptied)
	}
	t.Logf("before the fill:\n%s", emptied)
}

// fillWhilePreviousWrites runs the fills whose records are fillTables while the previous build
// writes each of cycle in turn, round and round. The boot fills of the processes started behind
// older (startBehind) wait for it, so the test ends older once two writes are answered; each fill
// then runs its batches, each of which the triggers of those writes wait for or go before, and
// records itself done (done reads whether every record does). The writes go on for two more
// answers and stop, and the test fails unless each record's cursor is at or past the greatest key
// the store held when the fills could begin, so that each recomputed every issue. It logs how many
// of the writes were answered before the fills could begin, while they ran and after the last
// finished, and requires no count of them, since a fill can run all its batches between two
// writes.
func fillWhilePreviousWrites(t *testing.T, builds *twoBuilds, previous *dispatchProcess, cycle []sourceWrite, older pgx.Tx, olderID string, fillTables []string, done func(*testing.T, *twoBuilds) bool) {
	t.Helper()
	ctx := context.Background()
	var (
		written atomic.Int64
		// writtenAt is when each write was answered. Only the writer appends to it, and the test
		// reads it once the writer has ended.
		writtenAt []time.Time
	)
	stopWriting := make(chan struct{})
	writerEnded := make(chan error, 1)
	go func() {
		for i := 0; ; i++ {
			select {
			case <-stopWriting:
				writerEnded <- nil
				return
			default:
			}
			if _, err := cycle[i%len(cycle)].send(previous); err != nil {
				writerEnded <- err
				return
			}
			writtenAt = append(writtenAt, time.Now())
			written.Add(1)
		}
	}()
	writing := func(what string, holds func() bool) {
		t.Helper()
		testwait.Until(t, what, func() (int64, bool) {
			select {
			case err := <-writerEnded:
				t.Fatalf("the %s's writes stopped before %s: %v", builds.previousName(), what, err)
			default:
			}
			return written.Load(), holds()
		})
	}
	writing("two writes of the previous build before the fill begins", func() bool { return written.Load() >= 2 })
	// The issues the store holds before the fill can begin: a pass that recomputes each of them ends
	// with its cursor at or past the greatest of their keys, in the order the fill reads them.
	var lastBefore string
	if err := builds.database.Pool.QueryRow(ctx, `select max(key) from issues`).Scan(&lastBefore); err != nil {
		t.Fatalf("read the greatest issue key before the fill: %v", err)
	}
	from := time.Now()
	if err := older.Commit(ctx); err != nil {
		t.Fatalf("end transaction %s, which holds the fill back: %v", olderID, err)
	}
	writing("the fills of "+strings.Join(fillTables, " and ")+" to record themselves done", func() bool { return done(t, builds) })
	atDone := written.Load()
	writing("two writes of the previous build after the fill finished", func() bool { return written.Load() >= atDone+2 })
	close(stopWriting)
	if err := testwait.Receive(t, "the previous build's writes to stop", writerEnded); err != nil {
		t.Fatalf("the %s's writes: %v", builds.previousName(), err)
	}
	var to time.Time
	for _, fillTable := range fillTables {
		var cursor string
		var completed time.Time
		var passed bool
		if err := builds.database.Pool.QueryRow(ctx,
			`select cursor, completed_at, cursor >= $1 from `+fillTable, lastBefore).Scan(&cursor, &completed, &passed); err != nil {
			t.Fatalf("read the %s record once it reads done: %v", fillTable, err)
		}
		if !passed {
			t.Errorf("the fill whose record is %s recorded itself done with its cursor at %q, before %q, the greatest key of the issues the store held when it began, so it did not recompute every issue", fillTable, cursor, lastBefore)
		}
		if completed.After(to) {
			to = completed
		}
		t.Logf("the fill whose record is %s could begin at %s and recorded itself done at %s with its cursor at %q, at or past %q, the greatest issue key when it could begin",
			fillTable, from.Format(time.RFC3339Nano), completed.Format(time.RFC3339Nano), cursor, lastBefore)
	}
	var before, during, after int
	for _, at := range writtenAt {
		switch {
		case at.Before(from):
			before++
		case at.After(to):
			after++
		default:
			during++
		}
	}
	t.Logf("the %s's writes were answered %d before the fills could begin, %d while they ran and %d after the last finished",
		builds.previousName(), before, during, after)
}

// requirePriorityMemberRows fails the test unless priority_members holds exactly want of the
// priorities (member), in any order.
func requirePriorityMemberRows(t *testing.T, builds *twoBuilds, after string, priorities []string, want ...string) {
	t.Helper()
	rows, err := builds.database.Pool.Query(context.Background(),
		`select priority_id, issue_key, own, inherited from priority_members where priority_id = any($1::text[])`, priorities)
	if err != nil {
		t.Fatalf("read priority_members after %s: %v", after, err)
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var priority, issue string
		var own, inherited bool
		err := row.Scan(&priority, &issue, &own, &inherited)
		return member(priority, issue, own, inherited), err
	})
	if err != nil {
		t.Fatalf("read priority_members after %s: %v", after, err)
	}
	slices.Sort(held)
	want = slices.Clone(want)
	slices.Sort(want)
	if !slices.Equal(held, want) {
		t.Fatalf("after %s, priority_members holds %q, want %q", after, held, want)
	}
}

// storedAndWalked is one path read from each of this build's two processes.
type storedAndWalked struct{ stored, walked string }

// readStoredAndWalked reads path from walking, then from stored, then from walking again, until
// the two reads of walking answer the same, and answers the read of each process between them. A
// process's work in the background can append an event between two reads, which moves the newest
// event under a priority, and two equal walks around the stored read say that nothing the read
// answers moved while it was taken.
func readStoredAndWalked(t *testing.T, stored, walking *dispatchProcess, path, after string) storedAndWalked {
	t.Helper()
	return testwait.Until(t, "two equal reads of "+path+" by the walking process around one by the storing process, after "+after,
		func() (storedAndWalked, bool) {
			walked := getJSON(t, walking, path, nil)
			read := storedAndWalked{stored: string(getJSON(t, stored, path, nil)), walked: string(walked)}
			return read, bytes.Equal(walked, getJSON(t, walking, path, nil))
		})
}

// requireTheStoredReadAnswersAsTheWalk fails the test unless stored's GET /api/v1/priorities
// answers each of targets byte for byte as walking's does (readStoredAndWalked).
func requireTheStoredReadAnswersAsTheWalk(t *testing.T, stored, walking *dispatchProcess, after string, targets []string) {
	t.Helper()
	for _, target := range targets {
		path := "/api/v1/priorities?" + target
		if read := readStoredAndWalked(t, stored, walking, path, after); read.stored != read.walked {
			t.Errorf("after %s, GET %s over the stored membership answers %d bytes, want the walk's %d byte for byte:\n%.800s\nwant\n%.800s",
				after, path, len(read.stored), len(read.walked), read.stored, read.walked)
		}
	}
}

// newestMemberEvent is the newest event under a priority as the events give it: of the event of
// last_seq of each issue priority_members holds a row of under the priority, the one with the
// greatest created_at, which is main's rule for a priority's newest_event_at.
type newestMemberEvent struct {
	issue string
	seq   int64
	at    time.Time
}

func (e newestMemberEvent) same(other newestMemberEvent) bool {
	return e.issue == other.issue && e.seq == other.seq && e.at.Equal(other.at)
}

// requireTheNewestEventIsTheAppended fails the test unless appended's event of last_seq, which the
// previous build appended last, is the newest event under priority as the events give it
// (newestMemberEvent), and unless this build's read over the stored membership and its fields
// (stored) and its read over the fields from issues, which sends main's text (fromIssues), each
// answer that event's created_at as the priority's newest_event_at. The census before it held the
// rows of priority_members equal to the walk, so the members read from that table are the walk's.
// It reads the events before and after the two reads and keeps a reading where both agree, since a
// process's work in the background can append an event between them. It prints the line
// c-members-rollback's run reads.
func requireTheNewestEventIsTheAppended(t *testing.T, builds *twoBuilds, stored, fromIssues *dispatchProcess, priority, appended string) {
	t.Helper()
	ctx := context.Background()
	readEvents := func() newestMemberEvent {
		var newest newestMemberEvent
		if err := builds.database.Pool.QueryRow(ctx, `
			select i.key, e.seq, e.created_at
			from priority_members m
			join issues i on i.key = m.issue_key
			join events e on e.issue_key = i.key and e.seq = i.last_seq
			where m.priority_id = $1
			order by e.created_at desc, i.key collate "C"
			limit 1`, priority).Scan(&newest.issue, &newest.seq, &newest.at); err != nil {
			t.Fatalf("read the newest event under %s from the events: %v", priority, err)
		}
		return newest
	}
	type answered struct {
		at    time.Time
		found bool
	}
	answer := func(p *dispatchProcess) answered {
		var read struct {
			Priorities []struct {
				ID   string `json:"id"`
				Work struct {
					NewestEventAt *time.Time `json:"newest_event_at"`
				} `json:"work"`
			} `json:"priorities"`
		}
		getJSON(t, p, "/api/v1/priorities", &read)
		for _, row := range read.Priorities {
			if row.ID == priority && row.Work.NewestEventAt != nil {
				return answered{at: *row.Work.NewestEventAt, found: true}
			}
		}
		return answered{}
	}
	type reading struct {
		events             newestMemberEvent
		stored, fromIssues answered
	}
	got := testwait.Until(t, "two equal reads of the newest event under "+priority+" around one read of each process",
		func() (reading, bool) {
			before := readEvents()
			r := reading{stored: answer(stored), fromIssues: answer(fromIssues)}
			r.events = readEvents()
			return r, r.events.same(before)
		})
	if got.events.issue != appended {
		t.Fatalf("after the %s's append to %s, the newest event under %s is %s's event %d at %s, want %s's: the case reads no append of the previous build",
			builds.previousName(), appended, priority, got.events.issue, got.events.seq, got.events.at.UTC().Format(time.RFC3339Nano), appended)
	}
	for _, read := range []struct {
		what string
		answered
	}{
		{"this build's read over the stored membership and its fields", got.stored},
		{"this build's read over the fields from issues, main's text", got.fromIssues},
	} {
		if !read.found || !read.at.Equal(got.events.at) {
			t.Fatalf("after the %s's append to %s, %s answers %s's newest_event_at %s (found %t), want %s, the created_at of %s's event %d",
				builds.previousName(), appended, read.what, priority, read.at.UTC().Format(time.RFC3339Nano), read.found,
				got.events.at.UTC().Format(time.RFC3339Nano), appended, got.events.seq)
		}
	}
	t.Logf("c-members-rollback: the %s appended event %d to %s at %s, the newest under %s; this build's read over the stored membership and its fields answers it, as main's text does",
		builds.previousName(), got.events.seq, appended, got.events.at.UTC().Format(time.RFC3339Nano), priority)
}
