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

// The previous build serves on this tree's schema, so its writes of an `advances` relation and of
// an issue's parent fire the triggers this tree's migrations put on priority_tuples and issues, in
// that build's own transactions, and priority_members follows them although that build reads and
// writes no row of it. Through the previous build's routes the test asserts, retracts and asserts
// again, makes a child under a parent, and moves an issue and its child down into a priority's tree
// and up out of it. After each write the census (graphcensus.CensusPriorityMembers) reads zero
// differences, the table holds the pairs the write leaves, and this build's GET /api/v1/priorities
// answers byte for byte what its walking text answers over the same database.
//
// Two processes of this build serve beside the previous build's. The first read the fill's record
// done at its first read of the priorities, and so reads the stored membership for its life
// (priorityMembersFilled). The second starts once the record reads not done again and names as the
// migration's the id of a transaction the test holds open, which holds the second's boot fill back
// before its first batch, so that process walks for as long as the transaction is open. A row the
// test writes into the table and no source holds moves the first process's answer and not the
// second's: that is what says the two send the two texts.
//
// Then the fill: the previous build makes enough issues under the tree that the fill takes several
// batches, and the test empties the table and sets the fill's record back to its start, which is
// what this tree's migrations leave over sources written before the triggers, and ends the
// transaction while the previous build writes each kind of source change in turn. The second
// process's boot fill then runs its batches, each of which the triggers of those writes wait for or
// go before, and once its record (priority_members_fill) reads done with its cursor at or past the
// greatest key the store held when the fill could begin, so that it recomputed every issue, the
// census reads zero differences. The test logs how many of those writes were answered between the
// end of the transaction and the time the record says the fill finished, and requires no count of
// them, since the fill can run all its batches between two writes.
//
// Its control is this tree's migrations without the trigger that follows an update of issues'
// parent_key: the previous build's move of an issue down into the tree leaves the table without the
// issue and its child, and the census refuses it:
// `census: priority_members REFUSED (2 difference(s))`.
func TestTwoBuildsKeepThePriorityMembersEqualToTheWalk(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 3)
	ctx := context.Background()
	builds := newTwoBuilds(t)
	previous := builds.startPrevious(t, nil)
	stored := builds.startCurrent(t, nil)
	testwait.Until(t, "this build's boot fill of priority_members to record itself done", func() (bool, bool) {
		done := priorityMembersFillDone(t, builds)
		return done, done
	})
	// No request reached this process before this one, so this read is its first read of the fill's
	// record, which reads done, and it keeps that answer for its life.
	getJSON(t, stored, "/api/v1/priorities", nil)

	walking, older, olderID := startWalkingBeside(t, builds, "priority_members_fill", "/api/v1/priorities", priorityMembersFillDone)
	t.Logf("two processes of the %s serve beside the %s: one reads the stored membership, and one walks while transaction %s holds its fill back",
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
	}

	// The two processes send the two texts: a pair the table holds and no source does counts q
	// under the first priority in the stored read alone.
	if _, err := builds.database.Pool.Exec(ctx,
		`insert into priority_members (priority_id, issue_key, own, inherited) values ($1, $2, true, false)`, first, q); err != nil {
		t.Fatalf("write a pair no source holds into priority_members: %v", err)
	}
	for _, target := range []string{"", "summary=true"} {
		path := "/api/v1/priorities?" + target
		if read := readStoredAndWalked(t, stored, walking, path, "the test wrote a pair no source holds"); read.stored == read.walked {
			t.Fatalf("with (%s, %s) in priority_members and in no source, GET %s answers the same from both processes of the %s, so neither the stored read nor the walk is shown:\n%.800s",
				first, q, path, builds.currentName(), read.stored)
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
	check("the previous build asserts "+first+" on "+a+" again",
		member(first, a, true, false), member(first, b, false, true), member(first, c, false, true), member(first, n, false, true),
		member(second, e, true, false))

	// Enough issues that the fill takes several batches (store.PriorityMembersBatch), so the
	// previous build's writes can land between them: the previous build makes them under c, which
	// advances the first priority through a, and under e, which states the second itself.
	seeded := 2*store.PriorityMembersBatch + store.PriorityMembersBatch/2
	makeIssuesForTheFill(t, builds, previous, project, seeded, [2]string{c, e})
	madeMany := fmt.Sprintf("the previous build makes %d issues under %s and %s", seeded, c, e)
	requirePriorityMembersEqualTheWalk(t, builds, madeMany)
	requireTheStoredReadAnswersAsTheWalk(t, stored, walking, madeMany, targets)

	// The fill, over sources the table holds nothing of, while the previous build writes.
	emptyForTheFill(t, builds, "priority_members", "priority_members_fill", graphcensus.CensusPriorityMembers)
	fillWhilePreviousWrites(t, builds, previous, []sourceWrite{
		stateAdvances(a, first, second),
		moveUnder(d, c),
		newIssue(project, "A child made while the fill runs", b),
		moveUnder(d, ""),
		stateAdvances(a, first),
	}, older, olderID, "priority_members_fill", priorityMembersFillDone)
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

// newIssue makes an issue of project titled title, under parent where parent is not empty
// (POST /api/v1/issues).
func newIssue(project, title, parent string) sourceWrite {
	body := map[string]any{"project": project, "title": title, "force": true}
	if parent != "" {
		body["parent"] = parent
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

// olderTransaction opens a transaction on a connection of its own and takes a transaction id in
// it, and answers the transaction and that id. The fills of priority_members and issue_resolved
// each wait, before their first batch, for every transaction at or below the id their record names
// as the migration's (store.FillPriorityMembers, store.FillIssueResolved), so with this id in the
// record the fill waits until this transaction ends. The test's end closes the connection, which
// ends the transaction.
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
// which then walks for as long as that transaction is open. It answers the process, the
// transaction and its id. done reads whether the record reads done.
func startWalkingBeside(t *testing.T, builds *twoBuilds, table, path string, done func(*testing.T, *twoBuilds) bool) (*dispatchProcess, pgx.Tx, string) {
	t.Helper()
	older, olderID := olderTransaction(t, builds)
	if _, err := builds.database.Pool.Exec(context.Background(),
		`update `+table+` set done = false, completed_at = null, migration_xid = $1::xid8`, olderID); err != nil {
		t.Fatalf("set the %s record back to not done, behind transaction %s: %v", table, olderID, err)
	}
	options := builds.options(nil)
	options.Binary = builds.binary
	walking := startDispatchProcessWith(t, builds.databaseURL(t), options)
	walking.waitHealthy(t)
	// The fill's record reads not done behind the open transaction. No request reached the second
	// process before the read below, so that read is its first read of the record; the record still
	// reads not done after it, so it answered not done and the process walks.
	getJSON(t, walking, path, nil)
	if done(t, builds) {
		t.Fatalf("the %s record reads done after the walking process's first read of %s, while transaction %s holds the fill back, so that process may read the table rather than walk", table, path, olderID)
	}
	return walking, older, olderID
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

// emptyForTheFill empties table, sets the record of its fill (fillTable) back to its start, which is
// what this tree's migrations leave over sources written before the triggers, and fails the test
// unless the emptied table then differs from its walk (census), so that the fill has rows to write.
func emptyForTheFill[P censusReport](t *testing.T, builds *twoBuilds, table, fillTable string, census func(context.Context, *store.Store) (P, error)) {
	t.Helper()
	ctx := context.Background()
	if _, err := builds.database.Pool.Exec(ctx, `delete from `+table); err != nil {
		t.Fatalf("empty %s: %v", table, err)
	}
	if _, err := builds.database.Pool.Exec(ctx, `update `+fillTable+` set cursor = '', done = false, completed_at = null`); err != nil {
		t.Fatalf("set the %s record back to its start: %v", fillTable, err)
	}
	equal, emptied := takeCensus(t, builds, "the emptied "+table, census)
	if equal {
		t.Fatalf("the emptied %s already equals the walk, so the fill has nothing to write:\n%s", table, emptied)
	}
	t.Logf("before the fill:\n%s", emptied)
}

// fillWhilePreviousWrites runs the fill whose record is fillTable while the previous build writes
// each of cycle in turn, round and round. The second process's boot fill waits for older, so the
// test ends older once two writes are answered; the fill then runs its batches, each of which the
// triggers of those writes wait for or go before, and records itself done (done). The writes go on
// for two more answers and stop, and the test fails unless the record's cursor is at or past the
// greatest key the store held when the fill could begin, so that it recomputed every issue. It
// logs how many of the writes were answered before the fill could begin, while it ran and after
// it finished, and requires no count of them, since the fill can run all its batches between two
// writes.
func fillWhilePreviousWrites(t *testing.T, builds *twoBuilds, previous *dispatchProcess, cycle []sourceWrite, older pgx.Tx, olderID, fillTable string, done func(*testing.T, *twoBuilds) bool) {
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
	writing("the fill of "+fillTable+" to record itself done", func() bool { return done(t, builds) })
	atDone := written.Load()
	writing("two writes of the previous build after the fill finished", func() bool { return written.Load() >= atDone+2 })
	close(stopWriting)
	if err := testwait.Receive(t, "the previous build's writes to stop", writerEnded); err != nil {
		t.Fatalf("the %s's writes: %v", builds.previousName(), err)
	}
	var cursor string
	var to time.Time
	var passed bool
	if err := builds.database.Pool.QueryRow(ctx,
		`select cursor, completed_at, cursor >= $1 from `+fillTable, lastBefore).Scan(&cursor, &to, &passed); err != nil {
		t.Fatalf("read the %s record once it reads done: %v", fillTable, err)
	}
	if !passed {
		t.Errorf("the fill recorded itself done with its cursor at %q, before %q, the greatest key of the issues the store held when it began, so it did not recompute every issue", cursor, lastBefore)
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
	t.Logf("the fill could begin at %s and recorded itself done at %s with its cursor at %q, at or past %q, the greatest issue key when it could begin",
		from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano), cursor, lastBefore)
	t.Logf("the %s's writes were answered %d before the fill could begin, %d while it ran and %d after it finished",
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
