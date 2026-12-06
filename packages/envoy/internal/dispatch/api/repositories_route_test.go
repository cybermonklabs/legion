package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/projectrepos"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/testport"
)

func repositoriesRoutePeer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	peer := &httptest.Server{Listener: listener, Config: &http.Server{Handler: handler}}
	peer.Start()
	t.Cleanup(peer.Close)
	return peer
}

func TestTheRepositoriesRouteAnswersWhatTheBrokerReads(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	const subject = "system:serviceaccount:example:broker"
	token := issuer.Mint(t, issuer.signing, issuer.Claims(subject, serviceTokenAudience))
	database, renames := renamedRepositoryStore(t, "RENAMED", "acme/old", "acme/new")
	handler, _, _ := newTestServer(t, testServerOptions{store: database, renames: renames, oidc: issuer.verifier(t), accessAccounts: []string{subject}})
	createSuggestionProject(t, handler, "PUBA")
	createSuggestionProject(t, handler, "EMPTY")
	createSuggestionProject(t, handler, "DEEP")
	setDefaultRepository(t, handler, "PUBA", "acme/default")
	// A default that no issue takes does not belong in a public answer.
	setDefaultRepository(t, handler, "EMPTY", "acme/unused")
	create := func(project, title string, fields map[string]any) string {
		t.Helper()
		body := map[string]any{"project": project, "title": title, "force": true}
		for key, value := range fields {
			body[key] = value
		}
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
		requireAccessTokenStatus(t, response, http.StatusCreated, "")
		return decodeBody[model.Issue](t, response).Key
	}
	parent := create("PUBA", "Parent owns a repository", map[string]any{"repo": "acme/owned"})
	create("PUBA", "Child inherits the parent repository", map[string]any{"parent": parent})
	create("PUBA", "Default repository applies", nil)
	create("PUBA", "Duplicate repository is listed only once", map[string]any{"repo": "acme/owned"})
	create("PUBA", "Byte order punctuation", map[string]any{"repo": "acme/a-c"})
	create("PUBA", "Byte order letters", map[string]any{"repo": "acme/ab"})
	create("RENAMED", "Renamed repository", map[string]any{"repo": "acme/old"})
	if _, err := database.Pool.Exec(t.Context(), `insert into issues(key,project_key,number,title,parent_key,created_by,rank)
		select 'DEEP-'||n,'DEEP',n,'Legacy chain '||n,case when n=1 then null else 'DEEP-'||(n-1) end,
		'{"kind":"user","id":"alice"}',lpad(n::text,8,'0') from generate_series(1,$1) n`, refs.IssueDepthCap+3); err != nil {
		t.Fatal(err)
	}
	peer := repositoriesRoutePeer(t, handler)
	client := projectrepos.NewOn(nil, peer.URL, ciphertoken.NewAccountToken("TEST_ACCOUNT_TOKEN_FILE", accountTokenFile(t, token)), peer.Client())
	for _, row := range []struct {
		name, project string
		want          []string
		status        int
	}{
		{"publicRule", "PUBA", []string{"acme/a-c", "acme/ab", "acme/default", "acme/owned"}, 200},
		{"canonicalRename", "RENAMED", []string{"acme/new"}, 200},
		{"projectWithNoIssue", "EMPTY", []string{}, 200},
		{"unresolvedDeepChain", "DEEP", nil, 500},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := client.Repositories(t.Context(), row.project)
			if row.status != 200 {
				if err == nil || got != nil {
					t.Fatalf("incomplete answer = %v,%v, want whole-answer failure", got, err)
				}
			} else if err != nil || !reflect.DeepEqual(got, row.want) {
				t.Fatalf("broker client repositories = %v,%v, want %v", got, err, row.want)
			}
			request, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, peer.URL+"/api/v1/access/projects/"+row.project+"/repositories", nil)
			request.Header.Set("Authorization", "Bearer "+token)
			response, err := peer.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			response.Body.Close()
			if err != nil || response.StatusCode != row.status {
				t.Fatalf("HTTP route = %d %s, %v; want %d", response.StatusCode, body, err, row.status)
			}
			if row.status == 200 {
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(body, &fields); err != nil {
					t.Fatal(err)
				}
				if len(fields) != 2 || fields["repository_ids"] != nil {
					t.Fatalf("public R7 answer changed shape: %s", body)
				}
			}
		})
	}
}

func TestOnlyAccessAccountsReadTheRepositoriesRoute(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	const subject = "system:serviceaccount:example:broker"
	const confirmer = "system:serviceaccount:example:confirmer"
	mint := func(subject string) string {
		return issuer.Mint(t, issuer.signing, issuer.Claims(subject, serviceTokenAudience))
	}
	rig := newBrokerTokenRigOn(t, testServerOptions{oidc: issuer.verifier(t), accessAccounts: []string{subject}, closingConfirmers: map[string]string{"store-fence": confirmer}})
	createSuggestionProject(t, rig.handler, brokerTestProject)
	personal := mintPersonalToken(t, rig.handler, "alice", "repositories-reader", nil)
	caller := newBrokerCaller(t)
	rig.broker.Says("daemon", liveDaemonToken(caller.jkt))
	path := "/api/v1/access/projects/" + brokerTestProject + "/repositories"
	for _, row := range []struct {
		name    string
		request func() *httptest.ResponseRecorder
	}{
		{"accessAccount", func() *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path, nil, mint(subject))
		}},
		{"listedConfirmer", func() *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path, nil, mint(confirmer))
		}},
		{"person", func() *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice")
		}},
		{"personalToken", func() *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path, nil, personal.Token)
		}},
		{"sharedToken", func() *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path, nil, "agent-token")
		}},
		{"daemon", func() *httptest.ResponseRecorder {
			return rig.serve(caller.presenting(t, http.MethodGet, path, "daemon", nil))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			status, code := 403, "ACCESS_ACCOUNT_REQUIRED"
			if row.name == "accessAccount" {
				status, code = 200, ""
			}
			requireAccessTokenStatus(t, row.request(), status, code)
		})
	}
	requireAccessTokenStatus(t, agentRequest(t, rig.handler, http.MethodGet, "/api/v1/access/projects/NONE/repositories", nil, mint(subject)), 404, "PROJECT_NOT_FOUND")
	// Verify the same production authorization at the v2 successor.
	requireAccessTokenStatus(t, agentRequest(t, rig.handler, http.MethodGet, "/api/v2/access-answers/"+brokerTestProject+"/repositories", nil, mint(subject)), 200, "")
}
