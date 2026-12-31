//go:build twobuild

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTwoBuildsKeepTheIssueResolvedEqualToTheWalk(t *testing.T) {
	t.Parallel()
	phase, phaseStart := "fixture", time.Now()
	mark := func(next string) {
		now := time.Now()
		t.Logf("issue resolved phase %s elapsed=%s", phase, now.Sub(phaseStart))
		phase, phaseStart = next, now
	}
	t.Cleanup(func() { mark("done") })
	defer func() { mark("cleanup") }()

	builds := newTwoBuilds(t)
	mark("pair-slot-reservation")
	dispatchSlots.reserve(t, 2)
	mark("start-previous")
	previous := builds.startPrevious(t, nil)
	mark("start-current")
	current := builds.startCurrent(t, nil)
	mark("project")

	project := uniqueProjectKey(t, "RSLV")
	previous.createProject(t, project, "Two builds' resolved values")
	listing := "/api/v1/issues?advances=any&advances=none&project=" + project
	listings := []string{listing, listing + "&limit=50"}

	write := func(w sourceWrite) []byte {
		t.Helper()
		mark("source-write")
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
		mark("census")
		requireIssueResolvedEqualTheWalk(t, builds, after)
		mark("listings")
		requireTheListingsAnswerAsTheWalk(t, builds, current, listings, after)
		mark("compare-build-listings")
		requirePreviousListingAnswers(t, builds, previous, current, "/api/v1/issues?project="+project, after)
	}

	a := issue("The root", "")
	b := issue("The root's child", a)
	c := issue("The root's grandchild", b)
	d := issue("The root that moves", "")
	issue("The child of the root that moves", d)
	check("the previous build's creates")

	mark("prove-listing-source")
	requireTheListingReadsIssueResolved(t, builds, current, listing, c, a)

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

	mark("concurrent-creates")
	makeIssuesAtOnce(t, builds, previous, project, [2]string{c, d})
	check(fmt.Sprintf("the previous build makes %d issues at once under %s and %s", issuesMadeAtOnce, c, d))

	mark("stop-current")
	stop(t, current)
	mark("stop-previous")
	stop(t, previous)
	mark("restart-previous")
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
		mark("rollback-census")
		requireIssueResolvedEqualTheWalk(t, builds, "the previous build alone "+w.what)
	}

	mark("restart-current")
	rolled := builds.startCurrent(t, nil)
	mark("roll-forward-listing-source")
	requireTheListingReadsIssueResolved(t, builds, rolled, listing, n, a)
	mark("roll-forward-census")
	requireIssueResolvedEqualTheWalk(t, builds, "the roll forward")
	mark("roll-forward-listings")
	requireTheListingsAnswerAsTheWalk(t, builds, rolled, listings, "the roll forward")
	mark("roll-forward-compare-build-listings")
	requirePreviousListingAnswers(t, builds, previous, rolled, "/api/v1/issues?project="+project, "the roll forward")
	t.Logf("c-resolved-rollback: the previous build (%s) restarted alone and made %d writes with no process of the %s running, after each of which issue_resolved was the walk; a new process of the %s then answered the project's listing and its page over issue_resolved as the walk at a cut answers them",
		shortCommit(builds.build.commit), len(rolledBack), builds.currentName(), builds.currentName())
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

func requireTheListingReadsIssueResolved(t *testing.T, builds *twoBuilds, current *dispatchProcess, path, issue, source string) {
	t.Helper()
	ctx := context.Background()
	if _, err := builds.database.Pool.Exec(ctx, `update issue_resolved set priority = 3, priority_source = $1 where issue_key = $2`, source, issue); err != nil {
		t.Fatalf("write a value no source holds into issue_resolved: %v", err)
	}
	if listingDifference(t, builds, current, path, "the test wrote a value no source holds") == "" {
		t.Fatalf("with a priority in issue_resolved and in no source, GET %s of the %s answers the same at the present and at a cut, so neither the resolved read nor the walk is shown",
			path, builds.currentName())
	}
	if _, err := builds.database.Pool.Exec(ctx, `select public.issue_resolved_recompute(array[$1::text], false)`, issue); err != nil {
		t.Fatalf("recompute %s's row: %v", issue, err)
	}
}

