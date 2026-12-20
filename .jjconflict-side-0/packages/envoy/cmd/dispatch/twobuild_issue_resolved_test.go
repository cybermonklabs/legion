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
	"testing"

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
// differences (fillWhilePreviousWrites).
//
// Last, the rollback and the roll forward after it. A rollback runs the release before alone over
// this tree's schema, which keeps the migrations and so the triggers: both processes of this build
// stop, and the previous build restarts alone, as its pods do. Through it the test sets an issue's
// own priority and repository, moves an issue down the chain, attaches an issue to components,
// makes an issue, and takes the attachment off, and after each write the census reads zero
// differences, with no process of this build running to write the table. Then a new process of
// this build starts, as the roll forward starts it: both fills' records read done, so it runs no
// fill, and its first listing keeps that answer for its life. A value no source holds moves its
// answer and not a walking process's, and its listings answer the walk's bytes. It prints the
// line `c-resolved-rollback: the previous build (<commit>) restarted alone …` that the check of
// that name reads.
//
// Its control is this tree's migrations with 20261205103101 creating no trigger on
// issue_components: the previous build's attachment of the root leaves the chain's three issues
// without their owner, and the census refuses it with one difference in each direction for each
// of the three, `census: issue_resolved REFUSED (6 difference(s))`.
func TestTwoBuildsKeepTheIssueResolvedEqualToTheWalk(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 3)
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

	walking, older, olderID := startWalkingBeside(t, builds, "issue_resolved_fill", listing, issueResolvedFillDone)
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
	requireTheTwoTexts(t, builds, resolved, walking, listing, c, a)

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
	makeIssuesForTheFill(t, builds, previous, project, seeded, [2]string{c, d})
	requireIssueResolvedEqualTheWalk(t, builds, fmt.Sprintf("the previous build makes %d issues under %s and %s", seeded, c, d))

	// The fill, over issues the table holds nothing of, while the previous build writes.
	emptyForTheFill(t, builds, "issue_resolved", []string{"issue_resolved_fill"}, graphcensus.CensusIssueResolved)
	fillWhilePreviousWrites(t, builds, previous, []sourceWrite{
		patchIssue(a, map[string]any{"priority": 1}),
		moveUnder(d, c),
		patchIssue(b, map[string]any{"components": map[string]any{"mode": "none", "reason": "Set while the fill runs"}}),
		newIssue(project, "A child made while the fill runs", b),
		moveUnder(d, ""),
		patchIssue(b, map[string]any{"components": map[string]any{"mode": "inherit"}}),
		patchIssue(a, map[string]any{"priority": 2}),
	}, older, olderID, []string{"issue_resolved_fill"}, issueResolvedFillDone)
	requireIssueResolvedEqualTheWalk(t, builds, "the fill, while the previous build wrote")
	for _, path := range []string{listing, paged} {
		if read := readStoredAndWalked(t, resolved, walking, path, "the fill"); read.stored != read.walked {
			t.Errorf("after the fill, GET %s over issue_resolved answers %d bytes, want the walk's %d byte for byte", path, len(read.stored), len(read.walked))
		}
	}

	// The rollback: no process of this build runs, and the previous build restarts alone over this
	// tree's schema and writes each kind of source change. Each write fires the triggers in that
	// build's own transaction, the table's only writer while this build is gone.
	stop(t, resolved)
	stop(t, walking)
	stop(t, previous)
	previous = builds.startPrevious(t, nil)
	rolledBack := []struct {
		what  string
		write sourceWrite
	}{
		{"sets " + c + "'s own priority and repository", patchIssue(c, map[string]any{"priority": 1, "repo": "acme/rolled-back-" + strings.ToLower(project)})},
		{"moves " + d + " down under " + n, moveUnder(d, n)},
		{"attaches " + c + " to no component", patchIssue(c, map[string]any{"components": map[string]any{"mode": "none", "reason": "Attached while this build was rolled back"}})},
		{"makes an issue under " + d, newIssue(project, "A child made while this build was rolled back", d)},
		{"takes " + c + "'s attachment off", patchIssue(c, map[string]any{"components": map[string]any{"mode": "inherit"}})},
	}
	for _, w := range rolledBack {
		write(w.write)
		requireIssueResolvedEqualTheWalk(t, builds, "the previous build alone "+w.what)
	}

	// The roll forward: a new process of this build. Both fills' records read done, so its boot
	// runs no fill, and this first listing reads both records done, which it keeps for its life.
	rolled := builds.startCurrent(t, nil)
	getJSON(t, rolled, listing, nil)
	walkingAgain, _, againID := startWalkingBeside(t, builds, "issue_resolved_fill", listing, issueResolvedFillDone)
	requireTheTwoTexts(t, builds, rolled, walkingAgain, listing, n, a)
	requireIssueResolvedEqualTheWalk(t, builds, "the roll forward")
	answered := make([]int, 0, 2)
	for _, path := range []string{listing, paged} {
		read := readStoredAndWalked(t, rolled, walkingAgain, path, "the roll forward")
		if read.stored != read.walked {
			t.Fatalf("after the roll forward, GET %s over issue_resolved answers %d bytes, want the walk's %d byte for byte:\n%.800s\nwant\n%.800s",
				path, len(read.stored), len(read.walked), read.stored, read.walked)
		}
		answered = append(answered, len(read.stored))
	}
	requirePreviousListingAnswers(t, builds, previous, walkingAgain, "/api/v1/issues?project="+project, "the roll forward")
	t.Logf("c-resolved-rollback: the previous build (%s) restarted alone and made %d writes with no process of the %s running, after each of which issue_resolved was the walk; a new process of the %s then read both fills done at its first listing, and its listing over issue_resolved answers the walk's %d bytes, and its page %d bytes, beside a process that walks while transaction %s holds its fill back",
		shortCommit(builds.build.commit), len(rolledBack), builds.currentName(), builds.currentName(), answered[0], answered[1], againID)
}

