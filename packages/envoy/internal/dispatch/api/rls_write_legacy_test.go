package api

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
)

func compatibilityLegacyExtraSetup(route apiRoute) func(*testing.T, *routeTour) tourRequest {
	switch route.Method + " " + route.Pattern {
	case "POST /api/v1/projects/{key}/results":
		return func(t *testing.T, tour *routeTour) tourRequest {
			project := tour.project(t)
			compatibilityLegacySpecGitHub(tour.github)
			requireTaken(t, "set the results project's default repository", dispatchRequest(t, tour.handler, http.MethodPut,
				"/api/v1/projects/"+project+"/default-repository", map[string]any{"repo": specResultsRepository}, "alice"), http.StatusOK)
			caller := newBrokerCaller(t)
			token := "compatibility-results-" + project
			tour.brokerSays(token, resultsOnlyToken(caller.jkt, project))
			return tourRequest{
				Path: map[string]string{"key": project},
				Body: passOf(probeCheck),
				As:   tourCaller{Token: token, Broker: caller},
			}
		}
	case "POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert":
		return func(t *testing.T, tour *routeTour) tourRequest {
			rig := compatibilityLegacyPremortem(t, tour)
			return tourRequest{
				Path: map[string]string{"key": rig.issue, "slug": rig.slug},
				Body: map[string]any{"prevented_by": rig.premortemMap(), "dry_run": false},
				As:   tourPerson("alice"),
			}
		}
	case "POST /api/v1/issues/{key}/nodes/{id}/findings",
		"POST /api/v1/issues/{key}/nodes/{id}/pointers",
		"POST /api/v1/issues/{key}/nodes/{id}/settle",
		"POST /api/v1/issues/{key}/nodes/{id}/state",
		"POST /api/v1/issues/{key}/risks":
		return func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			rig := reasoningRig{t: t, handler: tour.handler, database: tour.database, issue: issue.Key}
			kind := "trade-off"
			if strings.HasSuffix(route.Pattern, "/risks") {
				kind = graphstore.LensKindPreMortem
			}
			lens := rig.invoke("dispatch://"+issue.Key+"/spec", kind, "alice", nil)
			path := map[string]string{"key": issue.Key}
			if strings.Contains(route.Pattern, "{id}") {
				path["id"] = "lens/" + lens.ID
			}
			sent := tourRequest{Path: path, As: tourPerson("alice")}
			switch {
			case strings.HasSuffix(route.Pattern, "/findings"):
				sent.Body = map[string]any{"text": "A second region doubles the cost."}
			case strings.HasSuffix(route.Pattern, "/pointers"):
				sent.Body = map[string]any{
					"kind": graphstore.TupleHasKind, "action": pointerRetarget,
					"from": "trade-off", "to": "botec",
				}
			case strings.HasSuffix(route.Pattern, "/settle"):
				requireTaken(t, "mark the lens proposed",
					writeStateAs(t, tour.handler, issue.Key, lens.Address, graphstore.StateProposed, "alice"),
					http.StatusOK)
				sent.Body = map[string]any{}
			case strings.HasSuffix(route.Pattern, "/state"):
				sent.Body = map[string]any{"state": graphstore.StateOvertaken}
			case strings.HasSuffix(route.Pattern, "/risks"):
				sent.Body = map[string]any{
					"lens":          lens.Address,
					"heading":       "The migration locks the table.",
					"early_warning": "Writes queue.",
					"prevention":    "Build the index concurrently.",
				}
			}
			return sent
		}
	case "POST /api/v2/session-moves", "POST /api/v2/session-moves/assign", "POST /api/v2/session-moves/consume":
		return func(t *testing.T, tour *routeTour) tourRequest {
			reserved, session, sandbox := compatibilityLegacySessionMove(t, tour)
			if route.Pattern == "/api/v2/session-moves" {
				return reserved
			}
			body := map[string]string{"sandbox_uid": sandbox, "session_id": session, "person": "alice"}
			if strings.HasSuffix(route.Pattern, "/consume") {
				reserveRoute := tour.requireMounted(t, http.MethodPost, "/session-moves")
				requireTaken(t, "reserve the session move before consuming it", tour.send(t, reserveRoute, reserved, ""), http.StatusCreated)
			} else {
				body["generation"] = "2026-12-21T14:25:00.123456789Z"
			}
			return tourRequest{Body: body, As: tourBearer(tour.serviceTokens.mintAs(t, sessionMoveWatch))}
		}
	case "PUT /api/v1/settings/delivery", "PUT /api/v2/settings/delivery":
		return func(t *testing.T, tour *routeTour) tourRequest {
			compatibilityLegacyDeliveryGitHub(tour.github)
			return tourRequest{Body: map[string]any{
				"deploy_repo":             "acme/widgets",
				"deploy_workflow_path":    "deploy.yml",
				"production_job_names":    []string{"widgets-release / widgets-release"},
				"pr_checks_workflow_path": "pr-checks.yml",
				"population_authors":      []string{"octocat"},
			}, As: tourPerson("alice")}
		}
	case "PUT /api/v1/projects/{key}/legion/daemon", "PUT /api/v2/projects/{key}/legion/daemon",
		"DELETE /api/v1/projects/{key}/legion/daemon", "DELETE /api/v2/projects/{key}/legion/daemon":
		return func(t *testing.T, tour *routeTour) tourRequest {
			project := tour.project(t)
			body := map[string]any{"state_url": "http://legion.internal:13370"}
			if route.Method == http.MethodDelete {
				nameLegionDaemon(t, tour.handler, project, body["state_url"].(string))
				body = nil
			}
			return tourRequest{Path: map[string]string{"key": project}, Body: body, As: tourPerson("alice")}
		}
	}
	return nil
}

