package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	accessOwner      = "owner@example.com"
	accessAdmin      = "admin@example.com"
	accessFull       = "full@example.com"
	accessRestricted = "restricted@example.com"
)

type accessFixture struct {
	handler  http.Handler
	database *store.Store
	deps     Deps
}

func newAccessFixture(t *testing.T, options testServerOptions) accessFixture {
	t.Helper()
	options.admins = []string{accessAdmin}
	handler, database, deps := newTestServer(t, options)
	for email, kind := range map[string]string{accessOwner: "full", accessAdmin: "full", accessFull: "full", accessRestricted: "restricted"} {
		seedMember(t, database, deps, email, kind, "")
	}
	return accessFixture{handler: handler, database: database, deps: deps}
}

func (f accessFixture) project(t *testing.T, key string) string {
	t.Helper()
	if created := f.send(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": key, "name": key}, accessOwner); created.Code != http.StatusCreated {
		t.Fatalf("create %s: %d %s", key, created.Code, created.Body.String())
	}
	accessWrite(t, f.database, "give "+key+" to its owner", func(tx pgx.Tx) error {
		_, _, err := access.SetOwner(context.Background(), tx, f.deps.Events, key, accessOwner, model.Actor{Kind: "user", ID: accessOwner})
		return err
	})
	return createdIssue(t, "file "+key+"'s issue", f.send(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": key, "title": "Work of " + key, "spec": "# Spec\n\nA passage of " + key + "."}, accessOwner)).Key
}

func (f accessFixture) send(t *testing.T, method, target string, body any, login string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, f.handler, method, target, body, login)
}

func wantAccess(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code apicode.Code) {
	t.Helper()
	if response.Code != status || !code.IsZero() && gateRefusalOf(response).Code != code.Name() {
		t.Errorf("%s: %d %.400s, want %d %s", what, response.Code, response.Body.String(), status, code.Name())
	}
}

func (f accessFixture) makePrivate(t *testing.T, key string) {
	t.Helper()
	accessWrite(t, f.database, "make "+key+" private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(context.Background(), tx, f.deps.Events, key, model.ProjectPrivate, model.Actor{Kind: "user", ID: accessOwner})
		return err
	})
	if record, err := access.ReadProject(context.Background(), f.database.Pool, key, access.VisibilityArgument(*model.ServerViewer)); err != nil ||
		record.Visibility != model.ProjectPrivate {
		t.Fatalf("%s after the owner made it private reads %+v (%v), want private", key, record, err)
	}
}

func (f accessFixture) makeRestricted(t *testing.T, email string) {
	t.Helper()
	accessWrite(t, f.database, "make "+email+" restricted", func(tx pgx.Tx) error {
		_, err := access.SetMemberKind(context.Background(), tx, email, model.MemberRestricted)
		return err
	})
	if kind, err := access.MemberKind(context.Background(), f.database.Pool, email); err != nil || kind != model.MemberRestricted {
		t.Fatalf("%s after the store made them restricted reads %q (%v), want restricted", email, kind, err)
	}
}

func (f accessFixture) accessChangers(t *testing.T, key string) []string {
	t.Helper()
	rows, err := f.database.Pool.Query(context.Background(), `
		select coalesce(actor->>'id', '') from events where type = 'project.access_changed' and project_key = $1 order by id
	`, key)
	if err != nil {
		t.Fatalf("read %s's access changes: %v", key, err)
	}
	changers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read %s's access changes: %v", key, err)
	}
	return changers
}

func TestALimitedMemberReadsOnlyItselfAndTheOwner(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	f.project(t, "SHARED")
	f.makePrivate(t, "SHARED")
	const pending, group, channel = "pending@example.com", "operators", "C0123456789"
	ctx := context.Background()
	by := model.Actor{Kind: "user", ID: accessOwner}
	accessWrite(t, f.database, "set SHARED's access list and channel", func(tx pgx.Tx) error {
		if _, _, err := access.PutGroup(ctx, tx, f.deps.Events, group, accessOwner, []string{accessFull}, by); err != nil {
			return err
		}
		for _, person := range []string{accessOwner, accessRestricted, accessFull, pending} {
			if _, _, err := access.AddPrincipal(ctx, tx, f.deps.Events, "SHARED", "person", person, by); err != nil {
				return err
			}
		}
		if _, _, err := access.AddPrincipal(ctx, tx, f.deps.Events, "SHARED", "group", group, by); err != nil {
			return err
		}
		_, _, err := access.SetSlackChannels(ctx, tx, f.deps.Events, "SHARED", []string{channel}, by, model.ServerViewer)
		return err
	})
	minted := f.send(t, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
		"name": "SHARED reader", "projects": []string{"SHARED"}, "scopes": []string{model.ScopePerson},
	}, accessRestricted)
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint limited member's token: %d %s", minted.Code, minted.Body.String())
	}
	token := decodeBody[struct {
		Token string `json:"token"`
	}](t, minted).Token

	limited := model.ProjectAccess{
		Project: "SHARED", Owner: accessOwner, Visibility: model.ProjectPrivate,
		People: []string{accessOwner, accessRestricted}, Groups: []string{},
		NotSignedIn: []string{}, SlackChannels: []string{},
	}
	full := model.ProjectAccess{
		Project: "SHARED", Owner: accessOwner, Visibility: model.ProjectPrivate,
		People: []string{accessFull, accessOwner, pending, accessRestricted}, Groups: []string{group},
		NotSignedIn: []string{pending}, SlackChannels: []string{channel},
	}
	check := func(t *testing.T, response *httptest.ResponseRecorder, want model.ProjectAccess, wantChannelTime bool) {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("read access: %d %s", response.Code, response.Body.String())
		}
		got := decodeBody[model.ProjectAccess](t, response)
		if (got.SlackChannelsChangedAt != nil) != wantChannelTime {
			t.Errorf("channel change timestamp = %v, want present: %t", got.SlackChannelsChangedAt, wantChannelTime)
		}
		got.SlackChannelsChangedAt = nil
		if got.Closing == nil || got.Closing.ClickedAt == nil || len(got.Closing.Missing) != 0 {
			t.Errorf("closing = %+v, want the time of the click and no name", got.Closing)
		}
		got.Closing = nil
		if !reflect.DeepEqual(got, want) {
			t.Errorf("access record = %+v, want %+v", got, want)
		}
	}
	checkLimited := func(t *testing.T, response *httptest.ResponseRecorder, want model.ProjectAccess) {
		t.Helper()
		if response.Code == http.StatusOK {
			object := decodeBody[map[string]json.RawMessage](t, response)
			wantKeys := []string{"closing", "groups", "not_signed_in", "owner", "people", "project", "slack_channels", "slack_channels_changed_at", "visibility"}
			if keys := slices.Sorted(maps.Keys(object)); !slices.Equal(keys, wantKeys) {
				t.Fatalf("limited access JSON keys = %v, want %v", keys, wantKeys)
			}
		}
		check(t, response, want, false)
	}
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/projects/SHARED/access"
		t.Run(version+"/full sign-in", func(t *testing.T) {
			check(t, f.send(t, http.MethodGet, path, nil, accessFull), full, true)
		})
		t.Run(version+"/limited sign-in", func(t *testing.T) {
			checkLimited(t, f.send(t, http.MethodGet, path, nil, accessRestricted), limited)
		})
	}
	t.Run("v2/limited token", func(t *testing.T) {
		checkLimited(t, agentRequest(t, f.handler, http.MethodGet, "/api/v2/projects/SHARED/access", nil, token), limited)
	})

	t.Run("listed owner who never signed in", func(t *testing.T) {
		const legacyOwner = "legacy-owner@example.com"
		seedExec(t, f.database, "insert a project with a legacy owner",
			`insert into projects (key, name, default_assignee) values ('LEGACY', 'Legacy', $1)`, legacyOwner)
		f.makePrivate(t, "LEGACY")
		accessWrite(t, f.database, "list LEGACY's readers", func(tx pgx.Tx) error {
			for _, person := range []string{accessFull, accessRestricted} {
				if _, _, err := access.AddPrincipal(ctx, tx, f.deps.Events, "LEGACY", "person", person, by); err != nil {
					return err
				}
			}
			return nil
		})
		const path = "/api/v2/projects/LEGACY/access"
		limited := model.ProjectAccess{
			Project: "LEGACY", Owner: legacyOwner, Visibility: model.ProjectPrivate,
			People: []string{accessRestricted}, Groups: []string{},
			NotSignedIn: []string{}, SlackChannels: []string{},
		}
		checkLimited(t, f.send(t, http.MethodGet, path, nil, accessRestricted), limited)
		accessWrite(t, f.database, "list LEGACY's owner", func(tx pgx.Tx) error {
			_, _, err := access.AddPrincipal(ctx, tx, f.deps.Events, "LEGACY", "person", legacyOwner, by)
			return err
		})
		full := model.ProjectAccess{
			Project: "LEGACY", Owner: legacyOwner, Visibility: model.ProjectPrivate,
			People: []string{accessFull, legacyOwner, accessRestricted}, Groups: []string{},
			NotSignedIn: []string{legacyOwner}, SlackChannels: []string{},
		}
		check(t, f.send(t, http.MethodGet, path, nil, accessFull), full, false)
		limited.People = []string{legacyOwner, accessRestricted}
		checkLimited(t, f.send(t, http.MethodGet, path, nil, accessRestricted), limited)
	})

	t.Run("restricted owner", func(t *testing.T) {
		seedExec(t, f.database, "make SHARED's owner restricted",
			`update people set member_kind = 'restricted' where email = $1`, accessOwner)
		owned := limited
		owned.People = []string{accessOwner}
		checkLimited(t, f.send(t, http.MethodGet, "/api/v2/projects/SHARED/access", nil, accessOwner), owned)
	})
}

