package api

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"
)

// landingPartsSpecBound is the most database parts one landing may read at once: four. It is
// written out here rather than read from landingPartsAtOnce, the constant under test, so a bound
// raised past four fails this test on its count, as landingServiceSpecBound does for the bound on
// a silent service.
const landingPartsSpecBound = 4

// landingPartHold is how long the test holds each database part of a landing before its read
// (landingPartWatch): long beside the part's own read on a test database, so the time the landing
// answers in is the time its holds take, one after another or beside each other, and the reads
// along the landing's longest chain, under -race on a loaded runner, are a small share of it.
const landingPartHold = 300 * time.Millisecond

// A cold page's landing answers in about the time of its slowest group of database parts rather
// than in their sum: its parts read beside each other, at most landingPartsAtOnce at once. The issue
// here holds a spec that marks requirements, comments, an ask, a message, a handoff, a plan, a
// Verification document and a document holding a decision the agent made, with a Change asked of
// it, so its landing at tab=conversation reads every database part an issue landing at that tab
// can, two dozen of them, and leaves none of them null.
//
// The landing is read once as it is and once with each of its database parts held for
// landingPartHold before it reads (the server's landingPartWatch, set between the two reads), and
// the watch counts the parts reading at every moment. The held landing must answer in under half
// of what its parts were held in all, which a landing that read them one after another cannot,
// since it waits out every hold in turn; no moment may have more than landingPartsSpecBound parts
// reading, which a landing with no bound goes past at once, since it starts together every part
// that needs nothing of another; and each part must answer, held, what it answers with nothing
// held, which is what the route it stands in for answers
// (TestLandingAnswersWhatThePerResourceRoutesAnswer).
func TestLandingReadsItsDatabasePartsBesideEachOtherAtMostFourAtOnce(t *testing.T) {
	// Not parallel: it holds the landing to a wall-clock bound, `took < inAll/2`, which the load of
	// the package's parallel tests could make it miss: half the time its parts were held in all.
	listenerURL, _ := newFakeListener(t,
		map[string][]string{"ses-1": {"notifications.dispatch.>"}},
		[]map[string]any{{"session_id": "ses-1", "title": "planner", "machine_id": "box-1", "last_seen": 100}})
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour, envoyURL: listenerURL})
	createTestProject(t, handler, "LAND")
	addArchitectureSource(t, database, "LAND", "legion/land")
	issue := createSpecIssue(t, handler, "LAND", "# Spec\n\nThe landing reads this document.\n\n"+twoRequirements)
	root := createThreadComment(t, handler, issue.Key, map[string]any{"body": "a comment the landing carries"}, "alice")
	createThreadComment(t, handler, issue.Key,
		map[string]any{"body": "a reply alice has not read", "reply_to": root.ID}, "bob")
	if asked := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		map[string]any{"question": "Does the landing carry this ask?"}, "alice"); asked.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", asked.Code, asked.Body.String())
	}
	owner := "/api/v1/issues/" + issue.Key
	uploadDocument(t, handler, owner, "plan.md", ":::plan_task{#t1}\nThe landing reads the plan.\n:::\n")
	uploadDocument(t, handler, owner, "verification.md", twoChecks)
	// The agent writes choices.md: a `decision` block the agent writes is a decision a Change can
	// be asked of (landingChangeDocumentIDs), which one a person writes is not.
	choices := agentUploadAs(t, handler, issue.Key, "choices.md", ":::decision{#c1}\nThe landing reads every document's blocks.\n:::\n", nil)
	createThreadComment(t, handler, issue.Key, map[string]any{
		"body":   "Change this decision.",
		"anchor": map[string]any{"artifact": choices.Artifact.Slug, "quote": "The landing reads every document's blocks."},
	}, "alice")
	createIssueMessage(t, handler, issue.Key, map[string]any{"body": "a message the landing carries"}, "alice")
	recordedHandoff(t, handler, issue.Key, "plan", `{"summary": "a handoff the landing carries"}`)
	if pinned := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+issue.Key+"/state",
		map[string]any{"pinned": true}, "alice"); pinned.Code != http.StatusOK {
		t.Fatalf("pin issue: status=%d body=%s", pinned.Code, pinned.Body.String())
	}
	target := "/api/v1/landing?page=issue&key=" + issue.Key + "&tab=conversation"

	// What every part answers with nothing held, each one read: a null here would make the
	// comparison below prove nothing of that part.
	unheld := readLanding(t, handler, target)
	unheldPage := unheld.partOf(t, "issue")
	for _, member := range []string{"inbox", "pinned_issues", "projects", "agent_states", "unread_replies", "priority_summary"} {
		if string(unheld.Shell[member]) == "null" {
			t.Fatalf("GET %s with nothing held: shell.%s is null, want what its route answers", target, member)
		}
	}
	for _, member := range []string{
		"issue", "user_state", "comments", "asks", "ask_threads", "open_asks", "messages", "threads", "decisions",
		"decision_changes", "handoffs", "coverage", "architecture_sources", "document", "document_blocks",
		"thread_reads", "cited", "reference_targets",
	} {
		if _, held := unheldPage[member]; !held || string(unheldPage[member]) == "null" {
			t.Fatalf("GET %s with nothing held: page.issue.%s is null, want what its route answers", target, member)
		}
	}

	var watched struct {
		sync.Mutex
		// reading is how many parts are between their watch's call and its end now, and most the
		// largest reading has been.
		reading, most int
		// held counts the holds of each part, by its name.
		held map[string]int
	}
	watched.held = map[string]int{}
	watch := landingPartWatch(func(ctx context.Context, name string) func() {
		watched.Lock()
		watched.reading++
		watched.most = max(watched.most, watched.reading)
		watched.held[name]++
		watched.Unlock()
		hold := time.NewTimer(landingPartHold)
		defer hold.Stop()
		select {
		case <-hold.C:
		case <-ctx.Done():
		}
		return func() {
			watched.Lock()
			watched.reading--
			watched.Unlock()
		}
	})
	served.landingPartWatch = watch
	started := time.Now()
	response := serveLanding(t.Context(), handler, target)
	took := time.Since(started)
	held := landingFrom(t, target, response)

	// The landing waits for every part before it answers, so the watch has seen its last end.
	watched.Lock()
	most, names := watched.most, maps.Clone(watched.held)
	watched.Unlock()
	parts := 0
	for _, holds := range names {
		parts += holds
	}
	inAll := time.Duration(parts) * landingPartHold
	t.Logf("GET %s answered in %v; %d database parts were held %v each, %v in all, and at most %d of them read at once",
		target, took.Round(time.Millisecond), parts, landingPartHold, inAll, most)
	if took >= inAll/2 {
		t.Errorf("GET %s answered after %v, want under %v, half the %v its %d database parts were held in all: its parts read one after another",
			target, took.Round(time.Millisecond), inAll/2, inAll, parts)
	}
	if most > landingPartsSpecBound {
		t.Errorf("GET %s had %d database parts reading at once, want at most %d (landingPartsAtOnce)", target, most, landingPartsSpecBound)
	}
	// Every database part of this landing, each held once: the shell's, the issue page's at its
	// Conversation, the issue's spec's three reads, its two role documents' blocks, its coverage,
	// its project's sources, the comments of the one document its decisions stand in, the one
	// unread comment thread's own read, the page's own issue's summary, which is all its texts
	// cite, and the members its outline names. A part read past the watch is one the two checks
	// above do not hold to the bound.
	for _, name := range []string{
		"shell.inbox", "shell.pinned_issues", "shell.projects", "shell.agent_states", "shell.unread_replies",
		"shell.priority_summary",
		"issue.detail", "issue.decisions", "issue.user_state", "issue.comments", "issue.ask_threads", "issue.handoffs",
		"issue.open_asks", "issue.messages", "issue.threads",
		"issue.coverage", "issue.architecture_sources", "issue.document.text", "issue.document.blocks",
		"issue.document.read", "issue.document_blocks.plan", "issue.document_blocks.verification",
		"issue.decision_changes." + choices.Artifact.ID,
		"issue.thread_reads.comment", "issue.cited.issue", "issue.reference_targets",
	} {
		if names[name] != 1 {
			t.Errorf("GET %s held its part %s %d times, want once: every database part reads once, through landingPartWatch's seam",
				target, name, names[name])
		}
	}

	// Holding a part changes when it reads, never what it answers. The threads' as_of is the
	// database time of its own read, which no two reads share (listMyReplies).
	heldPage := held.partOf(t, "issue")
	for _, member := range slices.Sorted(maps.Keys(unheld.Shell)) {
		assertSameJSON(t, "shell."+member+" (held)", held.Shell[member], unheld.Shell[member])
	}
	for _, member := range slices.Sorted(maps.Keys(unheldPage)) {
		if member == "threads" {
			assertSameJSONExcept(t, "page.issue.threads (held)", heldPage[member], unheldPage[member], "as_of")
			continue
		}
		assertSameJSON(t, "page.issue."+member+" (held)", heldPage[member], unheldPage[member])
	}
}
