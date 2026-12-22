package api

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestNonLegionPullRequestUsesOnlyIssueAcceptance(t *testing.T) {
	t.Parallel()
	rig := newApproveOnlyRig(t, testServerOptions{})
	routes := rig.served.routes()
	tools := toolspec.DispatchTools
	if err := noSideReviewRegistration(routes, tools); err != nil {
		t.Error(err)
	}
	t.Logf("inspected write registrations in %d HTTP routes and %d Dispatch tools", len(routes), len(tools))
	t.Run("renamed side-review route", func(t *testing.T) {
		const path = "/api/v2/settlements"
		type settlement struct {
			Repo    string `json:"repo"`
			Number  int    `json:"number"`
			Head    string `json:"head_sha"`
			Verdict string `json:"verdict" enum:"approve,changes"`
		}
		renamed := mountRow(routeRow{
			Method: http.MethodPost, Pattern: "/settlements", Versions: onlyV2,
			Body: requestBody{Kind: bodyJSON, Type: struct {
				Submission settlement `json:"submission"`
			}{}},
		})
		err := noSideReviewRegistration(append(slices.Clone(routes), renamed...), tools)
		if err == nil || !strings.Contains(err.Error(), http.MethodPost+" "+path) {
			t.Fatalf("renamed route for a standalone pull-request decision: got %v, want rejection naming %s", err, path)
		}
	})

	issue := issueInRepository(t, rig.handler, "OUT", "acme/widgets", "A change made outside Legion").Key
	const number = 12
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, delivery.PullRequestHead{
		Repo: "acme/widgets", Number: number, HeadSHA: headCommit, HeadRef: "feature/change", BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionSource: "title", AttributionComplete: true, Title: issue + ": a change",
		URL: "https://github.com/acme/widgets/pull/12", CheckedAt: new(time.Now().UTC()),
	}); err != nil {
		t.Fatal(err)
	}
	if got := stepsOf(t, rig.handler, issue); len(got) != 0 {
		t.Fatalf("fixture is not a pull request outside Legion: it already has step records %v", got)
	}

	uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
	result := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/results", resultBody("k1", "pass", headCommit, nil), "bob")
	if result.Code != http.StatusCreated {
		t.Fatalf("record a passing check as a non-assignee: %d %s", result.Code, result.Body.String())
	}
	checks := checkOf(t, readResults(t, rig.handler, issue), "k1").Results
	if len(checks) != 1 || checks[0].Verdict != "pass" || checks[0].ID != decodeBody[recordedResult](t, result).Result.ID {
		t.Fatalf("check results = %+v, want the non-assignee's recorded pass", checks)
	}
	specResult := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/OUT/results",
		map[string]any{"check": "k1", "commit": headCommit, "verdict": "pass", "observed": "Passed."}, "bob")
	if code, _ := refusalOf(t, specResult); specResult.Code != http.StatusForbidden || code != apicode.ResultsScopeRequired.V1Name() {
		t.Errorf("project CI result with a person credential: %d %s, want 403 RESULTS_SCOPE_REQUIRED", specResult.Code, specResult.Body.String())
	}

	body := withFields(acceptanceBody(), map[string]any{"end_commit": headCommit})
	id := workflowstore.AcceptanceStepID(issue, "acme/widgets", number, headCommit)
	paths := []string{"/api/v1/issues/" + issue + "/steps/" + id, "/api/v2/issues/" + issue + "/steps/" + id}
	for _, path := range paths {
		for _, login := range []string{"bob", "alice"} {
			attempt := body
			if login == "alice" {
				attempt = withFields(body, map[string]any{"role": "reviewer"})
			}
			refused := dispatchRequest(t, rig.handler, http.MethodPut, path, attempt, login)
			if code, _ := refusalOf(t, refused); refused.Code != http.StatusForbidden || code != apicode.StepWriter.V1Name() {
				t.Errorf("%s at %s: %d %s, want 403 STEP_WRITER", login, path, refused.Code, refused.Body.String())
			}
		}
		if refused := rig.send(t, rig.approveOnly, http.MethodPut, path, body); !refusedAsApproveOnly(refused) {
			t.Errorf("approve-only token at %s: %d %s, want 403 APPROVE_ONLY_TOKEN", path, refused.Code, refused.Body.String())
		}
	}
	if got := stepsOf(t, rig.handler, issue); len(got) != 0 {
		t.Fatalf("a check result or a refused acceptance left a step record: %+v", got)
	}

	minted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "acceptor", "scopes": []string{"person"}}, "alice")
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint the assignee's token: %d %s", minted.Code, minted.Body.String())
	}
	token := decodeBody[agentTokenResponse](t, minted).Token
	accepted := agentRequest(t, rig.handler, http.MethodPut, paths[1]+"?session=outside-acceptor", body, token)
	if accepted.Code != http.StatusOK {
		t.Fatalf("the assignee's agent records acceptance: %d %s", accepted.Code, accepted.Body.String())
	}
	steps := stepsOf(t, rig.handler, issue)
	if len(steps) != 1 || steps[0].ID != id || steps[0].Role != "acceptance" || steps[0].Result != "passed" ||
		steps[0].Repo == nil || *steps[0].Repo != "acme/widgets" || steps[0].PullRequest == nil || *steps[0].PullRequest != number ||
		steps[0].EndCommit == nil || *steps[0].EndCommit != headCommit {
		t.Fatalf("stored steps = %+v, want one passed issue acceptance of acme/widgets#%d at %s", steps, number, headCommit)
	}
	if maker := madeByOf(t, rig.database, issue, id); maker.Kind != "user" || maker.ID != "alice" || maker.Act == nil || maker.Act.Session != "outside-acceptor" {
		t.Fatalf("acceptance maker = %+v, want the assignee acting through outside-acceptor", maker)
	}
}