// Only the owner, while a full member, and an administrator change a project's access: a full
// member who sees the project and a restricted member its list names are refused, at /api/v1 too.
func TestOnlyTheOwnerOrAnAdminChangesAProjectsAccess(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	f.project(t, "OWNED")
	wantAccess(t, "the owner lists the restricted member", f.send(t, http.MethodPut,
		"/api/v2/projects/OWNED/access/persons/"+accessRestricted, nil, accessOwner), http.StatusOK, apicode.Code{})

	for _, version := range []string{"/api/v1", "/api/v2"} {
		put := func(login string) *httptest.ResponseRecorder {
			return f.send(t, http.MethodPut, version+"/projects/OWNED/access", map[string]any{"visibility": model.ProjectPublic}, login)
		}
		for _, refused := range []string{accessFull, accessRestricted} {
			wantAccess(t, version+" visibility by "+refused, put(refused), http.StatusForbidden, apicode.ProjectOwnerRequired)
			wantAccess(t, version+" a person listed by "+refused, f.send(t, http.MethodPut,
				version+"/projects/OWNED/access/persons/other@example.com", nil, refused), http.StatusForbidden, apicode.ProjectOwnerRequired)

		}
		for _, taken := range []string{accessOwner, accessAdmin} {
			wantAccess(t, version+" visibility by "+taken, put(taken), http.StatusOK, apicode.Code{})
		}
	}
	wantAccess(t, "a write naming neither owner nor visibility", f.send(t, http.MethodPut, "/api/v2/projects/OWNED/access",
		map[string]any{}, accessOwner), http.StatusBadRequest, apicode.ProjectAccessInput)

	wantAccess(t, "a transfer to a restricted member", f.send(t, http.MethodPut, "/api/v2/projects/OWNED/access",
		map[string]any{"owner": accessRestricted}, accessOwner), http.StatusBadRequest, apicode.OwnerNotAllowed)

	seedExec(t, f.database, "make the owner restricted", `update people set member_kind = 'restricted' where email = $1`, accessOwner)
	wantAccess(t, "visibility by the owner made restricted", f.send(t, http.MethodPut, "/api/v2/projects/OWNED/access",
		map[string]any{"visibility": model.ProjectPublic}, accessOwner), http.StatusForbidden, apicode.ProjectOwnerRequired)

}

// A create makes the project's default assignee its owner (the insert trigger
// projects_owner_from_default), so a full member's create that names a restricted member as the
// default is refused at both versions and creates nothing: no project, no event, and the
// restricted member's sign-in reads no such project. A create that names a full member stands and
// makes them the owner, so the refusal is the member kind's. On a free key a restricted member and
// a login nobody has signed in with get one answer, 400 ASSIGNEE_NOT_ALLOWED with one message that
// names neither, and on a taken key a full member, a restricted one and that login get one 409
// PROJECT_EXISTS.
func TestACreateMakesNoRestrictedMemberAProjectsOwner(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	const stranger = "stranger@example.com"
	for _, create := range []struct{ version, refused, unknown, kept string }{
		{"/api/v1", "NEWONE", "UNKNOWNONE", "KEPTONE"},
		{"/api/v2", "NEWTWO", "UNKNOWNTWO", "KEPTTWO"},
	} {
		send := func(key, assignee string) *httptest.ResponseRecorder {
			return f.send(t, http.MethodPost, create.version+"/projects",
				map[string]any{"key": key, "name": key, "default_assignee": assignee}, accessFull)
		}
		restricted := send(create.refused, accessRestricted)
		unknown := send(create.unknown, stranger)
		wantAccess(t, create.version+" a create naming a restricted default", restricted, http.StatusBadRequest, apicode.AssigneeNotAllowed)
		wantAccess(t, create.version+" a create naming a login nobody signed in with", unknown, http.StatusBadRequest, apicode.AssigneeNotAllowed)
		if answer, other := gateRefusalOf(restricted), gateRefusalOf(unknown); restricted.Code != unknown.Code || answer != other {
			t.Errorf("%s: a restricted default answers %d %+v and an unknown one %d %+v, want one answer", create.version,
				restricted.Code, answer, unknown.Code, other)
		}
		for _, login := range []string{accessRestricted, stranger} {
			if body := restricted.Body.String() + unknown.Body.String(); strings.Contains(body, login) {
				t.Errorf("%s: a refused create names %s: %s", create.version, login, body)
			}
		}
		for _, key := range []string{create.refused, create.unknown} {
			var written int
			if err := f.database.Pool.QueryRow(context.Background(), `
				select (select count(*) from projects where key = $1) + (select count(*) from events where project_key = $1)
			`, key).Scan(&written); err != nil {
				t.Fatalf("read what the refused create of %s wrote: %v", key, err)
			}
			if written != 0 {
				t.Errorf("%s: the refused create of %s left %d rows of projects and events, want none", create.version, key, written)
			}
		}
		wantAccess(t, create.version+" the restricted member reads the refused project", f.send(t, http.MethodGet,
			"/api/v2/projects/"+create.refused+"/access", nil, accessRestricted), http.StatusNotFound, apicode.Code{})

		wantAccess(t, create.version+" a create naming a full member", send(create.kept, accessOwner), http.StatusCreated, apicode.Code{})
		var owner string
		if err := f.database.Pool.QueryRow(context.Background(), `select coalesce(owner, '') from projects where key = $1`, create.kept).Scan(&owner); err != nil ||
			owner != accessOwner {
			t.Errorf("%s: %s's owner reads %q (%v), want %s", create.version, create.kept, owner, err, accessOwner)
		}

		taken := map[string]*httptest.ResponseRecorder{}
		for _, assignee := range []string{accessOwner, accessRestricted, stranger} {
			taken[assignee] = send(create.kept, assignee)
			wantAccess(t, create.version+" a create of a taken key naming "+assignee, taken[assignee], http.StatusConflict, apicode.ProjectExists)
		}
		for _, assignee := range []string{accessRestricted, stranger} {
			if answer, full := gateRefusalOf(taken[assignee]), gateRefusalOf(taken[accessOwner]); taken[assignee].Code != taken[accessOwner].Code || answer != full {
				t.Errorf("%s: a taken key naming %s answers %d %+v and naming a full member %d %+v, want one answer", create.version,
					assignee, taken[assignee].Code, answer, taken[accessOwner].Code, full)
			}
		}
	}
}

