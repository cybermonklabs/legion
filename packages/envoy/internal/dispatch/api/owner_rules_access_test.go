package api

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func holdAccessOwnerTables(t *testing.T, database *store.Store) {
	t.Helper()
	holdToProjects(t, database, map[string]string{
		"projects":             "key",
		"project_access":       "project_key",
		"access_groups":        "null::text",
		"access_group_members": "null::text",
		"people":               "null::text",
	})
}

func TestOwnerProjectAccessWorksForAnAdminOutsideTheProject(t *testing.T) {
	t.Parallel()
	for _, visibility := range []string{model.ProjectPublic, model.ProjectPrivate} {
		t.Run(visibility, func(t *testing.T) {
			handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{admins: []string{accessAdmin}})
			for _, person := range []string{accessOwner, accessAdmin, accessFull} {
				seedMember(t, database, deps, person, "full", "")
			}
			seedMember(t, database, deps, accessRestricted, "restricted", "")
			seedExec(t, database, "the project", `
				insert into projects (key, name, default_assignee, visibility) values ('VAULT', 'Vault', $1, $2)
			`, accessOwner, visibility)
			seedExec(t, database, "the project's access", `
				insert into project_access (project_key, principal_kind, principal, added_by)
				values ('VAULT', 'person', $1, '{"kind":"user","id":"alice"}')
			`, accessRestricted)
			seedExec(t, database, "the project's rank setting", `insert into project_rank_orders (project_key) values ('VAULT')`)
			holdAccessOwnerTables(t, database)
			holdToProjects(t, database, map[string]string{
				"events":                 "project_key",
				"project_rank_orders":    "project_key",
				"project_access_changes": "(select project_key from events where id = project_access_changes.event_id)",
			})
			for index, version := range []string{"/api/v1", "/api/v2"} {
				path := version + "/projects/VAULT/access"
				read := dispatchRequest(t, handler, http.MethodGet, path, nil, accessAdmin)
				requireTaken(t, "the administrator reads the access record", read, http.StatusOK)
				if got := decodeBody[model.ProjectAccess](t, read); got.Project != "VAULT" || got.Owner != accessOwner ||
					got.Visibility != visibility || !slices.Equal(got.People, []string{accessRestricted}) {
					t.Fatalf("the administrator reads %+v, want VAULT's complete access record", got)
				}
				listed := dispatchRequest(t, handler, http.MethodPut, path+"/persons/"+accessFull, nil, accessAdmin)
				requireTaken(t, "the administrator lists a person", listed, http.StatusOK)
				if got := decodeBody[model.ProjectAccess](t, listed); !slices.Equal(got.People, []string{accessFull, accessRestricted}) {
					t.Fatalf("the administrator's list write answers %+v, want both people", got)
				}
				requireTaken(t, "the administrator removes the person", dispatchRequest(t, handler, http.MethodDelete,
					path+"/persons/"+accessFull, nil, accessAdmin), http.StatusOK)
				requireTaken(t, "the administrator transfers the project", dispatchRequest(t, handler, http.MethodPut,
					path, map[string]any{"owner": accessAdmin}, accessAdmin), http.StatusOK)
				requireTaken(t, "the administrator returns the project", dispatchRequest(t, handler, http.MethodPut,
					path, map[string]any{"owner": accessOwner}, accessAdmin), http.StatusOK)
				var owner string
				var listedPeople, changes, records int
				if err := database.Pool.QueryRow(context.Background(), `
					select owner,
						(select count(*) from project_access where project_key = 'VAULT'),
						(select count(*) from events where project_key = 'VAULT' and type = 'project.access_changed'),
						(select count(*) from project_access_changes)
					from projects where key = 'VAULT'
				`).Scan(&owner, &listedPeople, &changes, &records); err != nil || owner != accessOwner || listedPeople != 1 ||
					changes != 4*(index+1) || records != changes {
					t.Fatalf("stored access: owner %q, %d listed, %d events, %d records (%v)", owner, listedPeople, changes, records, err)
				}
				bad := dispatchRequest(t, handler, http.MethodPut, path, map[string]any{"owner": accessRestricted}, accessAdmin)
				wantAccess(t, "a restricted owner remains refused", bad, http.StatusBadRequest, apicode.OwnerNotAllowed)
				outside := dispatchRequest(t, handler, http.MethodPut, path+"/persons/other@example.com", nil, accessFull)
				want := http.StatusForbidden
				if visibility == model.ProjectPrivate {
					want = http.StatusNotFound
				}
				requireTaken(t, "an ordinary member still cannot change access", outside, want)
			}
		})
	}
}

