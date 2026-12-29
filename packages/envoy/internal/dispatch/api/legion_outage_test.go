package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Only the project's own proven daemon writes its outage, with the project's outage grant on: the
// grant admits no other caller.
func TestLegionOutageAcceptsOnlyItsProvenProjectDaemon(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true, outageIssueProjects: []string{brokerTestProject}})
	project := brokerTestProject
	if got := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": "Outage"}); got.Code != http.StatusCreated {
		t.Fatalf("create project: %d %s", got.Code, got.Body.String())
	}
	caller := newBrokerCaller(t)
	body := map[string]any{"action": "join", "item": 1, "effect": 1, "kind": "start", "subject": project + "-1/task", "episode": 1, "last_error": "launch refused"}
	path := "/api/v2/projects/" + project + "/legion-outages"
	rig.broker.Says("non-daemon", liveNamedToken(caller.jkt))
	rig.requireCreateRefused(t, func() *http.Request {
		return caller.presenting(t, http.MethodPost, path, "non-daemon", body)
	})
	t.Run("other project's daemon", func(t *testing.T) {
		rig.broker.Says("other-project", liveDaemonTokenOf(caller.jkt, "OTHER"))
		rig.requireCreateRefused(t, func() *http.Request {
			return caller.presenting(t, http.MethodPost, path, "other-project", body)
		})
		end := map[string]any{"action": "end", "item": 1, "effect": 2}
		response := rig.serve(caller.presenting(t, http.MethodPost, path, "other-project", end))
		requireRefused(t, response, http.StatusForbidden, apicode.ProjectScope.V1Name())
		if got := response.Header().Get("WWW-Authenticate"); got != "" {
			t.Errorf("unexpected authentication challenge on end: %q", got)
		}
	})
	t.Run("daemon session on a person-scoped token", func(t *testing.T) {
		token := liveDaemonToken(caller.jkt)
		token.ProjectScope, token.Projects = ciphertoken.ProjectScopePerson, nil
		rig.broker.Says("person", token)
		response := rig.serve(caller.presenting(t, http.MethodPost, path, "person", body))
		requireRefused(t, response, http.StatusForbidden, apicode.RoleHolderForbidden.V1Name())
		if got := response.Header().Get("WWW-Authenticate"); got != "" {
			t.Errorf("unexpected authentication challenge for person: %q", got)
		}
	})
	t.Run("no legion status", func(t *testing.T) {
		token := liveDaemonToken(caller.jkt)
		token.Scope = "dispatch.write"
		rig.broker.Says("no-legion-status", token)
		response := rig.serve(caller.presenting(t, http.MethodPost, path, "no-legion-status", body))
		if response.Code != http.StatusForbidden {
			t.Errorf("status %d %s, want 403", response.Code, response.Body.String())
		}
	})
	if got := countRows(t, rig.database, "select count(*) from issues"); got != 0 {
		t.Fatalf("unauthorized writes created %d issues", got)
	}
	rig.broker.Says("daemon", liveDaemonToken(caller.jkt))
	got := rig.serve(caller.presenting(t, http.MethodPost, path, "daemon", body))
	if got.Code != http.StatusOK {
		t.Fatalf("proven project daemon: %d %s, want 200", got.Code, got.Body.String())
	}

	rig.broker.Says("issue-creator", liveIssueCreateToken(caller.jkt, project, brokerTestSession))
	effects := countRows(t, rig.database, "select count(*) from core_outage_effects where project = $1", project)
	for _, tc := range []struct {
		action string
		body   map[string]any
	}{
		{"join", outageJoin(1, 2, project+"-1/another-task", "launch refused")},
		{"end", map[string]any{"action": "end", "item": 1, "effect": 3}},
	} {
		t.Run(tc.action+" with issue-create but no daemon identity", func(t *testing.T) {
			request := caller.presenting(t, http.MethodPost, path, "issue-creator", tc.body)
			request.Header.Set(contracts.IdempotencyKeyHeader, "issue-creator-"+tc.action)
			response := rig.serve(request)
			requireRefused(t, response, http.StatusForbidden, apicode.RoleHolderForbidden.V1Name())
			if got := response.Header().Get("WWW-Authenticate"); got != "" {
				t.Errorf("unexpected authentication challenge: %q", got)
			}
			if got := countRows(t, rig.database, "select count(*) from core_outage_effects where project = $1", project); got != effects {
				t.Errorf("refused %s changed outage effects from %d to %d", tc.action, effects, got)
			}
		})
	}
}

