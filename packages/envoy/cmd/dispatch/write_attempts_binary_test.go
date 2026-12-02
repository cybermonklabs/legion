package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheBinaryRunsAConflictingWriteAgainAsANewAttempt(t *testing.T) {
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		SettleDelay: 300 * time.Millisecond,
		Env:         map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_PARENT_STATUS_RULE": "on"},
	})
	process.waitHealthy(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s\n%s", dispatchOutputHeading, process.Output.String())
		}
	})
	beforeMetrics := process.call(t, http.MethodGet, "/metrics", "", http.StatusOK)
	const project = "TRIES"
	process.createProject(t, project, "Write attempts")
	issue := func(t *testing.T, title string) (key, artifactID string) {
		t.Helper()
		return process.createIssueIn(t, project, title, "Before the edit.")
	}

	const editBody = `{"ops":[{"op":"insert","after":"end","markdown":"Made by the API."}]}`
	const edited = "Before the edit.\n\nMade by the API.\n"
	t.Run("a_edit_before_first_write", func(t *testing.T) {
		_, artifact := issue(t, "Edit refused before the first write")
		path := "/api/v1/artifacts/" + artifact + "/edits"
		// Clear the seed's pending settlement timer. A write that takes over an armed
		// timer rearms it on exit even if the edit fails, which prevents a retry.
		process.call(t, http.MethodPost, "/api/v1/artifacts/_test/quiesce", "", http.StatusOK)
		before := readAttemptDocument(t, database, artifact)
		fault := armBinaryConflict(t, process, http.MethodPost, path, "40001", 1, 1, "before_first_write")
		const key = "first-write-edit"
		answer := process.send(t, http.MethodPost, path, editBody, asKeyed(dispatchTestLogin, key))
		requireRetriedBinaryWrite(t, process, http.MethodPost, path, "40001", "", fault, http.StatusOK)
		requireBinaryAnswer(t, answer, http.StatusOK)
		requireAttemptDocument(t, readAttemptDocument(t, database, artifact), before.versions+1, edited)
		var marked int
		readAttemptSQL(t, database.Pool, `select count(*) from request_keys
			where idempotency_key = $1 and status = 200 and committed_at is not null and attempt = 1`, []any{key}, &marked)
		if marked != 1 {
			t.Fatalf("the edit left %d marked successful keys in holder generation 1, want one", marked)
		}
	})

	t.Run("b_edit_at_commit_with_a_browser", func(t *testing.T) {
		_, artifact := issue(t, "Edit refused at COMMIT with a browser connected")
		path := "/api/v1/artifacts/" + artifact + "/edits"
		before := readAttemptDocument(t, database, artifact)
		browser := process.openEditor(t, artifact, "Before the edit.\n")
		const hold = 2 * time.Second
		setRecoveryHold := func(delay time.Duration) {
			process.call(t, http.MethodPost, "/_test/room-recovery-holds",
				encodedBody(t, map[string]any{"artifact_id": artifact, "delay_ms": delay.Milliseconds()}), http.StatusNoContent)
		}
		setRecoveryHold(hold)
		defer setRecoveryHold(0)
		fault := armBinaryConflict(t, process, http.MethodPost, path, "40001", 1, 1, "commit")
		answer := process.send(t, http.MethodPost, path, editBody, asKeyed(dispatchTestLogin, "commit-edit"))
		requireBinaryAnswer(t, answer, http.StatusOK)
		attempts := requireRetriedBinaryWrite(t, process, http.MethodPost, path, "40001", "commit", fault, http.StatusOK)
		rooms := attempts[0].Rooms
		if len(rooms) != 1 || rooms[0].ArtifactID != artifact || rooms[0].Generation == 0 || rooms[0].FailedAt.IsZero() ||
			rooms[0].RecoveredAt.Sub(rooms[0].FailedAt) < hold || attempts[1].StartedAt.Before(rooms[0].RecoveredAt) {
			t.Fatalf("attempt 2 started at %s; want it to start after %s's failed room was held for %s and recovered: %+v",
				attempts[1].StartedAt, artifact, hold, rooms)
		}
		requireAttemptDocument(t, readAttemptDocument(t, database, artifact), before.versions+1, edited)

		// Recovery closes the failed browser connection; a fresh connection must see the
		// committed edit and be able to append text to the document.
		testwait.Receive(t, "the failed room's browser connection to end", browser.Ended)
		browser = process.openEditor(t, artifact, edited)
		const withBrowserEdit = "Before the edit. Appended by the browser.\n\nMade by the API.\n"
		replaceText(t, browser, "Before the edit.", "Before the edit. Appended by the browser.")
		waitForDocumentText(t, process, artifact, withBrowserEdit)
		browser.Close()
		latest := testwait.Until(t, "the browser append to produce a stored version", func() (attemptDocument, bool) {
			state := readAttemptDocument(t, database, artifact)
			return state, state.versions >= before.versions+2
		})
		requireAttemptDocument(t, latest, before.versions+2, withBrowserEdit)
	})

	t.Run("c_daemon_status_patch_40P01", func(t *testing.T) {
		key, _ := issue(t, "Daemon status patch")
		path := "/api/v1/issues/" + key
		var sequence int64
		readAttemptSQL(t, database.Pool, `select last_seq from issues where key = $1`, []any{key}, &sequence)
		fault := armBinaryConflict(t, process, http.MethodPatch, path, "40P01", 1, 1, "before_first_write")
		answer := process.send(t, http.MethodPatch, path, daemonStatusBody(t, key, sequence), daemonStatusHeaders())
		requireBinaryAnswer(t, answer, http.StatusOK)
		requireRetriedBinaryWrite(t, process, http.MethodPatch, path, "40P01", "statement", fault, http.StatusOK)
		requireAttemptIssueStatus(t, database, key, "in_progress")
		requireAttemptEvents(t, database, key, "issue.updated", 1)
	})

	t.Run("d_claim_delete_v2_patch_and_large_upload", func(t *testing.T) {
		claimed, _ := issue(t, "Release a claim")
		claimPath := "/api/v1/issues/" + claimed + "/claim"
		process.call(t, http.MethodPost, claimPath, `{}`, http.StatusOK)
		fault := armBinaryConflict(t, process, http.MethodDelete, claimPath, "40001", 1, 1, "before_first_write")
		process.call(t, http.MethodDelete, claimPath, `{}`, http.StatusOK)
		requireRetriedBinaryWrite(t, process, http.MethodDelete, claimPath, "40001", "", fault, http.StatusOK)
		var cleared bool
		readAttemptSQL(t, database.Pool, `select claimed_by is null and claimed_at is null from issues where key = $1`, []any{claimed}, &cleared)
		if !cleared {
			t.Fatalf("%s still holds its claim", claimed)
		}
		requireAttemptEvents(t, database, claimed, "issue.released", 1)

		patched, _ := issue(t, "Patch a title through v2")
		patchPath := "/api/v2/issues/" + patched
		fault = armBinaryConflict(t, process, http.MethodPatch, patchPath, "40001", 1, 1, "before_first_write")
		const title = "Patched through v2"
		answer := process.send(t, http.MethodPatch, patchPath, encodedBody(t, map[string]string{"title": title}),
			asKeyed(dispatchTestLogin, "v2-title"))
		requireBinaryAnswer(t, answer, http.StatusOK)
		requireRetriedBinaryWrite(t, process, http.MethodPatch, patchPath, "40001", "statement", fault, http.StatusOK)
		var storedTitle string
		readAttemptSQL(t, database.Pool, `select title from issues where key = $1`, []any{patched}, &storedTitle)
		if storedTitle != title {
			t.Fatalf("%s's stored title = %q, want %q", patched, storedTitle, title)
		}
		requireAttemptEvents(t, database, patched, "issue.updated", 1)

		uploaded, _ := issue(t, "Upload a file larger than one MiB")
		uploadPath := "/api/v1/issues/" + uploaded + "/artifacts"
		fault = armBinaryConflict(t, process, http.MethodPost, uploadPath, "40001", 1, 1, "before_first_write")
		const filename = "large.bin"
		file := bytes.Repeat([]byte{0, 1, 3, 7}, (1<<18)+1)
		body, contentType, err := apitest.MultipartUpload(map[string]string{"name": filename}, filename, "application/octet-stream", file)
		if err != nil {
			t.Fatal(err)
		}
		headers := asKeyed(dispatchTestLogin, "large-upload")
		headers.Set("Content-Type", contentType)
		answer = process.send(t, http.MethodPost, uploadPath, body.String(), headers)
		requireBinaryAnswer(t, answer, http.StatusCreated)
		requireRetriedBinaryWrite(t, process, http.MethodPost, uploadPath, "40001", "", fault, http.StatusCreated)
		var receipt struct {
			Artifact struct{ ID string } `json:"artifact"`
		}
		if err := json.Unmarshal(answer.body, &receipt); err != nil || receipt.Artifact.ID == "" {
			t.Fatalf("read the uploaded artifact's id: %v: %s", err, answer)
		}
		var artifacts, versions int
		var content []byte
		readAttemptSQL(t, database.Pool, `select (select count(*) from artifacts where issue_key = $1 and name = $2),
			(select count(*) from artifact_versions where artifact_id = $3),
			(select content from artifact_versions where artifact_id = $3 and number = 1)`, []any{uploaded, filename, receipt.Artifact.ID}, &artifacts, &versions, &content)
		if artifacts != 1 || versions != 1 || !bytes.Equal(content, file) {
			t.Fatalf("upload left %d artifacts and %d versions; version 1 has %d bytes (match: %v), want one artifact with one %d-byte version",
				artifacts, versions, len(content), bytes.Equal(content, file), len(file))
		}
		requireAttemptEvents(t, database, uploaded, "artifact.created", 1)
	})

	t.Run("e_status_change_runs_out_of_attempts", func(t *testing.T) {
		key, _ := issue(t, "Start a status change again after exhaustion")
		path := "/api/v1/issues/" + key + "/status-change"
		const requestKey = "start-after-exhaustion"
		const body = `{"status":"in_progress"}`
		headers := asKeyed(dispatchTestLogin, requestKey)
		fault := armBinaryConflict(t, process, http.MethodPost, path, "40001", "every", 1, "before_first_write")
		answer := process.send(t, http.MethodPost, path, body, headers)
		requireBinaryWriteConflict(t, answer, requestKey)
		attempts := readBinaryWriteAttempts(t, process, http.MethodPost, path)
		requireBinaryAttemptRequest(t, attempts, "", 3)
		for _, attempt := range attempts {
			attempt.requireConflict(t, "40001", "statement", fault)
		}
		if row := readBinaryKey(t, database, requestKey); row.rows != 0 {
			t.Fatalf("exhaustion left %+v under the key, want no row", row)
		}
		requireAttemptEvents(t, database, key, "issue.updated", 0)

		clearBinaryConflict(t, process, fault)
		answer = process.send(t, http.MethodPost, path, body, headers)
		requireBinaryAnswer(t, answer, http.StatusOK)
		all := readBinaryWriteAttempts(t, process, http.MethodPost, path)
		if len(all) != 4 {
			t.Fatalf("got %d attempts after the repeat, want 3 failed and one successful: %+v", len(all), all)
		}
		requireBinaryAttemptRequest(t, all[3:], attempts[0].RequestID, 1)
		all[3].requireSuccess(t, http.StatusOK)
		requireAttemptIssueStatus(t, database, key, "in_progress")
		requireAttemptEvents(t, database, key, "issue.updated", 1)
	})

	t.Run("f_status_change_after_a_committed_step_and_resumed", func(t *testing.T) {
		parent, _ := issue(t, "Start a parent and its child")
		created := process.call(t, http.MethodPost, "/api/v1/issues", encodedBody(t, map[string]any{
			"project": project, "title": "Start the child after its parent", "parent": parent, "force": true,
		}), http.StatusCreated)
		var child struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(created, &child); err != nil || child.Key == "" {
			t.Fatalf("read the created child's key: %v: %s", err, created)
		}
		path := "/api/v1/issues/" + parent + "/status-change"
		const requestKey = "resume-after-a-committed-step"
		const body = `{"status":"in_progress","include_children":true}`
		headers := asKeyed(dispatchTestLogin, requestKey)
		fault := armBinaryConflict(t, process, http.MethodPost, path, "40001", 1, 2, "before_first_write")
		answer := process.send(t, http.MethodPost, path, body, headers)
		requireBinaryAnswer(t, answer, http.StatusInternalServerError)
		first := readBinaryWriteAttempts(t, process, http.MethodPost, path)
		requireBinaryAttemptRequest(t, first, "", 1)
		first[0].requireConflict(t, "40001", "statement", fault)
		requireBinaryStatusChanges(t, answer, parent)
		if first[0].WritingTransactions != 2 {
			t.Fatalf("the trace has %d writing transactions, want the committed parent and the refused child", first[0].WritingTransactions)
		}
		point := readBinaryKey(t, database, requestKey)
		if point.rows != 1 || point.recovery == "" || !slices.Equal(point.steps, []string{parent}) {
			t.Fatalf("the first run kept %+v, want a recovery point for %s alone", point, parent)
		}
		requireAttemptEvents(t, database, parent, "issue.updated", 1)
		requireAttemptEvents(t, database, child.Key, "issue.updated", 0)

		clearBinaryConflict(t, process, fault)
		fault = armBinaryConflict(t, process, http.MethodPost, path, "40001", "every", 1, "before_first_write")
		answer = process.send(t, http.MethodPost, path, body, headers)
		requireBinaryWriteConflict(t, answer, requestKey)
		requireBinaryStatusChanges(t, answer, parent)
		all := readBinaryWriteAttempts(t, process, http.MethodPost, path)
		if len(all) != 4 {
			t.Fatalf("got %d attempts after the second request, want one from the first and three from the repeat: %+v", len(all), all)
		}
		requireBinaryAttemptRequest(t, all[1:], first[0].RequestID, 3)
		for _, attempt := range all[1:] {
			attempt.requireConflict(t, "40001", "statement", fault)
		}
		if kept := readBinaryKey(t, database, requestKey); kept.rows != 1 || kept.recovery != point.recovery || !slices.Equal(kept.steps, point.steps) {
			t.Fatalf("resumed conflicts left recovery %+v, want unchanged recovery %+v", kept, point)
		}
		requireAttemptEvents(t, database, parent, "issue.updated", 1)
		requireAttemptEvents(t, database, child.Key, "issue.updated", 0)

		clearBinaryConflict(t, process, fault)
		answer = process.send(t, http.MethodPost, path, body, headers)
		requireBinaryAnswer(t, answer, http.StatusOK)
		requireBinaryStatusChanges(t, answer, parent, child.Key)
		after := readBinaryWriteAttempts(t, process, http.MethodPost, path)
		if len(after) != 5 {
			t.Fatalf("got %d attempts after the third request, want one more successful attempt: %+v", len(after), after)
		}
		requireBinaryAttemptRequest(t, after[4:], all[1].RequestID, 1)
		after[4].requireSuccess(t, http.StatusOK)
		for _, key := range []string{parent, child.Key} {
			requireAttemptIssueStatus(t, database, key, "in_progress")
			requireAttemptEvents(t, database, key, "issue.updated", 1)
		}
		if finished := readBinaryKey(t, database, requestKey); finished.rows != 1 || !slices.Equal(finished.steps, []string{parent, child.Key}) {
			t.Fatalf("the completed key kept %+v, want a single step row for each issue in order", finished)
		}
	})

	t.Run("h_metrics_deltas", func(t *testing.T) {
		after := process.call(t, http.MethodGet, "/metrics", "", http.StatusOK)
		for _, route := range []struct {
			name               string
			retries, conflicts int64
		}{
			{"POST /api/v1/artifacts/{id}/edits", 2, 0},
			{daemonStatusRoute, 1, 0},
			{"DELETE /api/v1/issues/{key}/claim", 1, 0},
			{"PATCH /api/v2/issues/{key}", 1, 0},
			{"POST /api/v1/issues/{key}/artifacts", 1, 0},
			{"POST /api/v1/issues/{key}/status-change", 4, 2},
		} {
			requireWriteCounterDeltas(t, beforeMetrics, after, route.name, route.retries, route.conflicts)
		}
	})
}