func noSideReviewRegistration(routes []apiRoute, tools []toolspec.DispatchTool) error {
	var unexpected []string
	var acceptanceMounts, resultMounts int
	var resultTool bool
	for _, tool := range tools {
		if tool.Name == "dispatch_result" {
			resultTool = true
			continue
		}
		fields := map[string]bool{}
		for _, field := range tool.Arguments {
			fields[field.Name] = true
		}
		if sideReviewInput(fields) || strings.Contains(tool.Name, "pull_request_reviewer") || strings.Contains(tool.Name, "pull_request_verdict") {
			unexpected = append(unexpected, "tool "+tool.Name)
		}
	}
	for _, route := range routes {
		switch route.Method {
		case http.MethodPost, http.MethodPatch, http.MethodPut, http.MethodDelete:
		default:
			continue
		}
		path := strings.TrimPrefix(route.Pattern, versionPrefix(route.Version))
		switch route.Method + " " + path {
		case "PUT /issues/{key}/steps/{id}":
			acceptanceMounts++
			continue
		case "PUT /issues/{key}/steps/{id}/commit-set", "PUT /issues/{key}/steps/{id}/rating", "PUT /issues/{key}/steps/{id}/experiment":
			continue
		case "PUT /issues/{key}/attestations/{generation}/{task}/{attester}/{place}":
			// The assignee cannot write this route; TestOnlyTheDaemonWritesAnAttestation checks it.
			continue
		case "POST /issues/{key}/results":
			resultMounts++
			continue
		case "POST /issues/{key}/results/dry-run":
			continue
		case "POST /projects/{key}/results":
			if route.ResultsScope {
				continue
			}
		}
		fields := map[string]bool{}
		for _, segment := range strings.Split(path, "/") {
			if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") {
				fields[segment[1:len(segment)-1]] = true
			}
		}
		visiting := make(map[reflect.Type]bool)
		shaped := sideReviewJSONInput(reflect.TypeOf(route.shape().Request), fields, visiting)
		for _, arm := range route.Body.Arms {
			shaped = sideReviewJSONInput(reflect.TypeOf(arm), fields, visiting) || shaped
		}
		if shaped || sideReviewInput(fields) || strings.Contains(path, "/pull-requests/") || strings.Contains(path, "/pulls/") {
			unexpected = append(unexpected, route.Method+" "+route.Pattern)
		}
	}
	if len(unexpected) != 0 {
		slices.Sort(unexpected)
		return fmt.Errorf("standalone pull-request decision registrations: %s", strings.Join(unexpected, ", "))
	}
	if !resultTool || acceptanceMounts != 2 || resultMounts != 2 {
		return fmt.Errorf("incomplete registration census: result tool %t, %d issue acceptance and %d check-result write mounts; want the tool and both versions of both routes", resultTool, acceptanceMounts, resultMounts)
	}
	return nil
}

func sideReviewInput(fields map[string]bool) bool {
	pull := fields["pull_request"] || fields["pull_request_number"] || fields["pr_number"] || fields["number"] && fields["repo"]
	head := fields["head"] || fields["head_sha"] || fields["commit"] || fields["end_commit"]
	return pull || head && (fields["verdict"] || fields["decision"] || fields["approval"])
}

func sideReviewJSONInput(typ reflect.Type, fields map[string]bool, visiting map[reflect.Type]bool) bool {
	for typ != nil && (typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Array || typ.Kind() == reflect.Slice) {
		typ = typ.Elem()
	}
	if typ == nil || typ.Kind() != reflect.Struct || visiting[typ] {
		return false
	}
	visiting[typ] = true
	defer delete(visiting, typ)
	if fields == nil {
		fields = make(map[string]bool)
	}
	for _, f := range reflect.VisibleFields(typ) {
		field, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if field != "" && field != "-" {
			fields[field] = true
		}
		// Fields in unrelated objects do not together name one pull request.
		if field != "-" && f.IsExported() && sideReviewJSONInput(f.Type, nil, visiting) {
			return true
		}
	}
	return sideReviewInput(fields)
}