type outageRig struct {
	*brokerTokenRig
	caller *brokerCaller
	path   string
}

func newOutageRig(t *testing.T) *outageRig {
	t.Helper()
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true, outageIssueProjects: []string{brokerTestProject}})
	if got := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": brokerTestProject, "name": "Outage"}); got.Code != http.StatusCreated {
		t.Fatalf("create project: %d %s", got.Code, got.Body.String())
	}
	caller := newBrokerCaller(t)
	rig.broker.Says("daemon", liveDaemonToken(caller.jkt))
	return &outageRig{brokerTokenRig: rig, caller: caller, path: "/api/v2/projects/" + brokerTestProject + "/legion-outages"}
}

func (r *outageRig) send(t *testing.T, key string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	request := r.caller.presenting(t, http.MethodPost, r.path, "daemon", body)
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	return r.serve(request)
}

func outageJoin(item, effect int64, subject, lastError string) map[string]any {
	return map[string]any{"action": "join", "item": item, "effect": effect, "kind": "step", "subject": subject, "episode": effect, "last_error": lastError}
}

// With enforcement on, a project the outage grant does not name gets no outage issue: the join is
// refused 403 ISSUE_CREATE_SCOPE_REQUIRED naming issue-create and writes nothing. The refusal
// releases its key, so the daemon's repeat of the same join under the same key opens the issue once
// the deployment names the project (the server built again on the same store, as a rollout does).
// A refusal kept under the key would answer that repeat the 403 again.
func TestLegionOutageOpensOnceTheDeploymentGrantsItsProject(t *testing.T) {
	t.Parallel()
	ungranted := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true})
	if got := ungranted.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": brokerTestProject, "name": "Outage"}); got.Code != http.StatusCreated {
		t.Fatalf("create project: %d %s", got.Code, got.Body.String())
	}
	caller := newBrokerCaller(t)
	join := func() *http.Request {
		request := caller.presenting(t, http.MethodPost, "/api/v2/projects/"+brokerTestProject+"/legion-outages", "daemon",
			outageJoin(1, 61, "A/x", "launch refused"))
		request.Header.Set(contracts.IdempotencyKeyHeader, "outage-before-its-grant")
		return request
	}
	ungranted.broker.Says("daemon", liveDaemonToken(caller.jkt))
	ungranted.requireCreateRefused(t, join)
	if got := countRows(t, ungranted.database, "select (select count(*) from core_outage_items) + (select count(*) from core_outage_effects)"); got != 0 {
		t.Fatalf("the refused join left %d outage rows, want none", got)
	}

	granted := newBrokerTokenRigOn(t, testServerOptions{store: ungranted.database, issueCreateScope: true, outageIssueProjects: []string{brokerTestProject}})
	granted.broker.Says("daemon", liveDaemonToken(caller.jkt))
	opened := decodeBody[legionOutageRecord](t, wantStatus(t, "the same join under its key once the project is granted", granted.serve(join()), http.StatusOK))
	if opened.Issue == "" || opened.Ended {
		t.Fatalf("the granted join answered %+v, want the open outage issue", opened)
	}
	if got := countRows(t, granted.database, "select count(*) from core_outage_items where dispatch_issue = $1", opened.Issue); got != 1 {
		t.Errorf("the granted join left %d outage items for %s, want 1", got, opened.Issue)
	}
}