func armBinaryConflict(t *testing.T, process *dispatchProcess, method, path, state string, attempts any, tx int, place string) string {
	t.Helper()
	body := encodedBody(t, map[string]any{
		"method": method, "path": path, "sqlstate": state, "attempts": attempts, "transaction": tx, "place": place,
	})
	answer := process.call(t, http.MethodPost, "/_test/write-conflicts", body, http.StatusCreated)
	var armed struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer, &armed); err != nil || armed.ID == "" {
		t.Fatalf("arming the conflict returned no case id: %v: %s", err, answer)
	}
	t.Cleanup(func() { clearBinaryConflict(t, process, armed.ID) })
	return armed.ID
}

func clearBinaryConflict(t *testing.T, process *dispatchProcess, id string) {
	t.Helper()
	process.call(t, http.MethodDelete, "/_test/write-conflicts/"+id, "", http.StatusNoContent)
}

func requireRetriedBinaryWrite(t *testing.T, process *dispatchProcess, method, path, state, place, fault string, status int) []binaryWriteAttempt {
	t.Helper()
	attempts := readBinaryWriteAttempts(t, process, method, path)
	requireBinaryAttemptRequest(t, attempts, "", 2)
	attempts[0].requireConflict(t, state, place, fault)
	attempts[1].requireSuccess(t, status)
	return attempts
}

