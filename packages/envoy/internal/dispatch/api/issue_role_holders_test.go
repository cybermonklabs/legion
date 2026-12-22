package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

// putRoleHoldersAs sends PUT /api/v1/issues/{key}/role-holders over the deployment's bearer, the
// credential every pane of a Legion project holds, with the body given whole, so a row can send
// what the daemon never would.
func putRoleHoldersAs(t *testing.T, handler http.Handler, issueKey string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return bearerRequest(t, handler, http.MethodPut, "/api/v1/issues/"+issueKey+"/role-holders", body)
}

// daemonSessionOf is the actor the Legion daemon of project writes as.
func daemonSessionOf(project string) map[string]any {
	return map[string]any{"kind": "session", "id": "legion-daemon:" + project}
}

// claimTokenOf is the Legion claim token of role's agent on issueKey: legion-<project>-<issue key,
// lowercased>-<role>, the one shape CutClaimToken splits, so a role-holder set names a holder's
// claim with it.
func claimTokenOf(issueKey, role string) string {
	return "legion-" + strings.ToLower(legionProjectOf(issueKey)) + "-" + strings.ToLower(issueKey) + "-" + role
}

// publishRoleHolders publishes an issue's whole set as the Legion daemon of the issue's project
// does, and answers what the route stored.
func publishRoleHolders(t *testing.T, handler http.Handler, issueKey string, holders []issueRoleHolder) issueRoleHolders {
	t.Helper()
	response := putRoleHoldersAs(t, handler, issueKey, map[string]any{"holders": holders, "actor": daemonSessionOf(legionProjectOf(issueKey))})
	if response.Code != http.StatusOK {
		t.Fatalf("publish %v on %s: status=%d body=%s", holders, issueKey, response.Code, response.Body.String())
	}
	return decodeBody[issueRoleHolders](t, response)
}

// readRoleHolders reads an issue's stored set back off GET /api/v1/issues/{key}/role-holders.
func readRoleHolders(t *testing.T, handler http.Handler, issueKey string) issueRoleHolders {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/role-holders", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the role holders of %s: status=%d body=%s", issueKey, response.Code, response.Body.String())
	}
	return decodeBody[issueRoleHolders](t, response)
}

// requireHeldRole checks the role Dispatch gives a caller who proves its session.
func requireHeldRole(t *testing.T, database *store.Store, issueKey, session, want string) {
	t.Helper()
	got, err := readIssueActorRole(context.Background(), database.Pool, issueKey, model.Actor{Kind: "session", ID: session, Proven: true})
	if err != nil {
		t.Fatalf("read the role %s holds on %s: %v", session, issueKey, err)
	}
	if got.role != want {
		t.Fatalf("session %q holds %q on %s, want %q", session, got.role, issueKey, want)
	}
}

// roleHolderIssue makes project ACME and one issue in it.
func roleHolderIssue(t *testing.T, handler http.Handler) string {
	t.Helper()
	createAdviceProject(t, handler, "ACME")
	return createAdviceIssue(t, handler, "ACME", "Role holders", nil).Key
}

// countRoleHolders counts every row of issue_role_holders, on any issue.
func countRoleHolders(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from issue_role_holders`).Scan(&count); err != nil {
		t.Fatalf("count the role holders: %v", err)
	}
	return count
}

// The daemon publishes the issue's whole set each time. A session that a later set does not name
// holds no role of the issue, and the empty set leaves no session with a role.
func TestTheDaemonPublishesTheRoleHoldersOfAnIssue(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := roleHolderIssue(t, handler)

	published := publishRoleHolders(t, handler, issue, []issueRoleHolder{{Role: "tester", Session: "ses-a"}})
	if published.Issue != issue || len(published.Holders) != 1 || published.Holders[0].Role != "tester" || published.Holders[0].Session != "ses-a" {
		t.Fatalf("the publish answered %#v, want %s with tester ses-a", published, issue)
	}
	requireHeldRole(t, database, issue, "ses-a", "tester")
	requireHeldRole(t, database, issue, "", "")

	publishRoleHolders(t, handler, issue, []issueRoleHolder{{Role: "tester", Session: "ses-b"}})
	requireHeldRole(t, database, issue, "ses-a", "")
	requireHeldRole(t, database, issue, "ses-b", "tester")

	publishRoleHolders(t, handler, issue, []issueRoleHolder{})
	requireHeldRole(t, database, issue, "ses-a", "")
	requireHeldRole(t, database, issue, "ses-b", "")
}

// Two sessions that change roles in one publication meet neither key of the table: the
// publication deletes each pair that it does not name before it inserts the new pairs.
func TestTwoSessionsThatChangeRolesInOnePublication(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := roleHolderIssue(t, handler)

	publishRoleHolders(t, handler, issue, []issueRoleHolder{{Role: "tester", Session: "ses-a"}, {Role: "implementer", Session: "ses-b"}})
	publishRoleHolders(t, handler, issue, []issueRoleHolder{{Role: "tester", Session: "ses-b"}, {Role: "implementer", Session: "ses-a"}})
	requireHeldRole(t, database, issue, "ses-a", "implementer")
	requireHeldRole(t, database, issue, "ses-b", "tester")
}

// The daemon publishes again at each boot and at each start and end of a claim. A pair that did
// not change keeps the time that Dispatch first recorded it.
func TestAnUnchangedHolderKeepsItsTime(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := roleHolderIssue(t, handler)

	first := publishRoleHolders(t, handler, issue, []issueRoleHolder{{Role: "tester", Session: "ses-a"}})
	if len(first.Holders) != 1 || first.Holders[0].RecordedAt.IsZero() {
		t.Fatalf("the first publish answered %#v, want tester ses-a with its time", first)
	}
	// Each write is its own transaction, so a write that sets now() again sets a later time once the
	// database's clock reads past the first one's: the wait ends on that clock.
	awaitDatabasePast(t, database, first.Holders[0].RecordedAt)
	again := publishRoleHolders(t, handler, issue, []issueRoleHolder{{Role: "tester", Session: "ses-a"}})
	if len(again.Holders) != 1 || !again.Holders[0].RecordedAt.Equal(first.Holders[0].RecordedAt) {
		t.Fatalf("the second publish answered %#v, want the time %s of the first", again, first.Holders[0].RecordedAt)
	}
	if read := readRoleHolders(t, handler, issue); len(read.Holders) != 1 || !read.Holders[0].RecordedAt.Equal(first.Holders[0].RecordedAt) {
		t.Fatalf("the read answered %#v, want the time %s of the first publish", read, first.Holders[0].RecordedAt)
	}
}

// roleHolderEvent is one issue.role_holders_changed entry of an issue's event log, as GET
// /api/v1/issues/{key}/events serves it.
type roleHolderEvent struct {
	Seq   int `json:"seq"`
	Actor struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"actor"`
	Notify    bool                   `json:"notify"`
	CreatedAt time.Time              `json:"created_at"`
	Payload   issueRoleHoldersChange `json:"payload"`
}

// roleHolderEvents reads the issue's issue.role_holders_changed events off its event log, oldest
// first.
func roleHolderEvents(t *testing.T, handler http.Handler, issueKey string) []roleHolderEvent {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/events", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the events of %s: status=%d body=%s", issueKey, response.Code, response.Body.String())
	}
	var changes []roleHolderEvent
	for _, raw := range decodeBody[[]json.RawMessage](t, response) {
		var head struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			t.Fatalf("decode an event of %s: %v", issueKey, err)
		}
		if head.Type != "issue.role_holders_changed" {
			continue
		}
		var change roleHolderEvent
		if err := json.Unmarshal(raw, &change); err != nil {
			t.Fatalf("decode a role-holder event of %s: %v (%s)", issueKey, err, raw)
		}
		changes = append(changes, change)
	}
	return changes
}

// Each publication that changes the set appends one issue event, issue.role_holders_changed, that
// names the set before it and the set it stored, as the daemon's session and at the time of the
// write, so a reader of the issue's events can tell who held each role at a past time. A
// publication of the set already stored, as each boot sends, appends none.
func TestEachChangeOfTheRoleHoldersIsOneIssueEvent(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := roleHolderIssue(t, handler)

	first := publishRoleHolders(t, handler, issue, []issueRoleHolder{{Role: "architect", Session: "ses-a"}})
	publishRoleHolders(t, handler, issue, []issueRoleHolder{{Role: "architect", Session: "ses-a"}})
	second := publishRoleHolders(t, handler, issue, []issueRoleHolder{{Role: "implementer", Session: "ses-c"}, {Role: "architect", Session: "ses-b"}})
	third := publishRoleHolders(t, handler, issue, []issueRoleHolder{})
	publishRoleHolders(t, handler, issue, []issueRoleHolder{})

	changes := roleHolderEvents(t, handler, issue)
	want := []struct{ previous, holders []issueRoleHolderRecord }{
		{[]issueRoleHolderRecord{}, first.Holders},
		{first.Holders, second.Holders},
		{second.Holders, third.Holders},
	}
	if len(changes) != len(want) {
		t.Fatalf("%s has %d role-holder events after five publications of three changes, want %d: %+v", issue, len(changes), len(want), changes)
	}
	for i, change := range changes {
		if change.Payload.Key != issue {
			t.Errorf("event %d names the issue %q, want %s", i, change.Payload.Key, issue)
		}
		if !reflect.DeepEqual(change.Payload.PreviousHolders, want[i].previous) || !reflect.DeepEqual(change.Payload.Holders, want[i].holders) {
			t.Errorf("event %d moved %+v to %+v, want %+v to %+v", i, change.Payload.PreviousHolders, change.Payload.Holders, want[i].previous, want[i].holders)
		}
		if change.Actor.Kind != "session" || change.Actor.ID != "legion-daemon:ACME" {
			t.Errorf("event %d was written by %s:%s, want session:legion-daemon:ACME", i, change.Actor.Kind, change.Actor.ID)
		}
		if change.Notify {
			t.Errorf("event %d notifies, want it to wake nobody", i)
		}
		if change.CreatedAt.IsZero() || (i > 0 && (change.CreatedAt.Before(changes[i-1].CreatedAt) || change.Seq <= changes[i-1].Seq)) {
			t.Errorf("event %d is seq %d at %s, after seq %d at %s", i, change.Seq, change.CreatedAt, changes[max(i-1, 0)].Seq, changes[max(i-1, 0)].CreatedAt)
		}
	}
}