// A join opens one issue, assigned to the project's default and holding the error as a comment;
// another obligation adds a comment; a repeat of an effect adds nothing; a changed body under the
// same effect is refused; the end closes the issue through the issue writer once.
func TestLegionOutageOpensCommentsAndClosesOnce(t *testing.T) {
	t.Parallel()
	r := newOutageRig(t)
	first := r.send(t, "o-1", outageJoin(1, 11, "A/x", "launch refused: no pod"))
	if first.Code != http.StatusOK {
		t.Fatalf("first join: %d %s", first.Code, first.Body.String())
	}
	opened := decodeBody[legionOutageRecord](t, first)
	var assignee, status string
	if err := r.database.Pool.QueryRow(context.Background(), `select coalesce(assignee,''), status from issues where key=$1`, opened.Issue).Scan(&assignee, &status); err != nil {
		t.Fatal(err)
	}
	var want string
	if err := r.database.Pool.QueryRow(context.Background(), `select default_assignee from projects where key=$1`, brokerTestProject).Scan(&want); err != nil {
		t.Fatal(err)
	}
	if assignee != want || status == "done" {
		t.Fatalf("opened issue assignee %q status %q, want the project default %q and open", assignee, status, want)
	}
	if second := r.send(t, "o-2", outageJoin(1, 12, "B/y", "no start error is recorded")); second.Code != http.StatusOK || decodeBody[legionOutageRecord](t, second).Issue != opened.Issue {
		t.Fatalf("second join: %d %s", second.Code, second.Body.String())
	}
	if repeat := r.send(t, "o-1b", outageJoin(1, 11, "A/x", "launch refused: no pod")); repeat.Code != http.StatusOK {
		t.Fatalf("repeated effect under a new key: %d %s", repeat.Code, repeat.Body.String())
	}
	if changed := r.send(t, "o-1c", outageJoin(1, 11, "A/x", "a different error")); changed.Code < 400 || changed.Code >= 500 {
		t.Fatalf("changed body under the same effect: %d %s, want a refusal", changed.Code, changed.Body.String())
	}
	if got := countRows(t, r.database, "select count(*) from comments where issue_key=$1", opened.Issue); got != 2 {
		t.Fatalf("comments on the outage = %d, want 2 (one per obligation)", got)
	}
	if got := countRows(t, r.database, "select count(*) from comments where issue_key=$1 and body like '%launch refused: no pod%'", opened.Issue); got != 1 {
		t.Fatalf("comments holding the first error = %d, want 1", got)
	}
	end := map[string]any{"action": "end", "item": 1, "effect": 13}
	if closed := r.send(t, "o-end", end); closed.Code != http.StatusOK {
		t.Fatalf("end: %d %s", closed.Code, closed.Body.String())
	}
	if again := r.send(t, "o-end-2", end); again.Code != http.StatusOK {
		t.Fatalf("repeated end: %d %s", again.Code, again.Body.String())
	}
	if err := r.database.Pool.QueryRow(context.Background(), `select status from issues where key=$1`, opened.Issue).Scan(&status); err != nil || status != "done" {
		t.Fatalf("outage issue status %q (%v), want done", status, err)
	}
	if got := countRows(t, r.database, "select count(*) from events where issue_key=$1 and type='issue.closed'", opened.Issue); got != 1 {
		t.Fatalf("status-change events = %d, want exactly one close through the issue writer", got)
	}
	if got := countRows(t, r.database, "select count(*) from issues where project_key=$1", brokerTestProject); got != 1 {
		t.Fatalf("issues = %d, want one outage issue", got)
	}
}

func TestFirstOutageCommentAttributesItsOwnSpecReference(t *testing.T) {
	t.Parallel()
	r := newOutageRig(t)
	issue := brokerTestProject + "-1"
	ref := "dispatch://" + issue + "/spec"
	opened := decodeBody[legionOutageRecord](t, wantStatus(t, "open the outage citing only its spec",
		r.send(t, "open", outageJoin(1, 1, "A/x", ref)), http.StatusOK))
	if opened.Issue != issue {
		t.Fatalf("outage opened %q, want %q", opened.Issue, issue)
	}
	var document, comment string
	var eventTypes []string
	var eventIDs, sequences []int64
	var payload model.CommentEventPayload
	if err := r.database.Pool.QueryRow(t.Context(), `
		select a.id::text, c.id::text,
			(select array_agg(type order by id) from events where issue_key = $1),
			(select array_agg(id order by id) from events where issue_key = $1),
			(select array_agg(seq order by id) from events where issue_key = $1),
			(select payload from events where issue_key = $1 and type = 'comment.created')
		from artifacts a join comments c on c.issue_key = a.issue_key
		where a.issue_key = $1 and a.is_primary
	`, issue).Scan(&document, &comment, &eventTypes, &eventIDs, &sequences, &payload); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(eventTypes, []string{"issue.created", "comment.created"}) ||
		!slices.Equal(sequences, []int64{1, 2}) || len(eventIDs) != 2 || eventIDs[0] <= 0 || eventIDs[1] <= eventIDs[0] {
		t.Fatalf("events for %s in order: types %v, IDs %v, sequences %v", issue, eventTypes, eventIDs, sequences)
	}
	if payload.Comment.ID != comment || payload.Comment.IssueKey == nil || *payload.Comment.IssueKey != issue {
		t.Fatalf("stored comment %s on %s differs from the event's comment %+v", comment, issue, payload.Comment)
	}
	requireIndexedMentions(t, r.handler, "outage comment", "dispatch://"+issue+"/comment/"+comment, ref)
	want := []model.ChangedReference{{Kind: "artifact", ID: document, Ref: ref}, {Kind: "issue", ID: issue}}
	if got := payload.ReferencesChanged; !slices.Equal(got, want) || payload.ReferencesChangedTruncated {
		t.Fatalf("outage spec reference changes = %+v, want %+v", got, want)
	}
	t.Logf("spec-only cited document %s and its owning issue %s; event types %v, IDs %v, sequences %v",
		document, issue, eventTypes, eventIDs, sequences)
}

