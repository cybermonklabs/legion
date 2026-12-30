//go:build testhooks

package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var createProofUnchanging = map[string]bool{
	"POST /api/v1/artifacts/{id}/restores":             true,
	"POST /api/v2/artifacts/{id}/restores":             true,
	"POST /api/v1/issues/{key}/results/dry-run":        true,
	"POST /api/v2/issues/{key}/results/dry-run":        true,
	"POST /api/v1/issues/{key}/result-carries/dry-run": true,
	"POST /api/v2/issues/{key}/result-carries/dry-run": true,
	"POST /api/v1/markdown/file-round-trip":            true,
	"POST /api/v1/markdown/round-trip":                 true,
	"POST /api/v2/markdown-file-round-trips":           true,
	"POST /api/v2/markdown-round-trips":                true,
	"POST /api/v1/credential-requests/machine-lookup":  true,
	"POST /api/v2/machine-login-lookups":               true,
}

var createProofIdleSteps = map[string]bool{
	"POST /agents/{session_id}/interrupts":                               true,
	"DELETE /me/github-account":                                          true,
	"PUT /members/{email}":                                               true,
	"PATCH /me/marks: the narrowing put back":                            true,
	"PATCH /me/marks/{kind}/{id}: message":                               true,
	"PATCH /me/marks/{kind}/{id}: message dismissed as the page drew it": true,
	"PATCH /me/marks/{kind}/{id}: thread put back":                       true,
	"PATCH /me/marks/{kind}/{id}: ask un-snoozed":                        true,
}

func createProofArm(t *testing.T, route apiRoute, request tourRequest) (arm string, union bool) {
	t.Helper()
	switch route.Body.Kind {
	case bodyStateUnion:
		arm, _ = createProofObject(t, request.Body)["state"].(string)
		return arm, true
	case bodyKindUnion:
		return request.Path["kind"], true
	}
	return "", false
}

func createProofExcludedCalls(routes []apiRoute) []createProofFixture {
	reasons, own := createProofNonCreates(), map[string][]createProofFixture{}
	for _, call := range slices.Concat(createProofUntouredCalls(), brokerExcludedCalls()) {
		own[call.Route] = append(own[call.Route], call)
	}
	var calls []createProofFixture
	for _, route := range routes {
		if !keyedMethod(route) {
			continue
		}
		name, toured := route.Method+" "+route.Pattern, createProofTourName(route)
		if !slices.ContainsFunc(own[name], func(call createProofFixture) bool { return call.SetupBroker != nil }) {
			for _, step := range tourSteps() {
				reason := reasons[name]
				if createProofNonCreatingSteps[toured+": "+step.Name] != "" {
					reason = createProofNonCreatingSteps[toured+": "+step.Name]
				}
				described := strings.TrimSuffix(toured+": "+step.Name, ": ")
				if reason == "" || step.Method+" "+step.Pattern != toured || step.Status < 200 || step.Status >= 300 ||
					createProofIdleSteps[described] || route.Pattern == "/api/v1/me/inbox/dismiss" || route.Pattern == "/api/v1/me/inbox/read" {
					continue
				}
				call := createProofFixture{Route: name, Variant: step.Name, Status: step.Status, Setup: step.setup, Excluded: reason}
				if word, _, _ := strings.Cut(step.Name, " "); route.Body.Arms[word] != nil {
					call.Arm = word
				} else if len(route.Body.Arms) == 1 {
					call.Arm = slices.Collect(maps.Keys(route.Body.Arms))[0]
				}
				calls = append(calls, call)
			}
		}
		for _, call := range own[name] {
			call.Excluded = reasons[name]
			if call.Excluded == "" {
				call.Excluded = createProofNonCreatingArms[name][call.Arm]
			}
			calls = append(calls, call)
		}
	}
	for index := range calls {
		calls[index].Variant = strings.TrimSpace("creates nothing " + calls[index].Variant)
	}
	return calls
}