func compatibilityLegacyGitHubJSON(status int, body any) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, status, body)
	}
}

func compatibilityLegacySpecGitHub(github *tourGitHub) {
	base := "/repos/" + specResultsRepository
	github.answer(http.MethodGet, base+"/installation", compatibilityLegacyGitHubJSON(http.StatusOK, map[string]any{
		"id": tourInstallation, "app_slug": "dispatch-test",
		"permissions": map[string]string{"contents": "read", "checks": "read"},
	}))
	github.answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", tourInstallation),
		compatibilityLegacyGitHubJSON(http.StatusCreated, map[string]any{
			"token": "ghs_tour", "expires_at": "2099-01-01T00:00:00Z",
		}))
	github.answer(http.MethodGet, fmt.Sprintf("%s/check-runs/%d", base, specResultsCheckRun),
		compatibilityLegacyGitHubJSON(http.StatusOK, map[string]any{
			"id": specResultsCheckRun, "name": "go-checks", "head_sha": specResultsCommit, "status": "in_progress",
		}))
	entries := make([]map[string]any, 0, len(specResultsFiles))
	for name, content := range specResultsFiles {
		sha := "blob-" + specResultsCommit + "-" + name
		entries = append(entries, map[string]any{
			"path": name, "mode": "100644", "type": "blob", "sha": sha, "size": len(content),
		})
		github.answer(http.MethodGet, base+"/git/blobs/"+sha, compatibilityLegacyGitHubJSON(http.StatusOK, map[string]string{
			"content": base64.StdEncoding.EncodeToString([]byte(content)), "encoding": "base64",
		}))
	}
	github.answer(http.MethodGet, base+"/git/trees/"+specResultsCommit+":.dispatch/spec",
		compatibilityLegacyGitHubJSON(http.StatusOK, map[string]any{
			"sha": "tree-" + specResultsCommit, "truncated": false, "tree": entries,
		}))
	github.answer(http.MethodGet, base+"/contents/"+specResultsWorkflowPath,
		compatibilityLegacyGitHubJSON(http.StatusOK, map[string]any{
			"type": "file", "path": specResultsWorkflowPath, "size": len(specResultsWorkflow),
			"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(specResultsWorkflow)),
		}))
}