// A refused publication stores nothing and so appends no event.
func TestARefusedRoleHoldersPublicationAppendsNoEvent(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := roleHolderIssue(t, handler)
	holders := []issueRoleHolder{{Role: "architect", Session: "ses-a"}}

	forbidden := putRoleHoldersAs(t, handler, issue, map[string]any{"holders": holders, "actor": map[string]any{"kind": "session", "id": "ses-a"}})
	invalid := putRoleHoldersAs(t, handler, issue, map[string]any{"holders": []issueRoleHolder{{Role: "controller", Session: "ses-a"}}, "actor": daemonSessionOf("ACME")})
	if forbidden.Code != http.StatusForbidden || invalid.Code != http.StatusBadRequest {
		t.Fatalf("the refusals answered %d and %d, want 403 and 400", forbidden.Code, invalid.Code)
	}
	if changes := roleHolderEvents(t, handler, issue); len(changes) != 0 {
		t.Fatalf("%s has %d role-holder events after two refused publications, want 0: %+v", issue, len(changes), changes)
	}
}

// Two roles outside Legion's six whose byte order and a libc collation's order disagree (a libc
// collation ignores the - in design-review, so it sorts designer first, while by bytes design-review
// sorts first) read back in one order, so a republication of the unchanged set appends no
// issue.role_holders_changed. The previous set the change check compares is read in byte order
// (collate "C"), and the stored set this write computes is sorted in Go to that same order.
func TestAnUnchangedSetOfRolesThatCollateApartAppendsNoEvent(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := roleHolderIssue(t, handler)
	set := []issueRoleHolder{{Role: "designer", Session: "ses-d"}, {Role: "design-review", Session: "ses-r"}}
	publishRoleHolders(t, handler, issue, set)
	publishRoleHolders(t, handler, issue, set)
	if changes := roleHolderEvents(t, handler, issue); len(changes) != 1 {
		t.Fatalf("%s has %d role-holder events after a set and its unchanged republication, want the one for the first write: %+v", issue, len(changes), changes)
	}
}

// recorded_at is keyed by (role, session), so a session that moves to another role takes the time of
// the move, not the time it first held its old role.
func TestASessionThatMovesRolesTakesTheTimeOfTheMove(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := roleHolderIssue(t, handler)
	first := publishRoleHolders(t, handler, issue, []issueRoleHolder{{Role: "tester", Session: "ses-x"}})
	if len(first.Holders) != 1 {
		t.Fatalf("the first publish answered %#v, want ses-x as tester", first)
	}
	awaitDatabasePast(t, database, first.Holders[0].RecordedAt)
	moved := publishRoleHolders(t, handler, issue, []issueRoleHolder{{Role: "reviewer", Session: "ses-x"}})
	if len(moved.Holders) != 1 || moved.Holders[0].Role != "reviewer" {
		t.Fatalf("the move answered %#v, want ses-x as reviewer", moved)
	}
	if !moved.Holders[0].RecordedAt.After(first.Holders[0].RecordedAt) {
		t.Fatalf("ses-x moved to reviewer at %s, want a time after its tester time %s", moved.Holders[0].RecordedAt, first.Holders[0].RecordedAt)
	}
}

// Under a credential that proves no session, only the daemon's own session for the issue's project
// writes the set. A role session, the daemon of another project and a person are each refused, and
// no row is written. The daemon's publication then stores the set on /api/v1, and the same set
// again on /api/v2, which changes nothing: neither marks the issue's project in
// project_role_holder_marks, and no pair it stores has daemon_proven true.
func TestUnderACredentialThatProvesNoSessionOnlyTheIssuesDaemonNamesTheRoleHolders(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := roleHolderIssue(t, handler)
	holders := []issueRoleHolder{{Role: "tester", Session: "ses-a"}}

	refusals := map[string]*httptest.ResponseRecorder{
		"a role session": putRoleHoldersAs(t, handler, issue, map[string]any{
			"holders": holders, "actor": map[string]any{"kind": "session", "id": "ses-a"},
		}),
		"the daemon of another project": putRoleHoldersAs(t, handler, issue, map[string]any{
			"holders": holders, "actor": daemonSessionOf("OTHER"),
		}),
		// A person's own credential decides the actor, so a body that names the daemon does not
		// make the person the daemon.
		"a person": dispatchRequest(t, handler, http.MethodPut, "/api/v1/issues/"+issue+"/role-holders", map[string]any{
			"holders": holders, "actor": daemonSessionOf("ACME"),
		}, "alice"),
	}
	for caller, response := range refusals {
		code, _ := refusalOf(t, response)
		if response.Code != http.StatusForbidden || code != "ROLE_HOLDER_FORBIDDEN" {
			t.Errorf("%s: status=%d body=%s, want 403 ROLE_HOLDER_FORBIDDEN", caller, response.Code, response.Body.String())
		}
	}
	if count := countRoleHolders(t, database); count != 0 {
		t.Fatalf("issue_role_holders holds %d rows after the refusals, want 0", count)
	}

	publishRoleHolders(t, handler, issue, holders)
	stored := readStoredRoleHolders(t, database, issue)
	requireStoredRoleHolders(t, stored, holders)
	if len(stored) == 0 {
		t.Fatalf("the daemon's publication of %v stored no pair", holders)
	}
	requireNoRoleHolderMark(t, database, "ACME")
	// Wait until the database's clock has passed the first publication's, so a pair written again
	// would take a later time: a kept pair then shows by its unchanged time.
	awaitDatabasePast(t, database, stored[0].RecordedAt)
	unchanged := bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-set", map[string]any{
		"holders": holders, "actor": daemonSessionOf("ACME"),
	})
	requireTaken(t, "the daemon's /api/v2 publication of the stored set", unchanged, http.StatusOK)
	if after := readStoredRoleHolders(t, database, issue); !sameStoredRoleHolders(after, stored) {
		t.Errorf("the daemon's /api/v2 publication of the stored set left %+v, want every pair and its time kept: %+v", after, stored)
	}
	requireNoRoleHolderMark(t, database, "ACME")
}

// requireNoRoleHolderMark fails unless project_role_holder_marks holds no row of project: no
// publication marks its project.
func requireNoRoleHolderMark(t *testing.T, database *store.Store, project string) {
	t.Helper()
	if marks := countRows(t, database, `select count(*) from project_role_holder_marks where project_key = $1`, project); marks != 0 {
		t.Errorf("project_role_holder_marks holds %d rows of %s, want none: no publication marks its project", marks, project)
	}
}

// storedRoleHolder is one row of issue_role_holders, with its daemon_proven, which no answer of
// the route carries and no publication sets.
type storedRoleHolder struct {
	Role         string
	Session      string
	RecordedAt   time.Time
	DaemonProven bool
}

