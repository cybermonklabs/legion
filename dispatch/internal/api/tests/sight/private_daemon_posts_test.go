//go:build testhooks

package sight_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
)

// A private project's own daemon sees its project, so it posts on the project's issues whoever its person is.
// No other token gets there while its person doesn't see the project.
func TestAPrivateProjectsDaemonPostsOnItsIssuesForAPersonWhoDoesNotSeeThem(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	const (
		own     = "the private project's daemon"
		named   = "another token that names the private project"
		another = "the public project's daemon"
		results = "a CI run's results token for the private project"
	)
	daemon, other := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject), testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.BrokerTestProject)
	names, ci := apitest.LiveNamedToken(rig.Caller.Jkt), apitest.ResultsOnlyToken(rig.Caller.Jkt, apitest.PrivateTestProject)
	daemon.Person, other.Person, names.Person, ci.Person = apitest.UnlistedPerson, apitest.UnlistedPerson, apitest.UnlistedPerson, apitest.UnlistedPerson
	names.Projects = []string{apitest.PrivateTestProject}
	rig.Broker.Says(own, daemon)
	rig.Broker.Says(another, other)
	rig.Broker.Says(named, names)
	rig.Broker.Says(results, ci)

	issue := rig.Private.Issue
	remark := map[string]any{"body": "A word on the issue."}
	notice := map[string]any{"body": "A notice.\n\n<!-- legion-outbox:7 -->",
		"actor": model.Actor{Kind: "session", ID: core.LegionDaemonSessionPrefixForTest + apitest.PrivateTestProject}}
	for _, write := range []struct {
		name, path string
		body       map[string]any
	}{
		{"a comment on v1", "/api/v1/issues/" + issue + "/comments", remark},
		{"a comment on v2", "/api/v2/issues/" + issue + "/comments", remark},
		{"a notice", "/api/v2/issues/" + issue + "/notice-comments", notice},
		{"a file on v1", "/api/v1/issues/" + issue + "/artifacts", nil},
		{"a file on v2", "/api/v2/issues/" + issue + "/artifacts", nil},
	} {
		send := func(token, key string) *httptest.ResponseRecorder {
			t.Helper()
			var request *http.Request
			if write.body == nil {
				request = rig.Caller.PresentingUpload(t, write.path, token, key+".bin", "application/octet-stream", []byte(key))
			} else {
				request = rig.Caller.Presenting(t, http.MethodPost, write.path, token, write.body)
			}
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			return rig.Serve(request)
		}
		key := uuid.NewString()
		if first := send(own, key); first.Code != http.StatusCreated {
			t.Errorf("%s by %s: %d %s, want 201", write.name, own, first.Code, first.Body)
		} else if again := send(own, key); again.Code != http.StatusCreated || !apitest.Replayed(again) {
			t.Errorf("%s by %s, sent again: %d (replayed %t) %s, want 201 again", write.name, own, again.Code, apitest.Replayed(again), again.Body)
		}
		for _, token := range []string{named, another, results} {
			if refused := send(token, uuid.NewString()); refused.Code != http.StatusForbidden && refused.Code != http.StatusNotFound {
				t.Errorf("%s by %s: %d %s, want a refusal", write.name, token, refused.Code, refused.Body)
			}
		}
	}
}

// The two lists that a project's daemon reads show it its private project and the project's events whoever its person is.
// No other token of that person shows them, neither the secrets broker's nor the person's own.
func TestAPrivateProjectsDaemonReadsItsProjectAndItsEventsForAPersonWhoDoesNotSeeThem(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	const project, repository = apitest.PrivateTestProject, "example/the-private-repository"
	testserver.SetDefaultRepository(t, rig.Handler, project, repository)
	issue := rig.Issue(t, project, "An issue of the private project", nil)
	var ofIssue, ofProject int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `select max(id) filter (where issue_key = $1), max(id) filter (where type = 'project.updated' and project_key = $2) from events`,
		issue, project).Scan(&ofIssue, &ofProject); err != nil {
		t.Fatalf("read the newest event of the issue and of the project: %v", err)
	}
	minted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/me/agent-tokens",
		map[string]any{"name": "lists the project", "scopes": []string{model.ScopePerson}, "projects": []string{project}}, apitest.UnlistedPerson)
	apitest.RequireTaken(t, "the person mints a token that lists the project", minted, http.StatusCreated)
	personal := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
	rig.MakePrivate(t)

	named, creates := apitest.LiveNamedToken(rig.Caller.Jkt), testserver.LiveDaemonTokenOf(rig.Caller.Jkt, project)
	named.Projects, creates.Scope = []string{project}, cipheroauth.ScopeLegionStatus+" "+cipheroauth.ScopeIssueCreate
	for _, reader := range []struct {
		name, token string
		answer      ciphertoken.Introspection
		person      string
		sees        bool
	}{
		{"the project's daemon", "own", testserver.LiveDaemonTokenOf(rig.Caller.Jkt, project), apitest.UnlistedPerson, true},
		{"the project's daemon for a member", "own-member", testserver.LiveDaemonTokenOf(rig.Caller.Jkt, project), apitest.BrokerTestPerson, true},
		{"another project's daemon", "other", testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.BrokerTestProject), apitest.UnlistedPerson, false},
		{"a token of the daemon's session with a second scope", "creates", creates, apitest.UnlistedPerson, false},
		{"another token that names the project", "named", named, apitest.UnlistedPerson, false},
		{"the person's own token that lists the project", "", ciphertoken.Introspection{}, apitest.UnlistedPerson, false},
	} {
		read := func(path string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, rig.Handler, http.MethodGet, path, nil, personal)
		}
		if reader.token != "" {
			reader.answer.Person = reader.person
			rig.Broker.Says(reader.token, reader.answer)
			read = func(path string) *httptest.ResponseRecorder {
				return rig.Send(t, reader.token, http.MethodGet, path, nil)
			}
		}
		for _, path := range []string{"/api/v1/projects", "/api/v2/projects"} {
			answer := read(path)
			if told := strings.Contains(answer.Body.String(), repository); answer.Code != http.StatusOK || told != reader.sees {
				t.Errorf("%s reads %s: %d, told of %s %t, want %t: %.400s", reader.name, path, answer.Code, repository, told, reader.sees, answer.Body)
			}
		}
		for event, of := range map[int64]string{ofIssue: issue, ofProject: repository} {
			for _, path := range []string{"/api/v1/events/log", "/api/v2/events"} {
				path += fmt.Sprintf("?after=%d&limit=1", event-1)
				answer := read(path)
				apitest.RequireTaken(t, reader.name+" reads "+path, answer, http.StatusOK)
				listed := json.RawMessage(answer.Body.Bytes())
				if strings.HasPrefix(path, "/api/v2/") {
					listed = apitest.DecodeBody[struct {
						Items json.RawMessage `json:"items"`
					}](t, answer).Items
				}
				type told struct {
					ID      int64  `json:"id"`
					Project string `json:"project"`
				}
				events := apitest.DecodeAnswer[[]told](t, listed)
				named := slices.Equal(events, []told{{event, project}}) && strings.Contains(string(listed), of)
				if named != reader.sees || !reader.sees && (strings.Contains(string(listed), of) || slices.ContainsFunc(events, func(one told) bool { return one.ID == event || one.Project == project })) {
					t.Errorf("%s reads %s: that event alone, with %s: %t, want %t: %.400s", reader.name, path, of, named, reader.sees, answer.Body)
				}
			}
		}
	}
}