func requireBinaryAnswer(t *testing.T, answer httpAnswer, status int) {
	t.Helper()
	if answer.status != status {
		t.Fatalf("answered %s, want HTTP %d", answer, status)
	}
}

func requireBinaryWriteConflict(t *testing.T, answer httpAnswer, key string) {
	t.Helper()
	if answer.status != http.StatusServiceUnavailable || answer.code() != "WRITE_CONFLICT" ||
		answer.header.Get("Retry-After") != "1" || answer.header.Get("Cache-Control") != "no-store" || answer.header.Get("Idempotency-Key") != key {
		t.Fatalf("answered %s with headers %v; want 503 WRITE_CONFLICT, Retry-After: 1, Cache-Control: no-store, and Idempotency-Key: %s", answer, answer.header, key)
	}
}

func requireBinaryStatusChanges(t *testing.T, answer httpAnswer, keys ...string) {
	t.Helper()
	var body struct {
		Changed []struct {
			Key    string `json:"key"`
			Status string `json:"status"`
		} `json:"changed"`
	}
	if err := json.Unmarshal(answer.body, &body); err != nil {
		t.Fatalf("read the status change's entries: %v: %s", err, answer)
	}
	var changed []string
	for _, entry := range body.Changed {
		if entry.Status != "in_progress" {
			t.Errorf("%s's changed entry has status %s, want in_progress", entry.Key, entry.Status)
		}
		changed = append(changed, entry.Key)
	}
	if !slices.Equal(changed, keys) {
		t.Fatalf("changed entries %v, want %v in commit order", changed, keys)
	}
}

