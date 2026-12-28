//go:build twobuild

package main

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

// markRead is a comment's mark as an open document holds it: who wrote it in the text, and who wrote it and its replies in
// the record beside the text.
type markRead struct {
	found          bool
	mark, recorded string
	replies        []string
}

func readMark(t *testing.T, document *crdt.Doc, comment string) markRead {
	t.Helper()
	tree, err := pmdoc.Read(document.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read the document's tree: %v", err)
	}
	attrs, found := pmdoc.FindMarkAttrs(tree, string(docs.MarkComment), comment)
	read := markRead{found: found, mark: attrs.By().Value()}
	value, _ := document.GetMap("marks").Get(comment)
	record, _ := value.(map[string]any)
	read.recorded, _ = record["by"].(string)
	replies, _ := record["replies"].([]any)
	for _, reply := range replies {
		held, _ := reply.(map[string]any)
		by, _ := held["by"].(string)
		read.replies = append(read.replies, by)
	}
	return read
}

// TestThePreviousBuildReadsAnAgentsMarkAsOneOfAnUnknownWriter: this build writes no agent's id into a document. A server of
// the build before, which runs beside it while a release rolls out, reads such a mark with the word that it has for a mark
// without a writer. It reads the text, the comments and their places as this build does, and its own edit keeps the marks.
func TestThePreviousBuildReadsAnAgentsMarkAsOneOfAnUnknownWriter(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	previous, current := builds.startPrevious(t, nil), builds.startCurrent(t, nil)
	project := uniqueProjectKey(t, "MKWR")
	current.createProject(t, project, "Marks of agents beside an earlier build")
	issue, spec := createDocument(t, current, project, "Two kinds of writers", "The quick brown fox jumps.\n\nThe lazy dog sleeps.\n")
	comments := "/api/v1/issues/" + issue + "/comments"
	quote := func(word string) map[string]any { return map[string]any{"artifact": "spec", "quote": word} }
	byAgent := func(body map[string]any) string {
		t.Helper()
		body["actor"] = seedSession("twobuild-mark-writer")
		return seededID(t, "an agent's comment", seedAgentCall(t, current, http.MethodPost, comments, body, http.StatusCreated))
	}
	byPerson := func(body map[string]any) string {
		t.Helper()
		return seededID(t, "a person's comment", current.call(t, http.MethodPost, comments, jsonBody(t, body), http.StatusCreated))
	}
	const unknown = "unknown"
	person := "user:" + dispatchTestLogin
	agents := byAgent(map[string]any{"body": "Which brown?", "anchor": quote("brown")})
	byPerson(map[string]any{"body": "This one.", "reply_to": agents})
	persons := byPerson(map[string]any{"body": "How lazy?", "anchor": quote("lazy")})
	byAgent(map[string]any{"body": "Very.", "reply_to": persons})

	require := func(when, text string) {
		t.Helper()
		for _, process := range []*dispatchProcess{previous, current} {
			where := when + ", the " + builds.buildName(process)
			// An edit through one server reaches the other a moment later.
			testwait.Eventually(t, where+" to read "+text, func() bool { return strings.Contains(process.documentText(t, spec), text) })
			document := checkedPageRoomDoc(t, checkedPageRoom(t, process, spec))
			for _, mark := range []struct {
				of, id string
				want   markRead
			}{
				{"the agent's comment", agents, markRead{found: true, mark: unknown, recorded: unknown, replies: []string{person}}},
				{"the person's comment", persons, markRead{found: true, mark: person, recorded: person, replies: []string{unknown}}},
			} {
				if read := readMark(t, document, mark.id); !reflect.DeepEqual(read, mark.want) {
					t.Errorf("%s reads the mark of %s as %+v, want %+v", where, mark.of, read, mark.want)
				}
			}
		}
		listed := make([]versionAnswer, 0, 2)
		for _, process := range []*dispatchProcess{previous, current} {
			answer := process.send(t, http.MethodGet, comments+"?artifact="+spec, "", asUser(dispatchTestLogin))
			if body := string(answer.body); answer.status != http.StatusOK || !strings.Contains(body, agents) || !strings.Contains(body, persons) {
				t.Fatalf("%s, the %s lists the document's comments as %s, want both", when, builds.buildName(process), answer)
			}
			listed = append(listed, versionAnswer(answer))
		}
		if difference, _ := answerDifference("GET /api/v1/issues/{key}/comments", listed[0], listed[1], acrossBuilds); difference != "" {
			t.Errorf("%s, the two builds list the comments and their places differently: %s", when, difference)
		}
	}
	require("as this build wrote them", "The quick brown fox jumps.")
	previous.call(t, http.MethodPost, "/api/v1/artifacts/"+spec+"/edits", `{"ops":[{"op":"replace","find":"fox","with":"hare"}]}`, http.StatusOK)
	require("after an edit through the earlier build", "The quick brown hare jumps.")
}