// A rollback from this build to the previous build finds nothing deleted and nothing restored.
// With both builds serving one database, this build removes an untouched document, refuses the
// delete of a written one and both restores of it, and an edit, a comment and an ask land on the
// issue. Then no process of this build runs and the previous build restarts alone: the database
// holds no row of artifact_deletions and no artifact.restored event; the previous build lists,
// reads and writes the written document; it answers the removed document 404 ARTIFACT_NOT_FOUND
// and lists it nowhere, so no deleted document comes back live. The row fails at a build whose
// delete writes a mark (requireNoDeletionState), and at one that removes a written document.
func TestTwoBuildsRollBackToTheEarlierBuildAndFindNothingDeleted(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	project := uniqueProjectKey(t, "RBDL")
	current.createProject(t, project, "A rollback after this build's deletes")
	issue, _ := createDocument(t, current, project, "Documents a rollback finds", "The spec.\n")
	untouched := makeTypedDocument(t, current, builds.currentName(), issue, "Removed before the rollback.md")
	written, _ := uploadVersionedDocument(t, current, issue, "Kept through the rollback.md", "# Kept\n\nWords somebody wrote.\n")

	current.call(t, http.MethodDelete, "/api/v1/artifacts/"+untouched.id, "", http.StatusNoContent)
	if refused := current.send(t, http.MethodDelete, "/api/v1/artifacts/"+written, "", asUser(dispatchTestLogin)); refused.status != http.StatusConflict || refused.code() != "ARTIFACT_NOT_UNTOUCHED" {
		t.Fatalf("the %s answers the delete of the written document with %s, want 409 ARTIFACT_NOT_UNTOUCHED", builds.currentName(), refused)
	}
	for _, version := range []string{"v1", "v2"} {
		if refused := current.send(t, http.MethodPost, "/api/"+version+"/artifacts/"+written+"/restores", "", asUser(dispatchTestLogin)); refused.status != http.StatusConflict || refused.code() != "RESTORE_NOT_AVAILABLE" {
			t.Fatalf("the %s answers the restore of the written document at /api/%s with %s, want 409 RESTORE_NOT_AVAILABLE", builds.currentName(), version, refused)
		}
	}
	const paragraph = "A paragraph written before the rollback."
	appendParagraph(t, current, written, paragraph)
	current.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", jsonBody(t, map[string]string{"body": "A comment before the rollback."}), http.StatusCreated)
	current.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", jsonBody(t, map[string]string{"question": "Asked before the rollback?"}), http.StatusCreated)
	requireNoDeletionState(t, builds, "before the rollback")

	// The rollback: no process of this build runs, and the previous build restarts alone.
	stop(t, current)
	stop(t, previous)
	previous = builds.startPrevious(t, nil)
	requireNoDeletionState(t, builds, "once the "+builds.previousName()+" runs alone")
	var listed []struct {
		ID string `json:"id"`
	}
	getJSON(t, previous, "/api/v1/issues/"+issue+"/artifacts", &listed)
	ids := make([]string, 0, len(listed))
	for _, document := range listed {
		ids = append(ids, document.ID)
	}
	if !slices.Contains(ids, written) || slices.Contains(ids, untouched.id) {
		t.Errorf("the %s alone lists the issue's documents %q, want the written document %s and not the removed one %s",
			builds.previousName(), ids, written, untouched.id)
	}
	if text := previous.documentText(t, written); !strings.Contains(text, paragraph) {
		t.Errorf("the %s alone reads the written document as %q, want it with the paragraph written before the rollback", builds.previousName(), text)
	}
	uploadVersionedDocument(t, previous, issue, "Kept through the rollback.md", "# Kept\n\nWritten by the earlier build after the rollback.\n")
	if gone := previous.send(t, http.MethodGet, "/api/v1/artifacts/"+untouched.id, "", asUser(dispatchTestLogin)); gone.status != http.StatusNotFound || gone.code() != "ARTIFACT_NOT_FOUND" {
		t.Errorf("the %s alone answers the removed document with %s, want 404 ARTIFACT_NOT_FOUND", builds.previousName(), gone)
	}
	t.Logf("c-rollback: the %s restarted alone over the database this build served; it found no delete mark and no restore, listed, read and wrote the written document, and answered the removed one 404",
		builds.previousName())
}

// requireTheTwoTexts fails the test unless resolved reads issue_resolved and walking walks: a
// priority written into issue's row of issue_resolved from source, which no source holds, moves
// resolved's answer to path and not walking's. It then recomputes the row, which takes the value
// back out.
func requireTheTwoTexts(t *testing.T, builds *twoBuilds, resolved, walking *dispatchProcess, path, issue, source string) {
	t.Helper()
	ctx := context.Background()
	if _, err := builds.database.Pool.Exec(ctx, `update issue_resolved set priority = 3, priority_source = $1 where issue_key = $2`, source, issue); err != nil {
		t.Fatalf("write a value no source holds into issue_resolved: %v", err)
	}
	if read := readStoredAndWalked(t, resolved, walking, path, "the test wrote a value no source holds"); read.stored == read.walked {
		t.Fatalf("with a priority in issue_resolved and in no source, GET %s answers the same from both processes of the %s, so neither the resolved read nor the walk is shown:\n%.800s",
			path, builds.currentName(), read.stored)
	}
	if _, err := builds.database.Pool.Exec(ctx, `select public.issue_resolved_recompute(array[$1::text], false)`, issue); err != nil {
		t.Fatalf("recompute %s's row: %v", issue, err)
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