func TestOwnerCreatesTheProjectBeforeItsViewerCanSeeIt(t *testing.T) {
	t.Parallel()
	for _, visibility := range []string{model.ProjectPublic, model.ProjectPrivate} {
		t.Run(visibility, func(t *testing.T) {
			handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
			seedMember(t, database, deps, accessOwner, "full", "")
			seedMember(t, database, deps, accessFull, "full", "")
			seedExec(t, database, "another owner's project", `
				insert into projects (key, name, default_assignee, visibility) values ('HIDDEN', 'Hidden', $1, $2)
			`, accessOwner, visibility)
			holdAccessOwnerTables(t, database)
			holdToProjects(t, database, map[string]string{"project_rank_orders": "project_key", "events": "project_key"})
			for index, version := range []string{"/api/v1", "/api/v2"} {
				key := []string{"NEWONE", "NEWTWO"}[index]
				created := dispatchRequest(t, handler, http.MethodPost, version+"/projects",
					map[string]any{"key": key, "name": key}, accessFull)
				requireTaken(t, "create a project absent from the request's viewer", created, http.StatusCreated)
				var owner, payloadKey string
				var seq, settings, events int
				if err := database.Pool.QueryRow(context.Background(), `
					select p.owner, p.last_seq,
						(select count(*) from project_rank_orders where project_key = p.key),
						(select count(*) from events where project_key = p.key and type = 'project.created'),
						(select payload->>'key' from events where project_key = p.key and type = 'project.created')
					from projects p where p.key = $1
				`, key).Scan(&owner, &seq, &settings, &events, &payloadKey); err != nil || owner != accessFull ||
					seq != 1 || settings != 1 || events != 1 || payloadKey != key {
					t.Fatalf("created project %s: owner %q, seq %d, %d settings, %d events, payload %q (%v)",
						key, owner, seq, settings, events, payloadKey, err)
				}
				duplicate := dispatchRequest(t, handler, http.MethodPost, version+"/projects",
					map[string]any{"key": "HIDDEN", "name": "Duplicate", "default_assignee": "nobody@example.com"}, accessFull)
				wantAccess(t, "a held key is refused before the assignee", duplicate, http.StatusConflict, apicode.ProjectExists)
				bad := dispatchRequest(t, handler, http.MethodPost, version+"/projects",
					map[string]any{"key": "bad-key", "name": "Invalid"}, accessFull)
				wantAccess(t, "an invalid project is refused", bad, http.StatusBadRequest, apicode.InvalidProject)
			}
		})
	}
}