func TestTheSwitchToPrivateIsRefusedWhereItIsNotTurnedOn(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	f.project(t, "SECRET")
	record := func(key string) model.ProjectAccess {
		t.Helper()
		read, err := access.ReadProject(context.Background(), f.database.Pool, key, access.VisibilityArgument(*model.ServerViewer))
		if err != nil {
			t.Fatalf("read %s's access record: %v", key, err)
		}
		return read
	}
	events := func() int {
		t.Helper()
		var count int
		if err := f.database.Pool.QueryRow(context.Background(), `select count(*) from events`).Scan(&count); err != nil {
			t.Fatalf("count the events: %v", err)
		}
		return count
	}
	before, eventsBefore := record("SECRET"), events()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, login := range []string{accessOwner, accessAdmin} {
			wantAccess(t, version+" "+login+" switches SECRET private", f.send(t, http.MethodPut, version+"/projects/SECRET/access",
				map[string]any{"visibility": model.ProjectPrivate}, login), http.StatusConflict, apicode.PrivateSwitchUnavailable)
		}
	}
	wantAccess(t, "a switch to private beside a new owner", f.send(t, http.MethodPut, "/api/v2/projects/SECRET/access",
		map[string]any{"visibility": model.ProjectPrivate, "owner": accessFull}, accessOwner), http.StatusConflict, apicode.PrivateSwitchUnavailable)
	if after := record("SECRET"); !reflect.DeepEqual(after, before) || after.Visibility != model.ProjectPublic {
		t.Errorf("SECRET's access record after the refused switches = %+v, want it unchanged, public: %+v", after, before)
	}
	if after := events(); after != eventsBefore {
		t.Errorf("the refused switches moved the event log from %d events to %d", eventsBefore, after)
	}
	f.project(t, "CLOSED")
	f.makePrivate(t, "CLOSED")
	wantAccess(t, "the owner switches CLOSED, already private, public", f.send(t, http.MethodPut, "/api/v2/projects/CLOSED/access",
		map[string]any{"visibility": model.ProjectPublic}, accessOwner), http.StatusOK, apicode.Code{})
	if after := record("CLOSED"); after.Visibility != model.ProjectPublic {
		t.Errorf("CLOSED after its switch to public reads %+v, want public", after)
	}
}

