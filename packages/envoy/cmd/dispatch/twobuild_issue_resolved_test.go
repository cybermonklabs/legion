//go:build twobuild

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

	seeded := 2*cursorFillFixtureBatch + 2
	makeIssuesForTheFill(t, builds, previous, project, seeded, [2]string{c, d})
	requireIssueResolvedEqualTheWalk(t, builds, fmt.Sprintf("the previous build makes %d issues under %s and %s", seeded, c, d))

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
	requireCursorFillFixtureBatch(t, "issue_resolved", walking)
	requireIssueResolvedEqualTheWalk(t, builds, "the fill, while the previous build wrote")
	for _, path := range []string{listing, paged} {
		if read := readStoredAndWalked(t, resolved, walking, path, "the fill"); read.stored != read.walked {
			t.Errorf("after the fill, GET %s over issue_resolved answers %d bytes, want the walk's %d byte for byte", path, len(read.stored), len(read.walked))
		}
	}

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

func patchIssue(issue string, fields map[string]any) sourceWrite {
	return sourceWrite{what: fmt.Sprintf("write %s's %v", issue, fields), method: http.MethodPatch,
		path: "/api/v1/issues/" + issue, body: fields, status: http.StatusOK}
}

func issueResolvedFillDone(t *testing.T, builds *twoBuilds) bool {
	t.Helper()
	done, err := store.IssueResolvedFill.Done(context.Background(), builds.database.Pool)
	if err != nil {
		t.Fatalf("read the fill of issue_resolved: %v", err)
	}
	return done
}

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
