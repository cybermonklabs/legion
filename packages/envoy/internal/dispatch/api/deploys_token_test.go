// deploys_token_test.go holds Dispatch to its deploys list. A deploy token comes from a pinned
// reusable recorder and has only the deploys OAuth and project scopes. It names the caller
// workflow as its service and no person or project. It can use only the routes whose declarations
// state DeploysScope: deploy records and own-identity reads. Every other row and GET
// /ws/live answer 403 DEPLOYS_ONLY_TOKEN before the route's handler, before the sign-in check
// and before its Idempotency-Key is read (refuseLimitedToken). The walks are the results token's
// (results_token_test.go).
package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	deploysTokenSession = "example-deploys"
	deploysTokenService = "example-org/example-repo/.github/workflows/deploy.yaml@refs/heads/main"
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

func TestDeploysOnlyWriteWithoutLimitedTokenGate(t *testing.T) {
	s := &server{deploysRefusal: "deploy token cannot use this route"}
	for _, route := range []apiRoute{
		{Method: http.MethodPost},
		{Method: http.MethodPost, DeploysScope: true},
		{Method: http.MethodPost, CallerIntrospection: true},
	} {
		req := httptest.NewRequest(route.Method, "/api/v2/probe", nil)
		req = admitCaller(req, resolvedCaller{
			actor: model.Actor{Credential: &model.Credential{DeploysOnly: true, ProjectScope: ciphertoken.ProjectScopeDeploys}},
		})
		res := httptest.NewRecorder()
		s.writeNeedsASignedInPerson(route, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})(res, req)
		if route.DeploysScope || route.CallerIntrospection {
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
		kind:    "a deploys token",
		answer:  deploysOnlyToken,
		listed:  func(route apiRoute) bool { return route.DeploysScope || route.CallerIntrospection },
		refusal: apicode.DeploysOnlyToken.Name(),
		listAnswers: map[string]limitedAnswer{
			v1Deploy:              {http.StatusBadRequest, "DEPLOY_INPUT"},
			v2Deploy:              {http.StatusBadRequest, "DEPLOY_INPUT"},
			whoami:                {http.StatusOK, ""},
			me:                    {http.StatusOK, ""},
			introspectionDocument: {http.StatusOK, ""},
			introspectionCheck:    {http.StatusOK, ""},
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

func TestDeployJudgeSharesRecorderGrantWithTheMountedWrite(t *testing.T) {
	t.Parallel()
	const (
		repo         = "acme/widgets"
		grantMessage = "the deploy token cannot record this repository and program"
		buildMessage = "program must be 1 to 64 lowercase letters, digits or hyphens, and commit must be 40 lowercase hex characters, or 64 for a SHA-256 repository"
		wrongService = "acme/widgets/.github/workflows/other.yaml@refs/heads/main"
		wrongSession = "another-deploy-session"
	)
	options, github := resultsGitHubCountedOptions(t, map[string]bool{repo: true}, map[string]bool{afterMergeC1: true}, "main",
		func(string, string) (int, string) { return http.StatusOK, "ahead" })
	clock := clocktest.New(time.Date(2026, time.November, 29, 12, 0, 0, 0, time.UTC))
	options.clock = clock
	options.deployRecorderRows = mustDeployRecorderRows(t, deploysTokenService+"="+deploysTokenSession+"="+repo+"=worker")
	rig := newBrokerTokenRigOn(t, options)
	presenter := newBrokerCaller(t)
	for _, identity := range []struct{ token, service, session string }{
		{"granted", deploysTokenService, deploysTokenSession},
		{"wrong-service", wrongService, deploysTokenSession},
		{"wrong-session", deploysTokenService, wrongSession},
	} {
		answer := deploysOnlyToken(presenter.jkt)
		answer.Service, answer.Session = identity.service, identity.session
		rig.broker.Says(identity.token, answer)
	}
	var route *apiRoute
	for _, mounted := range rig.served.routes() {
		if mounted.Method == http.MethodPost && mounted.Pattern == "/api/v2/deploys" {
			route = &mounted
			break
		}
	}
	if route == nil {
		t.Fatal("POST /api/v2/deploys is not mounted")
	}
	countRows := func() int {
		t.Helper()
		var count int
		if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from deploys`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	for _, each := range []struct {
		name, token, service, session string
		fields                        map[string]any
		status                        int
		code, message                 string
		mountedAdvice                 bool
	}{
		{name: "ungranted-program", fields: map[string]any{"program": "scheduler"}, status: http.StatusForbidden,
			code: "DEPLOYS_ONLY_TOKEN", message: grantMessage, mountedAdvice: true},
		{name: "ungranted-repository", fields: map[string]any{"repo": "acme/other"}, status: http.StatusForbidden,
			code: "DEPLOYS_ONLY_TOKEN", message: grantMessage},
		{name: "wrong-service", token: "wrong-service", service: wrongService, status: http.StatusForbidden,
			code: "DEPLOYS_ONLY_TOKEN", message: grantMessage},
		{name: "wrong-session", token: "wrong-session", session: wrongSession, status: http.StatusForbidden,
			code: "DEPLOYS_ONLY_TOKEN", message: grantMessage},
		{name: "repository-before-build-and-grant", fields: map[string]any{"repo": "not-a-repository", "program": "Worker", "commit": "bad"},
			status: http.StatusBadRequest, code: "DEPLOY_INPUT", message: "repo must be owner/repo"},
		{name: "program-before-grant", fields: map[string]any{"program": "Worker"}, status: http.StatusBadRequest,
			code: "DEPLOY_INPUT", message: buildMessage},
		{name: "commit-before-grant", fields: map[string]any{"program": "scheduler", "commit": "bad"}, status: http.StatusBadRequest,
			code: "DEPLOY_INPUT", message: buildMessage},
		{name: "grant-before-later-inputs", fields: map[string]any{"program": "scheduler", "generation": 0, "image_digest": "bad",
			"config_fingerprint": "", "deployed_at": clock.Now().Add(time.Hour)}, status: http.StatusForbidden,
			code: "DEPLOYS_ONLY_TOKEN", message: grantMessage},
		{name: "generation-before-image", fields: map[string]any{"generation": 0, "image_digest": "bad"}, status: http.StatusBadRequest,
			code: "DEPLOY_INPUT", message: "generation must be an integer of 1 or more"},
		{name: "image-before-fingerprint", fields: map[string]any{"image_digest": "bad", "config_fingerprint": ""}, status: http.StatusBadRequest,
			code: "DEPLOY_INPUT", message: "image_digest must be sha256: and 64 lowercase hexadecimal characters"},
		{name: "fingerprint-before-time", fields: map[string]any{"config_fingerprint": "", "deployed_at": clock.Now().Add(time.Hour)},
			status: http.StatusBadRequest, code: "DEPLOY_INPUT", message: "config_fingerprint must be 1 to 128 characters"},
		{name: "future-time-before-github", fields: map[string]any{"deployed_at": clock.Now().Add(5*time.Minute + time.Microsecond)},
			status: http.StatusBadRequest, code: "DEPLOY_INPUT", message: "deployed_at must not be more than five minutes in the future"},
		{name: "granted-normalized-repository", fields: map[string]any{"repo": "Acme/Widgets"}, status: http.StatusCreated, mountedAdvice: true},
	} {
		t.Run(each.name, func(t *testing.T) {
			token, service, session := each.token, each.service, each.session
			if token == "" {
				token = "granted"
			}
			if service == "" {
				service = deploysTokenService
			}
			if session == "" {
				session = deploysTokenSession
			}
			body := deployBody("worker", afterMergeC1)
			for key, value := range each.fields {
				body[key] = value
			}
			beforeRows, beforeGitHub := countRows(), len(github.Requests())
			var mounted *capabilityStepForTest
			if each.mountedAdvice {
				response := rig.serve(presenter.presenting(t, http.MethodPost, capabilityChecksPath, token,
					capabilityCheckRequest{Command: "dispatch_deploy", Policy: body}))
				if response.Code != http.StatusOK {
					t.Fatalf("mounted capability advice = %d %s, want 200", response.Code, response.Body)
				}
				answer := decodeBody[capabilityAnswerForTest](t, response)
				step := oneStep(t, each.name, answer)
				wantDecision := "denied"
				if each.status == http.StatusCreated {
					wantDecision = "at-call"
				}
				if answer.Decision != wantDecision || len(answer.Gaps) != 0 ||
					step.Method != http.MethodPost || step.Route != "/api/v2/deploys" || step.Path != "/api/v2/deploys" {
					t.Errorf("mounted capability advice = %+v, want %s on POST /api/v2/deploys with no gap", answer, wantDecision)
				}
				mounted = &step
			}
			request := presenter.presenting(t, http.MethodPost, capabilityChecksPath, token, nil)
			withAPIVersion(apiV2, func(_ http.ResponseWriter, versioned *http.Request) { request = versioned })(httptest.NewRecorder(), request)
			advice := func() capabilityStepAnswer {
				tx, err := rig.database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(t.Context()) }()
				caller, err := checkCaller(rig.served, request)
				if err != nil {
					t.Fatal(err)
				}
				if !caller.broker || !caller.actor.Proven || caller.actor.Kind != "session" || caller.actor.ID != session ||
					caller.actor.Service == nil || *caller.actor.Service != service || caller.credential == nil || !caller.credential.DeploysOnly {
					t.Fatalf("resolved caller = %+v, want verified deploy recorder %s for %s", caller, session, service)
				}
				caller, err = caller.withViewer(t.Context(), tx)
				if err != nil {
					t.Fatal(err)
				}
				encoded, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				judged, err := rig.served.judgeStep(t.Context(), tx, request, caller,
					plannedStep{route: route, path: route.Pattern, values: stepPath{}, body: encoded}, (*server).judgeDeploy)
				if err != nil {
					t.Fatal(err)
				}
				return judged
			}()
			if mounted != nil && (mounted.Verdict != advice.Verdict || mounted.Reason != string(advice.Reason) ||
				mounted.Code != advice.Code || mounted.Message != advice.Message) {
				t.Errorf("mounted advice %+v differs from the shared-predicate judgment %+v", *mounted, advice)
			}
			if countRows() != beforeRows || len(github.Requests()) != beforeGitHub {
				t.Fatal("step advice wrote a deploy or looked up GitHub")
			}
			if each.status == http.StatusCreated {
				if advice.Verdict != "at-call" || advice.Reason != "RULE_AT_CALL" || advice.Code != "DEPLOY_COMMIT_UNKNOWN" ||
					advice.Message != "GitHub answers whether the repository holds the commit, which only the call asks" {
					t.Errorf("step advice = %+v, want GitHub-only at-call DEPLOY_COMMIT_UNKNOWN", advice)
				}
			} else if advice.Verdict != "denied" || advice.Reason != "" || advice.Code != each.code || advice.Message != each.message {
				t.Errorf("step advice = %+v, want denied %s %q before GitHub", advice, each.code, each.message)
			}
			response := rig.serve(presenter.presenting(t, http.MethodPost, "/api/v2/deploys", token, body))
			if response.Code != each.status {
				t.Fatalf("mounted deploy write = %d %s, want %d", response.Code, response.Body, each.status)
			}
			if each.status != http.StatusCreated {
				if refusal := gateRefusalOf(response); refusal.Code != each.code || refusal.Error != each.message {
					t.Errorf("mounted deploy refusal = %+v, want %s %q", refusal, each.code, each.message)
				}
				if mounted != nil {
					refusal := gateRefusalOf(response)
					if mounted.Code != refusal.Code || mounted.Message != refusal.Error || mounted.Message == rig.served.deploysRefusal {
						t.Errorf("mounted advice %+v, twin write %s; want the distinct recorder refusal", *mounted, response.Body)
					}
				}
				if countRows() != beforeRows || len(github.Requests()) != beforeGitHub {
					t.Fatal("refused deploy wrote a row or looked up GitHub")
				}
				return
			}
			deploy := decodeBody[displaymodel.Deploy](t, response)
			if deploy.Repo != repo || deploy.Program != "worker" || deploy.Commit != afterMergeC1 ||
				deploy.RecordedBy.Kind != "session" || deploy.RecordedBy.ID != session || deploy.RecordedBy.Service == nil ||
				*deploy.RecordedBy.Service != service || countRows() != beforeRows+1 {
				t.Fatalf("mounted deploy = %+v, want one deploy bound to recorder %s for %s", deploy, session, service)
			}
			commitReads := 0
			for _, read := range github.Requests()[beforeGitHub:] {
				if read.Method == http.MethodGet && read.Path == "/repos/acme/widgets/commits/"+afterMergeC1 {
					commitReads++
				}
			}
			if commitReads != 1 {
				t.Fatalf("granted write made %d commit lookups, want one real GitHub lookup; requests = %+v", commitReads, github.Requests()[beforeGitHub:])
			}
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

// TestADeploysTokenRecordsADeployAndWritesNothingElse: the deploys token records a deploy on both
// versions, 201, whose writer is its session for its service, and is refused 403
// DEPLOYS_ONLY_TOKEN, writing nothing, on a comment of an issue of a public project and an ask on
// it on both versions, a review of its document (an approval) on both, and a broadcast on both,
// the deployment-wide write the spec names. The control, run first, is a job's public token of the
// same workflow and session, the token the deploy entry replaces, which writes the same comment.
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
	} {
		refused := rig.serve(caller.presenting(t, write.method, write.path, token, write.body))
		if refused.Code != http.StatusForbidden || gateRefusalOf(refused).Code != apicode.DeploysOnlyToken.Name() {
			t.Errorf("%s by the deploys token = %d %s; want 403 %s", write.name, refused.Code, refused.Body.String(), apicode.DeploysOnlyToken.Name())
		}
	}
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