// A private project's list, which its owner writes, decides which full member reads it: one it
// does not name reads none of it and is answered as for a key no project holds, and one it names
// reads it until taken off. The project is made private at the store, as E6b's switch will.
func TestTheOwnersListDecidesWhoReadsAPrivateProject(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	issue := f.project(t, "SECRET")
	f.makePrivate(t, "SECRET")
	readIssue := func() int { return f.send(t, http.MethodGet, "/api/v2/issues/"+issue, nil, accessFull).Code }
	if code := readIssue(); code != http.StatusNotFound {
		t.Errorf("a full member's read of the private project's issue: %d, want 404", code)
	}
	hidden := f.send(t, http.MethodGet, "/api/v2/projects/SECRET/access", nil, accessFull)
	missing := f.send(t, http.MethodGet, "/api/v2/projects/NOPE/access", nil, accessFull)
	if hidden.Code != http.StatusNotFound || gateRefusalOf(hidden) != (refusalAnswer{
		Code: gateRefusalOf(missing).Code, Error: strings.ReplaceAll(gateRefusalOf(missing).Error, "NOPE", "SECRET"),
	}) {
		t.Errorf("a full member's read of SECRET's access: %d %s; of a key no project holds: %d %s; want one 404",
			hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
	}
	wantAccess(t, "a full member's write of SECRET's access, answered as a key no project holds", f.send(t, http.MethodPut,
		"/api/v2/projects/SECRET/access", map[string]any{"visibility": model.ProjectPublic}, accessFull),
		http.StatusNotFound, apicode.ProjectNotFound)
	wantAccess(t, "the owner lists the full member", f.send(t, http.MethodPut, "/api/v2/projects/SECRET/access/persons/"+accessFull,
		nil, accessOwner), http.StatusOK, apicode.Code{})
	if code := readIssue(); code != http.StatusOK {
		t.Errorf("a listed full member's read of the private project's issue: %d, want 200", code)
	}
	wantAccess(t, "the owner takes the full member off", f.send(t, http.MethodDelete, "/api/v2/projects/SECRET/access/persons/"+accessFull,
		nil, accessOwner), http.StatusOK, apicode.Code{})
	if code := readIssue(); code != http.StatusNotFound {
		t.Errorf("a full member taken off the list reads the private project's issue: %d, want 404", code)
	}
	if changers := f.accessChangers(t, "SECRET"); len(changers) < 3 || !slices.Equal(changers[len(changers)-3:], []string{accessOwner, accessOwner, accessOwner}) {
		t.Errorf("SECRET's access changes name %v, want the owner's three last", changers)
	}
}

// An administrator not on a private project's list reads and writes its access record, and still
// reads none of its content; each write is recorded as theirs.
func TestAnAdminReachesEveryProjectsAccessRecordAndNoneOfItsContent(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	issue := f.project(t, "HIDDEN")
	f.makePrivate(t, "HIDDEN")
	read := f.send(t, http.MethodGet, "/api/v2/projects/HIDDEN/access", nil, accessAdmin)
	wantAccess(t, "the administrator reads HIDDEN's access", read, http.StatusOK, apicode.Code{})
	if record := decodeBody[model.ProjectAccess](t, read); record.Owner != accessOwner || record.Visibility != model.ProjectPrivate {
		t.Errorf("the administrator read %+v, want HIDDEN private and owned by %s", record, accessOwner)
	}
	wantAccess(t, "the administrator reads HIDDEN's issue", f.send(t, http.MethodGet, "/api/v2/issues/"+issue, nil, accessAdmin),
		http.StatusNotFound, apicode.Code{})

	wantAccess(t, "a full member reads HIDDEN's access", f.send(t, http.MethodGet, "/api/v2/projects/HIDDEN/access", nil, accessFull),
		http.StatusNotFound, apicode.ProjectNotFound)

	given := f.send(t, http.MethodPut, "/api/v2/projects/HIDDEN/access", map[string]any{"owner": accessFull}, accessAdmin)
	wantAccess(t, "the administrator gives HIDDEN to the full member", given, http.StatusOK, apicode.Code{})
	if record := decodeBody[model.ProjectAccess](t, given); record.Owner != accessFull {
		t.Errorf("the transfer answered %+v, want HIDDEN owned by %s", record, accessFull)
	}
	if changers := f.accessChangers(t, "HIDDEN"); len(changers) == 0 || changers[len(changers)-1] != accessAdmin {
		t.Errorf("HIDDEN's access changes name %v, want the administrator's last", changers)
	}
	wantAccess(t, "the administrator reads HIDDEN's issue after the transfer", f.send(t, http.MethodGet, "/api/v2/issues/"+issue, nil, accessAdmin),
		http.StatusNotFound, apicode.Code{})
}

// An administrator's agent credential is held to its own list of projects, as an owner's is: a
// token that does not list the private project neither reads nor writes its access record, and no
// token of theirs reaches the member routes. Their own sign-in, which lists no project, keeps both.
func TestAnAdminsTokenIsHeldToItsProjects(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	f.project(t, "SEEN")
	f.project(t, "INFRA")
	wantAccess(t, "the owner lists the administrator on SEEN", f.send(t, http.MethodPut,
		"/api/v2/projects/SEEN/access/persons/"+accessAdmin, nil, accessOwner), http.StatusOK, apicode.Code{})
	f.makePrivate(t, "SEEN")
	mint := func(projects []string) string {
		body := map[string]any{"name": "the administrator's", "scopes": []string{model.ScopePerson, model.ScopeApprove}}
		if projects != nil {
			body["projects"] = projects
		}
		minted := f.send(t, http.MethodPost, "/api/v2/me/agent-tokens", body, accessAdmin)
		wantAccess(t, "the administrator mints a token", minted, http.StatusCreated, apicode.Code{})
		return decodeBody[struct {
			Token string `json:"token"`
		}](t, minted).Token
	}
	for name, token := range map[string]string{"a token listing nothing": mint(nil), "a token listing INFRA alone": mint([]string{"INFRA"})} {
		read := agentRequest(t, f.handler, http.MethodGet, "/api/v2/projects/SEEN/access", nil, token)
		missing := agentRequest(t, f.handler, http.MethodGet, "/api/v2/projects/NOPE/access", nil, token)
		if read.Code != http.StatusNotFound || gateRefusalOf(read) != (refusalAnswer{
			Code: gateRefusalOf(missing).Code, Error: strings.ReplaceAll(gateRefusalOf(missing).Error, "NOPE", "SEEN"),
		}) {
			t.Errorf("%s reads SEEN's access: %d %s; a key no project holds: %d %s; want one 404",
				name, read.Code, read.Body.String(), missing.Code, missing.Body.String())
		}
		wantAccess(t, name+" writes SEEN's access", agentRequest(t, f.handler, http.MethodPut, "/api/v2/projects/SEEN/access",
			map[string]any{"owner": accessAdmin}, token), http.StatusNotFound, apicode.ProjectNotFound)
		wantAccess(t, name+" lists the members", agentRequest(t, f.handler, http.MethodGet, "/api/v2/members", nil, token),
			http.StatusForbidden, apicode.AdminRequired)
		wantAccess(t, name+" marks a member", agentRequest(t, f.handler, http.MethodPut, "/api/v2/members/"+accessFull,
			map[string]any{"member_kind": "full"}, token), http.StatusForbidden, apicode.AdminRequired)
	}
	listed := mint([]string{"SEEN"})
	wantAccess(t, "a token listing SEEN reads its access", agentRequest(t, f.handler, http.MethodGet,
		"/api/v2/projects/SEEN/access", nil, listed), http.StatusOK, apicode.Code{})
	wantAccess(t, "a token listing SEEN lists the members", agentRequest(t, f.handler, http.MethodGet, "/api/v2/members", nil, listed),
		http.StatusForbidden, apicode.AdminRequired)
	wantAccess(t, "the administrator's sign-in reads SEEN's access", f.send(t, http.MethodGet, "/api/v2/projects/SEEN/access", nil, accessAdmin),
		http.StatusOK, apicode.Code{})
	wantAccess(t, "the administrator's sign-in lists the members", f.send(t, http.MethodGet, "/api/v2/members", nil, accessAdmin),
		http.StatusOK, apicode.Code{})
}

// No project-scoped token changes a project's access, and a token that acts for its person changes
// it only as that person may. The gate leaves a project-scoped token's write of a project's row to
// the project check (holdToSight), but such a token never reaches the access routes' own check:
// the access writes need both person and approve (v2SettlesScope), and the broker's token scoped
// to one project holds neither (brokerTokenActor), so each such token is refused 403
// OAUTH_SCOPE_REQUIRED whoever it acts for, the owner and an administrator included. A confirmed
// box sign-in, of the project scope person, holds both and names no one project, so the gate runs
// for it as for any caller and mayChangeAccess judges it: with a list naming VLX, a full member who
// neither owns VLX nor administers is refused 403 PROJECT_OWNER_REQUIRED where the owner's token
// writes; an administrator's token writes VLX and is refused on OTHER, a public project its list
// does not name, where the administrator's own sign-in writes OTHER.
// Controls: give a token of the project scope named the person and approve scopes in
// brokerTokenActor, and the first subtest fails; drop the owner comparison from mayChangeAccess,
// and the second fails; let adminReaches ignore the credential's list, and the third fails.
func TestAProjectScopedTokenChangesNoAccess(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{admins: []string{accessAdmin}})
	f := accessFixture{handler: rig.handler, database: rig.database, deps: rig.deps}
	for email, kind := range map[string]string{accessOwner: "full", accessAdmin: "full", accessFull: "full"} {
		seedMember(t, f.database, f.deps, email, kind, "")
	}
	f.project(t, "VLX")
	f.project(t, "OTHER")
	caller := newBrokerCaller(t)
	token := func(person string, named bool) string {
		kind, answer := "box sign-in", signInApproveAnswer(caller.jkt)
		if named {
			kind, answer = "token scoped to VLX", liveNamedToken(caller.jkt)
		}
		name := person + "'s " + kind
		answer.Person, answer.Session, answer.Projects = person, "ses_vlx_"+strings.ReplaceAll(kind, " ", "_")+"_"+strings.SplitN(person, "@", 2)[0], []string{"VLX"}
		rig.broker.Says(name, answer)
		return name
	}
	public := map[string]any{"visibility": model.ProjectPublic}
	visibility := func(version, key, token string) *httptest.ResponseRecorder {
		return rig.serve(caller.presenting(t, http.MethodPut, version+"/projects/"+key+"/access", token, public))
	}
	listing := func(version, key, token string) *httptest.ResponseRecorder {
		return rig.serve(caller.presenting(t, http.MethodPut, version+"/projects/"+key+"/access/persons/"+accessFull, token, nil))
	}
	versions := []string{"/api/v1", "/api/v2"}

	t.Run("a token scoped to VLX, whoever it acts for", func(t *testing.T) {
		for _, person := range []string{accessFull, accessOwner, accessAdmin} {
			named := token(person, true)
			for _, version := range versions {
				for _, key := range []string{"VLX", "OTHER"} {
					wantAccess(t, version+" "+named+" sets "+key+"'s visibility", visibility(version, key, named),
						http.StatusForbidden, apicode.OAuthScopeRequired)
					wantAccess(t, version+" "+named+" lists a person on "+key, listing(version, key, named),
						http.StatusForbidden, apicode.OAuthScopeRequired)
				}
			}
		}
	})

	t.Run("a box sign-in of a person who neither owns VLX nor administers", func(t *testing.T) {
		full, owner := token(accessFull, false), token(accessOwner, false)
		for _, version := range versions {
			wantAccess(t, version+" the full member's token sets VLX's visibility", visibility(version, "VLX", full),
				http.StatusForbidden, apicode.ProjectOwnerRequired)
			wantAccess(t, version+" the full member's token lists a person on VLX", listing(version, "VLX", full),
				http.StatusForbidden, apicode.ProjectOwnerRequired)
			wantAccess(t, version+" the owner's token sets VLX's visibility", visibility(version, "VLX", owner), http.StatusOK, apicode.Code{})
		}
	})

	t.Run("an administrator's box sign-in", func(t *testing.T) {
		admin := token(accessAdmin, false)
		for _, version := range versions {
			wantAccess(t, version+" the administrator's token sets VLX's visibility", visibility(version, "VLX", admin), http.StatusOK, apicode.Code{})
			wantAccess(t, version+" the administrator's token sets OTHER's visibility", visibility(version, "OTHER", admin),
				http.StatusForbidden, apicode.ProjectOwnerRequired)
			wantAccess(t, version+" the administrator's token lists a person on OTHER", listing(version, "OTHER", admin),
				http.StatusForbidden, apicode.ProjectOwnerRequired)
			wantAccess(t, version+" the administrator's sign-in sets OTHER's visibility", f.send(t, http.MethodPut,
				version+"/projects/OTHER/access", public, accessAdmin), http.StatusOK, apicode.Code{})
		}
	})
}

