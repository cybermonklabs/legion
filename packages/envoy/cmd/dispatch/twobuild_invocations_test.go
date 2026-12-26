//go:build twobuild

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"testing"
)

const mixedBuildInvocationDigest = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const mixedBuildSkipInvocationDiscovery = false

var errMixedBuildInvocationUnsupported = errors.New("the served document does not declare invocation support")

type mixedBuildInvocationClient struct {
	id         string
	digest     string
	invocation bool
}

type mixedBuildInvocationDocument struct {
	Invocations *bool                                 `json:"x-dispatch-invocations"`
	Paths       map[string]map[string]json.RawMessage `json:"paths"`
}

func mixedBuildReadInvocationDocument(t *testing.T, process *dispatchProcess) mixedBuildInvocationDocument {
	t.Helper()
	answer := process.send(t, http.MethodGet, "/api/v2/openapi", "", http.Header{"Accept-Encoding": {"identity"}})
	var document mixedBuildInvocationDocument
	if answer.status != http.StatusOK || json.Unmarshal(answer.body, &document) != nil || len(document.Paths) == 0 {
		t.Fatalf("read the served whole document: %s", answer)
	}
	return document
}

func mixedBuildChooseInvocationClient(t *testing.T, process *dispatchProcess, id string, explicit bool) (*mixedBuildInvocationClient, error) {
	t.Helper()
	client := &mixedBuildInvocationClient{id: id, digest: mixedBuildInvocationDigest}
	if mixedBuildSkipInvocationDiscovery && !explicit {
		client.invocation = true
		return client, nil
	}
	document := mixedBuildReadInvocationDocument(t, process)
	client.invocation = document.Invocations != nil && *document.Invocations
	if explicit && !client.invocation {
		return nil, errMixedBuildInvocationUnsupported
	}
	return client, nil
}

func (client *mixedBuildInvocationClient) headers(step string) http.Header {
	if !client.invocation {
		return asKeyed(dispatchTestLogin, client.id+":"+step)
	}
	header := asKeyed(dispatchTestLogin, step)
	header.Set("Dispatch-Invocation-Id", client.id)
	header.Set("Dispatch-Invocation-Digest", client.digest)
	return header
}