func TestOwnerSearchRecordRuleStillCountsHiddenProjects(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
	seedMember(t, database, deps, accessOwner, "full", "")
	seedMember(t, database, deps, accessFull, "full", "")
	seedExec(t, database, "the searched projects", `
		insert into projects (key, name, default_assignee) values ('SEEN', 'Seen', $1), ('HIDDEN', 'Hidden', $1)
	`, accessOwner)
	seen := asOfIssue(t, handler, map[string]any{"project": "SEEN", "title": "Seen"})
	now := time.Now().UTC().Truncate(time.Microsecond)
	ids := seedSearchRecords(t, database,
		seededSearchRecord{at: now.Add(-time.Minute), callerID: accessOwner, filters: `{"projects":["SEEN"],"project_count":1}`},
		seededSearchRecord{at: now, callerID: accessOwner, filters: `{"projects":["HIDDEN"],"project_count":1}`},
		seededSearchRecord{at: now.Add(time.Minute), callerID: accessOwner, filters: `{"projects":["SEEN"],"project_count":2}`},
	)
	seedExec(t, database, "an opened hit of the visible record", `
		insert into search_opened_hits (search_id, rank, kind, item_id) values ($1::uuid, 1, 'issue', $2)
	`, ids[0], seen.Key)
	holdAccessOwnerTables(t, database)
	window := url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		path := version + "/search-records?" + window.Encode()
		public := readSearchRecords(t, handler, path, accessFull)
		if !slices.Equal(searchRecordIDs(public), ids) || public.Total == nil || *public.Total != 3 {
			t.Fatalf("with every project public: records %v, total %s; want all three", searchRecordIDs(public), searchRecordsTotal(public))
		}
		seedExec(t, database, "hide the other project", `update projects set visibility = 'private' where key = 'HIDDEN'`)
		hidden := readSearchRecords(t, handler, path, accessFull)
		if !slices.Equal(searchRecordIDs(hidden), ids[:1]) || hidden.Total == nil || *hidden.Total != 1 || len(hidden.Items[0].OpenedHits) != 1 {
			t.Fatalf("with a hidden project: records %v, total %s; want only %s with its opened hit", searchRecordIDs(hidden), searchRecordsTotal(hidden), ids[0])
		}
		position := now.Format(time.RFC3339Nano) + "," + ids[1]
		after := dispatchRequest(t, handler, http.MethodGet, path+"&"+url.Values{"after": {position}}.Encode(), nil, accessFull)
		code := apicode.PositionInvalid
		if version == "/api/v1" {
			code = apicode.InvalidQuery
		}
		wantAccess(t, "an after above the newest visible record", after, http.StatusBadRequest, code)
		seedExec(t, database, "make the other project public again", `update projects set visibility = 'public' where key = 'HIDDEN'`)
	}
}

func TestOwnerMembershipAnswerReadsTheProjectForTheAccessAccount(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{
		oidc: issuer.verifier(t), accessAccounts: []ServiceSubject{{Subject: serviceTokenSubject}},
	})
	seedMember(t, database, deps, accessOwner, "full", "")
	seedMember(t, database, deps, accessRestricted, "restricted", "")
	seedExec(t, database, "a private project's channels", `
		insert into projects (key, name, default_assignee, visibility, slack_channels)
		values ('VAULT', 'Vault', $1, 'private', '{C0123456789}')
	`, accessOwner)
	seedExec(t, database, "the project's member", `
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ('VAULT', 'person', $1, '{"kind":"user","id":"alice"}')
	`, accessRestricted)
	account := issuer.mint(t, serviceTokenAudience)
	before := make([]model.AccessAnswer, 2)
	for index, version := range []string{"/api/v1", "/api/v2"} {
		response := agentRequest(t, handler, http.MethodGet, version+"/projects/VAULT/membership?person="+accessRestricted, nil, account)
		requireTaken(t, "read the membership without policies", response, http.StatusOK)
		before[index] = decodeBody[model.AccessAnswer](t, response)
	}
	holdAccessOwnerTables(t, database)
	for index, version := range []string{"/api/v1", "/api/v2"} {
		response := agentRequest(t, handler, http.MethodGet, version+"/projects/VAULT/membership?person="+accessRestricted, nil, account)
		requireTaken(t, "the access account reads the hidden project's membership", response, http.StatusOK)
		answer := decodeBody[model.AccessAnswer](t, response)
		if !reflect.DeepEqual(answer, before[index]) || !answer.Visible || answer.Project != "VAULT" || answer.Owner != accessOwner ||
			answer.MemberKind != "restricted" || !slices.Equal(answer.SlackChannels, []string{"C0123456789"}) {
			t.Errorf("the policy changed the membership answer from %+v to %+v", before[index], answer)
		}
		missing := agentRequest(t, handler, http.MethodGet, version+"/projects/NONE/membership", nil, account)
		wantAccess(t, "a missing project remains missing", missing, http.StatusNotFound, apicode.ProjectNotFound)
	}
}