// A restricted member's broker token that names one project is held to it where a write judges
// other issues by that one project: a status change's cascade, and the children a 409
// FOREIGN_CHILD_OPEN lists. The member is listed on BRK and on OTHER, both public, and its token
// names BRK alone. Two things hold it there, each alone enough: the credential those checks build
// is restricted (api's listedCredential sets Restricted from the viewer's member kind, so its list
// narrows every project), and Resolve narrows a restricted member's viewer to its credential's
// list, which both places read beside the credential (the cascade's left-out rule, seenByViewer).
// So:
//   - include_children into work over a child in OTHER: the parent moves, the child stays in
//     triage under it, and the answer names it in no entry of changed;
//   - an acceptance write over an open child in OTHER: 409 FOREIGN_CHILD_OPEN listing no child, and
//     nothing written.
//
// A full member's token naming BRK moves the child and lists it, as a full member's list narrows
// the private projects alone. Control: run 50034036835 dropped the viewer from the cascade's
// left-out rule and let seenByViewer keep every item, on a base whose credential was not yet
// restricted, and both restricted subtests failed. Since listedCredential, a control has to break
// both the viewer's rule and the credential's Restricted for this test to fail.
func TestARestrictedMembersTokenIsHeldToItsProjectInACascadeAndAnOpenChildRefusal(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour})
	const other = privateTestProject
	token := func(person, session string) string {
		answer := liveNamedToken(rig.caller.jkt)
		answer.Person, answer.Session, answer.Projects = person, session, []string{brokerTestProject}
		name := person + "'s token naming " + brokerTestProject
		rig.broker.Says(name, answer)
		return name
	}
	type family struct{ parent, child, title string }
	newFamily := func(title string) family {
		parent := rig.issue(t, brokerTestProject, title+", the parent", nil)
		childTitle := title + ", the child in " + other
		return family{parent: parent, child: rig.issue(t, other, childTitle, map[string]any{"parent": parent}), title: childTitle}
	}
	pickedUp, pickedUpByFull := newFamily("Picked up by the restricted member"), newFamily("Picked up by the full member")
	accepted := newFamily("Accepted over an open child")
	seedMember(t, rig.database, rig.deps, accessRestricted, "restricted", brokerTestProject)
	seedMember(t, rig.database, rig.deps, accessRestricted, "restricted", other)
	seedMember(t, rig.database, rig.deps, accessFull, "full", "")
	restricted, full := token(accessRestricted, "ses_restricted_brk"), token(accessFull, "ses_full_brk")
	checker := ruleRig{database: rig.database}

	t.Run("include_children into work over a child in the other project", func(t *testing.T) {
		body := map[string]any{"status": "todo", "include_children": true}
		moved := rig.send(t, restricted, http.MethodPost, "/api/v1/issues/"+pickedUp.parent+"/status-change", body)
		requireTaken(t, "the restricted member's status change", moved, http.StatusOK)
		if slices.Contains(cascadeChanged(t, moved.Body.String()), pickedUp.child) {
			t.Errorf("the restricted member's status change names %s in changed: %s", pickedUp.child, moved.Body.String())
		}
		if strings.Contains(moved.Body.String(), pickedUp.title) {
			t.Errorf("the restricted member's status change holds the child's title: %s", moved.Body.String())
		}
		checker.requireIssue(t, pickedUp.parent, "todo", "")
		checker.requireIssue(t, pickedUp.child, model.IssueStatusTriage, pickedUp.parent)
		requireTaken(t, "the full member's status change",
			rig.send(t, full, http.MethodPost, "/api/v1/issues/"+pickedUpByFull.parent+"/status-change", body), http.StatusOK)
		checker.requireIssue(t, pickedUpByFull.child, "todo", pickedUpByFull.parent)
	})

	t.Run("an acceptance write over an open child in the other project", func(t *testing.T) {
		body := map[string]any{"status": "done", "refuse_open_foreign_children": true}
		for _, write := range []struct {
			name, token string
			want        []string
		}{
			{"the restricted member's token", restricted, []string{}},
			{"the full member's token", full, []string{accepted.child + " " + other + " " + model.IssueStatusTriage}},
		} {
			before := rig.written(t, accepted.parent, accepted.child)
			response := rig.send(t, write.token, http.MethodPatch, "/api/v1/issues/"+accepted.parent, body)
			if after := rig.written(t, accepted.parent, accepted.child); after != before {
				t.Errorf("%s's refused write changed %s to %s, want nothing written", write.name, before, after)
			}
			if response.Code != http.StatusConflict {
				t.Fatalf("%s: status=%d body=%s, want 409 FOREIGN_CHILD_OPEN", write.name, response.Code, response.Body.String())
			}
			refusal := decodeBody[foreignChildOpenAnswer](t, response)
			got := []string{}
			for _, issue := range refusal.Issues {
				got = append(got, issue.Key+" "+issue.Project+" "+issue.Status)
			}
			if refusal.Code != "FOREIGN_CHILD_OPEN" || !slices.Equal(got, write.want) {
				t.Errorf("%s's refusal lists %v, want FOREIGN_CHILD_OPEN listing %v: %s", write.name, got, write.want, response.Body.String())
			}
			if len(write.want) == 0 && (strings.Contains(response.Body.String(), accepted.child) || strings.Contains(response.Body.String(), accepted.title)) {
				t.Errorf("%s's refusal names the child %s: %s", write.name, accepted.child, response.Body.String())
			}
		}
	})
}