func TestInvocationModeStaysFixedAcrossSupportingAndOlderBuilds(t *testing.T) {
	t.Parallel()
	build := openPreviousBuild(t)
	_, fixed := os.LookupEnv("DISPATCH_RETRY_ROLLBACK_BUILD")
	if fixed {
		build = openPinnedBuild(t, "DISPATCH_RETRY_ROLLBACK_BUILD", retryRollbackCommit, "retry rollback", "retryRollbackCommit")
	} else if _, commit := twoBuildCurrentSource(t); build.commit != commit {
		t.Fatal("a mixed-build comparison requires DISPATCH_RETRY_ROLLBACK_BUILD; only the same-build comparison can omit it")
	}
	builds := newTwoBuildsOf(t, build)
	dispatchSlots.reserve(t, 2)
	older := builds.startPrevious(t, nil)
	on := builds.startCurrent(t, map[string]string{"DISPATCH_INVOCATIONS": "on"})
	olderDocument := mixedBuildReadInvocationDocument(t, older)
	if fixed && olderDocument.Invocations != nil {
		t.Fatalf("the pinned pre-support build advertises invocations: %v", *olderDocument.Invocations)
	}
	mixedBuildRequireInvocationDeclaration(t, on, true)
	project := uniqueProjectKey(t, "MODE")
	older.createProject(t, project, "Invocation mode during a roll")
	issue, _ := older.createIssueIn(t, project, "Keep the first mode", "The spec.")

	t.Run("discovery selects plain before the first write and keeps it on head", func(t *testing.T) {
		client, err := mixedBuildChooseInvocationClient(t, older, "plain-"+project, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, step := range []string{"note", "receipt"} {
			mixedBuildRequireOneMessageAcross(t, older, on, issue, "A plain "+step+" during the roll.", client.headers(step))
		}
		if client.invocation || client.headers("note").Get("Dispatch-Invocation-Id") != "" || client.headers("note").Get("Dispatch-Invocation-Digest") != "" {
			t.Fatal("the client did not keep the plain mode selected before its first write")
		}
	})

	t.Run("explicit invocation on an undeclared build sends nothing", func(t *testing.T) {
		beforeMessages, beforeKeys := mixedBuildWriteCounts(t, builds, issue)
		client, err := mixedBuildChooseInvocationClient(t, older, "explicit-"+project, true)
		if client != nil || !errors.Is(err, errMixedBuildInvocationUnsupported) {
			t.Fatalf("explicit invocation selected client=%+v error=%v, want refusal before a write", client, err)
		}
		afterMessages, afterKeys := mixedBuildWriteCounts(t, builds, issue)
		if afterMessages != beforeMessages || afterKeys != beforeKeys {
			t.Fatalf("explicit unsupported invocation wrote messages/keys: (%d,%d) -> (%d,%d)", beforeMessages, beforeKeys, afterMessages, afterKeys)
		}
	})

	if fixed {
		t.Run("the fixed older build really ignores invocation headers", func(t *testing.T) {
			plain := asKeyed(dispatchTestLogin, "ignored-"+project)
			body := "The pre-support build writes its ordinary key."
			first := mixedBuildPostMessage(t, older, issue, body, plain)
			header := plain.Clone()
			header.Set("Dispatch-Invocation-Id", "ignored-"+project)
			header.Set("Dispatch-Invocation-Digest", mixedBuildInvocationDigest)
			repeated := mixedBuildPostMessage(t, older, issue, body, header)
			mixedBuildRequireMessageReplay(t, first, repeated)
			mixedBuildRequireMessageCount(t, older, issue, body, 1)
		})
	}

	t.Run("the older state route cannot lose the reason", func(t *testing.T) {
		mixedBuildRequireStateAcross(t, builds, older, on, project, olderDocument, fixed)
	})

	stop(t, older)
	off := builds.launchCurrent(t, builds.databaseURL(t), map[string]string{"DISPATCH_INVOCATIONS": "off"})
	waitTwoBuildReady(t, off)
	mixedBuildRequireInvocationDeclaration(t, off, false)

	t.Run("supporting off and on builds handle the same step namespace", func(t *testing.T) {
		client := &mixedBuildInvocationClient{id: "off-on-" + project, digest: mixedBuildInvocationDigest, invocation: true}
		mixedBuildRequireOneMessageAcross(t, off, on, issue, "An invocation step written while advertising is off.", client.headers("off-note"))
		mixedBuildRequireOneMessageAcross(t, on, off, issue, "An invocation step retried while advertising is off.", client.headers("on-note"))
		bad := client.headers("refused")
		bad.Set("Dispatch-Invocation-Digest", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
		refused := off.send(t, http.MethodPost, "/api/v2/issues/"+issue+"/messages", `{"body":"The wrong digest runs nothing."}`, bad)
		if refused.status != http.StatusUnprocessableEntity || refused.code() != "KEY_REUSED" {
			t.Fatalf("declaration-off build did not bind the invocation digest: %s", refused)
		}
		mixedBuildRequireMessageCount(t, on, issue, "The wrong digest runs nothing.", 0)
	})

	t.Run("a discovered invocation stays an invocation on a supporting off build", func(t *testing.T) {
		client, err := mixedBuildChooseInvocationClient(t, on, "on-off-"+project, true)
		if err != nil {
			t.Fatal(err)
		}
		mixedBuildRequireOneMessageAcross(t, on, off, issue, "Discovery is not repeated when advertising changes.", client.headers("note"))
	})
}

func TestPlainAndInvocationStepKeysStaySeparateAcrossBuilds(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, map[string]string{"DISPATCH_INVOCATIONS": "on"})
	mixedBuildRequireInvocationDeclaration(t, current, true)
	project := uniqueProjectKey(t, "KEYS")
	previous.createProject(t, project, "Plain and invocation namespaces")
	issue, _ := previous.createIssueIn(t, project, "Separate keys", "The spec.")

	t.Run("the moving previous release selects its mode once", func(t *testing.T) {
		client, err := mixedBuildChooseInvocationClient(t, previous, "previous-"+project, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, step := range []string{"note", "receipt"} {
			mixedBuildRequireOneMessageAcross(t, previous, current, issue, "The moving previous release's "+step+".", client.headers(step))
		}
	})

	for _, row := range []struct {
		name, plain, invocation, step string
		invocationFirst               bool
	}{
		{name: "equal text plain first", plain: "equal-first", invocation: "first", step: "equal-first"},
		{name: "equal text invocation first", plain: "equal-after", invocation: "after", step: "equal-after", invocationFirst: true},
		{name: "joined text plain first", plain: "roll-1:note", invocation: "roll-1", step: "note"},
		{name: "joined text invocation first", plain: "roll-2:note", invocation: "roll-2", step: "note", invocationFirst: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			client, err := mixedBuildChooseInvocationClient(t, current, row.invocation, true)
			if err != nil {
				t.Fatal(err)
			}
			plainHeader := asKeyed(dispatchTestLogin, row.plain)
			plainBody, stepBody := row.name+": plain write.", row.name+": invocation write."
			var plain, step httpAnswer
			if row.invocationFirst {
				step = mixedBuildPostMessage(t, current, issue, stepBody, client.headers(row.step))
				plain = mixedBuildPostMessage(t, previous, issue, plainBody, plainHeader)
			} else {
				plain = mixedBuildPostMessage(t, previous, issue, plainBody, plainHeader)
				step = mixedBuildPostMessage(t, current, issue, stepBody, client.headers(row.step))
			}
			if mixedBuildMessageID(t, plain) == mixedBuildMessageID(t, step) || plain.header.Get("Idempotency-Replayed") != "" || step.header.Get("Idempotency-Replayed") != "" {
				t.Fatalf("plain and invocation requests did not write independently: plain=%s step=%s", plain, step)
			}
			for _, reader := range []*dispatchProcess{previous, current} {
				mixedBuildRequireMessageReplay(t, plain, mixedBuildPostMessage(t, reader, issue, plainBody, plainHeader))
				mixedBuildRequireMessageCount(t, reader, issue, plainBody, 1)
				mixedBuildRequireMessageCount(t, reader, issue, stepBody, 1)
			}
			mixedBuildRequireMessageReplay(t, step, mixedBuildPostMessage(t, current, issue, stepBody, client.headers(row.step)))
		})
	}

	t.Run("the moving previous release reads reason-bearing events", func(t *testing.T) {
		mixedBuildRequireStateAcross(t, builds, previous, current, project, mixedBuildReadInvocationDocument(t, previous), false)
	})
}

func mixedBuildRequireInvocationDeclaration(t *testing.T, process *dispatchProcess, want bool) {
	t.Helper()
	document := mixedBuildReadInvocationDocument(t, process)
	if document.Invocations == nil || *document.Invocations != want {
		t.Fatalf("served whole document invocation declaration = %v, want %t", document.Invocations, want)
	}
}

func mixedBuildPostMessage(t *testing.T, process *dispatchProcess, issue, text string, header http.Header) httpAnswer {
	t.Helper()
	answer := process.send(t, http.MethodPost, "/api/v2/issues/"+issue+"/messages", jsonBody(t, map[string]string{"body": text}), header)
	if answer.status != http.StatusCreated || answer.header.Get("Idempotency-Key") != header.Get("Idempotency-Key") {
		t.Fatalf("post step %q: %s headers=%v", header.Get("Idempotency-Key"), answer, answer.header)
	}
	return answer
}

func mixedBuildMessageID(t *testing.T, answer httpAnswer) string {
	t.Helper()
	var message struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer.body, &message); err != nil || message.ID == "" {
		t.Fatalf("decode the message answer: %v: %s", err, answer)
	}
	return message.ID
}

