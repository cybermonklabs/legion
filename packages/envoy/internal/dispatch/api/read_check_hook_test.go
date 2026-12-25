package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

const readCheckHook = "/api/v1/_test/read-check/{kind}/{id}"

func readCheckPaths(kind, id string) []string {
	v1 := strings.NewReplacer("{kind}", kind, "{id}", id).Replace(readCheckHook)
	return []string{v1, testHookV2Pattern(v1)}
}

type readCheckCaller struct {
	name    string
	request func(t *testing.T, path string) *http.Request
}

func TestTheReadCheckHookAnswersWhetherTheWriteRoutesReadCheckAdmitsTheCaller(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{testHooks: true}, serveDelegationForTest)
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	readable := map[string]bool{brokerTestProject: true, privateTestProject: false}
	rows := map[string]map[string]string{}
	for project := range readable {
		issue := rig.issue(t, project, "Rows the read check hook reads in "+project, map[string]any{"spec": "# Spec\n\nA passage.\n"})
		uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
		thread := "/api/v1/issues/" + issue
		rows[project] = map[string]string{
			"message": seededID(t, rig.brokerTokenRig, "message", thread+"/messages", map[string]any{"body": "A message of " + project + "."}),
			"comment": seededID(t, rig.brokerTokenRig, "comment", thread+"/comments", map[string]any{"body": "A comment of " + project + "."}),
			"ask": seededID(t, rig.brokerTokenRig, "question", thread+"/asks", map[string]any{
				"question": "Is it kept in " + project + "?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
			}),
			"result": recordResultAsSession(t, rig.handler, issue, brokerTestSession, resultBody("k1", "pass", headCommit, nil)).ID,
		}
	}
	rig.makePrivate(t)

	personal := mintPersonalToken(t, rig.handler, unlistedPerson, "the unlisted person's token", nil).Token
	scoped := rig.namingTokenOf(unlistedPerson)
	const approveToken, delegatedToken = "the unlisted person's approve-only token", "the unlisted person's delegated token of the private project"
	approve := approveOnlyAnswer(rig.caller.jkt)
	approve.Person = unlistedPerson
	rig.broker.Says(approveToken, approve)
	delegated := personScopedTokenAnswer(rig.caller.jkt)
	delegated.Person, delegated.Subject, delegated.Scope = unlistedPerson, brokerTestSession, ""
	delegated.ProjectScope, delegated.Projects = ciphertoken.ProjectScopeDelegated, []string{privateTestProject}
	delegated.Act = &oauthwire.Actor{Subject: ciphertoken.LegionDaemonSessionPrefix + privateTestProject}
	rig.broker.Says(delegatedToken, delegated)
	presenting := func(token string) func(*testing.T, string) *http.Request {
		return func(t *testing.T, path string) *http.Request {
			return rig.caller.presenting(t, http.MethodGet, path, token, nil)
		}
	}
	callers := []readCheckCaller{
		{"the unlisted person at a browser", func(t *testing.T, path string) *http.Request {
			return withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), unlistedPerson)
		}},
		{"the unlisted person's personal token", func(t *testing.T, path string) *http.Request {
			return brokerRequest(t, http.MethodGet, path, nil, "Bearer "+personal, "")
		}},
		{"the unlisted person's broker token naming the private project", presenting(scoped)},
		{approveToken, presenting(approveToken)},
		{delegatedToken, presenting(delegatedToken)},
	}

	admitted := func(t *testing.T, caller readCheckCaller, path string) bool {
		t.Helper()
		response := rig.serve(caller.request(t, path))
		var answer map[string]json.RawMessage
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &answer) != nil {
			t.Fatalf("%s: GET %s answered %d %s, want 200 with the read check's answer", caller.name, path, response.Code, response.Body.String())
		}
		if members := slices.Sorted(maps.Keys(answer)); !slices.Equal(members, []string{"admitted"}) {
			t.Fatalf("%s: GET %s answered the members %v, want admitted alone", caller.name, path, members)
		}
		var held bool
		if err := json.Unmarshal(answer["admitted"], &held); err != nil {
			t.Fatalf("%s: GET %s answered admitted %s, want true or false", caller.name, path, answer["admitted"])
		}
		return held
	}
	for _, caller := range callers {
		t.Run(caller.name, func(t *testing.T) {
			for project, ids := range rows {
				for kind, id := range ids {
					for _, path := range readCheckPaths(kind, id) {
						if got := admitted(t, caller, path); got != readable[project] {
							t.Errorf("GET %s, the %s of %s: admitted %t, want %t", path, kind, project, got, readable[project])
						}
					}
				}
			}
			for _, path := range readCheckPaths("message", uuid.NewString()) {
				if admitted(t, caller, path) {
					t.Errorf("GET %s, an id no message holds: admitted, want not", path)
				}
			}
			for _, path := range readCheckPaths("issue", rows[brokerTestProject]["message"]) {
				response := rig.serve(caller.request(t, path))
				if refusal := gateRefusalOf(response); response.Code != http.StatusNotFound || refusal.Code != "NOT_FOUND" {
					t.Errorf("GET %s, a kind no write route's read check reads: %d %s, want 404 NOT_FOUND", path, response.Code, response.Body.String())
				}
			}
		})
	}
}

func TestTheReadCheckHookIsMountedOnlyUnderTestHooksAndNamedInNoRefusal(t *testing.T) {
	t.Parallel()
	paths := readCheckPaths("message", uuid.NewString())
	handler, _, _ := newTestServer(t, testServerOptions{})
	for _, path := range paths {
		if response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"); response.Code != http.StatusNotFound {
			t.Errorf("without the test hooks, GET %s answered %d %s, want 404", path, response.Code, response.Body.String())
		}
	}
	hooked := []string{http.MethodGet + " " + readCheckHook, http.MethodGet + " " + testHookV2Pattern(readCheckHook)}
	without, with := (&server{}).routes(), (&server{deps: Deps{TestHooksEnabled: true}}).routes()
	for _, name := range hooked {
		if slices.ContainsFunc(without, func(route apiRoute) bool { return route.Method+" "+route.Pattern == name }) {
			t.Errorf("the table without the test hooks mounts %s", name)
		}
		if !slices.ContainsFunc(with, func(route apiRoute) bool { return route.Method+" "+route.Pattern == name && route.ApproveOnly }) {
			t.Errorf("the table with the test hooks does not mount %s on the approve list", name)
		}
	}
	refusal := approveOnlyRefusalFor(without)
	if hooks := approveOnlyRefusalFor(with); hooks != refusal || strings.Contains(refusal, "/_test") {
		t.Errorf("the approve-only refusal with the test hooks is %q and without them %q, want one text naming no test hook", hooks, refusal)
	}
}