func compatibilityLegacyDeliveryGitHub(github *tourGitHub) {
	const base = "/repos/acme/widgets"
	github.answer(http.MethodGet, base+"/installation", compatibilityLegacyGitHubJSON(http.StatusOK, map[string]any{
		"id": tourInstallation, "app_slug": "dispatch-tour",
		"permissions": map[string]string{"contents": "read"},
	}))
	github.answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", tourInstallation),
		compatibilityLegacyGitHubJSON(http.StatusCreated, map[string]any{
			"token": "ghs_tour", "expires_at": "2099-01-01T00:00:00Z",
		}))
	github.answer(http.MethodGet, base, compatibilityLegacyGitHubJSON(http.StatusOK, map[string]any{"default_branch": "main"}))
	github.answer(http.MethodGet, base+"/actions/workflows/deploy.yml",
		compatibilityLegacyGitHubJSON(http.StatusOK, map[string]string{"path": ".github/workflows/deploy.yml"}))
	github.answer(http.MethodGet, base+"/actions/workflows/pr-checks.yml",
		compatibilityLegacyGitHubJSON(http.StatusOK, map[string]string{"path": ".github/workflows/pr-checks.yml"}))
}

func compatibilityLegacyPremortem(t *testing.T, tour *routeTour) premortemRig {
	t.Helper()
	project := tour.project(t)
	createIssue := func(spec string) tourIssue {
		created := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": project, "title": "Reasoned compatibility work", "spec": spec,
		}, "alice")
		requireTaken(t, "create the reasoning issue", created, http.StatusCreated)
		issue := decodeBody[tourIssue](t, created)
		awaitSettled(t, tour.database, issue.Document)
		return issue
	}
	issue := createIssue(":::requirement{#r1}\nEvery write is idempotent.\n:::\n")
	spec := "dispatch://" + issue.Key + "/spec"
	verification := uploadDocument(t, tour.handler, "/api/v1/issues/"+issue.Key, "verification.md",
		checkServing("k1", refs.BlockRef(spec, "r1"))+"\n"+checkServing("k2", refs.BlockRef(spec, "r1")))
	other := createIssue(":::requirement{#r9}\nEvery node kind has a predicate.\n:::\n")
	otherVerification := uploadDocument(t, tour.handler, "/api/v1/issues/"+other.Key, "verification.md",
		checkServing("k9", refs.BlockRef("dispatch://"+other.Key+"/spec", "r9")))
	capture := readPremortemCapture(t)
	document := uploadDocument(t, tour.handler, "/api/v1/issues/"+issue.Key, "graph-premortem.md", capture.Document.Markdown)
	awaitSettled(t, tour.database, verification.Artifact.ID, otherVerification.Artifact.ID, document.Artifact.ID)
	verificationAddress := "dispatch://" + issue.Key + "/artifact/" + verification.Artifact.Slug
	return premortemRig{
		reasoningRig: reasoningRig{
			t: t, handler: tour.handler, database: tour.database, issue: issue.Key, spec: spec,
			check:       refs.BlockRef(verificationAddress, "k1"),
			secondCheck: refs.BlockRef(verificationAddress, "k2"),
		},
		capture:         capture,
		slug:            document.Artifact.Slug,
		otherIssueCheck: refs.BlockRef("dispatch://"+other.Key+"/artifact/"+otherVerification.Artifact.Slug, "k9"),
	}
}

func compatibilityLegacySessionMove(t *testing.T, tour *routeTour) (tourRequest, string, string) {
	t.Helper()
	awaitBackgroundWrites(t, tour.served)
	number := tour.keys.Add(1)
	session := fmt.Sprintf("session-compatibility-move-%d", number)
	sandbox := fmt.Sprintf("019a0000-1234-7000-8000-%012d", number)
	caller := newBrokerCaller(t)
	const proof = "compatibility-current-registration-proof"
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/registry/"+session || r.URL.Query().Get("view") != "live-move-registration" {
			http.NotFound(w, r)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]string{
			"session_id": session, "registration_principal": "person:alice",
			"proof_hash": moveProofHash(proof), "key_thumbprint": caller.jkt,
		})
	}))
	originalEnvoy, originalConsumers := tour.served.deps.Envoy, tour.served.deps.SessionMoveConsumers
	tour.served.deps.Envoy = dispatchenvoy.New(listener.URL)
	tour.served.deps.SessionMoveConsumers = []ServiceSubject{{Subject: sessionMoveWatch}}
	t.Cleanup(func() {
		awaitBackgroundWrites(t, tour.served)
		tour.served.deps.Envoy, tour.served.deps.SessionMoveConsumers = originalEnvoy, originalConsumers
		listener.Close()
	})
	answer := personScopedTokenAnswer(caller.jkt)
	answer.Session, answer.Machine = session, "box@project.iam.gserviceaccount.com"
	token := "compatibility-box-" + session
	tour.brokerSays(token, answer)
	return tourRequest{
		Body: map[string]string{"sandbox_uid": sandbox, "registration_proof": proof},
		As:   tourCaller{Token: token, Broker: caller},
	}, session, sandbox
}