func mixedBuildRequireMessageReplay(t *testing.T, first, repeated httpAnswer) {
	t.Helper()
	if repeated.header.Get("Idempotency-Replayed") != "?1" || mixedBuildMessageID(t, first) != mixedBuildMessageID(t, repeated) {
		t.Fatalf("the retry did not replay its original message: first=%s repeated=%s headers=%v", first, repeated, repeated.header)
	}
}

func mixedBuildRequireOneMessageAcross(t *testing.T, first, second *dispatchProcess, issue, text string, header http.Header) {
	t.Helper()
	written := mixedBuildPostMessage(t, first, issue, text, header)
	if written.header.Get("Idempotency-Replayed") != "" {
		t.Fatalf("the first step unexpectedly replayed: %s", written)
	}
	repeated := mixedBuildPostMessage(t, second, issue, text, header)
	mixedBuildRequireMessageCount(t, second, issue, text, 1)
	mixedBuildRequireMessageReplay(t, written, repeated)
	mixedBuildRequireMessageReplay(t, written, mixedBuildPostMessage(t, first, issue, text, header))
	mixedBuildRequireMessageCount(t, first, issue, text, 1)
}

func mixedBuildRequireMessageCount(t *testing.T, reader *dispatchProcess, issue, text string, want int) {
	t.Helper()
	var messages []struct {
		Message struct {
			Body string `json:"body"`
		} `json:"message"`
	}
	getJSON(t, reader, "/api/v1/issues/"+issue+"/messages", &messages)
	count := 0
	for _, message := range messages {
		if message.Message.Body == text {
			count++
		}
	}
	if count != want {
		t.Fatalf("step %q wrote %d messages, want %d", text, count, want)
	}
}

