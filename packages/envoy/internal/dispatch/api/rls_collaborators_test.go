package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The two sessions of TestTheCollaboratorsOfAnIssueNameNoSessionItsReaderDoesNotSee, each with the
// title it stamps on its comment.
const (
	collaboratorSeenTester        = "ses_seen_tester"
	collaboratorSeenTesterTitle   = "The tester bob sees"
	collaboratorHiddenTester      = "ses_hidden_tester"
	collaboratorHiddenTesterTitle = "The tester of the hidden project"
)

// TestTheCollaboratorsOfAnIssueNameNoSessionItsReaderDoesNotSee (INFRA-6168 R3): the collaborators
// of an issue its reader sees, GET /api/v1/issues/{key}/collaborators and GET
// /api/v2/issues/{key}/collaborators, name no session that the session rule hides from that reader
// (access.SessionClause, dispatch_session_visible): no agent row of it, no title, no Legion entry,
// and no replaced_by or replaced_at of another session's entry that names it, so the answer reads
// as one where that session does not exist. Row security passes the issue's events and its role
// holders by the issue alone, whatever session they name, so the answer applies the rule where it
// is built (forgetHiddenSessions).
//
// While every project is public, alice files OPEN-1 in the public project OPEN, and the issue's
// daemon publishes ses_seen_tester as its tester and then ses_hidden_tester in its place. Each
// session comments on OPEN-1 under a title of its own, through the shared token. ses_seen_tester
// acted in OPEN alone, and ses_hidden_tester in OPEN and in HIDE: the row writes their
// session_projects pairs itself, as the backfill records a session's acts, since an act through
// the shared token records none. Then HIDE turns private, owned by alice. alice sees HIDE, and so
// both sessions; bob, a full member that HIDE's list does not name, sees ses_seen_tester alone.
//
// While every project is public, bob reads the bodies alice reads, and each names both sessions.
// Once HIDE is private, alice reads each body byte for byte as before, and bob reads alice's answer
// with ses_hidden_tester missing: no row of it, and ses_seen_tester, which stood before it in the
// tester role, the role's last session, replaced by nobody. Neither of bob's bodies holds the
// hidden session's id or title.
//
// Control: issueCollaboratorsOf without its call of forgetHiddenSessions fails the row: bob's
// bodies name ses_hidden_tester, as the current tester and as ses_seen_tester's replaced_by.
func TestTheCollaboratorsOfAnIssueNameNoSessionItsReaderDoesNotSee(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	handler, database, deps := newTestServer(t, testServerOptions{})
	seedPeople(t, database, "bob")
	key := createInteractionIssue(t, handler, "OPEN", "The issue both testers worked", "spec").Key
	createAdviceProject(t, handler, "HIDE")

	seenAt := roleRecordedAt(t, publishRoleHolders(t, handler, key, []issueRoleHolder{{Role: "tester", Session: collaboratorSeenTester}}), "tester")
	awaitDatabasePast(t, database, seenAt)
	hiddenAt := roleRecordedAt(t, publishRoleHolders(t, handler, key, []issueRoleHolder{{Role: "tester", Session: collaboratorHiddenTester}}), "tester")
	for _, session := range []struct{ id, title string }{
		{collaboratorSeenTester, collaboratorSeenTesterTitle},
		{collaboratorHiddenTester, collaboratorHiddenTesterTitle},
	} {
		wantStatus(t, session.id+"'s comment", bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
			"body": "Tests pass, says " + session.id + ".", "actor": claimActorBody(session.id, session.title),
		}), http.StatusCreated)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into session_projects (session_id, project_key, first_at) values ($1, 'OPEN', now()), ($2, 'OPEN', now()), ($2, 'HIDE', now())
	`, collaboratorSeenTester, collaboratorHiddenTester); err != nil {
		t.Fatalf("tie the testers to the projects they acted in: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into session_projects_filled default values`); err != nil {
		t.Fatalf("mark the session ties filled: %v", err)
	}

	read := func(t *testing.T, login, version string) string {
		t.Helper()
		return wantStatus(t, login+"'s GET /api/"+version+"/issues/"+key+"/collaborators",
			dispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/issues/"+key+"/collaborators", nil, login), http.StatusOK).Body.String()
	}
	versions := []string{"v1", "v2"}
	before := map[string]string{}
	for _, version := range versions {
		before[version] = read(t, "alice", version)
		for _, mark := range []string{collaboratorSeenTester, collaboratorSeenTesterTitle, collaboratorHiddenTester, collaboratorHiddenTesterTitle} {
			requireHolds(t, "alice's "+version+" body while every project is public", before[version], mark)
		}
		if got := read(t, "bob", version); got != before[version] {
			t.Fatalf("bob's %s body while every project is public:\n%s\nwant alice's:\n%s", version, got, before[version])
		}
	}
	answer := decodeCollaborators[collaboratorsAnswer](t, "alice's v1 body", before["v1"])
	if got := answer.sessionIDs(); len(got) != 2 || got[0] != collaboratorHiddenTester || got[1] != collaboratorSeenTester {
		t.Fatalf("alice's agents = %v, want [%s %s]: the current tester, then the tester it replaced", got, collaboratorHiddenTester, collaboratorSeenTester)
	}
	if seen := answer.Agents[1].Legion; seen == nil || seen.StartedAt != timestampValue(seenAt) ||
		seen.ReplacedBy == nil || *seen.ReplacedBy != collaboratorHiddenTester || seen.ReplacedAt == nil || *seen.ReplacedAt != timestampValue(hiddenAt) {
		t.Fatalf("alice's %s legion = %+v, want the tester since %s, replaced by %s at %s", collaboratorSeenTester, seen, timestampValue(seenAt), collaboratorHiddenTester, timestampValue(hiddenAt))
	}

	makeRLSPrivate(t, database, deps.Events, "HIDE")
	for _, sight := range []struct {
		login, session string
		visible        bool
	}{
		{"alice", collaboratorSeenTester, true},
		{"alice", collaboratorHiddenTester, true},
		{"bob", collaboratorSeenTester, true},
		{"bob", collaboratorHiddenTester, false},
	} {
		var visible bool
		if err := deps.Store.Pool.QueryRow(store.WithViewer(ctx, personViewer(t, database, sight.login)), `select dispatch_session_visible($1)`, sight.session).Scan(&visible); err != nil {
			t.Fatalf("read whether %s's viewer admits %s: %v", sight.login, sight.session, err)
		}
		if visible != sight.visible {
			t.Fatalf("dispatch_session_visible(%s) under %s's viewer = %t, want %t", sight.session, sight.login, visible, sight.visible)
		}
	}

	for _, version := range versions {
		if got := read(t, "alice", version); got != before[version] {
			t.Errorf("alice's %s body once HIDE is private:\n%s\nwant it as before:\n%s", version, got, before[version])
		}
	}
	bob := map[string]string{}
	for _, version := range versions {
		bob[version] = read(t, "bob", version)
		for _, mark := range []string{collaboratorHiddenTester, collaboratorHiddenTesterTitle} {
			if strings.Contains(bob[version], mark) {
				t.Errorf("bob's %s body names %q, of a session he does not see:\n%s", version, mark, bob[version])
			}
		}
	}

	// alice's answer with ses_hidden_tester missing: ses_hidden_tester is the tester role's last
	// session, so ses_seen_tester, before it, becomes the role's last, replaced by nobody.
	wantV1 := decodeCollaborators[collaboratorsAnswer](t, "alice's v1 body", before["v1"])
	agents := wantV1.Agents[:0:0]
	for _, agent := range wantV1.Agents {
		if agent.SessionID == collaboratorHiddenTester {
			continue
		}
		if agent.SessionID == collaboratorSeenTester {
			agent.Legion.ReplacedBy, agent.Legion.ReplacedAt = nil, nil
		}
		agents = append(agents, agent)
	}
	wantV1.Agents = agents
	if got := decodeCollaborators[collaboratorsAnswer](t, "bob's v1 body", bob["v1"]); !reflect.DeepEqual(got, wantV1) {
		t.Errorf("bob's v1 answer once HIDE is private = %+v\nwant alice's with %s missing: %+v\nbody: %s", got, collaboratorHiddenTester, wantV1, bob["v1"])
	}
	wantV2 := decodeCollaborators[issueCollaboratorsV2](t, "alice's v2 body", before["v2"])
	items := wantV2.Items[:0:0]
	for _, item := range wantV2.Items {
		if item.SessionID == collaboratorHiddenTester {
			continue
		}
		if item.SessionID == collaboratorSeenTester {
			item.Legion.ReplacedBy, item.Legion.ReplacedAt = nil, nil
		}
		items = append(items, item)
	}
	wantV2.Items, wantV2.Total = items, len(items)
	if got := decodeCollaborators[issueCollaboratorsV2](t, "bob's v2 body", bob["v2"]); !reflect.DeepEqual(got, wantV2) {
		t.Errorf("bob's v2 answer once HIDE is private = %+v\nwant alice's with %s missing: %+v\nbody: %s", got, collaboratorHiddenTester, wantV2, bob["v2"])
	}
}

// decodeCollaborators is body decoded as a T, failing t, which names what, where it does not decode.
func decodeCollaborators[T any](t *testing.T, what, body string) T {
	t.Helper()
	var value T
	if err := json.Unmarshal([]byte(body), &value); err != nil {
		t.Fatalf("decode %s: %v: %s", what, err, body)
	}
	return value
}