// No release before E6b makes a person a restricted member: the route refuses the kind restricted
// to the administrator at both versions, before it writes, so the person's kind, the machine-login
// revocations and the event log stay as they were. That holds for a person who owns a project too,
// whose 409 MEMBER_OWNS comes back with E6b. Making a person full stands. E6b lifts the refusal,
// and its test of an administrator making a person restricted comes with it.
func TestMakingARestrictedMemberIsNotYetAvailable(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	f.project(t, "OPEN")
	count := func(what, query string) int {
		t.Helper()
		var n int
		if err := f.database.Pool.QueryRow(context.Background(), query).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", what, err)
		}
		return n
	}
	events := func() int { return count("the events", `select count(*) from events`) }
	revocations := func() int {
		return count("the machine-login revocations", `select count(*) from machine_login_revocations`)
	}
	kindOf := func(email string) model.MemberKind {
		t.Helper()
		kind, err := access.MemberKind(context.Background(), f.database.Pool, email)
		if err != nil {
			t.Fatalf("read %s's member kind: %v", email, err)
		}
		return kind
	}
	eventsBefore, revocationsBefore := events(), revocations()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, email := range []string{accessFull, accessOwner} {
			wantAccess(t, version+" the administrator makes "+email+" restricted", f.send(t, http.MethodPut, version+"/members/"+email,
				map[string]any{"member_kind": "restricted"}, accessAdmin), http.StatusConflict, apicode.RestrictedMemberUnavailable)
			if kind := kindOf(email); kind != model.MemberFull {
				t.Errorf("%s after the refused %s write reads %q, want full", email, version, kind)
			}
		}
	}
	if after := events(); after != eventsBefore {
		t.Errorf("the refused writes moved the event log from %d events to %d", eventsBefore, after)
	}
	if after := revocations(); after != revocationsBefore {
		t.Errorf("the refused writes moved the machine-login revocations from %d to %d", revocationsBefore, after)
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		wantAccess(t, version+" the administrator makes the restricted member full", f.send(t, http.MethodPut, version+"/members/"+accessRestricted,
			map[string]any{"member_kind": "full"}, accessAdmin), http.StatusOK, apicode.Code{})
		if kind := kindOf(accessRestricted); kind != model.MemberFull {
			t.Errorf("%s after the %s write making them full reads %q, want full", accessRestricted, version, kind)
		}
	}
}

func TestMeAnswersWhetherTheCallerCanManageMembers(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	wantAdmin := func(caller string, response *httptest.ResponseRecorder, admin bool) {
		t.Helper()
		wantAccess(t, caller, response, http.StatusOK, apicode.Code{})
		answer := decodeBody[struct {
			Admin *bool `json:"admin"`
		}](t, response)
		if answer.Admin == nil || *answer.Admin != admin {
			t.Errorf("/me for %s: %s, want admin=%t", caller, response.Body.String(), admin)
		}
	}
	for _, tc := range []struct {
		login string
		admin bool
	}{
		{accessAdmin, true},
		{accessFull, false},
		{accessRestricted, false},
	} {
		wantAdmin(tc.login, f.send(t, http.MethodGet, "/api/v2/me", nil, tc.login), tc.admin)
	}
	minted := f.send(t, http.MethodPost, "/api/v2/me/agent-tokens",
		map[string]any{"name": "administrator's token", "scopes": []string{model.ScopePerson}}, accessAdmin)
	wantAccess(t, "mint the administrator's token", minted, http.StatusCreated, apicode.Code{})
	token := decodeBody[struct {
		Token string `json:"token"`
	}](t, minted).Token
	wantAdmin("administrator's token", agentRequest(t, f.handler, http.MethodGet, "/api/v2/me", nil, token), false)
	wantAccess(t, "administrator's token cannot list members",
		agentRequest(t, f.handler, http.MethodGet, "/api/v2/members", nil, token), http.StatusForbidden, apicode.AdminRequired)
}

