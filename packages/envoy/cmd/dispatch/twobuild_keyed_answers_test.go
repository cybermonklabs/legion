//go:build twobuild

package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestThePreviousBuildWritesNothingUnderAKeyThisBuildAnswered repeats on the previous build two writes of this one. A key
// that holds a whole answer gives it. A key whose server died in the step after the commit holds what the commit knew: a
// build that does not read it refuses the repeat as a write that committed.
func TestThePreviousBuildWritesNothingUnderAKeyThisBuildAnswered(t *testing.T) {
	t.Parallel()
	builds := newTwoBuildsOf(t, openPreviousBuild(t))
	dispatchSlots.reserve(t, 2)
	older, newer := builds.startPrevious(t, nil), builds.startCurrent(t, nil)
	project := uniqueProjectKey(t, "KEYS")
	newer.createProject(t, project, "Keys of both builds")
	_, artifactID := newer.createIssueIn(t, project, "An edit repeated on the previous build", "Before the edit.")
	ctx := testwait.Context(t)
	replayed := func(answer httpAnswer) bool { return answer.header.Get(contracts.IdempotencyReplayedHeader) == "?1" }

	const priorityKey, priorities = "priority-of-this-build", "/api/v2/priorities"
	priority := `{"id":"both-builds","title":"One answer on both builds","description":"Written once."}`
	first := newer.send(t, http.MethodPost, priorities, priority, asKeyed(dispatchTestLogin, priorityKey))
	if first.status != http.StatusCreated {
		t.Fatalf("this build writes the priority: %s", first)
	}
	again := older.send(t, http.MethodPost, priorities, priority, asKeyed(dispatchTestLogin, priorityKey))
	ofPriority := func(answer httpAnswer) string {
		body, _, _ := strings.Cut(string(answer.body), `"write_recipients":`)
		return body
	}
	if again.status != first.status || !replayed(again) || ofPriority(again) != ofPriority(first) {
		t.Errorf("the previous build repeats the priority: %s, want this build's answer %s", again, first)
	}

	const editKey, marker = "edit-of-this-build", "Written once."
	edits := "/api/v1/artifacts/" + artifactID + "/edits"
	edit := fmt.Sprintf(`{"ops":[{"op":"insert","after":"end","markdown":%q}]}`, marker+"\n")
	if answer := newer.send(t, http.MethodPost, edits, edit, asKeyed(dispatchTestLogin, editKey)); answer.status != http.StatusOK {
		t.Fatalf("this build edits the document: %s", answer)
	}
	lost, err := builds.database.Pool.Exec(ctx, `
		update request_keys set status = null, headers = null, response = null, leased_at = now() - interval '1 hour',
			recovery = jsonb_build_object('unsettled_answer', jsonb_build_object(
				'status', status, 'headers', headers, 'response', translate(encode(response, 'base64'), E'\n', '')))
		where idempotency_key = $1 and status = 200`, editKey)
	if err != nil || lost.RowsAffected() != 1 {
		t.Fatalf("put the key of the edit back to what its commit left: %s, %v, want one key", lost, err)
	}
	repeat := older.send(t, http.MethodPost, edits, edit, asKeyed(dispatchTestLogin, editKey))
	refused := repeat.status == http.StatusConflict && repeat.code() == "KEY_COMMITTED"
	if !refused && (repeat.status != http.StatusOK || !replayed(repeat)) {
		t.Errorf("the previous build repeats the edit: %s, want the commit's answer or 409 KEY_COMMITTED", repeat)
	}
	for _, process := range []*dispatchProcess{older, newer} {
		text := process.call(t, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/text", "", http.StatusOK)
		if strings.Count(string(text), marker) != 1 {
			t.Errorf("the %s reads %s after the repeat, want the edit once", builds.buildName(process), text)
		}
	}
}
