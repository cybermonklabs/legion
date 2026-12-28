package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// A private project's daemon opens the project's outage although the token's person is not on the
// project's list: the token names the project, so the project check takes the write by its list
// (R-35), and the join writes in the project that the token lists (admittedIssueWriteProject), not
// in those that the person's own viewer sees.
func TestAPrivateProjectsDaemonOpensItsOutageByItsList(t *testing.T) {
	t.Parallel()
	for _, memberKind := range []string{"full", "restricted"} {
		t.Run(memberKind, func(t *testing.T) {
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
			if _, _, err := access.SetVisibility(t.Context(), tx, r.deps.Events, brokerTestProject, model.ProjectPrivate, by, noWaitRestriction); err != nil {
				t.Fatalf("make %s private: %v", brokerTestProject, err)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			seedMember(t, r.database, r.deps, brokerTestPerson, memberKind, "")
			joined := r.send(t, "private-join", outageJoin(1, 21, "A/x", "launch refused: no pod"))
			if joined.Code != http.StatusOK {
				t.Fatalf("the daemon's join on private %s, its person %s not listed: %d %s, want 200", brokerTestProject, brokerTestPerson, joined.Code, joined.Body.String())
			}
			opened := decodeBody[legionOutageRecord](t, joined)
			want := legionOutageRecord{Project: brokerTestProject, Item: 1, Issue: opened.Issue}
			if opened.Issue == "" || opened != want {
				t.Fatalf("the first join answered %+v, want the open outage in %s", opened, brokerTestProject)
			}
			for _, reader := range []struct {
				name string
				read *httptest.ResponseRecorder
			}{
				{"daemon", r.serve(r.caller.presenting(t, http.MethodGet, "/api/v1/issues/"+opened.Issue+"/comments", "daemon", nil))},
				{"person", r.asPerson(t, http.MethodGet, "/api/v1/issues/"+opened.Issue+"/comments", nil)},
			} {
				if reader.read.Code != http.StatusNotFound {
					t.Errorf("%s's ordinary read of private outage comments: %d %s, want 404", reader.name, reader.read.Code, reader.read.Body)
				}
			}
			second := outageJoin(1, 22, "B/y", "another launch refused")
			for _, key := range []string{"private-second-join", "private-second-join-retry"} {
				got := r.send(t, key, second)
				if got.Code != http.StatusOK || decodeBody[legionOutageRecord](t, got) != want {
					t.Fatalf("join with fresh key %s: %d %s, want 200 %+v", key, got.Code, got.Body, want)
				}
			}
			changed := r.send(t, "private-changed-effect", outageJoin(1, 22, "B/y", "changed error"))
			if changed.Code != http.StatusUnprocessableEntity || decodeBody[refusalAnswer](t, changed).Code != "KEY_REUSED" {
				t.Fatalf("changed content under an existing effect: %d %s, want 422 KEY_REUSED", changed.Code, changed.Body)
			}
			if got := countRows(t, r.database, "select count(*) from comments where issue_key=$1", opened.Issue); got != 2 {
				t.Fatalf("comments after join and retry = %d, want 2", got)
			}
			if got := countRows(t, r.database, "select count(*) from core_outage_effects where project=$1 and item=1", brokerTestProject); got != 2 {
				t.Fatalf("effects after join, retry and refused changed content = %d, want 2", got)
			}
			end := map[string]any{"action": "end", "item": 1, "effect": 23}
			want.Ended = true
			for _, key := range []string{"private-end", "private-end-retry"} {
				got := r.send(t, key, end)
				if got.Code != http.StatusOK || decodeBody[legionOutageRecord](t, got) != want {
					t.Fatalf("end with fresh key %s: %d %s, want 200 %+v", key, got.Code, got.Body, want)
				}
			}
			late := r.send(t, "private-late-join", outageJoin(1, 24, "C/z", "late launch refused"))
			if late.Code != http.StatusOK || decodeBody[legionOutageRecord](t, late) != want {
				t.Fatalf("join after the private outage ended: %d %s, want 200 %+v", late.Code, late.Body, want)
			}
			var ended bool
			var status string
			if err := r.database.Pool.QueryRow(t.Context(), `
				select o.ended, i.status from core_outage_items o join issues i on i.key=o.dispatch_issue
				where o.project=$1 and o.item=1
			`, brokerTestProject).Scan(&ended, &status); err != nil || !ended || status != "done" {
				t.Fatalf("outage ended=%v issue status=%q (%v), want ended and done", ended, status, err)
			}
			for _, check := range []struct {
				name  string
				query string
				arg   string
				want  int64
			}{
				{"issues", "select count(*) from issues where project_key=$1", brokerTestProject, 1},
				{"comments", "select count(*) from comments where issue_key=$1", opened.Issue, 2},
				{"close events", "select count(*) from events where issue_key=$1 and type='issue.closed'", opened.Issue, 1},
				{"effects", "select count(*) from core_outage_effects where project=$1 and item=1", brokerTestProject, 4},
			} {
				if got := countRows(t, r.database, check.query, check.arg); got != check.want {
					t.Errorf("%s after all private outage writes = %d, want %d", check.name, got, check.want)
				}
			}
		})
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

func TestOutageRowsStayWithinTheirProjectUnderTheRequestRole(t *testing.T) {
	t.Parallel()
	rig := newOutageRig(t)
	const marker = "Authorized outage failure marker"
	opened := rig.send(t, "private-outage-open", outageJoin(1, 1, "visible-obligation", marker))
	requireTaken(t, "open the authorized outage", opened, http.StatusOK)
	issue := decodeBody[legionOutageRecord](t, opened).Issue
	seedSnapshotReader(t, rig.database)
	takeProjectFromTheReader(t, rig.database, rig.deps.Events, brokerTestProject)
	for _, table := range []string{"core_outage_items", "core_outage_effects"} {
		for _, reader := range []struct {
			viewer store.Viewer
			want   int
		}{
			{store.Viewer{Open: true, Person: snapshotReader}, 0},
			{store.Viewer{Open: true, Person: brokerTestPerson, Sees: []string{brokerTestProject}}, 1},
		} {
			if count := metadataRowCount(t, rig.database, reader.viewer,
				`select count(*) from `+table+` where project = $1`, brokerTestProject); count != reader.want {
				t.Errorf("raw %s count = %d, want %d", table, count, reader.want)
			}
		}
	}
	owner := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+issue+"/comments", nil)
	requireTaken(t, "owner reads outage details", owner, http.StatusOK)
	if !strings.Contains(owner.Body.String(), marker) {
		t.Errorf("authorized outage details lack marker: %s", owner.Body)
	}
	for _, raw := range []string{`{`, `{"action":"join","item":-1,"effect":0}`} {
		send := func(project string) *httptest.ResponseRecorder {
			request := httptest.NewRequest(http.MethodPost, "/api/v2/projects/"+project+"/legion-outages", strings.NewReader(raw))
			request.RemoteAddr = brokerTestAddress
			request.Header.Set("X-Dispatch-User", snapshotReader)
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
			return rig.serve(request)
		}
		hidden, missing := send(brokerTestProject), send(missingProject)
		if hidden.Code < 400 || hidden.Code >= 500 {
			t.Errorf("hidden outage write: %d %s, want a client refusal", hidden.Code, hidden.Body)
		}
		metadataMissingTwin(t, hidden, missing, brokerTestProject, missingProject)
	}
}
