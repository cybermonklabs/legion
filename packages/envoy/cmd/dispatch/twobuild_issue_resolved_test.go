//go:build twobuild

// The issue_resolved half of the two-build suite: the projection of what each issue resolves by
// its parent chain, which this tree's migrations add with the triggers on issues and
// issue_components and the fill's progress row, while the previous build, which holds no code that
// knows the table, writes those sources beside this build (twobuild_harness_test.go holds the
// harness every half starts its builds with).

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The previous build serves on this tree's schema, so its writes of an issue's parent, priority
// and repository and of an issue's component attachment fire the triggers this tree's migrations
// put on issues and issue_components, in that build's own transactions, and issue_resolved follows
// them although that build reads and writes no row of it. Through the previous build's routes the
// test makes a chain of issues, sets a repository and a priority on its root, attaches the root and
// then its child to components and takes the child's attachment off, makes an issue under the
// chain, moves an issue down into the chain and up out of it, and sets and clears the child's own
// priority. After each write the census (graphcensus.CensusIssueResolved) reads zero differences,
// this build's listing of the project answers byte for byte what its walking text answers over
// the same database, and the previous build's listing still answers, with the same issues.
//
// Two processes of this build serve beside the previous build's. The first read both fills'
// records done at its first listing, and so reads issue_resolved for its life (listingResolved).
// The second starts once the record of issue_resolved's fill reads not done again and names as the
// migration's the id of a transaction the test holds open, which holds the second's boot fill back
// before its first batch, so that process sends the stored text, which walks each row's chain, for
// as long as the transaction is open. A value the test writes into issue_resolved and no source
// holds moves the first process's answer and not the second's: that is what says the two send the
// two texts.
//
// Then the fill: the previous build makes enough issues under the chain that the fill takes several
// batches, and the test empties the table and sets the fill's record back to its start, which is
// what this tree's migrations leave over issues written before the triggers, and ends the
// transaction while the previous build writes each kind of source change in turn. The second
// process's boot fill then runs its batches, and once its record reads done with its cursor at or
// past the greatest key the store held when the fill could begin, the census reads zero
// differences. The test logs how many of those writes were answered while the fill ran and
// requires no count of them, since the fill can run all its batches between two writes.
//
// Its control is this tree's migrations with 20261205103101 creating no trigger on
// issue_components: the previous build's attachment of the root leaves the chain's three issues
// without their owner, and the census refuses it, `census: issue_resolved REFUSED (6
// difference(s))` (build Job infra-5609-cutbc-t3-bbjvr).
func TestTwoBuildsKeepTheIssueResolvedEqualToTheWalk(t *testing.T) {
	ctx := context.Background()
	builds := newTwoBuilds(t)
	previous := builds.startPrevious(t, nil)
	resolved := builds.startCurrent(t, nil)
	testwait.Until(t, "this build's boot fills of priority_members and issue_resolved to record themselves done", func() (bool, bool) {
		done := priorityMembersFillDone(t, builds) && issueResolvedFillDone(t, builds)
		return done, done
	})

	project := uniqueProjectKey(t, "RSLV")
	previous.createProject(t, project, "Two builds' resolved values")
	listing := "/api/v1/issues?advances=any&advances=none&project=" + project
	paged := listing + "&limit=50"
	// No listing reached this process before this one, so this read is its first read of both
	// fills' records, which read done, and it keeps that answer for its life.
	getJSON(t, resolved, listing, nil)

	older, olderID := olderTransaction(t, builds)
	if _, err := builds.database.Pool.Exec(ctx,
		`update issue_resolved_fill set done = false, completed_at = null, migration_xid = $1::xid8`, olderID); err != nil {
		t.Fatalf("set the issue_resolved fill's record back to not done, behind transaction %s: %v", olderID, err)
	}
	options := builds.options(nil)
	options.Binary = builds.binary
	walking := startDispatchProcessWith(t, builds.databaseURL(t), options)
	walking.waitHealthy(t)
	// The record reads not done behind the open transaction. No listing reached the second process
	// before the read below, so that read is its first read of the record; the record still reads
	// not done after it, so it answered not done and the process walks.
	getJSON(t, walking, listing, nil)
	if issueResolvedFillDone(t, builds) {
		t.Fatalf("the issue_resolved fill's record reads done after the walking process's first listing, while transaction %s holds the fill back, so that process may read the table rather than walk", olderID)
	}
	t.Logf("two processes of the %s serve beside the %s: one reads issue_resolved, and one walks while transaction %s holds its fill back",
		builds.currentName(), builds.previousName(), olderID)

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
	check := func(after string) {
		t.Helper()
		requireIssueResolvedEqualTheWalk(t, builds, after)
		for _, path := range []string{listing, paged} {
			if read := readStoredAndWalked(t, resolved, walking, path, after); read.stored != read.walked {
				t.Errorf("after %s, GET %s over issue_resolved answers %d bytes, want the walk's %d byte for byte:\n%.800s\nwant\n%.800s",
					after, path, len(read.stored), len(read.walked), read.stored, read.walked)
			}
		}
		requirePreviousListingAnswers(t, builds, previous, walking, "/api/v1/issues?project="+project, after)
	}

	a := issue("The root", "")
	b := issue("The root's child", a)
	c := issue("The root's grandchild", b)
	d := issue("The root that moves", "")
	issue("The child of the root that moves", d)
	check("the previous build's creates")

	// The two processes send the two texts: a value the table holds and no source does answers
	// c's priority in the resolved listing alone.
	if _, err := builds.database.Pool.Exec(ctx, `update issue_resolved set priority = 3, priority_source = $1 where issue_key = $2`, a, c); err != nil {
		t.Fatalf("write a value no source holds into issue_resolved: %v", err)
	}
	if read := readStoredAndWalked(t, resolved, walking, listing, "the test wrote a value no source holds"); read.stored == read.walked {
		t.Fatalf("with a priority in issue_resolved and in no source, GET %s answers the same from both processes of the %s, so neither the resolved read nor the walk is shown:\n%.800s",
			listing, builds.currentName(), read.stored)
	}
	if _, err := builds.database.Pool.Exec(ctx, `select public.issue_resolved_recompute(array[$1::text], false)`, c); err != nil {
		t.Fatalf("recompute %s's row: %v", c, err)
	}

	write(patchIssue(a, map[string]any{"repo": "acme/" + strings.ToLower(project), "priority": 2}))
	check("the previous build sets a repository and a priority on " + a)
	write(patchIssue(a, map[string]any{"components": map[string]any{"mode": "none", "reason": "The chain is not architectural"}}))
	check("the previous build attaches " + a + " to no component")
	write(patchIssue(b, map[string]any{"components": map[string]any{"mode": "none", "reason": "Its own reason"}}))
	check("the previous build attaches " + b + " to no component of its own")
	write(patchIssue(b, map[string]any{"components": map[string]any{"mode": "inherit"}}))
	check("the previous build takes " + b + "'s attachment off")
	n := issue("A child made under the grandchild", c)
	check("the previous build makes " + n + " under " + c)
	write(moveUnder(d, c))
	check("the previous build moves " + d + " down under " + c)
	write(patchIssue(b, map[string]any{"priority": 1, "repo": "acme/child-of-" + strings.ToLower(project)}))
	check("the previous build sets " + b + "'s own priority and repository")
	write(patchIssue(b, map[string]any{"priority": nil, "repo": nil}))
	check("the previous build clears " + b + "'s own priority and repository")
	write(moveUnder(d, ""))
	check("the previous build moves " + d + " up to the root")

	// Enough issues that the fill takes several batches (store.IssueResolvedBatch), so the
	// previous build's writes can land between them: the previous build makes them under c, which
	// takes a's values, and under d, which takes none.
	seeded := 2*store.IssueResolvedBatch + store.IssueResolvedBatch/2
	const makers = 8
	made := make(chan error, makers)
	for maker := range makers {
		go func() {
			for i := maker; i < seeded; i += makers {
				parent := c
				if i%2 == 1 {
					parent = d
				}
				if _, err := newIssue(project, fmt.Sprintf("Made for the fill %d", i), parent).send(previous); err != nil {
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
	requireIssueResolvedEqualTheWalk(t, builds, fmt.Sprintf("the previous build makes %d issues under %s and %s", seeded, c, d))

	// The fill, over issues the table holds nothing of, while the previous build writes.
	if _, err := builds.database.Pool.Exec(ctx, `delete from issue_resolved`); err != nil {
		t.Fatalf("empty issue_resolved: %v", err)
	}
	if _, err := builds.database.Pool.Exec(ctx, `update issue_resolved_fill set cursor = '', done = false, completed_at = null`); err != nil {
		t.Fatalf("set the issue_resolved fill's record back to its start: %v", err)
	}
	emptied, err := graphcensus.CensusIssueResolved(ctx, builds.database)
	if err != nil {
		t.Fatalf("take the census of the emptied issue_resolved: %v", err)
	}
	var emptiedLines strings.Builder
	emptied.Write(&emptiedLines)
	if emptied.Equal() {
		t.Fatalf("the emptied issue_resolved already equals the walks, so the fill has nothing to write:\n%s", emptiedLines.String())
	}
	t.Logf("before the fill:\n%s", emptiedLines.String())

	cycle := []sourceWrite{
		patchIssue(a, map[string]any{"priority": 1}),
		moveUnder(d, c),
		patchIssue(b, map[string]any{"components": map[string]any{"mode": "none", "reason": "Set while the fill runs"}}),
		newIssue(project, "A child made while the fill runs", b),
		moveUnder(d, ""),
		patchIssue(b, map[string]any{"components": map[string]any{"mode": "inherit"}}),
		patchIssue(a, map[string]any{"priority": 2}),
	}
	var (
		written   atomic.Int64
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
	var lastBefore string
	if err := builds.database.Pool.QueryRow(ctx, `select max(key) from issues`).Scan(&lastBefore); err != nil {
		t.Fatalf("read the greatest issue key before the fill: %v", err)
	}
	from := time.Now()
	if err := older.Commit(ctx); err != nil {
		t.Fatalf("end transaction %s, which holds the fill back: %v", olderID, err)
	}
	writing("the fill of issue_resolved to record itself done", func() bool { return issueResolvedFillDone(t, builds) })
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
		`select cursor, completed_at, cursor >= $1 from issue_resolved_fill`, lastBefore).Scan(&cursor, &to, &passed); err != nil {
		t.Fatalf("read the issue_resolved fill's record once it reads done: %v", err)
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
	t.Logf("the %s's writes were answered %d before the fill could begin, %d while it ran and %d after it finished",
		builds.previousName(), before, during, after)
	requireIssueResolvedEqualTheWalk(t, builds, "the fill, while the previous build wrote")
	for _, path := range []string{listing, paged} {
		if read := readStoredAndWalked(t, resolved, walking, path, "the fill"); read.stored != read.walked {
			t.Errorf("after the fill, GET %s over issue_resolved answers %d bytes, want the walk's %d byte for byte", path, len(read.stored), len(read.walked))
		}
	}
}

// patchIssue writes fields of the issue (PATCH /api/v1/issues/{key}).
func patchIssue(issue string, fields map[string]any) sourceWrite {
	return sourceWrite{what: fmt.Sprintf("write %s's %v", issue, fields), method: http.MethodPatch,
		path: "/api/v1/issues/" + issue, body: fields, status: http.StatusOK}
}

// issueResolvedFillDone is whether the issue_resolved fill's record reads done
// (store.IssueResolvedFillDone).
func issueResolvedFillDone(t *testing.T, builds *twoBuilds) bool {
	t.Helper()
	done, err := builds.database.IssueResolvedFillDone(context.Background())
	if err != nil {
		t.Fatalf("read the fill of issue_resolved: %v", err)
	}
	return done
}

// requireIssueResolvedEqualTheWalk takes the census of issue_resolved against the walks over its
// sources (graphcensus.CensusIssueResolved) and fails the test with the census's lines unless it
// reads zero differences.
func requireIssueResolvedEqualTheWalk(t *testing.T, builds *twoBuilds, after string) {
	t.Helper()
	report, err := graphcensus.CensusIssueResolved(context.Background(), builds.database)
	if err != nil {
		t.Fatalf("take the census of issue_resolved after %s: %v", after, err)
	}
	var lines strings.Builder
	report.Write(&lines)
	if !report.Equal() {
		t.Fatalf("after %s, issue_resolved is not the walks over its sources:\n%s", after, lines.String())
	}
	t.Logf("after %s:\n%s", after, lines.String())
}

// requirePreviousListingAnswers fails the test unless the previous build's listing of path answers
// the issues this build's walking listing answers, in the same order: that build reads its own
// texts over this tree's schema, to which this tree adds a table and triggers and in which it
// changes no column that build reads.
func requirePreviousListingAnswers(t *testing.T, builds *twoBuilds, previous, walking *dispatchProcess, path, after string) {
	t.Helper()
	keys := func(body []byte) []string {
		var issues []struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(body, &issues); err != nil {
			t.Fatalf("after %s, decode GET %s: %v: %.300s", after, path, err, body)
		}
		listed := make([]string, 0, len(issues))
		for _, issue := range issues {
			listed = append(listed, issue.Key)
		}
		return listed
	}
	theirs, ours := keys(getJSON(t, previous, path, nil)), keys(getJSON(t, walking, path, nil))
	if len(ours) == 0 || !slices.Equal(theirs, ours) {
		t.Errorf("after %s, the %s's GET %s lists %v, and this build's %v", after, builds.previousName(), path, theirs, ours)
	}
}