// An administrator lists a restricted member, made restricted at the store as E6b's route will
// (makeRestricted), and makes them full again; nobody else may mark or list the members.
func TestAnAdminListsARestrictedMemberAndMakesThemFull(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	issue := f.project(t, "OPEN")
	mark := func(login, email, kind string) *httptest.ResponseRecorder {
		return f.send(t, http.MethodPut, "/api/v2/members/"+email, map[string]any{"member_kind": kind}, login)
	}
	readIssue := func() int { return f.send(t, http.MethodGet, "/api/v2/issues/"+issue, nil, accessFull).Code }
	wantAccess(t, "a full member marks another", mark(accessOwner, accessFull, "restricted"), http.StatusForbidden, apicode.AdminRequired)
	f.makeRestricted(t, accessFull)
	kindOf := func(target string) string {
		return decodeBody[struct {
			MemberKind string `json:"member_kind"`
		}](t, f.send(t, http.MethodGet, target, nil, accessFull)).MemberKind
	}
	for _, target := range []string{"/api/v1/whoami", "/api/v2/me"} {
		if kind := kindOf(target); kind != "restricted" {
			t.Errorf("%s answers member_kind %q for the person made restricted, want restricted", target, kind)
		}
	}
	if code := readIssue(); code != http.StatusNotFound {
		t.Errorf("the restricted member's read of a public project that does not list them: %d, want 404", code)
	}
	var owed bool
	if err := f.database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from machine_login_revocations where email = $1 and done_at is null)`, accessFull).Scan(&owed); err != nil || !owed {
		t.Errorf("a revocation of the restricted member's machine logins is owed=%t (%v), want owed: they lost OPEN", owed, err)
	}
	listed := f.send(t, http.MethodGet, "/api/v2/members", nil, accessAdmin)
	wantAccess(t, "the administrator lists the members", listed, http.StatusOK, apicode.Code{})
	if members := decodeBody[page[model.Member]](t, listed); !slices.Contains(members.Items, model.Member{Email: accessFull, MemberKind: "restricted"}) {
		t.Errorf("the members list %+v, want %s restricted among them", members.Items, accessFull)
	}
	wantAccess(t, "a full member lists the members", f.send(t, http.MethodGet, "/api/v2/members", nil, accessOwner),
		http.StatusForbidden, apicode.AdminRequired)

	wantAccess(t, "the administrator makes them full again", mark(accessAdmin, accessFull, "full"), http.StatusOK, apicode.Code{})
	if code := readIssue(); code != http.StatusOK {
		t.Errorf("the full member's read of the public project again: %d, want 200", code)
	}
	if kind := kindOf("/api/v1/whoami"); kind != "full" {
		t.Errorf("whoami answers member_kind %q for the person made full again, want full", kind)
	}
	wantAccess(t, "a person nobody signed in as", mark(accessAdmin, "nobody@example.com", "full"), http.StatusNotFound, apicode.MemberNotFound)
}

// A restricted member's token lists the projects it reads, each one they see, and reads one of them
// once it turns private; a full member's token that does not list it does not.
func TestALimitedMembersTokenListsItsProjects(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	issue := f.project(t, "SEEN")
	f.project(t, "OTHER")
	wantAccess(t, "the owner lists the restricted member on SEEN", f.send(t, http.MethodPut,
		"/api/v2/projects/SEEN/access/persons/"+accessRestricted, nil, accessOwner), http.StatusOK, apicode.Code{})

	mint := func(login string, projects []string, scopes ...string) *httptest.ResponseRecorder {
		body := map[string]any{"name": fmt.Sprintf("a token of %d projects", len(projects)), "scopes": scopes}
		if projects != nil {
			body["projects"] = projects
		}
		return f.send(t, http.MethodPost, "/api/v2/me/agent-tokens", body, login)
	}
	wantAccess(t, "a restricted member's token listing nothing", mint(accessRestricted, nil, model.ScopePerson),
		http.StatusBadRequest, apicode.ProjectsRequired)

	wantAccess(t, "a restricted member's token listing a project they do not see", mint(accessRestricted, []string{"OTHER"}, model.ScopePerson),
		http.StatusBadRequest, apicode.TokenProjectsInput)

	wantAccess(t, "a read-only token listing a project", mint(accessRestricted, []string{"SEEN"}, model.ScopeRead),
		http.StatusBadRequest, apicode.TokenProjectsInput)

	many := make([]string, 17)
	for i := range many {
		many[i] = fmt.Sprintf("P%d", i)
		if created := f.send(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": many[i], "name": many[i]}, accessFull); created.Code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", many[i], created.Code, created.Body.String())
		}
	}
	wantAccess(t, "a token listing 16 projects", mint(accessFull, many[:16], model.ScopePerson), http.StatusCreated, apicode.Code{})
	wantAccess(t, "a token listing 17 projects", mint(accessFull, many, model.ScopePerson), http.StatusBadRequest, apicode.TokenProjectsInput)
	minted := mint(accessRestricted, []string{"SEEN", "SEEN"}, model.ScopePerson)
	wantAccess(t, "a restricted member's token listing SEEN", minted, http.StatusCreated, apicode.Code{})
	token := decodeBody[struct {
		Token    string   `json:"token"`
		Projects []string `json:"projects"`
	}](t, minted)
	if !slices.Equal(token.Projects, []string{"SEEN"}) {
		t.Errorf("the token lists %v, want [SEEN] once", token.Projects)
	}
	unlisted := decodeBody[struct {
		Token string `json:"token"`
	}](t, mint(accessFull, nil, model.ScopePerson)).Token
	f.makePrivate(t, "SEEN")
	if read := agentRequest(t, f.handler, http.MethodGet, "/api/v2/issues/"+issue, nil, token.Token); read.Code != http.StatusOK {
		t.Errorf("the restricted member's token reads SEEN's issue once SEEN is private: %d %.300s, want 200", read.Code, read.Body.String())
	}
	if read := agentRequest(t, f.handler, http.MethodGet, "/api/v2/issues/"+issue, nil, unlisted); read.Code != http.StatusNotFound {
		t.Errorf("a full member's token that lists no project reads SEEN's issue once SEEN is private: %d, want 404", read.Code)
	}
	wantAccess(t, "a full member's token listing private SEEN they are not listed on", mint(accessFull, []string{"SEEN"}, model.ScopePerson),
		http.StatusBadRequest, apicode.TokenProjectsInput)

	tokens := decodeBody[page[model.AgentToken]](t, f.send(t, http.MethodGet, "/api/v2/me/agent-tokens", nil, accessRestricted))
	if len(tokens.Items) != 1 || !slices.Equal(tokens.Items[0].Projects, []string{"SEEN"}) {
		t.Errorf("the restricted member's tokens list %+v, want one listing SEEN", tokens.Items)
	}
}

func TestTheAccessAnswersAdmitOnlyTheAccessAccounts(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	f := newAccessFixture(t, testServerOptions{oidc: issuer.verifier(t), accessAccounts: []ServiceSubject{{Subject: serviceTokenSubject}}})
	f.project(t, "PRIV")
	wantAccess(t, "the owner lists the restricted member on PRIV", f.send(t, http.MethodPut,
		"/api/v2/projects/PRIV/access/persons/"+accessRestricted, nil, accessOwner), http.StatusOK, apicode.Code{})

	f.makePrivate(t, "PRIV")
	f.project(t, "OPEN")
	account := issuer.mint(t, serviceTokenAudience)
	owners := f.send(t, http.MethodPost, "/api/v2/me/agent-tokens",
		map[string]any{"name": "the owner's", "scopes": []string{model.ScopePerson}, "projects": []string{"PRIV"}}, accessOwner)
	wantAccess(t, "the owner mints a token listing PRIV", owners, http.StatusCreated, apicode.Code{})
	fulls := f.send(t, http.MethodPost, "/api/v2/me/agent-tokens",
		map[string]any{"name": "the full member's", "scopes": []string{model.ScopePerson}}, accessFull)
	wantAccess(t, "a full member PRIV does not list mints a token", fulls, http.StatusCreated, apicode.Code{})
	type refusal struct {
		status int
		code   apicode.Code
	}
	tokenOf := func(response *httptest.ResponseRecorder) string {
		return decodeBody[struct {
			Token string `json:"token"`
		}](t, response).Token
	}
	refused := map[string]struct {
		token              string
		membership, person refusal
	}{
		"another workload's token": {issuer.Mint(t, issuer.signing, issuer.Claims("system:serviceaccount:legion:another-workload", serviceTokenAudience)),
			refusal{http.StatusUnauthorized, apicode.Unauthorized}, refusal{http.StatusUnauthorized, apicode.Unauthorized}},
		"the owner's personal token": {tokenOf(owners),
			refusal{http.StatusForbidden, apicode.AccessAccountRequired}, refusal{http.StatusForbidden, apicode.AccessAccountRequired}},
		"a full member's personal token, which does not see PRIV": {tokenOf(fulls),
			refusal{http.StatusForbidden, apicode.AccessAccountRequired}, refusal{http.StatusForbidden, apicode.AccessAccountRequired}},
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		answer := func(person string) model.AccessAnswer {
			response := agentRequest(t, f.handler, http.MethodGet, version+"/projects/PRIV/membership?person="+person, nil, account)
			wantAccess(t, version+" PRIV's answer for "+person, response, http.StatusOK, apicode.Code{})
			return decodeBody[model.AccessAnswer](t, response)
		}
		if got := answer(accessRestricted); !got.Visible || got.MemberKind != "restricted" || got.Visibility != model.ProjectPrivate || got.Owner != accessOwner {
			t.Errorf("%s: PRIV's answer for its listed restricted member = %+v, want visible, restricted, private, owned by %s", version, got, accessOwner)
		}
		if got := answer(accessFull); got.Visible {
			t.Errorf("%s: PRIV's answer for a full member it does not list = %+v, want not visible", version, got)
		}
		if got := answer(""); got.Visible {
			t.Errorf("%s: PRIV's answer for no person = %+v, want not visible, since PRIV is private", version, got)
		}
		person := agentRequest(t, f.handler, http.MethodGet, version+"/access/person?person="+accessRestricted, nil, account)
		wantAccess(t, version+" the restricted member's answer", person, http.StatusOK, apicode.Code{})
		if got := decodeBody[model.PersonAnswer](t, person); got.MemberKind != "restricted" || got.Held == nil || *got.Held {
			t.Errorf("%s: the restricted member's answer = %+v, want restricted and held false", version, got)
		}
		wantAccess(t, version+" a person answer naming nobody", agentRequest(t, f.handler, http.MethodGet, version+"/access/person", nil, account),
			http.StatusBadRequest, apicode.InvalidQuery)

		wantAccess(t, version+" a key no project holds", agentRequest(t, f.handler, http.MethodGet, version+"/projects/NOPE/membership", nil, account),
			http.StatusNotFound, apicode.ProjectNotFound)

		for name, caller := range refused {
			for _, key := range []string{"PRIV", "OPEN", "NOPE"} {
				membership := agentRequest(t, f.handler, http.MethodGet, version+"/projects/"+key+"/membership?person="+accessRestricted, nil, caller.token)
				wantAccess(t, version+" "+key+"'s membership by "+name, membership, caller.membership.status, caller.membership.code)
			}
			wantAccess(t, version+" the person answer by "+name, agentRequest(t, f.handler, http.MethodGet,
				version+"/access/person?person="+accessRestricted, nil, caller.token), caller.person.status, caller.person.code)
		}
	}
	unlisted := newAccessFixture(t, testServerOptions{oidc: issuer.verifier(t)})
	unlisted.project(t, "OPEN")
	for _, version := range []string{"/api/v1", "/api/v2"} {
		wantAccess(t, version+" the person answer on a server that lists no access account", agentRequest(t, unlisted.handler,
			http.MethodGet, version+"/access/person?person="+accessRestricted, nil, account), http.StatusForbidden, apicode.AccessAccountRequired)
		wantAccess(t, version+" OPEN's membership on a server that lists no access account", agentRequest(t, unlisted.handler,
			http.MethodGet, version+"/projects/OPEN/membership?person="+accessRestricted, nil, account), http.StatusForbidden, apicode.AccessAccountRequired)
	}
}

func TestACallerTheProjectAnswersDoNotServeGetsOneAnswerForEveryKey(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	keys := []string{"PRIV", "OPEN", "NOPE"}
	newFixture := func(t *testing.T, options testServerOptions) (accessFixture, string) {
		t.Helper()
		options.oidc = issuer.verifier(t)
		f := newAccessFixture(t, options)
		f.project(t, "PRIV")
		f.makePrivate(t, "PRIV")
		f.project(t, "OPEN")
		minted := f.send(t, http.MethodPost, "/api/v2/me/agent-tokens",
			map[string]any{"name": "the full member's", "scopes": []string{model.ScopePerson}}, accessFull)
		wantAccess(t, "a full member PRIV does not list mints a token", minted, http.StatusCreated, apicode.Code{})
		return f, decodeBody[struct {
			Token string `json:"token"`
		}](t, minted).Token
	}
	type answersRoute struct {
		method, path string
		body         any
		code         apicode.Code
	}
	membership := answersRoute{method: http.MethodGet, path: "/membership?person=" + accessFull, code: apicode.AccessAccountRequired}
	privacy := []answersRoute{
		{method: http.MethodGet, path: "/privacy-state", code: apicode.PrivacyStoreRequired},
		{method: http.MethodPut, path: "/privacy-state/acks/archive", body: map[string]any{"revision": 1, "held": "none"}, code: apicode.PrivacyStoreRequired},
	}
	wantOneAnswer := func(t *testing.T, f accessFixture, caller, token string, route answersRoute, status int, code apicode.Code) {
		t.Helper()
		for _, version := range []string{"/api/v1", "/api/v2"} {
			var first string
			for _, key := range keys {
				answer := agentRequest(t, f.handler, route.method, version+"/projects/"+key+route.path, route.body, token)
				what := caller + ": " + route.method + " " + version + "/projects/" + key + route.path
				wantAccess(t, what, answer, status, code)
				if first == "" {
					first = answer.Body.String()
				} else if answer.Body.String() != first {
					t.Errorf("%s answers %s, and at %s %s; want one answer", what, answer.Body.String(), keys[0], first)
				}
			}
		}
	}

	t.Run("no service account is listed", func(t *testing.T) {
		t.Parallel()
		f, personal := newFixture(t, testServerOptions{})
		service := issuer.mint(t, serviceTokenAudience)
		wantOneAnswer(t, f, "a service account", service, membership, http.StatusForbidden, membership.code)
		for _, route := range append([]answersRoute{membership}, privacy...) {
			wantOneAnswer(t, f, "a personal token whose owner does not see PRIV", personal, route, http.StatusForbidden, route.code)
		}
	})
	t.Run("both lists are set", func(t *testing.T) {
		t.Parallel()
		f, personal := newFixture(t, testServerOptions{accessAccounts: []ServiceSubject{{Subject: serviceTokenSubject}}, privacyStores: privacyTestStores()})
		unlisted := privacyTestToken(t, issuer, "system:serviceaccount:stores:unlisted")
		for _, route := range append([]answersRoute{membership}, privacy...) {
			wantOneAnswer(t, f, "an unlisted service account", unlisted, route, http.StatusUnauthorized, apicode.Unauthorized)
			wantOneAnswer(t, f, "a personal token whose owner does not see PRIV", personal, route, http.StatusForbidden, route.code)
		}
		account, store := issuer.mint(t, serviceTokenAudience), privacyTestToken(t, issuer, privacyTestStoreSubject)
		acknowledgement := privacy[1]
		wrongStore := acknowledgement
		wrongStore.path = "/privacy-state/acks/another-store"
		wantOneAnswer(t, f, "a listed store acknowledging for another store", store, wrongStore, http.StatusForbidden, apicode.PrivacyStoreRequired)
		for _, key := range keys {
			request := httptest.NewRequest(http.MethodPut, "/api/v2/projects/"+key+wrongStore.path, strings.NewReader("{"))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer "+store)
			answer := httptest.NewRecorder()
			f.handler.ServeHTTP(answer, request)
			wantAccess(t, "a wrong store is refused before reading its body for "+key, answer, http.StatusForbidden, apicode.PrivacyStoreRequired)
		}
		for _, version := range []string{"/api/v1", "/api/v2"} {
			for _, served := range []struct{ token, path string }{{account, membership.path}, {store, privacy[0].path}} {
				for _, key := range keys {
					status, code := http.StatusOK, apicode.Code{}
					if key == "NOPE" {
						status, code = http.StatusNotFound, apicode.ProjectNotFound
					}
					wantAccess(t, "the listed account reads "+version+" "+key+served.path,
						agentRequest(t, f.handler, http.MethodGet, version+"/projects/"+key+served.path, nil, served.token), status, code)
				}
			}
			for _, key := range keys {
				status, code := http.StatusConflict, apicode.PrivacyRevisionStale
				if key == "NOPE" {
					status, code = http.StatusNotFound, apicode.ProjectNotFound
				}
				wantAccess(t, "the listed store acknowledges "+version+" "+key,
					agentRequest(t, f.handler, acknowledgement.method, version+"/projects/"+key+acknowledgement.path, acknowledgement.body, store), status, code)
			}
		}
	})
}