func createProofExcludedCall(t *testing.T, tour *routeTour, route apiRoute, call createProofFixture, request tourRequest, broker *pgxpool.Pool) {
	t.Helper()
	createProofQuiet(t, tour)
	sources := createProofSources(t, tour, broker, call.Stores)
	before, digests := createProofRows(t, sources), databaseFingerprint(t, tour.database)
	answer := tour.send(t, route, request, uuid.NewString())
	succeeded := answer.Code >= 200 && answer.Code < 300
	if answer.Code != call.Status && (route.Version != apiV1 || !succeeded || call.Status >= 300) {
		t.Fatalf("the excluded route answered %d %s, want %d", answer.Code, answer.Body.String(), call.Status)
	}
	createProofQuiet(t, tour)
	after := createProofRows(t, sources)
	_, problems, _, _ := createProofStored(call.Stores, before, after)
	tuples := map[string]int{}
	named := strings.FieldsFunc(call.Excluded, func(r rune) bool { return r != '_' && !unicode.IsLetter(r) })
	for _, row := range createProofNewRows(before, after) {
		if row.counted() == row.Table || row.Body["asserted"] == false {
			continue
		}
		tuples[row.counted()]++
		if kind := createProofText(row.Body["kind"]); !slices.Contains(named, kind) {
			problems = append(problems, fmt.Sprintf("the excluded route stored %v of the kind %s, which its reason does not name", row, kind))
		}
	}
	changed := createProofChangedTables(digests, databaseFingerprint(t, tour.database))
	if !reflect.DeepEqual(before, after) && len(changed) == 0 {
		changed = []string{"broker"}
	}
	if (len(changed) == 0) != createProofUnchanging[call.Route] {
		problems = append(problems, fmt.Sprintf("the call changed the tables %v; a call that has nothing to do proves nothing about the route", changed))
	}
	for _, problem := range problems {
		t.Error(problem)
	}
	evidence, err := json.Marshal(map[string]any{"scenario": call.Route + "/" + call.Variant, "status": answer.Code, "reason": call.Excluded, "changed": changed, "tuples": tuples})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("keyed-create-excluded %s", evidence)
}

func createProofChangedTables(before, after map[string]string) []string {
	var changed []string
	for _, table := range slices.Sorted(maps.Keys(after)) {
		if before[table] != after[table] && table != "request_keys" && table != "request_key_steps" && table != "dpop_proofs" {
			changed = append(changed, table)
		}
	}
	return changed
}

