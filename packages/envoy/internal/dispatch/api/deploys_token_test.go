// deploys_token_test.go holds Dispatch to its deploys list. A deploy token comes from a pinned
// reusable recorder and has only the deploys OAuth and project scopes. It names the caller
// workflow as its service and no person or project. It can use only the routes whose declarations
// state DeploysScope: deploy records and own-identity reads. Every other row and GET
// /ws/live answer 403 DEPLOYS_ONLY_TOKEN before the route's handler, before the sign-in check
// and before its Idempotency-Key is read (refuseLimitedToken). The walks are the results token's
// (results_token_test.go).
package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	deploysTokenSession = "example-deploys"
	deploysTokenService = "example-org/example-repo/.github/workflows/deploy.yaml@refs/heads/main"

	deploysRouteRefusal = "this request's credential is a deploys token, which may call only the routes Dispatch's deploys list names (" +
		"POST /api/v1/deploys, GET /api/v1/whoami, POST /api/v2/deploys, GET /api/v2/me)"
)

func deploysOnlyToken(jkt string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:       true,
		ValidFor:     new(int64(8)),
		Session:      deploysTokenSession,
		Service:      deploysTokenService,
		ProjectScope: ciphertoken.ProjectScopeDeploys,
		Scope:        ciphertoken.ScopeDeploys,
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   jkt,
	}
}

func requireDeploysTokenRefusal(t *testing.T, method, path string, response *httptest.ResponseRecorder, message string) {
	t.Helper()
	if why := notTheGatesRefusal(response, apicode.DeploysOnlyToken.Name(), ""); why != "" {
		t.Errorf("%s %s; want 403 %s", path, why, apicode.DeploysOnlyToken.Name())
	}
	if got := gateRefusalOf(response).Error; got != message {
		t.Errorf("%s refusal message = %q, want %q", path, got, message)
	}
	if !refusesInProblems(method, path) {
		if got := response.Header().Get("Content-Type"); got != "application/json" {
			t.Errorf("%s refusal Content-Type = %q, want application/json", path, got)
		}
		return
	}
	if got := response.Header().Get("Content-Type"); got != apirefusal.ProblemContentType {
		t.Errorf("%s refusal Content-Type = %q, want %s", path, got, apirefusal.ProblemContentType)
	}
	decoder := json.NewDecoder(bytes.NewReader(response.Body.Bytes()))
	decoder.DisallowUnknownFields()
	var problem dispatchwire.Problem
	if err := decoder.Decode(&problem); err != nil {
		t.Errorf("%s refusal %s is no problem: %v", path, response.Body.String(), err)
		return
	}
	if problem.Status != response.Code || problem.Code != apicode.DeploysOnlyToken.Name() || problem.Detail != problem.Error {
		t.Errorf("%s refusal %s names status %d, code %s and detail %q, want %d, %s and its error",
			path, response.Body.String(), problem.Status, problem.Code, problem.Detail, response.Code, apicode.DeploysOnlyToken.Name())
	}
}

func refusesInProblems(method, path string) bool {
	mux := http.NewServeMux()
	for _, route := range readOnlyTable() {
		if route.refusalForm() == apirefusal.V2Problem {
			mux.HandleFunc(route.Method+" "+route.Pattern, func(http.ResponseWriter, *http.Request) {})
		}
	}
	_, pattern := mux.Handler(httptest.NewRequest(method, path, nil))
	return pattern != ""
}

func TestDeploysOnlyWriteWithoutLimitedTokenGate(t *testing.T) {
	s := &server{deploysRefusal: "deploy token cannot use this route"}
	for _, allowed := range []bool{false, true} {
		route := apiRoute{Method: http.MethodPost, DeploysScope: allowed}
		req := httptest.NewRequest(route.Method, "/api/v2/deploys", nil)
		req = admitCaller(req, resolvedCaller{
			actor: model.Actor{Credential: &model.Credential{DeploysOnly: true, ProjectScope: ciphertoken.ProjectScopeDeploys}},
		})
		res := httptest.NewRecorder()
		s.writeNeedsASignedInPerson(route, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})(res, req)
		if allowed {
			if res.Code != http.StatusNoContent {
				t.Fatalf("marked route answered %d, want 204", res.Code)
			}
			continue
		}
		if res.Code != http.StatusForbidden {
			t.Fatalf("unmarked route answered %d, want 403 DEPLOYS_ONLY_TOKEN", res.Code)
		}
		if got := gateRefusalOf(res).Code; got != apicode.DeploysOnlyToken.Name() {
			t.Fatalf("unmarked route answered %s, want DEPLOYS_ONLY_TOKEN", got)
		}
	}
}

