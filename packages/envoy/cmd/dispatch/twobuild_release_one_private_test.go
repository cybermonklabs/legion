//go:build twobuild_release_one

package main

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// TestADirectConversationOfAPrivateProjectReadsAsMissingByIDOnBothBuilds: a direct message that the
// base stored, the session's answer to it and a direct post of release 1 are of a session that works
// in a private project. A full member outside the project reads each by its id, at the message
// routes of the base and at the message and comment routes of release 1, as an id no post has, while
// both processes serve one database. The three lists of the session's conversations on release 1
// answer that member as for a session nobody knows, with a count of 0. The person who wrote the
// posts reads the message and its answer on both builds, and the direct post on release 1.
//
// Production changes that fail it: access.CommentClause passing a post of no issue and no document
// without access.PartyClause, and agentCommentRootsCTE listing one with no condition of its own.
func TestADirectConversationOfAPrivateProjectReadsAsMissingByIDOnBothBuilds(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	base := roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "the base")
	head := roll.startHead(t)
	roll.makeIssue(t, base, "RPV")
	s := releaseOneSessionID()
	const word = "zebraquill"
	message := releaseOneDirectMessage(t, base, s, "The base's direct message: "+word+".", "steer", nil)
	requireReleaseOneDeliveredOnce(t, roll, message, s, releaseOneOnTime, "the base's direct message")
	answer := releaseOneID(t, "the session answers the message on the base", releaseOneCall(t, base, http.MethodPost, "/api/v1/messages/"+message+"/reply",
		releaseOneSessionAnswer(s, "The session's answer: "+word+".", 1), agentBearer()), http.StatusCreated)
	post := releaseOneDirectPost(t, head, s, "Release 1's direct post: "+word+".", "steer", nil)

	const outsider = "outsider@example.com"
	releaseOneExec(t, roll.database, "the two people", `insert into people (email, member_kind) values ($1, 'full'), ($2, 'full') on conflict do nothing`, dispatchTestLogin, outsider)
	releaseOneExec(t, roll.database, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
	releaseOneExec(t, roll.database, "place the session", `insert into session_projects (session_id, project_key) values ($1, $2) on conflict do nothing`, s, roll.project)
	releaseOneExec(t, roll.database, "tie the session to its person", `insert into session_owners (session_id, login) values ($1, $2) on conflict do nothing`, s, dispatchTestLogin)
	releaseOneExec(t, roll.database, "make the project private", `update projects set visibility = 'private', owner = $2 where key = $1`, roll.project, dispatchTestLogin)

	perRequest := regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|\d{4}-\d\d-\d\dT[0-9:.]+Z`)
	requireAlike := func(what string, got, unknown httpAnswer) {
		t.Helper()
		if got.status != unknown.status || perRequest.ReplaceAllString(string(got.body), "<value>") != perRequest.ReplaceAllString(string(unknown.body), "<value>") {
			t.Errorf("%s: %s, want the answer for an id nobody holds, %s", what, got, unknown)
		}
		if strings.Contains(string(got.body), word) {
			t.Errorf("%s holds the conversation's words: %s", what, got)
		}
	}
	messages, comments := []string{"/api/v1/messages/", "/api/v2/messages/"}, []string{"/api/v1/comments/", "/api/v2/comments/"}
	for _, read := range []struct {
		build string
		p     *dispatchProcess
		paths []string
		ids   []string
	}{
		{"the base", base, messages, []string{message, answer}},
		{"release 1", head, messages, []string{message, answer}},
		{"release 1", head, comments, []string{message, answer, post}},
	} {
		for _, path := range read.paths {
			unknown := releaseOneCall(t, read.p, http.MethodGet, path+uuid.NewString(), nil, asUser(outsider))
			if unknown.status != http.StatusNotFound {
				t.Errorf("%s answers GET %s of an id nobody holds %s, want 404", read.build, path, unknown)
			}
			for _, id := range read.ids {
				what := fmt.Sprintf("%s: GET %s%s", read.build, path, id)
				requireAlike(what, releaseOneCall(t, read.p, http.MethodGet, path+id, nil, asUser(outsider)), unknown)
				if own := releaseOneCall(t, read.p, http.MethodGet, path+id, nil, asReleaseOnePerson()); own.status != http.StatusOK || !strings.Contains(string(own.body), word) {
					t.Errorf("%s as its writer: %s, want 200 with its words", what, own)
				}
			}
		}
	}
	for _, path := range []string{"/api/v2/agents/%s/comments", "/api/v1/agents/%s/messages", "/api/v2/agents/%s/messages"} {
		listed := releaseOneCall(t, head, http.MethodGet, fmt.Sprintf(path, s), nil, asUser(outsider))
		requireAlike("release 1: GET "+path, listed, releaseOneCall(t, head, http.MethodGet, fmt.Sprintf(path, uuid.NewString()), nil, asUser(outsider)))
		if path != "/api/v1/agents/%s/messages" && !strings.Contains(string(listed.body), `"total":0`) {
			t.Errorf("release 1: GET %s: %s, want a count of 0", path, listed)
		}
		if own := releaseOneCall(t, head, http.MethodGet, fmt.Sprintf(path, s), nil, asReleaseOnePerson()); own.status != http.StatusOK || !strings.Contains(string(own.body), message) {
			t.Errorf("release 1: GET %s as the writer: %s, want 200 with the message", path, own)
		}
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}