// readStoredRoleHolders reads each row of issueKey from issue_role_holders, in role order.
func readStoredRoleHolders(t *testing.T, database *store.Store, issueKey string) []storedRoleHolder {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select role, session, recorded_at, daemon_proven from issue_role_holders where issue_key = $1 order by role
	`, issueKey)
	if err != nil {
		t.Fatalf("read the stored role holders of %s: %v", issueKey, err)
	}
	stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedRoleHolder, error) {
		var holder storedRoleHolder
		err := row.Scan(&holder.Role, &holder.Session, &holder.RecordedAt, &holder.DaemonProven)
		return holder, err
	})
	if err != nil {
		t.Fatalf("read the stored role holders of %s: %v", issueKey, err)
	}
	return stored
}

// sameStoredRoleHolders says whether two reads of the table are the same rows: the same pairs,
// times and daemon_proven.
func sameStoredRoleHolders(a, b []storedRoleHolder) bool {
	return slices.EqualFunc(a, b, func(x, y storedRoleHolder) bool {
		return x.Role == y.Role && x.Session == y.Session && x.RecordedAt.Equal(y.RecordedAt) && x.DaemonProven == y.DaemonProven
	})
}

// requireStoredRoleHolders fails unless stored is the set want, each pair with daemon_proven
// false, its default, which no publication changes.
func requireStoredRoleHolders(t *testing.T, stored []storedRoleHolder, want []issueRoleHolder) {
	t.Helper()
	matches := len(stored) == len(want)
	for _, pair := range want {
		index := slices.IndexFunc(stored, func(holder storedRoleHolder) bool { return holder.Role == pair.Role })
		matches = matches && index >= 0 && stored[index].Session == pair.Session && !stored[index].DaemonProven
	}
	if !matches {
		t.Errorf("the stored set is %+v, want %v with daemon_proven false on each pair", stored, want)
	}
}

// requireStoredRoleHolderTimes fails unless stored has exactly want's roles, each with recorded_at
// equal to that role's wanted time, regardless of row order.
func requireStoredRoleHolderTimes(t *testing.T, stored []storedRoleHolder, want map[string]time.Time, state string) {
	t.Helper()
	matches := len(stored) == len(want)
	for role, recordedAt := range want {
		index := slices.IndexFunc(stored, func(holder storedRoleHolder) bool { return holder.Role == role })
		matches = matches && index >= 0 && stored[index].RecordedAt.Equal(recordedAt)
	}
	if !matches {
		t.Errorf("the stored legacy fold %s is %+v, want recorded_at by role %v", state, stored, want)
	}
}

// TestOnlyTheDaemonsSessionPublishesRoleHolders: only the issue's daemon publishes its role
// holders: the daemon's own broker token, which proves session legion-daemon:<PROJECT> and holds
// legion-status, and the shared token whose actor names that session. Another project's daemon
// publishes with its own broker token too (TestAnotherProjectsDaemonPublishesRoleHoldersOnItsOwnBrokerToken).
// Every other credential of the inventory (newLegionStatusRigOn) is refused 403
// ROLE_HOLDER_FORBIDDEN, naming the daemon's session and the legion-status scope, or by the check
// in front of the handler with its own code, and the stored set and its times stay as they were.
// The daemon's own token publishes the set the shared token published, which keeps every pair and
// its time. Neither publication marks the project or sets proof on the legacy fold.
func TestOnlyTheDaemonsSessionPublishesRoleHolders(t *testing.T) {
	t.Parallel()
	const sharedAsTheDaemon = "the shared token naming the daemon's session"
	rig := newLegionStatusRig(t)
	issue := rig.issue(t, nil, "", "")
	path := "/api/v1/issues/" + issue + "/role-holders"
	set := []issueRoleHolder{{Role: "tester", Session: "ses-a"}, {Role: "implementer", Session: "ses-b"}}

	if taken := rig.credential(t, sharedAsTheDaemon).send(t, http.MethodPut, path, map[string]any{"holders": set}); taken.Code != http.StatusOK {
		t.Fatalf("%s publishes %v: status=%d body=%s", sharedAsTheDaemon, set, taken.Code, taken.Body.String())
	}
	first := readStoredRoleHolders(t, rig.database, issue)
	requireStoredRoleHolders(t, first, set)
	if len(first) == 0 {
		t.Fatalf("the shared token's publication of %v stored no pair", set)
	}
	// Wait until the database's clock has passed the first publication's, so a pair written again
	// would take a later time: a kept pair then shows by its unchanged time.
	awaitDatabasePast(t, rig.database, first[0].RecordedAt)
	rig.publishRoles(t, issue, set...)
	kept := readStoredRoleHolders(t, rig.database, issue)
	if !sameStoredRoleHolders(kept, first) {
		t.Errorf("the daemon's own token's publication of the same set left %+v, want every pair and its time kept: %+v", kept, first)
	}
	requireNoRoleHolderMark(t, rig.database, brokerTestProject)

	for _, credential := range rig.credentials {
		if credential.name == legionDaemonToken || credential.name == sharedAsTheDaemon {
			continue
		}
		t.Run(credential.name, func(t *testing.T) {
			response := credential.send(t, http.MethodPut, path, map[string]any{"holders": []issueRoleHolder{{Role: "tester", Session: "ses-c"}}})
			if credential.verdict == legionRefusedFirst {
				requireRefused(t, response, http.StatusForbidden, credential.code)
			} else {
				requireRefused(t, response, http.StatusForbidden, "ROLE_HOLDER_FORBIDDEN")
				if _, message := refusalOf(t, response); !strings.Contains(message, legionDaemonSessionOf(issue)) || !strings.Contains(message, "legion-status") {
					t.Errorf("the refusal's message %q names not both the daemon's session %s and the legion-status scope",
						message, legionDaemonSessionOf(issue))
				}
			}
			if after := readStoredRoleHolders(t, rig.database, issue); !sameStoredRoleHolders(after, kept) {
				t.Errorf("the stored set after the refused publication is %+v, want it as it was: %+v", after, kept)
			}
		})
	}
}

// TestAnotherProjectsDaemonPublishesRoleHoldersOnItsOwnBrokerToken: the daemon of project
// brokerTestProject publishes the role holders of another project's issue with its own broker
// token, which names its project, proves legion-daemon:<its project> and holds legion-status. A
// token that holds legion-status and proves a session that is no daemon's, and a token that
// proves the daemon's session and holds no legion-status, are each refused 403
// ROLE_HOLDER_FORBIDDEN, and the stored set stays as it was.
func TestAnotherProjectsDaemonPublishesRoleHoldersOnItsOwnBrokerToken(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	caller := newBrokerCaller(t)
	for _, project := range []string{brokerTestProject, "OTH"} {
		if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}); created.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, created.Code, created.Body.String())
		}
	}
	issue := createdIssue(t, "file another project's issue", rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "OTH", "title": "Another project's issue", "force": true,
	})).Key
	path := "/api/v1/issues/" + issue + "/role-holders"
	const daemonToken, roleToken, unscopedDaemonToken = "a-daemon-token", "a-role-token-holding-legion-status", "a-daemon-token-holding-no-legion-status"
	rig.broker.Says(daemonToken, liveDaemonToken(caller.jkt))
	role := liveNamedToken(caller.jkt)
	role.Scope = ciphertoken.ScopeLegionStatus
	rig.broker.Says(roleToken, role)
	unscoped := liveDaemonToken(caller.jkt)
	unscoped.Scope = "dispatch.write"
	rig.broker.Says(unscopedDaemonToken, unscoped)

	set := []issueRoleHolder{{Role: "tester", Session: "ses-a"}, {Role: "implementer", Session: "ses-b"}}
	published := rig.serve(caller.presenting(t, http.MethodPut, path, daemonToken, map[string]any{"holders": set}))
	requireTaken(t, "the publication of another project's daemon", published, http.StatusOK)
	stored := readStoredRoleHolders(t, rig.database, issue)
	requireStoredRoleHolders(t, stored, set)

	for _, token := range []string{roleToken, unscopedDaemonToken} {
		t.Run(token, func(t *testing.T) {
			response := rig.serve(caller.presenting(t, http.MethodPut, path, token, map[string]any{
				"holders": []issueRoleHolder{{Role: "tester", Session: "ses-c"}},
			}))
			if code, _ := refusalOf(t, response); response.Code != http.StatusForbidden || code != "ROLE_HOLDER_FORBIDDEN" {
				t.Fatalf("status=%d body=%s, want 403 ROLE_HOLDER_FORBIDDEN", response.Code, response.Body.String())
			}
			if after := readStoredRoleHolders(t, rig.database, issue); !sameStoredRoleHolders(after, stored) {
				t.Errorf("the refused publication left %+v, want %+v", after, stored)
			}
		})
	}
}

// TestRoleHolderPublicationOnAProvenProjectNeedsTheDaemonsProof: while a project's
// proven-sessions setting is on, a role-holder publication passes only on a credential that proves
// the session legion-daemon:<project>. The shared token's publication as the Legion daemon of the
// project is 403 ROLE_HOLDER_NOT_PROVEN naming the project and the daemon's session, and the stored
// set stays as it was; the daemon's own broker token, which proves its session, publishes; a broker
// token that proves a tester's session and names the daemon in its body is 403
// ACTOR_SESSION_MISMATCH. Once a person turns the setting off, the shared token publishes again.
func TestRoleHolderPublicationOnAProvenProjectNeedsTheDaemonsProof(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	createAdviceProject(t, rig.handler, brokerTestProject)
	issue := createAdviceIssue(t, rig.handler, brokerTestProject, "Role holders on a proven project", nil).Key
	daemon := legionDaemonSessionOf(issue)
	path := "/api/v1/issues/" + issue + "/role-holders"
	provenSessions := "/api/v1/projects/" + brokerTestProject + "/proven-sessions"
	published := []issueRoleHolder{{Role: "architect", Session: "ses-architect"}, {Role: "tester", Session: "ses-tester"}}
	next := []issueRoleHolder{{Role: "architect", Session: "ses-architect"}, {Role: "reviewer", Session: "ses-reviewer"}}
	shared := func(holders []issueRoleHolder) *httptest.ResponseRecorder {
		return putRoleHoldersAs(t, rig.handler, issue, map[string]any{"holders": holders, "actor": daemonSessionOf(brokerTestProject)})
	}
	requireHolders := func(what string, want []issueRoleHolder) {
		t.Helper()
		if held := sortedPairs(readRoleHolders(t, rig.handler, issue).Holders); !slices.Equal(held, want) {
			t.Errorf("%s: %s's role holders are %v, want %v", what, issue, held, want)
		}
	}
	requireTaken(t, "the shared token's publication before the setting is on", shared(published), http.StatusOK)
	requireTaken(t, "a person turns the proven-sessions setting on", rig.asPerson(t, http.MethodPut, provenSessions, map[string]any{}), http.StatusOK)

	refused := shared(next)
	if code, message := refusalOf(t, refused); refused.Code != http.StatusForbidden || code != "ROLE_HOLDER_NOT_PROVEN" {
		t.Errorf("the shared token's publication as %s: status=%d body=%s, want 403 ROLE_HOLDER_NOT_PROVEN", daemon, refused.Code, refused.Body.String())
	} else {
		for _, name := range []string{brokerTestProject, daemon} {
			if !strings.Contains(message, name) {
				t.Errorf("the shared token's publication as %s: the refusal %q does not name %s", daemon, message, name)
			}
		}
	}
	requireHolders("after the shared token's refused publication", published)

	const daemonToken, testerToken = "a-daemon-token", "a-tester-token"
	rig.broker.Says(daemonToken, liveDaemonToken(caller.jkt))
	tester := liveNamedToken(caller.jkt)
	tester.Session = "ses-tester"
	rig.broker.Says(testerToken, tester)
	proven := rig.serve(caller.presenting(t, http.MethodPut, path, daemonToken, map[string]any{"holders": next}))
	requireTaken(t, "the publication on the daemon's own broker token", proven, http.StatusOK)
	requireHolders("after the publication on the daemon's own broker token", next)
	mismatch := rig.serve(caller.presenting(t, http.MethodPut, path, testerToken, map[string]any{
		"holders": published, "actor": daemonSessionOf(brokerTestProject),
	}))
	if code, _ := refusalOf(t, mismatch); mismatch.Code != http.StatusForbidden || code != "ACTOR_SESSION_MISMATCH" {
		t.Errorf("the publication on a broker token that proves ses-tester, naming %s: status=%d body=%s, want 403 ACTOR_SESSION_MISMATCH",
			daemon, mismatch.Code, mismatch.Body.String())
	}
	requireHolders("after the publication on a broker token that proves ses-tester", next)

	requireTaken(t, "a person turns the proven-sessions setting off", rig.asPerson(t, http.MethodDelete, provenSessions, nil), http.StatusOK)
	requireTaken(t, "the shared token's publication with the setting off", shared(published), http.StatusOK)
	requireHolders("after the shared token's publication with the setting off", published)
}

// A body that is not the whole set of an issue is refused before the database sees it, and an
// issue that Dispatch does not know is refused with the code the daemon ends a publication on.
func TestARoleHoldersPublicationRefusesWhatIsNoSet(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := roleHolderIssue(t, handler)

	refused := map[string]map[string]any{
		"no holders":              {"actor": daemonSessionOf("ACME")},
		"the role controller":     {"holders": []issueRoleHolder{{Role: "controller", Session: "ses-a"}}, "actor": daemonSessionOf("ACME")},
		"a role with a capital":   {"holders": []issueRoleHolder{{Role: "Checker", Session: "ses-a"}}, "actor": daemonSessionOf("ACME")},
		"a role of 33 characters": {"holders": []issueRoleHolder{{Role: "c" + strings.Repeat("h", 32), Session: "ses-a"}}, "actor": daemonSessionOf("ACME")},
		"an empty session":        {"holders": []issueRoleHolder{{Role: "tester", Session: "  "}}, "actor": daemonSessionOf("ACME")},
		"a role named twice": {"holders": []issueRoleHolder{
			{Role: "tester", Session: "ses-a"}, {Role: "tester", Session: "ses-b"},
		}, "actor": daemonSessionOf("ACME")},
		"a session named twice": {"holders": []issueRoleHolder{
			{Role: "tester", Session: "ses-a"}, {Role: "implementer", Session: "ses-a"},
		}, "actor": daemonSessionOf("ACME")},
	}
	for name, body := range refused {
		response := putRoleHoldersAs(t, handler, issue, body)
		code, _ := refusalOf(t, response)
		if response.Code != http.StatusBadRequest || code != "INVALID_ROLE_HOLDER" {
			t.Errorf("%s: status=%d body=%s, want 400 INVALID_ROLE_HOLDER", name, response.Code, response.Body.String())
		}
	}
	if count := countRoleHolders(t, database); count != 0 {
		t.Fatalf("issue_role_holders holds %d rows after the refusals, want 0", count)
	}

	unknown := putRoleHoldersAs(t, handler, "ACME-999", map[string]any{"holders": []issueRoleHolder{}, "actor": daemonSessionOf("ACME")})
	if code, _ := refusalOf(t, unknown); unknown.Code != http.StatusNotFound || code != "ISSUE_NOT_FOUND" {
		t.Fatalf("an unknown issue: status=%d body=%s, want 404 ISSUE_NOT_FOUND", unknown.Code, unknown.Body.String())
	}
}

// The tester's production check comes after the close, so a closed issue takes its role holders.
func TestAClosedIssueTakesItsRoleHolders(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := roleHolderIssue(t, handler)
	setIssueStatus(t, handler, issue, "done")

	publishRoleHolders(t, handler, issue, []issueRoleHolder{{Role: "tester", Session: "ses-a"}})
	requireHeldRole(t, database, issue, "ses-a", "tester")
}

// A role the issue's plan defines holds a role of an issue as Legion's six do (legionclaim.IsRole):
// a set naming checker and linter beside the tester is stored whole, and the read the results route
// makes finds the checker's session. A role is a name of the role grammar, so one of 32 characters
// is taken too. The set reads back with Legion's six in the order of the default steps, then
// every other role by name. The controller, a name with a capital and a name of 33 characters are
// each refused 400 INVALID_ROLE_HOLDER naming the grammar, and the stored set stays as it was.
func TestARoleTheDeploymentDefinesHoldsARoleOfAnIssue(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := roleHolderIssue(t, handler)
	longest := "a" + strings.Repeat("b", 31)

	published := publishRoleHolders(t, handler, issue, []issueRoleHolder{
		{Role: "linter", Session: "ses-l"}, {Role: "checker", Session: "ses-c"}, {Role: "tester", Session: "ses-t"}, {Role: longest, Session: "ses-32"},
	})
	want := []issueRoleHolder{{Role: "tester", Session: "ses-t"}, {Role: longest, Session: "ses-32"},
		{Role: "checker", Session: "ses-c"}, {Role: "linter", Session: "ses-l"}}
	pairs := func(answer issueRoleHolders) []issueRoleHolder {
		got := []issueRoleHolder{}
		for _, holder := range answer.Holders {
			got = append(got, issueRoleHolder{Role: holder.Role, Session: holder.Session})
		}
		return got
	}
	if got := pairs(published); !slices.Equal(got, want) {
		t.Fatalf("the publish answered %#v, want %#v", got, want)
	}
	if got := pairs(readRoleHolders(t, handler, issue)); !slices.Equal(got, want) {
		t.Fatalf("the read answered %#v, want %#v", got, want)
	}
	requireHeldRole(t, database, issue, "ses-c", "checker")

	for name, role := range map[string]string{
		"the controller":          "controller",
		"a name with a capital":   "Checker",
		"a name of 33 characters": "c" + strings.Repeat("h", 32),
	} {
		response := putRoleHoldersAs(t, handler, issue, map[string]any{
			"holders": []issueRoleHolder{{Role: "tester", Session: "ses-t2"}, {Role: role, Session: "ses-x"}},
			"actor":   daemonSessionOf("ACME"),
		})
		code, message := refusalOf(t, response)
		if response.Code != http.StatusBadRequest || code != "INVALID_ROLE_HOLDER" || !strings.Contains(message, legionclaim.RolePattern) {
			t.Errorf("%s: status=%d body=%s, want 400 INVALID_ROLE_HOLDER naming the role grammar", name, response.Code, response.Body.String())
		}
	}
	if got := pairs(readRoleHolders(t, handler, issue)); !slices.Equal(got, want) {
		t.Fatalf("after the refusals the read answered %#v, want the stored set %#v", got, want)
	}
}

// The set reads back in the order of legionclaim.Roles, the order of the default steps (each
// task names its own), whatever order the publication named them in. The PUT answers in that
// order too. The publication names reviewer, implementer and tester, whose sort by name
// (implementer, reviewer, tester) is not their order (implementer, tester, reviewer).
func TestTheRoleHoldersOfAnIssueReadInWorkflowOrder(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := roleHolderIssue(t, handler)
	if none := readRoleHolders(t, handler, issue); none.Issue != issue || none.Holders == nil || len(none.Holders) != 0 {
		t.Fatalf("the read of an issue with no holder answered %#v, want %s with []", none, issue)
	}

	published := publishRoleHolders(t, handler, issue, []issueRoleHolder{{Role: "reviewer", Session: "ses-r"}, {Role: "implementer", Session: "ses-i"},
		{Role: "tester", Session: "ses-t"}})
	want := []issueRoleHolder{{Role: "implementer", Session: "ses-i"}, {Role: "tester", Session: "ses-t"}, {Role: "reviewer", Session: "ses-r"}}
	pairs := func(answer issueRoleHolders) []issueRoleHolder {
		got := []issueRoleHolder{}
		for _, holder := range answer.Holders {
			got = append(got, issueRoleHolder{Role: holder.Role, Session: holder.Session})
		}
		return got
	}
	if got := pairs(published); !slices.Equal(got, want) {
		t.Fatalf("the publish answered %#v, want %#v", got, want)
	}
	if got := pairs(readRoleHolders(t, handler, issue)); !slices.Equal(got, want) {
		t.Fatalf("the read answered %#v, want %#v", got, want)
	}
	// The deployment's bearer reads it too: the daemon and every pane hold that credential.
	bearer := bearerRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/role-holders", nil)
	if bearer.Code != http.StatusOK {
		t.Fatalf("the bearer's read: status=%d body=%s", bearer.Code, bearer.Body.String())
	}
	if got := pairs(decodeBody[issueRoleHolders](t, bearer)); !slices.Equal(got, want) {
		t.Fatalf("the bearer's read answered %#v, want %#v", got, want)
	}

	unknown := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/ACME-999/role-holders", nil, "alice")
	if code, _ := refusalOf(t, unknown); unknown.Code != http.StatusNotFound || code != "ISSUE_NOT_FOUND" {
		t.Fatalf("the read of an unknown issue: status=%d body=%s, want 404 ISSUE_NOT_FOUND", unknown.Code, unknown.Body.String())
	}
}

// sortedPairs is the set an answer names, as role and session pairs in role order.
func sortedPairs(holders []issueRoleHolderRecord) []issueRoleHolder {
	pairs := []issueRoleHolder{}
	for _, holder := range holders {
		pairs = append(pairs, issueRoleHolder{Role: holder.Role, Session: holder.Session})
	}
	slices.SortFunc(pairs, func(a, b issueRoleHolder) int { return strings.Compare(a.Role, b.Role) })
	return pairs
}

// Two publications of one issue that run at the same time leave one of the two sets, whole, and
// never a mix of both: the route replaces the issue's whole set. Each publication that answers 200
// answers the set that it stored, so the one that finished first answers its own set, and the one
// that finished last leaves its set stored. Eighty rounds, the number the check v-set-whole of
// dispatch://INFRA-3994 names, the three shapes in turn, because one round can pass by the order
// the two happen to run in.
func TestTwoPublicationsOfOneIssueAtOnceLeaveOneWholeSet(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := roleHolderIssue(t, handler)
	shapes := []struct {
		name string
		a, b []issueRoleHolder
	}{
		{"disjoint roles", []issueRoleHolder{{Role: "tester", Session: "a1"}}, []issueRoleHolder{{Role: "implementer", Session: "b1"}}},
		{"the same roles, other sessions",
			[]issueRoleHolder{{Role: "implementer", Session: "a2"}, {Role: "tester", Session: "a1"}},
			[]issueRoleHolder{{Role: "implementer", Session: "b2"}, {Role: "tester", Session: "b1"}}},
		{"two sessions that swap roles",
			[]issueRoleHolder{{Role: "implementer", Session: "s1"}, {Role: "tester", Session: "s2"}},
			[]issueRoleHolder{{Role: "implementer", Session: "s2"}, {Role: "tester", Session: "s1"}}},
	}
	for round := range 80 {
		shape := shapes[round%len(shapes)]
		publishRoleHolders(t, handler, issue, []issueRoleHolder{{Role: "architect", Session: "z0"}})
		sets := [][]issueRoleHolder{shape.a, shape.b}
		codes := make([]int, 2)
		answers := make([][]issueRoleHolder, 2)
		var start, done sync.WaitGroup
		start.Add(1)
		for index, set := range sets {
			done.Add(1)
			go func() {
				defer done.Done()
				start.Wait()
				response := putRoleHoldersAs(t, handler, issue, map[string]any{"holders": set, "actor": daemonSessionOf("ACME")})
				codes[index] = response.Code
				if response.Code == http.StatusOK {
					answers[index] = sortedPairs(decodeBody[issueRoleHolders](t, response).Holders)
				}
			}()
		}
		start.Done()
		done.Wait()
		stored := sortedPairs(readRoleHolders(t, handler, issue).Holders)
		if !slices.Equal(stored, shape.a) && !slices.Equal(stored, shape.b) {
			t.Errorf("%s, round %d: the issue stores %v, want exactly %v or %v", shape.name, round+1, stored, shape.a, shape.b)
		}
		for index, set := range sets {
			if codes[index] != http.StatusOK {
				t.Errorf("%s, round %d: publication %d answered %d, want 200", shape.name, round+1, index, codes[index])
			} else if !slices.Equal(answers[index], set) {
				t.Errorf("%s, round %d: publication %d of %v answered %v, want the set it stored", shape.name, round+1, index, set, answers[index])
			}
		}
	}
}

// A session that Dispatch's own rule does not take as a session id (text.IsSessionID) is refused
// with 400, and so is one so long that the table's unique index could not hold it: no body gives a
// 500, which the daemon would retry with no end. The stored set stays as it was.
func TestASessionThatIsNoSessionIDIsRefused(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := roleHolderIssue(t, handler)
	before := []issueRoleHolder{{Role: "tester", Session: "ses-t"}}
	// Characters that do not compress, so Postgres stores the session as long as it is.
	random := rand.New(rand.NewPCG(7, 7))
	const letters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	long := make([]byte, 3000)
	for index := range long {
		long[index] = letters[random.IntN(len(letters))]
	}
	for _, session := range []string{"ses\nx", " ses-t", "ses t", "ses\tx", "ses/x", "ses#x", string(long)} {
		publishRoleHolders(t, handler, issue, before)
		response := putRoleHoldersAs(t, handler, issue, map[string]any{
			"holders": []issueRoleHolder{{Role: "reviewer", Session: session}}, "actor": daemonSessionOf("ACME"),
		})
		label := session
		if len(label) > 20 {
			label = label[:20] + "…"
		}
		if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_ROLE_HOLDER" {
			t.Errorf("session %q: status=%d body=%.300s, want 400 INVALID_ROLE_HOLDER", label, response.Code, response.Body.String())
		}
		if stored := sortedPairs(readRoleHolders(t, handler, issue).Holders); !slices.Equal(stored, before) {
			t.Errorf("session %q: the issue stores %v after the refusal, want %v", label, stored, before)
		}
	}

	// The bound itself: a session of exactly maxRoleHolderSessionBytes is stored, and one byte more
	// is refused. Both are well inside what the unique index holds.
	atBound := string(long[:maxRoleHolderSessionBytes])
	publishRoleHolders(t, handler, issue, []issueRoleHolder{{Role: "reviewer", Session: atBound}})
	if stored := sortedPairs(readRoleHolders(t, handler, issue).Holders); len(stored) != 1 || stored[0].Session != atBound {
		t.Fatalf("a session of %d bytes: the issue stores %v, want it stored", len(atBound), stored)
	}
	over := putRoleHoldersAs(t, handler, issue, map[string]any{
		"holders": []issueRoleHolder{{Role: "reviewer", Session: atBound + "x"}}, "actor": daemonSessionOf("ACME"),
	})
	if code, _ := refusalOf(t, over); over.Code != http.StatusBadRequest || code != "INVALID_ROLE_HOLDER" {
		t.Fatalf("a session of %d bytes: status=%d body=%.300s, want 400 INVALID_ROLE_HOLDER", len(atBound)+1, over.Code, over.Body.String())
	}
}

// The contract spells a role as the route takes it, a name of the role grammar, in the `pattern` of
// each shape, and lists no enum of roles: the route takes a role the issue's plan defines, which no
// list names. The tag must spell the pattern legionclaim.IsRole matches.
func TestTheRoleHolderShapesSpellTheRoleGrammar(t *testing.T) {
	t.Parallel()
	for _, shape := range []any{issueRoleHolder{}, issueRoleHolderRecord{}} {
		field, ok := reflect.TypeOf(shape).FieldByName("Role")
		if !ok {
			t.Fatalf("%T has no Role", shape)
		}
		if got, want := field.Tag.Get("pattern"), legionclaim.RolePattern; got != want {
			t.Errorf("%T.Role spells the pattern %q, want %q", shape, got, want)
		}
		if enum, listed := field.Tag.Lookup("enum"); listed {
			t.Errorf("%T.Role lists the roles %q, want no enum: a role the issue's plan defines is a role of an issue", shape, enum)
		}
	}
}

// Each pair of a publication names its role and its session: the route refuses a pair that leaves
// either out (putIssueRoleHolders), so the contract a caller compiles against requires both. They
// are read from the committed document (committedOpenAPI), from which the TypeScript contract is
// generated, walking from the PUT's own request body to the schema of one pair, so the schema
// read is the one the route takes and not a name that only looks like it.
func TestTheContractRequiresTheRoleAndTheSessionOfEachHolder(t *testing.T) {
	t.Parallel()
	var document map[string]any
	if err := json.Unmarshal(committedOpenAPI(t), &document); err != nil {
		t.Fatalf("read the committed document: %v", err)
	}
	paths, _ := document["paths"].(map[string]any)
	item, _ := paths["/api/v1/issues/{key}/role-holders"].(map[string]any)
	put, _ := item["put"].(map[string]any)
	body, _ := put["requestBody"].(map[string]any)
	content, _ := body["content"].(map[string]any)
	media, _ := content["application/json"].(map[string]any)
	schema, declared := media["schema"].(map[string]any)
	if !declared {
		t.Fatal("the document declares no JSON request body for PUT /api/v1/issues/{key}/role-holders")
	}
	pair := openAPISchemaChild(document, openAPISchemaChild(document, schema, "holders"), "0")
	if reference, names := pair["$ref"].(string); names {
		components, _ := document["components"].(map[string]any)
		schemas, _ := components["schemas"].(map[string]any)
		pair, _ = schemas[strings.TrimPrefix(reference, "#/components/schemas/")].(map[string]any)
	}
	properties, _ := pair["properties"].(map[string]any)
	if _, role := properties["role"]; !role {
		t.Fatalf("the schema of one pair of the PUT's holders is %v, which names no role: the walk reached no pair", pair)
	}
	required := []string{}
	listed, _ := pair["required"].([]any)
	for _, field := range listed {
		name, _ := field.(string)
		required = append(required, name)
	}
	slices.Sort(required)
	if want := []string{"role", "session"}; !slices.Equal(required, want) {
		t.Fatalf("one pair of the PUT's holders requires %q in the committed contract, want %q: the route refuses a pair that leaves either out",
			required, want)
	}
}

// The table's own check on role holds the role grammar the route takes (legionclaim.IsRole), so a
// row the route writes is never refused by the table, a 500, and a row written past the route is
// held to the same rule: a role the issue's plan defines and a name of 32 characters are stored, and
// the controller, a name with a capital and a name of 33 characters are refused by the check.
func TestTheRoleHoldersTableChecksTheRoleGrammar(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := roleHolderIssue(t, handler)
	insert := func(role, session string) error {
		_, err := database.Pool.Exec(context.Background(),
			`insert into issue_role_holders (issue_key, role, session) values ($1, $2, $3)`, issue, role, session)
		return err
	}
	for role, session := range map[string]string{"checker": "ses-c", "a" + strings.Repeat("b", 31): "ses-32"} {
		if err := insert(role, session); err != nil {
			t.Errorf("the table refused the role %q: %v", role, err)
		}
	}
	for _, role := range []string{"controller", "Checker", "c" + strings.Repeat("h", 32)} {
		if err := insert(role, "ses-x"); !store.ReadSQLState(err).Is(pgerrcode.CheckViolation) {
			t.Errorf("the table answered the role %q with %v, want its check refusing it (%s)", role, err, pgerrcode.CheckViolation)
		}
	}
}

// roleHolderSetRoutes are the routes of an issue's role-holder set at each version, named by the
// version, which is a subtest's name: the read and the PUT of one version share one path.
var roleHolderSetRoutes = []struct {
	version string
	path    func(issue string) string
}{
	{"v1", func(issue string) string { return "/api/v1/issues/" + issue + "/role-holders" }},
	{"v2", func(issue string) string { return "/api/v2/issues/" + issue + "/role-holder-set" }},
}

// answeredRevision is the revision an answer of an issue's role-holder set names. It fails the
// test on an answer other than 200 and on one that names no revision.
func answeredRevision(t *testing.T, what string, response *httptest.ResponseRecorder) int64 {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s, want 200", what, response.Code, response.Body.String())
	}
	answer := decodeBody[struct {
		Revision *int64 `json:"revision"`
	}](t, response)
	if answer.Revision == nil {
		t.Fatalf("%s answered %s, which names no revision", what, response.Body.String())
	}
	return *answer.Revision
}

// storedRevisionRow is the issue's row of issue_role_holder_revisions, read past the routes: its
// revision, and whether the issue has a row.
func storedRevisionRow(t *testing.T, database *store.Store, issue string) (int64, bool) {
	t.Helper()
	var revision int64
	err := database.Pool.QueryRow(context.Background(),
		`select revision from issue_role_holder_revisions where issue_key = $1`, issue).Scan(&revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatalf("read the revision row of %s: %v", issue, err)
	}
	return revision, true
}

// execInOneTransaction runs statements past the routes, each with issue as $1, in one transaction
// of their own, and commits it.
func execInOneTransaction(t *testing.T, database *store.Store, issue string, statements ...string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction of %q: %v", statements, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement, issue); err != nil {
			t.Fatalf("%s, with $1 %s: %v", strings.TrimSpace(statement), issue, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit %q on %s: %v", statements, issue, err)
	}
}

// publishAsTheReleaseBefore stores holders as issue's set with the statements of the /api/v1
// publication of the release before this one, the release of the by-session set, which knows no
// revision: with legion.role_holders_by_session on for its transaction, it clears both tables of
// the issue in one statement, then inserts the set, unclaimed, into both in another.
func publishAsTheReleaseBefore(t *testing.T, database *store.Store, issue string, holders []issueRoleHolder) {
	t.Helper()
	ctx := context.Background()
	roles, sessions := make([]string, len(holders)), make([]string, len(holders))
	for index, holder := range holders {
		roles[index], sessions[index] = holder.Role, holder.Session
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the release before's publication on %s: %v", issue, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`set local legion.role_holders_by_session = 'on'`, nil},
		{`with cleared_sessions as (
			delete from issue_role_session_holders where issue_key = $1
		)
		delete from issue_role_holders where issue_key = $1`, []any{issue}},
		{`with published as (
			insert into issue_role_session_holders (issue_key, role, session, recorded_at)
			select $1::text, u.role, u.session, clock_timestamp() from unnest($2::text[], $3::text[]) as u(role, session)
		)
		insert into issue_role_holders (issue_key, role, session, recorded_at)
		select $1::text, f.role, f.session, clock_timestamp() from unnest($2::text[], $3::text[]) as f(role, session)`, []any{issue, roles, sessions}},
	} {
		if _, err := tx.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("the release before's publication on %s: %s: %v", issue, strings.TrimSpace(statement.sql), err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the release before's publication on %s: %v", issue, err)
	}
}

// seedRoleHoldersBeforeTheTriggers writes holders as issue's set the way a set stood when the
// migration of issue_role_holder_revisions applied, as the later migrations carried it: rows of
// issue_role_holders that no revision trigger saw, and their copy in issue_role_session_holders,
// which the reads fold. The transaction sets legion.role_holder_revision, which every revision
// trigger skips for, and not legion.role_holders_by_session, so the mirror trigger
// (role_holders_mirror) writes that copy as migration 20261203183106_issue_role_holders_by_session's
// backfill wrote it.
func seedRoleHoldersBeforeTheTriggers(t *testing.T, database *store.Store, issue string, holders []issueRoleHolder) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed of %s: %v", issue, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local legion.role_holder_revision = 'on'`); err != nil {
		t.Fatalf("mark the seed of %s for the revision triggers: %v", issue, err)
	}
	for _, holder := range holders {
		if _, err := tx.Exec(ctx, `insert into issue_role_holders (issue_key, role, session) values ($1, $2, $3)`,
			issue, holder.Role, holder.Session); err != nil {
			t.Fatalf("seed %s %s on %s: %v", holder.Role, holder.Session, issue, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seed of %s: %v", issue, err)
	}
}

// inRoleOrder is holders sorted by role, as sortedPairs puts an answer's pairs.
func inRoleOrder(holders []issueRoleHolder) []issueRoleHolder {
	return slices.SortedFunc(slices.Values(holders), func(a, b issueRoleHolder) int { return strings.Compare(a.Role, b.Role) })
}

// TestTheRoleHolderRevisionFollowsEveryChangeOfTheSet: the read and the PUT of an issue's
// role-holder set answer the set's revision, at /api/v1 and at /api/v2 (issue_role_holder_revisions).
// This release's write raises it by one where it changes a pair of the fold it answers, and
// nothing else; the triggers on issue_role_holders and issue_role_session_holders raise it by one
// for every other transaction that changes a pair of either table. A set that no write changed
// reads 0, a set stored before the migration among them. Each other transaction that inserts or
// deletes a pair, or changes a pair's role or session, raises it by one, an update in place, which no
// build writes, included; a change of a by-session pair's claim, works_step or daemon_proven alone
// leaves it. Each /api/v1 publication of the release before this one, which knows no revision,
// deletes and inserts the whole set, so it raises the revision by one, also with the stored pairs,
// and the read answers the pairs it stored; its publication of no holder over a fold whose copy in
// issue_role_holders is gone raises it by one too. A republication of the stored pairs by this
// release, a change of daemon_proven and an update that writes each pair as it was leave it. A
// write that changes the answered fold where issue_role_holders does not move, as after a roll left
// a session in the by-session set alone, raises it by one too; a write of this release that repairs
// a copy left behind and keeps the answered fold leaves it, where the statement that left the copy
// behind, which changed a pair of issue_role_holders, raised it by one. A cleared set keeps its
// row, and an issue's delete takes the row with it and fails nothing. A PUT that names
// expected_revision stores only at the stored revision: at another it answers 409
// ROLE_HOLDERS_CHANGED and stores nothing, also with the stored pairs, and of two PUTs at once that
// name one revision and each change the pairs, one stores and the other is refused.
func TestTheRoleHolderRevisionFollowsEveryChangeOfTheSet(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	shared, daemon := rig.credential(t, legionSharedToken), rig.credential(t, legionDaemonToken)
	first := []issueRoleHolder{{Role: "implementer", Session: "ses-implementer-1"}, {Role: "tester", Session: "ses-tester-1"}}
	second := []issueRoleHolder{{Role: "implementer", Session: "ses-implementer-2"}, {Role: "tester", Session: "ses-tester-1"}}
	third := []issueRoleHolder{{Role: "reviewer", Session: "ses-reviewer-3"}}
	// second with its two sessions in each other's roles: one PUT deletes both pairs and inserts
	// two, in one transaction.
	swapped := []issueRoleHolder{{Role: "implementer", Session: "ses-tester-1"}, {Role: "tester", Session: "ses-implementer-2"}}

	t.Run("an issue's delete takes its row with it and fails nothing", func(t *testing.T) {
		// No route deletes an issue, and an issue a route made is held by its documents and its
		// events, whose keys do not cascade. So this issue and its pair are written past the
		// routes, with no document and no event, and the issue's own delete cascades to its pair,
		// whose trigger then finds no issue.
		const issue = brokerTestProject + "-9001"
		execInOneTransaction(t, rig.database, issue,
			`insert into issues (key, project_key, number, title, created_by, rank)
			 values ($1, split_part($1, '-', 1), 9001, 'An issue to delete', '{"kind":"user","id":"alice"}', 'U9001')`)
		execInOneTransaction(t, rig.database, issue, `insert into issue_role_holders (issue_key, role, session) values ($1, 'tester', 'ses-deleted')`)
		if revision, held := storedRevisionRow(t, rig.database, issue); !held || revision != 1 {
			t.Fatalf("%s's revision row reads %d (held %t) after the insert of its first pair, want 1", issue, revision, held)
		}
		execInOneTransaction(t, rig.database, issue, `delete from issues where key = $1`)
		if revision, held := storedRevisionRow(t, rig.database, issue); held {
			t.Errorf("the deleted issue %s keeps its revision row at %d", issue, revision)
		}
		if stored := readStoredRoleHolders(t, rig.database, issue); len(stored) != 0 {
			t.Errorf("the deleted issue %s keeps the pairs %+v", issue, stored)
		}
	})

	for _, route := range roleHolderSetRoutes {
		t.Run(route.version, func(t *testing.T) {
			// put sends holders as issue's whole set on credential, naming expected as its
			// expected_revision where one is given. The shared token names the daemon's session.
			put := func(t *testing.T, credential legionCredential, issue string, holders []issueRoleHolder, expected ...int64) *httptest.ResponseRecorder {
				t.Helper()
				body := map[string]any{"holders": holders}
				if credential.name == legionSharedToken {
					body["actor"] = daemonSessionOf(brokerTestProject)
				}
				if len(expected) > 0 {
					body["expected_revision"] = expected[0]
				}
				return credential.send(t, http.MethodPut, route.path(issue), body)
			}
			read := func(t *testing.T, issue string) (int64, []issueRoleHolder) {
				t.Helper()
				response := rig.asPerson(t, http.MethodGet, route.path(issue), nil)
				revision := answeredRevision(t, "the read of "+issue, response)
				return revision, sortedPairs(decodeBody[issueRoleHolders](t, response).Holders)
			}
			// stores sends the PUT, requires that it stored holders, and answers the revision it
			// answered, which is the revision a read gives next.
			stores := func(t *testing.T, credential legionCredential, issue string, holders []issueRoleHolder, expected ...int64) int64 {
				t.Helper()
				what := fmt.Sprintf("the PUT of %v on %s", holders, issue)
				if len(expected) > 0 {
					what += fmt.Sprintf(" at expected_revision %d", expected[0])
				}
				revision := answeredRevision(t, what, put(t, credential, issue, holders, expected...))
				read, pairs := read(t, issue)
				if read != revision {
					t.Errorf("%s answered revision %d, and a read of the set answers %d", what, revision, read)
				}
				if want := inRoleOrder(holders); !slices.Equal(pairs, want) {
					t.Errorf("%s answered 200, and the issue stores %v, want %v", what, pairs, want)
				}
				return revision
			}
			requireRevision := func(t *testing.T, issue string, want int64, after string) {
				t.Helper()
				if got, _ := read(t, issue); got != want {
					t.Errorf("after %s, %s reads revision %d, want %d", after, issue, got, want)
				}
			}

			t.Run("a set never written reads 0", func(t *testing.T) {
				issue := rig.issue(t, nil, "", "")
				if revision, pairs := read(t, issue); revision != 0 || len(pairs) != 0 {
					t.Errorf("a new issue reads revision %d with %v, want 0 with no pair", revision, pairs)
				}
				if revision, held := storedRevisionRow(t, rig.database, issue); held {
					t.Errorf("a new issue holds a revision row at %d, want none before a write changes its set", revision)
				}
			})

			t.Run("each replacement moves it by one and answers the revision a read gives", func(t *testing.T) {
				issue := rig.issue(t, nil, "", "")
				for want, holders := range [][]issueRoleHolder{first, second, swapped} {
					if revision := stores(t, shared, issue, holders); revision != int64(want+1) {
						t.Errorf("replacement %d, of %v, answered revision %d, want %d", want+1, holders, revision, want+1)
					}
				}
			})

			t.Run("a republication of the stored pairs and a change of daemon_proven leave it", func(t *testing.T) {
				issue := rig.issue(t, nil, "", "")
				revision := stores(t, shared, issue, first)
				if again := stores(t, shared, issue, reversedTour(first)); again != revision {
					t.Errorf("the stored pairs again, in another order, answered revision %d, want %d", again, revision)
				}
				// The daemon's own token republishes the stored pairs and changes no pair; the route
				// writes the by-session pairs' daemon_proven from its credential but no daemon_proven
				// of issue_role_holders, so each pair there keeps its default, false.
				if republished := stores(t, daemon, issue, first); republished != revision {
					t.Errorf("the stored pairs again on the daemon's own token answered revision %d, want %d", republished, revision)
				}
				requireStoredRoleHolders(t, readStoredRoleHolders(t, rig.database, issue), first)
				// daemon_proven is a column outside the set: changing it, false to true, leaves the
				// revision.
				execInOneTransaction(t, rig.database, issue, `update issue_role_holders set daemon_proven = true where issue_key = $1`)
				requireRevision(t, issue, revision, "an update of daemon_proven alone")
			})

			t.Run("an update that writes each pair as it was leaves it, and a PUT naming the revision read before it stores", func(t *testing.T) {
				issue := rig.issue(t, nil, "", "")
				revision := stores(t, shared, issue, first)
				execInOneTransaction(t, rig.database, issue, `update issue_role_holders set session = session, role = role where issue_key = $1`)
				requireRevision(t, issue, revision, "an update that sets each pair to itself")
				if next := stores(t, shared, issue, second, revision); next != revision+1 {
					t.Errorf("the PUT naming revision %d answered revision %d, want %d", revision, next, revision+1)
				}
			})

			t.Run("each /api/v1 publication of the release before this one, which names no revision, moves it by one and is read back", func(t *testing.T) {
				issue := rig.issue(t, nil, "", "")
				revision := stores(t, shared, issue, first)
				for step, publication := range []struct {
					what    string
					holders []issueRoleHolder
				}{
					{"a change of the implementer's session", second},
					{"a republication of the same pairs, which it deletes and inserts again", second},
				} {
					publishAsTheReleaseBefore(t, rig.database, issue, publication.holders)
					want := revision + int64(step) + 1
					if got, pairs := read(t, issue); got != want || !slices.Equal(pairs, inRoleOrder(publication.holders)) {
						t.Errorf("after the release before's %s, %s reads revision %d with %v, want %d with %v",
							publication.what, issue, got, pairs, want, inRoleOrder(publication.holders))
					}
				}
			})

			t.Run("an update in place of a pair's session or role, which no build writes, raises the stored revision by one", func(t *testing.T) {
				issue := rig.issue(t, nil, "", "")
				revision := stores(t, shared, issue, first)
				for step, statement := range []string{
					`update issue_role_holders set session = 'ses-raw' where issue_key = $1 and role = 'tester'`,
					`update issue_role_holders set role = 'reviewer' where issue_key = $1 and role = 'tester'`,
				} {
					execInOneTransaction(t, rig.database, issue, statement)
					if row, held := storedRevisionRow(t, rig.database, issue); !held || row != revision+int64(step)+1 {
						t.Errorf("after %s, %s's revision row reads %d (held %t), want %d", statement, issue, row, held, revision+int64(step)+1)
					}
				}
			})

			t.Run("a clear and a repopulation of a surviving issue move it twice, and the issue keeps its row", func(t *testing.T) {
				issue := rig.issue(t, nil, "", "")
				revision := stores(t, shared, issue, first)
				cleared := stores(t, shared, issue, []issueRoleHolder{})
				if cleared != revision+1 {
					t.Errorf("the clear answered revision %d, want %d", cleared, revision+1)
				}
				if row, held := storedRevisionRow(t, rig.database, issue); !held || row != cleared {
					t.Errorf("the cleared issue's revision row reads %d (held %t), want %d", row, held, cleared)
				}
				if again := stores(t, shared, issue, first); again != revision+2 {
					t.Errorf("the repopulation answered revision %d, want %d", again, revision+2)
				}
			})

			t.Run("a write that changes the answered fold where its stored copy does not move raises it by one", func(t *testing.T) {
				// The state a roll leaves (TestRoleHolderV2ChecksRepairADriftedFold builds it with a
				// by-session publication and then the release before's delete of the fold's winner):
				// a session in the by-session set with no row in issue_role_holders, so the fold the
				// routes answer names it and issue_role_holders does not.
				issue := rig.issue(t, nil, "", "")
				execInOneTransaction(t, rig.database, issue, `
					insert into issue_role_session_holders (issue_key, role, session, claim, works_step, recorded_at)
					values ($1, 'tester', 'ses-o', '', false, now())`)
				revision, pairs := read(t, issue)
				if want := []issueRoleHolder{{Role: "tester", Session: "ses-o"}}; !slices.Equal(pairs, want) {
					t.Fatalf("the drifted set reads %v, want %v", pairs, want)
				}
				if cleared := stores(t, shared, issue, []issueRoleHolder{}, revision); cleared != revision+1 {
					t.Errorf("the PUT of no holder over the drifted fold answered revision %d, want %d", cleared, revision+1)
				}
				requireRefused(t, put(t, shared, issue, first, revision), http.StatusConflict, "ROLE_HOLDERS_CHANGED")
				requireRevision(t, issue, revision+1, "the refused PUT at the drifted fold's revision")
			})

			t.Run("an unmarked write of the stored copy raises it by one, and a repair of that copy that keeps the answered fold leaves it", func(t *testing.T) {
				// A statement that sets no legion.role_holder_revision is counted by the triggers: here
				// one deletes the copy's tester alone, with legion.role_holders_by_session on, so the
				// mirror leaves the by-session set and the answered fold as they were. This build's
				// PUT of that fold repairs the copy and changes no pair of the fold, so it raises
				// nothing; its next PUT, which changes a pair, raises it once.
				issue := rig.issue(t, nil, "", "")
				revision := stores(t, shared, issue, first)
				execInOneTransaction(t, rig.database, issue,
					`select pg_catalog.set_config('legion.role_holders_by_session', 'on', true), $1::text`,
					`delete from issue_role_holders where issue_key = $1 and role = 'tester'`)
				requireRevision(t, issue, revision+1, "the unmarked delete of the copy's tester")
				if _, pairs := read(t, issue); !slices.Equal(pairs, inRoleOrder(first)) {
					t.Fatalf("the answered fold after the copy's drift reads %v, want %v", pairs, first)
				}
				if repaired := stores(t, shared, issue, first, revision+1); repaired != revision+1 {
					t.Errorf("the PUT of the answered fold over the drifted copy answered revision %d, want %d", repaired, revision+1)
				}
				requireStoredRoleHolders(t, readStoredRoleHolders(t, rig.database, issue), first)
				requireRevision(t, issue, revision+1, "the repair of the copy")
				if next := stores(t, shared, issue, second, revision+1); next != revision+2 {
					t.Errorf("the PUT that changes a pair after the repair answered revision %d, want %d", next, revision+2)
				}
			})

			t.Run("the release before's publication of no holder over a fold whose copy is gone raises it by one", func(t *testing.T) {
				// Over the same drift, the by-session release's publication deletes the by-session set
				// and finds no row of issue_role_holders to delete; the triggers on
				// issue_role_session_holders count the clear of the answered fold.
				issue := rig.issue(t, nil, "", "")
				execInOneTransaction(t, rig.database, issue, `
					insert into issue_role_session_holders (issue_key, role, session, claim, works_step, recorded_at)
					values ($1, 'tester', 'ses-o', '', false, now())`)
				revision, _ := read(t, issue)
				publishAsTheReleaseBefore(t, rig.database, issue, []issueRoleHolder{})
				if cleared, pairs := read(t, issue); cleared != revision+1 || len(pairs) != 0 {
					t.Errorf("after the release before's publication of no holder, %s reads revision %d with %v, want %d with none", issue, cleared, pairs, revision+1)
				}
				requireRefused(t, put(t, shared, issue, first, revision), http.StatusConflict, "ROLE_HOLDERS_CHANGED")
			})

			t.Run("a change of a claim, of works_step or of daemon_proven alone in the by-session set leaves it", func(t *testing.T) {
				issue := rig.issue(t, nil, "", "")
				revision := stores(t, shared, issue, first)
				for _, statement := range []string{
					`update issue_role_session_holders set claim = 'claim-of-another', works_step = true where issue_key = $1`,
					`update issue_role_session_holders set claim = '', works_step = false where issue_key = $1`,
					`update issue_role_session_holders set daemon_proven = not daemon_proven where issue_key = $1`,
					`update issue_role_session_holders set role = role, session = session where issue_key = $1`,
				} {
					execInOneTransaction(t, rig.database, issue, statement)
					requireRevision(t, issue, revision, statement)
				}
			})

			t.Run("a set stored before the migration reads 0", func(t *testing.T) {
				issue := rig.issue(t, nil, "", "")
				seedRoleHoldersBeforeTheTriggers(t, rig.database, issue, first)
				if revision, pairs := read(t, issue); revision != 0 || !slices.Equal(pairs, inRoleOrder(first)) {
					t.Errorf("a set stored before the migration reads revision %d with %v, want 0 with %v", revision, pairs, first)
				}
				if again := stores(t, shared, issue, first); again != 0 {
					t.Errorf("the set stored before the migration, published again, answered revision %d, want 0", again)
				}
				if next := stores(t, shared, issue, second, 0); next != 1 {
					t.Errorf("the PUT naming revision 0 answered revision %d, want 1", next)
				}
			})

			t.Run("a PUT naming another revision than the stored one answers 409 ROLE_HOLDERS_CHANGED and stores nothing", func(t *testing.T) {
				issue := rig.issue(t, nil, "", "")
				stores(t, shared, issue, first)
				revision := stores(t, shared, issue, second, 1)
				if revision != 2 {
					t.Fatalf("the PUT naming the stored revision 1 answered revision %d, want 2", revision)
				}
				before := readStoredRoleHolders(t, rig.database, issue)
				sequence := issueLastSeq(t, rig.database, issue)
				for _, attempt := range []struct {
					name     string
					holders  []issueRoleHolder
					expected int64
				}{
					{"other pairs at an older revision", first, revision - 1},
					{"the stored pairs at an older revision", second, revision - 1},
					{"the stored pairs in another order at an older revision", reversedTour(second), revision - 1},
					{"the stored pairs at a revision the set never had", second, revision + 1},
					{"other pairs at revision 0", third, 0},
				} {
					t.Run(attempt.name, func(t *testing.T) {
						requireRefused(t, put(t, shared, issue, attempt.holders, attempt.expected), http.StatusConflict, "ROLE_HOLDERS_CHANGED")
					})
				}
				if after := readStoredRoleHolders(t, rig.database, issue); !sameStoredRoleHolders(after, before) {
					t.Errorf("the refused PUTs left %+v, want the set as it was: %+v", after, before)
				}
				requireRevision(t, issue, revision, "the refused PUTs")
				if after := issueLastSeq(t, rig.database, issue); after != sequence {
					t.Errorf("the refused PUTs moved %s's sequence from %d to %d, want no event", issue, sequence, after)
				}
			})

			t.Run("a negative expected_revision is 400 INVALID_ROLE_HOLDER", func(t *testing.T) {
				issue := rig.issue(t, nil, "", "")
				revision := stores(t, shared, issue, first)
				requireRefused(t, put(t, shared, issue, second, -1), http.StatusBadRequest, "INVALID_ROLE_HOLDER")
				if stored, pairs := read(t, issue); stored != revision || !slices.Equal(pairs, inRoleOrder(first)) {
					t.Errorf("after the refusal %s reads revision %d with %v, want %d with %v", issue, stored, pairs, revision, first)
				}
			})

			t.Run("of two PUTs at once that name one revision and each change the pairs, one stores and the other answers 409 ROLE_HOLDERS_CHANGED", func(t *testing.T) {
				issue := rig.issue(t, nil, "", "")
				revision := stores(t, shared, issue, first)
				// Both PUTs wait on the issue's owner lock, so both read the set only once the lock
				// is let go, one after the other.
				ctx := context.Background()
				holding, err := rig.database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the transaction that holds the issue's owner lock: %v", err)
				}
				defer func() { _ = holding.Rollback(ctx) }()
				if err := store.LockOwner(ctx, holding, store.IssueOwner(issue)); err != nil {
					t.Fatalf("take the issue's owner lock: %v", err)
				}
				sets := [][]issueRoleHolder{second, third}
				answers := make([]*httptest.ResponseRecorder, len(sets))
				var done sync.WaitGroup
				for index, set := range sets {
					done.Add(1)
					go func() {
						defer done.Done()
						answers[index] = put(t, shared, issue, set, revision)
					}()
				}
				storetest.WaitForLockWaiters(t, holding, len(sets))
				if err := holding.Rollback(ctx); err != nil {
					t.Fatalf("let the issue's owner lock go: %v", err)
				}
				done.Wait()
				stored := -1
				for index, answer := range answers {
					if answer.Code == http.StatusOK {
						if stored >= 0 {
							t.Fatalf("both PUTs naming revision %d stored: %s and %s", revision, answers[stored].Body.String(), answer.Body.String())
						}
						stored = index
						continue
					}
					requireRefused(t, answer, http.StatusConflict, "ROLE_HOLDERS_CHANGED")
				}
				if stored < 0 {
					t.Fatalf("neither PUT naming revision %d stored: %s and %s", revision, answers[0].Body.String(), answers[1].Body.String())
				}
				if read, pairs := read(t, issue); read != revision+1 || !slices.Equal(pairs, inRoleOrder(sets[stored])) {
					t.Errorf("after the two PUTs %s reads revision %d with %v, want %d with %v, the set of the one that stored",
						issue, read, pairs, revision+1, sets[stored])
				}
			})
		})
	}
}