func deploysLimitedToken() limitedToken {
	const (
		v1Deploy = "POST /api/v1/deploys"
		v2Deploy = "POST /api/v2/deploys"
		whoami   = "GET /api/v1/whoami"
		me       = "GET /api/v2/me"
	)
	return limitedToken{
		kind:   "a deploys token",
		answer: deploysOnlyToken,
		listed: func(route apiRoute) bool {
			switch route.Method + " " + route.Pattern {
			case v1Deploy, v2Deploy, whoami, me:
				return true
			}
			return false
		},
		refusal: apicode.DeploysOnlyToken.Name(),
		listAnswers: map[string]limitedAnswer{
			v1Deploy: {http.StatusBadRequest, "DEPLOY_INPUT"},
			v2Deploy: {http.StatusBadRequest, "DEPLOY_INPUT"},
			whoami:   {http.StatusOK, ""},
			me:       {http.StatusOK, ""},
		},
	}
}

// Dispatch lets a deploys token reach only POST /api/v1/deploys, POST /api/v2/deploys,
// GET /api/v1/whoami and GET /api/v2/me. Neither socket admits it.
func TestEveryRowTheDeploysListDoesNotNameRefusesADeploysTokenBeforeItsHandler(t *testing.T) {
	t.Parallel()
	walkEveryChainWith(t, deploysLimitedToken())
}

// TestTheMountedServerServesADeploysTokenOnTheDeploysListAlone: the mounted server answers a
// deploys token 403 DEPLOYS_ONLY_TOKEN on every row but POST /api/v1/deploys,
// POST /api/v2/deploys, GET /api/v1/whoami and GET /api/v2/me.
func TestTheMountedServerServesADeploysTokenOnTheDeploysListAlone(t *testing.T) {
	t.Parallel()
	walkTheMountedServerWith(t, deploysLimitedToken())
}

func TestDeployRecorderPolicyRefusesInvalidAndDuplicateRows(t *testing.T) {
	for _, value := range []string{
		"workflow==acme/widgets=worker",
		"workflow=session=widgets=worker",
		"workflow=session=acme/widgets=*",
		"one=session=Acme/Widgets=worker two=other=acme/widgets=worker",
	} {
		if _, err := ParseDeployRecorderRows(value); err == nil {
			t.Errorf("accepted invalid deploy policy %q", value)
		}
	}
	empty := mustDeployRecorderRows(t, "")
	service := "workflow"
	if empty.allows(model.Actor{Proven: true, Service: &service, ID: "session"}, "acme/widgets", "worker") {
		t.Fatal("an unset policy admitted a recorder")
	}
}