func requireTheListingsAnswerAsTheWalk(t *testing.T, builds *twoBuilds, current *dispatchProcess, paths []string, after string) {
	t.Helper()
	for _, path := range paths {
		if difference := listingDifference(t, builds, current, path, after); difference != "" {
			t.Errorf("after %s, GET %s over issue_resolved is not the walk's answer at a cut, which the comparison calls the manifest: %s", after, path, difference)
		}
	}
}

func listingDifference(t *testing.T, builds *twoBuilds, current *dispatchProcess, path, after string) string {
	t.Helper()
	start := time.Now()
	var cutLookup, historicalGET time.Duration
	attempts := 0
	defer func() {
		t.Logf("issue resolved listing path=%q after=%q attempts=%d cut-lookup=%s historical=%s elapsed=%s",
			path, after, attempts, cutLookup, historicalGET, time.Since(start))
	}()
	walk := func() httpAnswer {
		t.Helper()
		started := time.Now()
		total := &cutLookup
		defer func() { *total += time.Since(started) }()
		cut := databaseCutNow(t, builds.database)
		cutLookup += time.Since(started)
		started, total = time.Now(), &historicalGET
		answer := current.send(t, http.MethodGet, path+"&as_of="+url.QueryEscape(cut.String()), "", asUser(dispatchTestLogin))
		if answer.status != http.StatusOK {
			t.Fatalf("after %s, GET %s at the cut %s answers %s, want 200", after, path, cut, answer)
		}
		return answer
	}
	type reading struct {
		walked  httpAnswer
		present []byte
	}
	read := testwait.Until(t, "two equal reads of "+path+" at a cut around one at the present, after "+after, func() (reading, bool) {
		attempts++
		read := reading{walked: walk(), present: getJSON(t, current, path, nil)}
		return read, bytes.Equal(read.walked.body, walk().body)
	})
	walked, err := decodeVersionJSON(read.walked.body)
	if err != nil {
		t.Fatalf("after %s, decode GET %s at a cut: %v: %.300s", after, path, err, read.walked.body)
	}
	present, err := decodeVersionJSON(read.present)
	if err != nil {
		t.Fatalf("after %s, decode GET %s: %v: %.300s", after, path, err, read.present)
	}
	separator := func(r rune) bool { return r == ',' || r == ' ' }
	for pointer := range strings.FieldsFuncSeq(read.walked.header.Get(contracts.DispatchAsOfAbsentHeader), separator) {
		dropListedMember(present, strings.Split(strings.TrimPrefix(pointer, "/"), "/"))
	}
	difference, _ := versionJSONDifference(walked, present, oneBuild)
	return difference
}

func dropListedMember(value any, path []string) {
	switch node := value.(type) {
	case []any:
		for _, element := range node {
			dropListedMember(element, path[1:])
		}
	case map[string]any:
		if len(path) == 1 {
			delete(node, path[0])
			return
		}
		dropListedMember(node[path[0]], path[1:])
	}
}

func patchIssue(issue string, fields map[string]any) sourceWrite {
	return sourceWrite{what: fmt.Sprintf("write %s's %v", issue, fields), method: http.MethodPatch,
		path: "/api/v1/issues/" + issue, body: fields, status: http.StatusOK}
}

func requirePreviousListingAnswers(t *testing.T, builds *twoBuilds, previous, current *dispatchProcess, path, after string) {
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
	theirs, ours := keys(getJSON(t, previous, path, nil)), keys(getJSON(t, current, path, nil))
	if len(ours) == 0 || !slices.Equal(theirs, ours) {
		t.Errorf("after %s, the %s's GET %s lists %v, and this build's %v", after, builds.previousName(), path, theirs, ours)
	}
}