func requireAttemptIssueStatus(t *testing.T, database *store.Store, key, want string) {
	t.Helper()
	var status string
	readAttemptSQL(t, database.Pool, `select status from issues where key = $1`, []any{key}, &status)
	if status != want {
		t.Fatalf("%s has status %q, want %q", key, status, want)
	}
}

type attemptDocument struct {
	versions int
	markdown string
}

func readAttemptDocument(t *testing.T, database *store.Store, artifact string) attemptDocument {
	t.Helper()
	var state attemptDocument
	readAttemptSQL(t, database.Pool, `select count(*), coalesce((select markdown from artifact_versions
		where artifact_id = $1 order by number desc limit 1), '') from artifact_versions where artifact_id = $1`, []any{artifact}, &state.versions, &state.markdown)
	return state
}

func requireAttemptDocument(t *testing.T, state attemptDocument, versions int, markdown string) {
	t.Helper()
	if state.versions != versions || state.markdown != markdown {
		t.Fatalf("document has %d versions and latest markdown %q, want %d versions and %q", state.versions, state.markdown, versions, markdown)
	}
}

type binaryKeyState struct {
	rows     int
	recovery string
	steps    []string
}

func readBinaryKey(t *testing.T, database *store.Store, key string) binaryKeyState {
	t.Helper()
	var state binaryKeyState
	readAttemptSQL(t, database.Pool, `select count(*), coalesce(max(recovery::text), ''),
		array(select entry->>'key' from request_key_steps where idempotency_key = $1 order by id)
		from request_keys where idempotency_key = $1`, []any{key}, &state.rows, &state.recovery, &state.steps)
	return state
}