func TestDeployRecorderOwnsOnlyItsConfiguredRows(t *testing.T) {
	const (
		repo            = "example-org/deployment"
		frontend        = repo + "/.github/workflows/frontend.yaml@refs/heads/main"
		database        = repo + "/.github/workflows/database.yaml@refs/heads/main"
		frontendSession = "frontend-workflow-deploys"
		databaseSession = "database-workflow-deploys"
		frontendProgram = "frontend"
		databaseProgram = "database"
	)
	for _, planted := range []bool{true, false} {
		name := "declared ownership"
		if planted {
			name = "planted wrong owner"
		}
		t.Run(name, func(t *testing.T) {
			databaseOwner, session := database, databaseSession
			if planted {
				databaseOwner, session = frontend, frontendSession
			}
			policy := frontend + "=" + frontendSession + "=" + repo + "=" + frontendProgram + " " +
				databaseOwner + "=" + session + "=" + repo + "=" + databaseProgram
			rig := newBrokerTokenRigOn(t, testServerOptions{deployRecorderRows: mustDeployRecorderRows(t, policy)})
			caller := newBrokerCaller(t)
			for _, id := range []struct{ service, session string }{
				{frontend, frontendSession}, {database, databaseSession}, {frontend, "wrong-session"},
			} {
				answer := deploysOnlyToken(caller.jkt)
				answer.Service, answer.Session = id.service, id.session
				rig.broker.Says(id.session, answer)
			}
			post := func(path, session, targetRepo, program string, want int) {
				t.Helper()
				body := deployBody(program, afterMergeC1)
				body["repo"] = targetRepo
				res := rig.serve(caller.presenting(t, http.MethodPost, path, session, body))
				if res.Code != want || (want == http.StatusForbidden && gateRefusalOf(res).Code != apicode.DeploysOnlyToken.Name()) {
					t.Fatalf("%s %s %s/%s: got %d %s; want %d", path, session, targetRepo, program, res.Code, res.Body.String(), want)
				}
			}
			const v1, v2 = "/api/v1/deploys", "/api/v2/deploys"
			if planted {
				post(v2, frontendSession, repo, databaseProgram, http.StatusCreated)
				return
			}
			post(v2, frontendSession, repo, databaseProgram, http.StatusForbidden)
			post(v1, databaseSession, repo, frontendProgram, http.StatusForbidden)
			post(v2, frontendSession, repo, "unlisted", http.StatusForbidden)
			post(v2, frontendSession, "acme/widgets", frontendProgram, http.StatusForbidden)
			post(v1, "wrong-session", repo, frontendProgram, http.StatusForbidden)
			var rows int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from deploys`).Scan(&rows); err != nil || rows != 0 {
				t.Fatalf("refused writes left %d rows: %v", rows, err)
			}
			post(v1, frontendSession, repo, frontendProgram, http.StatusCreated)
			post(v2, databaseSession, repo, databaseProgram, http.StatusCreated)
			post(v2, frontendSession, repo, databaseProgram, http.StatusForbidden)
		})
	}
}

func mustDeployRecorderRows(t *testing.T, value string) DeployRecorderRows {
	t.Helper()
	rows, err := ParseDeployRecorderRows(value)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestADeploysTokenRecordsADeployAndWritesNothingElse(t *testing.T) {
	t.Parallel()
	policy := deploysTokenService + "=" + deploysTokenSession + "=acme/widgets="
	rig := newBrokerTokenRigOn(t, testServerOptions{
		deployRecorderRows: mustDeployRecorderRows(t, policy+"worker "+policy+"scheduler"),
	})
	caller := newBrokerCaller(t)
	const token, public = "the-deploy-records-token", "the-job-token-it-replaces"
	rig.broker.Says(token, deploysOnlyToken(caller.jkt))
	publicAnswer := deploysOnlyToken(caller.jkt)
	publicAnswer.ProjectScope, publicAnswer.Scope = ciphertoken.ProjectScopePublic, ""
	rig.broker.Says(public, publicAnswer)

	issue := createInteractionIssue(t, rig.handler, "DEPL", "A public project's issue", "A document to approve.\n")
	control := rig.serve(caller.presenting(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", public, map[string]any{"body": "a job token's comment"}))
	if control.Code != http.StatusCreated {
		t.Fatalf("the public job token's comment = %d %s; want 201, so each refusal below is the deploys token's own", control.Code, control.Body.String())
	}

	for _, path := range []string{"/api/v1/whoami", "/api/v2/me"} {
		identity := rig.serve(caller.presenting(t, http.MethodGet, path, token, nil))
		if identity.Code != http.StatusOK {
			t.Errorf("the deploys token's own identity at %s = %d %s; want 200", path, identity.Code, identity.Body.String())
			continue
		}
		got := decodeBody[struct {
			Session      string
			Service      string
			ProjectScope string `json:"project_scope"`
			Person       *string
			Owner        *string
			Project      *string
			Scopes       []string
		}](t, identity)
		if got.Session != deploysTokenSession || got.Service != deploysTokenService || got.ProjectScope != "deploys" ||
			got.Person != nil || got.Owner != nil || got.Project != nil || len(got.Scopes) != 1 || got.Scopes[0] != "deploys" {
			t.Errorf("the deploys token's identity at %s = %s; want workflow session and service, deploys scope, and no person or project", path, identity.Body.String())
		}
	}

	for _, version := range []struct{ path, program string }{{"/api/v1/deploys", "worker"}, {"/api/v2/deploys", "scheduler"}} {
		recorded := rig.serve(caller.presenting(t, http.MethodPost, version.path, token, deployBody(version.program, afterMergeC1)))
		if recorded.Code != http.StatusCreated {
			t.Fatalf("the deploys token's deploy record at %s = %d %s; want 201", version.path, recorded.Code, recorded.Body.String())
		}
		if version.path != "/api/v1/deploys" {
			continue
		}
		writer := decodeBody[deployResponse](t, recorded).Deploy.RecordedBy
		if writer.Kind != "session" || writer.ID != deploysTokenSession || writer.Service == nil || *writer.Service != deploysTokenService || writer.Owner != nil {
			t.Fatalf("the deploy's writer = %+v; want the session %s for the service %s and no person", writer, deploysTokenSession, deploysTokenService)
		}
	}
	var v2Writer string
	if err := rig.database.Pool.QueryRow(t.Context(), `select recorded_by->>'id' from deploys where program = 'scheduler'`).Scan(&v2Writer); err != nil {
		t.Fatal(err)
	}
	if v2Writer != deploysTokenSession {
		t.Fatalf("the /api/v2 deploy's writer is %q, want the session %s", v2Writer, deploysTokenSession)
	}

	const comment, question, broadcast = "a deploys token's comment", "May a deploys token ask this?", "a deploys token's broadcast"
	ask := map[string]any{"question": question, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}}
	send := map[string]any{"body": broadcast, "delivery": "btw", "session_ids": []string{"planner"}}
	if created := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "An authorized question", "options": ask["options"],
	}); created.Code != http.StatusCreated {
		t.Fatalf("the authorized ask = %d %s; want 201", created.Code, created.Body.String())
	}

	for _, write := range []struct {
		name, method, path string
		body               any
	}{
		{"a comment", http.MethodPost, "/api/v1/issues/" + issue.Key + "/comments", map[string]any{"body": comment}},
		{"a comment on /api/v2", http.MethodPost, "/api/v2/issues/" + issue.Key + "/comments", map[string]any{"body": comment}},
		{"an ask", http.MethodPost, "/api/v1/issues/" + issue.Key + "/asks", ask},
		{"an ask on /api/v2", http.MethodPost, "/api/v2/issues/" + issue.Key + "/asks", ask},
		{"an approval", http.MethodPost, "/api/v1/artifacts/" + issue.PrimaryArtifactID + "/reviews", map[string]any{"state": "approved"}},
		{"an approval on /api/v2", http.MethodPost, "/api/v2/artifacts/" + issue.PrimaryArtifactID + "/reviews", map[string]any{"state": "approved"}},
		{"a broadcast", http.MethodPost, "/api/v1/broadcasts", send},
		{"a broadcast on /api/v2", http.MethodPost, "/api/v2/broadcasts", send},
		{"an issue read", http.MethodGet, "/api/v1/issues/" + issue.Key, nil},
	} {
		t.Run(write.name, func(t *testing.T) {
			refused := rig.serve(caller.presenting(t, write.method, write.path, token, write.body))
			requireDeploysTokenRefusal(t, write.method, write.path, refused, deploysRouteRefusal)
		})
	}
	for _, key := range []string{"", "not a key"} {
		request := caller.presenting(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", token, map[string]any{"body": comment})
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		if key == "" {
			request.Header.Del(contracts.IdempotencyKeyHeader)
		}
		refused := rig.serve(request)
		requireDeploysTokenRefusal(t, request.Method, request.URL.Path, refused, deploysRouteRefusal)
	}
	var comments, asks, reviews, broadcasts int
	for _, count := range []struct {
		query string
		arg   any
		into  *int
	}{
		{`select count(*) from comments where body = $1`, comment, &comments},
		{`select count(*) from asks where question = $1`, question, &asks},
		{`select count(*) from artifact_reviews where artifact_id = $1`, issue.PrimaryArtifactID, &reviews},
		{`select count(*) from broadcasts where body = $1`, broadcast, &broadcasts},
	} {
		if err := rig.database.Pool.QueryRow(t.Context(), count.query, count.arg).Scan(count.into); err != nil {
			t.Fatal(err)
		}
	}
	if comments != 0 || asks != 0 || reviews != 0 || broadcasts != 0 {
		t.Fatalf("the refused writes recorded %d comments, %d asks, %d reviews and %d broadcasts; want none", comments, asks, reviews, broadcasts)
	}
}