func compatibilityCommandSignIn(tour *routeTour) func() {
	previous := tour.served.deps.Identity
	people := peoplestore.NewPgPeopleStore(tour.database.Pool, testSigningKey, nil)
	sessions := peoplestore.NewPgSessionStore(tour.database.Pool)
	tour.served.deps.Identity = identity.CookieIdentity{
		SigningKey: testSigningKey, Sessions: sessions,
		Membership: &identity.Membership{People: people, Sessions: sessions},
	}
	return func() { tour.served.deps.Identity = previous }
}

func compatibilityCommandPerson(t *testing.T, tour *routeTour) tourCaller {
	t.Helper()
	person := fmt.Sprintf("compatibility-command-%d@example.com", tour.keys.Add(1))
	people := peoplestore.NewPgPeopleStore(tour.database.Pool, testSigningKey, nil)
	if err := people.SignIn(t.Context(), person, "fixture-refresh-token", person); err != nil {
		t.Fatal(err)
	}
	generation, err := peoplestore.NewPgSessionStore(tour.database.Pool).EnsureSession(t.Context(), person)
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(person, generation, testSigningKey, false))
	if err != nil {
		t.Fatal(err)
	}
	return tourCaller{Cookie: cookie}
}

func compatibilityCommandRun(ended bool) func(*testing.T, *routeTour) tourRequest {
	return func(t *testing.T, tour *routeTour) tourRequest {
		t.Helper()
		issue := tour.issue(t)
		awaitBackgroundWrites(t, tour.served)
		held, err := tour.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer held.Rollback(t.Context())
		if _, err := held.Exec(t.Context(), `select id from going_runs where state in ('queued', 'working') for update`); err != nil {
			t.Fatalf("hold earlier command runs while leasing this fixture: %v", err)
		}
		// The server that answers an exported request knows a person by the header, and a run is its own person's alone.
		caller := tourPerson("alice")
		if !tour.exported {
			restore := compatibilityCommandSignIn(tour)
			defer restore()
			caller = compatibilityCommandPerson(t, tour)
		}
		w := commandWitness{
			db: tour.database, handler: tour.handler, server: tour.served, aliceCookie: caller.Cookie,
			alice: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if caller.Cookie == nil {
					r.Header.Set(identity.UserHeader, caller.Login)
				} else {
					r.AddCookie(caller.Cookie)
				}
				tour.handler.ServeHTTP(w, r.WithContext(t.Context()))
			}),
		}
		path, client := w.propose(t, "Rename the issue on the tour", e4Rename(t, issue.Key, "Approved tour title"))
		plan := w.readPlan(t, path)
		ticked := true
		request := tourRequest{
			Path: map[string]string{"id": plan.Run},
			As:   caller,
			Body: goingReviewInput{Decision: "approve", Plan: plan.Number, Version: plan.Version,
				Rows: []goingplan.Tick{{Row: 0, Tick: &ticked}}},
		}
		if ended {
			approved := w.review(t, path, plan, commandTick{Row: 0, Tick: true})
			requireCommandStatus(t, "approve the compatibility plan before reversal", approved, http.StatusOK)
			applyCommandRows(t, client, plan.Run, []int{0})
			e4IssueTitle(t, w.alice, issue.Key, "", "Approved tour title")
			request.Body = nil
		}
		return request
	}
}