func TestSavedOutageEndReplaysUnderAFreshKeyWhileItsIssueOwnerIsHeld(t *testing.T) {
	t.Parallel()
	r := newOutageRig(t)
	opened := decodeBody[legionOutageRecord](t, wantStatus(t, "open the outage",
		r.send(t, "open", outageJoin(1, 1, "A/x", "no pod")), http.StatusOK))
	end := map[string]any{"action": "end", "item": 1, "effect": 2}
	first := wantStatus(t, "end the outage", r.send(t, "first-end", end), http.StatusOK)
	firstRecord := decodeBody[legionOutageRecord](t, first)
	if !firstRecord.Ended || firstRecord.Issue != opened.Issue {
		t.Fatalf("end outcome %+v, want the closed outage %s", firstRecord, opened.Issue)
	}
	handler, pid := oneConnectionHandler(t, r.deps)
	hold := holdKeyOwner(t, r.database, opened.Issue)
	defer hold.Release()
	const replayKey = "fresh-end-key"
	request := r.caller.presenting(t, http.MethodPost, r.path, "daemon", end)
	request.Header.Set(contracts.IdempotencyKeyHeader, replayKey)
	rowEvents := countRows(t, r.database, `select count(*) from events where issue_key = $1`, opened.Issue)
	reply := answeredAtOnce(t, hold, handler, pid, request, "the saved outage end under a fresh HTTP key")
	if reply.Code != http.StatusOK || reply.Body.String() != first.Body.String() {
		t.Fatalf("replayed end answered %d %s, want 200 %s", reply.Code, reply.Body, first.Body)
	}
	if got := countRows(t, r.database, `select count(*) from request_keys where idempotency_key = $1 and status = 200`, replayKey); got != 1 {
		t.Fatalf("the fresh HTTP key has %d successful receipts, want one", got)
	}
	if got := countRows(t, r.database, `select count(*) from events where issue_key = $1`, opened.Issue); got != rowEvents {
		t.Fatalf("replay left %d issue events, want the original %d", got, rowEvents)
	}
	if got := countRows(t, r.database, `select count(*) from core_outage_effects where project = $1 and item = 1 and operation = 'end'`, brokerTestProject); got != 1 {
		t.Fatalf("saved outage end has %d effects, want one", got)
	}
	requireReadOnlyIssueHold(t, hold.Tx, opened.Issue)
	t.Logf("the daemon received 200 on the fresh HTTP key with one saved end effect and no additional event while %s's owner stayed held", opened.Issue)
}