func mixedBuildWriteCounts(t *testing.T, builds *twoBuilds, issue string) (messages, keys int) {
	t.Helper()
	if err := builds.database.Pool.QueryRow(t.Context(), `select
		(select count(*) from messages where issue_key = $1),
		(select count(*) from request_keys)`, issue).Scan(&messages, &keys); err != nil {
		t.Fatal(err)
	}
	return messages, keys
}

func mixedBuildRequireStateAcross(t *testing.T, builds *twoBuilds, older, current *dispatchProcess, project string, document mixedBuildInvocationDocument, fixed bool) {
	t.Helper()
	issue, _ := older.createIssueIn(t, project, "A reason survives the roll", "The spec.")
	path := "/api/v2/issues/" + issue + "/state"
	reason := "Close once with its reason during the roll."
	body := jsonBody(t, map[string]string{"state": "done", "reason": reason})
	header := asKeyed(dispatchTestLogin, "state-"+issue)
	before := older.call(t, http.MethodGet, "/api/v1/issues/"+issue, "", http.StatusOK)
	beforeMessages, _ := mixedBuildWriteCounts(t, builds, issue)
	beforeEvents := migrateRead[int](t, builds.database, `select count(*) from events
		where issue_key = $1 and type in ('issue.updated', 'issue.closed', 'message.created')`, issue)
	_, hasPut := document.Paths["/api/v2/issues/{key}/state"]["put"]
	if fixed && hasPut {
		t.Fatal("the fixed pre-support build unexpectedly declares the new state PUT")
	}
	first := older.send(t, http.MethodPut, path, body, header)
	if !hasPut {
		if first.status != http.StatusNotFound || first.code() != "NO_ROUTE" {
			t.Fatalf("the old missing PUT: %s, want 404 NO_ROUTE", first)
		}
		var beforeIssue, afterIssue struct {
			Status   string          `json:"status"`
			ClosedAt json.RawMessage `json:"closed_at"`
			LastSeq  int             `json:"last_seq"`
		}
		after := older.call(t, http.MethodGet, "/api/v1/issues/"+issue, "", http.StatusOK)
		if err := json.Unmarshal(before, &beforeIssue); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(after, &afterIssue); err != nil {
			t.Fatal(err)
		}
		if beforeIssue.Status != afterIssue.Status || string(beforeIssue.ClosedAt) != string(afterIssue.ClosedAt) || beforeIssue.LastSeq != afterIssue.LastSeq {
			t.Fatalf("the old missing PUT changed the issue: before=%s after=%s", before, after)
		}
		if afterEvents := migrateRead[int](t, builds.database, `select count(*) from events
			where issue_key = $1 and type in ('issue.updated', 'issue.closed', 'message.created')`, issue); afterEvents != beforeEvents {
			t.Fatalf("the old missing PUT changed state/message events: before=%d after=%d", beforeEvents, afterEvents)
		}
		mixedBuildRequireMessageCount(t, older, issue, reason, 0)
		if afterMessages, _ := mixedBuildWriteCounts(t, builds, issue); afterMessages != beforeMessages {
			t.Fatalf("the old missing PUT wrote a note: before=%d after=%d", beforeMessages, afterMessages)
		}
		var keys int
		if err := builds.database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key = $1`, header.Get("Idempotency-Key")).Scan(&keys); err != nil || keys != 0 {
			t.Fatalf("the old missing PUT claimed %d keys: %v", keys, err)
		}
		first = current.send(t, http.MethodPut, path, body, header)
	}
	if first.status != http.StatusOK || first.header.Get("Idempotency-Replayed") != "" {
		t.Fatalf("the first supported state PUT: %s headers=%v", first, first.header)
	}
	for range 2 {
		repeated := current.send(t, http.MethodPut, path, body, header)
		if repeated.status != http.StatusOK || repeated.header.Get("Idempotency-Replayed") != "?1" || string(repeated.body) != string(first.body) {
			t.Fatalf("the state PUT retry changed its answer: first=%s repeated=%s headers=%v", first, repeated, repeated.header)
		}
	}
	for _, reader := range []*dispatchProcess{older, current} {
		var state struct {
			Status   string  `json:"status"`
			ClosedAt *string `json:"closed_at"`
		}
		getJSON(t, reader, "/api/v1/issues/"+issue, &state)
		if state.Status != "done" || state.ClosedAt == nil {
			t.Fatalf("the reader lost the close: %+v", state)
		}
		mixedBuildRequireMessageCount(t, reader, issue, reason, 1)
	}
	type issueEvent struct {
		ID      int64           `json:"id"`
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}
	var oldEvents, newEvents []issueEvent
	getJSON(t, current, "/api/v1/issues/"+issue+"/events", &newEvents)
	getJSON(t, older, "/api/v1/issues/"+issue+"/events", &oldEvents)
	for _, event := range newEvents {
		if !slices.ContainsFunc(oldEvents, func(old issueEvent) bool { return old.ID == event.ID && old.Type == event.Type }) {
			t.Fatalf("the older event reader lost event %d (%s): old=%+v", event.ID, event.Type, oldEvents)
		}
	}
	closed, reasoned := 0, 0
	for _, event := range oldEvents {
		if event.Type == "issue.closed" {
			closed++
		}
		if event.Type != "issue.updated" {
			continue
		}
		var payload struct {
			Status string `json:"status"`
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Reason == reason && payload.Status == "done" {
			reasoned++
		}
	}
	if closed != 1 || reasoned != 1 {
		t.Fatalf("the older reader sees %d closes and %d reason-bearing updates, want one each", closed, reasoned)
	}
	openIssue, _ := older.createIssueIn(t, project, "An ordinary write after the reason events", "The spec.")
	retitle := fmt.Sprintf(`{"title":%q}`, "The older build still writes after the reason-bearing events")
	plain := asKeyed(dispatchTestLogin, "after-reason-"+openIssue)
	written := older.send(t, http.MethodPatch, "/api/v2/issues/"+openIssue, retitle, plain)
	repeated := current.send(t, http.MethodPatch, "/api/v2/issues/"+openIssue, retitle, plain)
	if written.status != http.StatusOK || repeated.status != http.StatusOK || repeated.header.Get("Idempotency-Replayed") != "?1" {
		t.Fatalf("ordinary keyed writes no longer cross builds after reason events: first=%s repeated=%s", written, repeated)
	}
}