func createProofUntouredCalls() []createProofFixture {
	calls := []createProofFixture{
		{
			Route: "POST /api/v1/issues/{key}/nodes/{id}/settle", Variant: "proposed-lens", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				issue, lens := createProofLens(t, tour)
				outsidePerson("alice").must(t, tour.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+nodePath(lens, "state"),
					map[string]any{"state": graphstore.StateProposed}, http.StatusOK)
				return tour, tourRequest{Path: map[string]string{"key": issue.Key, "id": lens}, As: tourPerson("alice")}
			},
		},
		{
			Route: "POST /api/v1/issues/{key}/nodes/{id}/state", Variant: "overtaken-lens", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				issue, lens := createProofLens(t, tour)
				return tour, tourRequest{Path: map[string]string{"key": issue.Key, "id": lens},
					Body: map[string]any{"state": graphstore.StateOvertaken}, As: tourPerson("alice")}
			},
		},
		{
			Route: "PUT /api/v2/issues/{key}/workflow/waits/{id}/acknowledgement", Variant: "answered-wait", Status: http.StatusOK,
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				f := createProofPeople(t)
				ask, wait := f.wait(t)
				f.answer(t, ask, f.person, "Ship the release branch.", nil)
				answer := peopleAskEvent(t, f.tour, f.issue.Key, ask.ID, "ask.answered")
				return f.tour, tourRequest{Path: map[string]string{"key": f.issue.Key, "id": wait}, As: f.architect,
					Body: workflowWaitAcknowledgement{AnswerEvent: answer.ID, Disposition: "received"}}
			},
		},
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		calls = append(calls, createProofFixture{
			Route: "POST " + version + "/artifacts/{id}/restores", Variant: "refused", Status: http.StatusConflict,
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				return tour, tourRequest{Path: map[string]string{"id": tour.issue(t).Document}, As: tourPerson("alice")}
			},
		})
	}
	for path, through := range map[string]string{
		"dismiss": "dismiss_through", "dismiss-by-type": "dismiss_through", "read": "read_through", "read-by-type": "read_through",
	} {
		calls = append(calls, createProofFixture{
			Route: "POST /api/v1/me/inbox/" + path, Variant: "a-reply", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				issue := tour.issue(t)
				root := createThreadComment(t, tour.handler, issue.Key, map[string]any{"body": "Ready to merge?"}, "alice")
				createThreadComment(t, tour.handler, issue.Key, map[string]any{"body": "The checks passed.", "reply_to": root.ID}, "bob")
				body := map[string]any{"project": []string{tour.projectOf(t, issue)}, through: time.Now().UTC().Format(time.RFC3339Nano)}
				if strings.HasSuffix(path, "-by-type") {
					body["type"] = []string{"comment"}
				}
				return tour, tourRequest{Body: body, As: tourPerson("alice")}
			},
		})
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		calls = append(calls, createProofFixture{
			Route: "POST " + version + "/agents/{session_id}/interrupts", Variant: "withdraws-a-message", Status: http.StatusOK,
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				stream := agentstream.NewMemory()
				listener := newQueueingListener(t, map[string]fakeSession{interruptTestSession: {title: "stop target", capabilities: []string{"steer"}}})
				handler, database, _, served := newRegisteredTestServer(t, testServerOptions{agentStream: stream, envoyURL: listener.url})
				message := sendWithdrawalMessage(t, handler, "", interruptTestSession)
				setStopped(t, stream, interruptTestSession, message.ID)
				return &routeTour{handler: handler, database: database, served: served}, tourRequest{
					Path: map[string]string{"session_id": interruptTestSession}, Body: map[string]any{"turn_id": "turn"}, As: tourPerson("alice"),
				}
			},
		})
	}
	return append(calls,
		createProofFixture{
			Route: "DELETE /api/v2/me/github-account", Variant: "linked-account", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				outsidePerson(tourPrincipalLogin).must(t, tour.handler, http.MethodGet, "/api/v2/me", nil, http.StatusOK)
				seedExec(t, tour.database, "a linked GitHub account", `insert into github_connections
					(issuer, subject, state, github_user_id, github_login, access_token) values ($1, $2, 'connected', 10, 'alice-gh', 'gh1:never-opened')`,
					tourPrincipal.Issuer, tourPrincipal.Subject)
				return tour, tourRequest{As: tourVerifiedPerson()}
			},
		},
		createProofFixture{
			Route: "PUT /api/v2/members/{email}", Variant: "restricted-made-full", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				seedMember(t, tour.database, tour.served.deps, "keyed-member@example.com", "restricted", "")
				return tour, tourRequest{Path: map[string]string{"email": "keyed-member@example.com"}, Body: map[string]any{"member_kind": "full"}, As: tourPerson("alice")}
			},
		},
		createProofFixture{
			Route: "PATCH /api/v2/me/marks/{kind}/{id}", Variant: "answered-message", Arm: "message", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				id := tour.directMessage(t)
				reply := decodeBody[model.Message](t, sessionRequest(t, tour.handler, http.MethodPost, "/api/v1/messages/"+id+"/reply", map[string]any{
					"actor": map[string]any{"kind": "session", "id": tourRecipient}, "attempt": 1, "body": "The tour goes north.",
				})).ID
				return tour, tourRequest{Path: map[string]string{"kind": "message", "id": id}, As: tourPerson("alice"),
					Body: map[string]any{"dismissed": true, "newest_reply": reply, "unread_replies": []string{reply}}}
			},
		},
	)
}

func createProofLens(t *testing.T, tour *routeTour) (issue tourIssue, address string) {
	t.Helper()
	issue = tour.issue(t)
	created := outsidePerson("alice").must(t, tour.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/lenses",
		map[string]any{"on": "dispatch://" + issue.Key + "/spec", "kind": "botec"}, http.StatusCreated)
	return issue, "lens/" + decodeBody[lensInvoked](t, created).ID
}
