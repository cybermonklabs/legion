// deploys_token_test.go holds Dispatch to its deploys list: a deploys token - one the secrets
// broker minted from a deploy entry for a job of the entry's workflow in one of its GitHub
// environments, the scope deploys alone beside the project scope deploys, the workflow as its
// service and no person or project - records a deploy on the routes whose declarations state
// DeploysScope, which mark deploy records and own-identity reads. Every other row and GET
// /ws/live answer 403 DEPLOYS_ONLY_TOKEN before the route's handler, before the sign-in check
// and before its Idempotency-Key is read (refuseLimitedToken). The walks are the results token's
// (results_token_test.go).
package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// deploysTokenSession and deploysTokenService are the session a deploy entry fixes and the
// workflow it lists, as the token the broker mints for its run names them.
const (
	deploysTokenSession = "example-deploys"
	deploysTokenService = "example-org/example-repo/.github/workflows/deploy.yaml@refs/heads/main"
)

// deploysOnlyToken is the broker's answer for a deploy entry's token
// (BROKER_EXCHANGE_DEPLOY_WORKFLOWS): live, bound to jkt, the scope deploys alone beside the
// project scope deploys, the workflow as its service, the entry's session, and no person, project,
// cut or run.
func deploysOnlyToken(jkt string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:       true,
		Session:      deploysTokenSession,
		Service:      deploysTokenService,
		ProjectScope: ciphertoken.ProjectScopeDeploys,
		Scope:        ciphertoken.ScopeDeploys,
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   jkt,
	}
}

func TestDeploysOnlyWriteWithoutLimitedTokenGate(t *testing.T) {
	s := &server{deploysRefusal: "deploy token cannot use this route"}
	for _, allowed := range []bool{false, true} {
		route := apiRoute{Method: http.MethodPost, DeploysScope: allowed}
		req := httptest.NewRequest(route.Method, "/api/v2/deploys", nil)
		req = req.WithContext(context.WithValue(req.Context(), resolvedCallerKey{}, resolvedCaller{
			actor: model.Actor{Credential: &model.Credential{DeploysOnly: true, ProjectScope: ciphertoken.ProjectScopeDeploys}},
		}))
		res := httptest.NewRecorder()
		// Mount only the write guard. The whole-route limited-token gate is absent.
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

// TestEveryRowTheDeploysListDoesNotNameRefusesADeploysTokenBeforeItsHandler: a deploys token
// reaches the handlers of the two deploy records and of the caller-introspection routes, and no
// socket.
func TestEveryRowTheDeploysListDoesNotNameRefusesADeploysTokenBeforeItsHandler(t *testing.T) {
	t.Parallel()
	walkEveryChainWith(t, deploysLimitedToken())
}

// TestTheMountedServerServesADeploysTokenOnTheDeploysListAlone: the mounted server answers a
// deploys token 403 DEPLOYS_ONLY_TOKEN on every row but the deploy records and the
// caller-introspection routes, whose handlers answer it.
func TestTheMountedServerServesADeploysTokenOnTheDeploysListAlone(t *testing.T) {
	t.Parallel()
	walkTheMountedServerWith(t, deploysLimitedToken())
}

// TestADeploysTokenRecordsADeployAndWritesNothingElse: the deploys token records a deploy on both
// versions, 201, whose writer is its session for its service, and is refused 403
// DEPLOYS_ONLY_TOKEN, writing nothing, on a comment of an issue of a public project and an ask on
// it on both versions, a review of its document (an approval) on both, and a broadcast on both,
// the deployment-wide write the spec names. The control, run first, is a job's public token of the
// same workflow and session, the token the deploy entry replaces, which writes the same comment.
func TestADeploysTokenRecordsADeployAndWritesNothingElse(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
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
	} {
		refused := rig.serve(caller.presenting(t, write.method, write.path, token, write.body))
		if refused.Code != http.StatusForbidden || gateRefusalOf(refused).Code != apicode.DeploysOnlyToken.Name() {
			t.Errorf("%s by the deploys token = %d %s; want 403 %s", write.name, refused.Code, refused.Body.String(), apicode.DeploysOnlyToken.Name())
		}
	}
	// The gate answers before the route reads its Idempotency-Key: a key that is no key at all, and
	// none, get the same refusal, not the key check's.
	for _, key := range []string{"", "not a key"} {
		request := caller.presenting(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", token, map[string]any{"body": comment})
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		if key == "" {
			request.Header.Del(contracts.IdempotencyKeyHeader)
		}
		refused := rig.serve(request)
		if refused.Code != http.StatusForbidden || gateRefusalOf(refused).Code != apicode.DeploysOnlyToken.Name() {
			t.Errorf("a comment by the deploys token with Idempotency-Key %q = %d %s; want 403 %s", key, refused.Code, refused.Body.String(), apicode.DeploysOnlyToken.Name())
		}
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