// A private project's daemon opens the project's outage although the token's person is not on the
// project's list: the token names the project, so the project check takes the write by its list
// (R-35), and the issue create the join runs holds the issue's project to the viewer the sight gate
// made for that write (viewerFrom), which sees the project the token lists, not to the person's own.
func TestAPrivateProjectsDaemonOpensItsOutageByItsList(t *testing.T) {
	t.Parallel()
	r := newOutageRig(t)
	const owner = "outage-owner"
	seedPeople(t, r.database, owner)
	tx, err := r.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	by := model.Actor{Kind: "user", ID: owner}
	if _, _, err := access.SetOwner(t.Context(), tx, r.deps.Events, brokerTestProject, owner, by); err != nil {
		t.Fatalf("give %s to %s: %v", brokerTestProject, owner, err)
	}
	if _, _, err := access.SetVisibility(t.Context(), tx, r.deps.Events, brokerTestProject, model.ProjectPrivate, by); err != nil {
		t.Fatalf("make %s private: %v", brokerTestProject, err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	joined := r.send(t, "private-join", outageJoin(1, 21, "A/x", "launch refused: no pod"))
	if joined.Code != http.StatusOK {
		t.Fatalf("the daemon's join on private %s, its person %s not listed: %d %s, want 200", brokerTestProject, brokerTestPerson, joined.Code, joined.Body.String())
	}
	if opened := decodeBody[legionOutageRecord](t, joined); opened.Issue == "" ||
		countRows(t, r.database, "select count(*) from issues where key=$1 and project_key=$2", opened.Issue, brokerTestProject) != 1 {
		t.Fatalf("the join answered %s, want the outage issue it opened in %s", joined.Body.String(), brokerTestProject)
	}
}

// A join that comes after its item ended is applied, not refused: the daemon queues joins under
// other issues than the end's, and its board rows of different issues run as they come due, so a
// join can reach Dispatch after the end. It answers ended, as a repeat of a join the item took
// before it ended does, records its effect, and posts no comment on the closed issue; the same
// request sent again under its key replays that answer, and its effect sent with another body is
// refused KEY_REUSED. The control is that repeat, which answers ended with or without the late
// join's rule.
func TestLegionOutageJoinAfterItsItemEndedAnswersEnded(t *testing.T) {
	t.Parallel()
	r := newOutageRig(t)
	first := r.send(t, "late-1", outageJoin(1, 51, "A/x", "launch refused"))
	if first.Code != http.StatusOK {
		t.Fatalf("first join: %d %s", first.Code, first.Body.String())
	}
	issue := decodeBody[legionOutageRecord](t, first).Issue
	if ended := r.send(t, "late-end", map[string]any{"action": "end", "item": 1, "effect": 52}); ended.Code != http.StatusOK {
		t.Fatalf("end: %d %s", ended.Code, ended.Body.String())
	}
	want := legionOutageRecord{Project: brokerTestProject, Item: 1, Issue: issue, Ended: true}
	if repeat := r.send(t, "late-1b", outageJoin(1, 51, "A/x", "launch refused")); repeat.Code != http.StatusOK || decodeBody[legionOutageRecord](t, repeat) != want {
		t.Fatalf("control: the first join sent again under a new key after the end: %d %s, want 200 %+v", repeat.Code, repeat.Body.String(), want)
	}
	late := outageJoin(1, 53, "B/y", "no start error is recorded")
	for _, attempt := range []struct {
		name     string
		replayed string
	}{{"first sent", ""}, {"sent again under its key", "?1"}} {
		got := r.send(t, "late-2", late)
		if got.Code != http.StatusOK || decodeBody[legionOutageRecord](t, got) != want || got.Header().Get(contracts.IdempotencyReplayedHeader) != attempt.replayed {
			t.Fatalf("a new join of item 1 after it ended, %s: %d %s (%s %q), want 200 %+v (%q)", attempt.name, got.Code, got.Body.String(),
				contracts.IdempotencyReplayedHeader, got.Header().Get(contracts.IdempotencyReplayedHeader), want, attempt.replayed)
		}
	}
	if got := countRows(t, r.database, "select count(*) from comments where issue_key=$1", issue); got != 1 {
		t.Fatalf("comments on the ended outage = %d, want 1: a join after the end posts none", got)
	}
	if got := countRows(t, r.database, "select count(*) from core_outage_effects where project=$1 and item=1 and effect=53 and operation='join' and subject='B/y'", brokerTestProject); got != 1 {
		t.Fatalf("recorded effects of the late join = %d, want 1", got)
	}
	if changed := r.send(t, "late-2c", outageJoin(1, 53, "B/y", "a different error")); changed.Code != http.StatusUnprocessableEntity || decodeBody[refusalAnswer](t, changed).Code != "KEY_REUSED" {
		t.Fatalf("the late join's effect sent with another body under a new key: %d %s, want 422 KEY_REUSED", changed.Code, changed.Body.String())
	}
}

// Two concurrent opens of different items in one project leave one open outage issue: the other is
// refused and writes nothing, to be sent again after the open one ends. A later open of another
// item while one is open is refused 503 OUTAGE_NOT_READY and writes nothing; the same open, under
// the same key the daemon's effect gives it, opens the project's next outage issue once the open
// one has ended, which it can only do because that refusal releases the key (storedStatus).
func TestLegionOutageKeepsOneOpenOutagePerProject(t *testing.T) {
	t.Parallel()
	r := newOutageRig(t)
	answers := make([]*httptest.ResponseRecorder, 2)
	var group sync.WaitGroup
	for i := range answers {
		group.Add(1)
		go func() {
			defer group.Done()
			answers[i] = r.send(t, "open-"+string(rune('a'+i)), outageJoin(int64(i+1), int64(20+i), "T/"+string(rune('a'+i)), "refused"))
		}()
	}
	group.Wait()
	ok := 0
	for _, a := range answers {
		if a.Code == http.StatusOK {
			ok++
		}
	}
	if ok != 1 {
		t.Fatalf("concurrent opens answered %d and %d, want exactly one success", answers[0].Code, answers[1].Code)
	}
	if got := countRows(t, r.database, "select count(*) from issues where project_key=$1", brokerTestProject); got != 1 {
		t.Fatalf("issues after concurrent opens = %d, want one", got)
	}
	if got := countRows(t, r.database, "select count(*) from core_outage_items where project=$1 and not ended", brokerTestProject); got != 1 {
		t.Fatalf("open outage items = %d, want one", got)
	}
	var openItem int64
	if err := r.database.Pool.QueryRow(context.Background(), "select item from core_outage_items where project=$1 and not ended", brokerTestProject).Scan(&openItem); err != nil {
		t.Fatal(err)
	}
	later := outageJoin(3, 30, "T/c", "refused")
	if refused := r.send(t, "open-c", later); refused.Code != http.StatusServiceUnavailable || decodeBody[refusalAnswer](t, refused).Code != "OUTAGE_NOT_READY" {
		t.Fatalf("an open of another item while item %d is open: %d %s, want 503 OUTAGE_NOT_READY", openItem, refused.Code, refused.Body.String())
	}
	if got := countRows(t, r.database, "select count(*) from issues where project_key=$1", brokerTestProject); got != 1 {
		t.Fatalf("issues after the refused open = %d, want one", got)
	}
	if ended := r.send(t, "end-open", map[string]any{"action": "end", "item": openItem, "effect": 40}); ended.Code != http.StatusOK {
		t.Fatalf("end item %d: %d %s", openItem, ended.Code, ended.Body.String())
	}
	if retried := r.send(t, "open-c", later); retried.Code != http.StatusOK || decodeBody[legionOutageRecord](t, retried).Item != 3 {
		t.Fatalf("the open sent again under its own key after item %d ended: %d %s, want 200 for item 3", openItem, retried.Code, retried.Body.String())
	}
	if got := countRows(t, r.database, "select count(*) from issues where project_key=$1", brokerTestProject); got != 2 {
		t.Fatalf("issues after the retried open = %d, want two", got)
	}
}

// A join whose answer is lost after commit is recovered under its key with the same issue, and
// opens no second issue.
func TestLegionOutageRecoversALostAnswer(t *testing.T) {
	t.Parallel()
	r := newOutageRig(t)
	ctx := context.Background()
	if _, err := r.database.Pool.Exec(ctx, `create function lose_outage_answer() returns trigger language plpgsql as $$
		begin raise exception 'the test loses the answer'; end $$;
		create trigger lose_outage_answer before update on request_keys
		for each row when (new.idempotency_key = 'lost-outage' and new.status is not null)
		execute function lose_outage_answer()`); err != nil {
		t.Fatal(err)
	}
	body := outageJoin(1, 31, "L/x", "launch refused")
	first := r.send(t, "lost-outage", body)
	if first.Code != http.StatusOK {
		t.Fatalf("first join: %d %s", first.Code, first.Body.String())
	}
	opened := decodeBody[legionOutageRecord](t, first)
	if _, err := r.database.Pool.Exec(ctx, `drop trigger lose_outage_answer on request_keys;
		update request_keys set leased_at = now() - interval '1 hour' where idempotency_key = 'lost-outage'`); err != nil {
		t.Fatal(err)
	}
	again := r.send(t, "lost-outage", body)
	if again.Code != http.StatusOK || decodeBody[legionOutageRecord](t, again).Issue != opened.Issue {
		t.Fatalf("recovered join: %d %s, want issue %s", again.Code, again.Body.String(), opened.Issue)
	}
	if got := countRows(t, r.database, "select count(*) from issues where project_key=$1", brokerTestProject); got != 1 {
		t.Fatalf("issues after the recovered join = %d, want one", got)
	}
}
