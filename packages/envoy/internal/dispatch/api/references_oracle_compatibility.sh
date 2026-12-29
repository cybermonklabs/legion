#!/usr/bin/env bash
set -euo pipefail

: "${1:?usage: references_oracle_compatibility.sh <historical source root>}"
patch --batch --forward --fuzz=0 --no-backup-if-mismatch -p1 -d "$1" <<'PATCH'
--- a/packages/envoy/internal/dispatch/api/issue_list_equality_test.go
+++ b/packages/envoy/internal/dispatch/api/issue_list_equality_test.go
@@ -12,8 +12,6 @@
 	"testing"
 	"time"
 
-	"github.com/jackc/pgx/v5"
-
 	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
 	"github.com/sjawhar/envoy/internal/dispatch/model"
 	"github.com/sjawhar/envoy/internal/dispatch/store"
@@ -339,31 +337,33 @@
 func scanMainListing(ctx context.Context, s *server, statement string, arguments []any, paged bool) ([]displaymodel.IssueSummary, int, error) {
 	issues := []displaymodel.IssueSummary{}
 	total, inPage := 0, true
-	err := s.queryListing(ctx, statement, arguments, func(rows pgx.Rows) error {
-		actors := make(actorDecodeCache)
-		var row issueSummaryRow
-		var leading []any
-		if paged {
-			leading = []any{&total, &inPage}
+	rows, err := s.deps.Store.Pool.Query(ctx, statement, arguments...)
+	if err != nil {
+		return nil, 0, err
+	}
+	defer rows.Close()
+	actors := make(actorDecodeCache)
+	var row issueSummaryRow
+	var leading []any
+	if paged {
+		leading = []any{&total, &inPage}
+	}
+	targets := frozenSummaryTargets(&row, leading...)
+	for rows.Next() {
+		row = issueSummaryRow{}
+		if err := rows.Scan(targets...); err != nil {
+			return nil, 0, err
 		}
-		targets := frozenSummaryTargets(&row, leading...)
-		for rows.Next() {
-			row = issueSummaryRow{}
-			if err := rows.Scan(targets...); err != nil {
-				return err
-			}
-			if !inPage {
-				continue
-			}
-			issue, err := row.resolveWith(actors)
-			if err != nil {
-				return err
-			}
-			issues = append(issues, issue)
+		if !inPage {
+			continue
 		}
-		return nil
-	})
-	if err != nil {
+		issue, err := row.resolveWith(actors)
+		if err != nil {
+			return nil, 0, err
+		}
+		issues = append(issues, issue)
+	}
+	if err := rows.Err(); err != nil {
 		return nil, 0, err
 	}
 	if !paged {
--- a/packages/envoy/internal/dispatch/api/references_linked_into_test.go
+++ b/packages/envoy/internal/dispatch/api/references_linked_into_test.go
@@ -172,7 +172,7 @@
 	served := storetest.Reopened(t, database, func(config *pgxpool.Config) {
 		config.ConnConfig.RuntimeParams["jit"] = "off"
 	})
-	handler, _, _, registered := newRegisteredTestServer(t, testServerOptions{store: served, referencesBound: referencesClosureBound})
+	handler, _, _, registered := newRegisteredTestServer(t, testServerOptions{store: served, graphTestOptions: graphTestOptions{referencesBound: referencesClosureBound}})
 	var jit string
 	if err := served.Pool.QueryRow(ctx, `select current_setting('jit')`).Scan(&jit); err != nil || jit != "off" {
 		t.Fatalf("the server's sessions read jit = %q (%v), want off", jit, err)
--- a/packages/envoy/internal/dispatch/api/references_test.go
+++ b/packages/envoy/internal/dispatch/api/references_test.go
@@ -332,7 +332,7 @@
 	t.Parallel()
 	trace := &closureReadTrace{}
 	fake := clocktest.New(time.Now())
-	handler, database, _ := newTestServer(t, testServerOptions{settle: pastTheRun, clock: fake, tracer: trace, referencesBound: referencesClosureBound})
+	handler, database, _ := newTestServer(t, testServerOptions{settle: pastTheRun, clock: fake, tracer: trace, graphTestOptions: graphTestOptions{referencesBound: referencesClosureBound}})
 	createReferenceAPIProject(t, handler, "CORE")
 	issue := createReferenceAPIIssue(t, handler, "CORE")
 	if response := issueReferencesRequest(t, handler, issue.Key, ""); response.Code != http.StatusOK {
@@ -507,7 +507,7 @@
 	t.Parallel()
 	trace := &closureReadTrace{}
 	fake := clocktest.New(time.Now())
-	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: pastTheRun, clock: fake, tracer: trace, referencesBound: referencesClosureBound})
+	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: pastTheRun, clock: fake, tracer: trace, graphTestOptions: graphTestOptions{referencesBound: referencesClosureBound}})
 	createReferenceAPIProject(t, handler, "CORE")
 	issue := createReferenceAPIIssue(t, handler, "CORE")
 	linked := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
--- a/packages/envoy/internal/dispatch/api/v2_references_bound_test.go
+++ b/packages/envoy/internal/dispatch/api/v2_references_bound_test.go
@@ -8,7 +8,7 @@
 
 //nolint:paralleltest // it holds the read to a wall-clock budget, the route's 2 s (referencesClosureBound), which the package's parallel tests would share the machine with.
 func TestV2IssueReferencesRefuseAtTheClosureBound(t *testing.T) {
-	handler, database, _ := newTestServer(t, testServerOptions{referencesBound: referencesClosureBound})
+	handler, database, _ := newTestServer(t, testServerOptions{graphTestOptions: graphTestOptions{referencesBound: referencesClosureBound}})
 	createReferenceAPIProject(t, handler, "CORE")
 	issue := createReferenceAPIIssue(t, handler, "CORE")
 	target := "/api/v2/issues/" + issue.Key + "/references"
--- a/packages/envoy/internal/dispatch/api/v2_references_pages_test.go
+++ b/packages/envoy/internal/dispatch/api/v2_references_pages_test.go
@@ -12,7 +12,7 @@
 
 func TestEachV2ReferencesListPagesPastItsLimit(t *testing.T) {
 	t.Parallel()
-	handler, _, _ := newTestServer(t, testServerOptions{settle: time.Hour, clock: clocktest.New(time.Now()), referencesBound: referencesClosureBound})
+	handler, _, _ := newTestServer(t, testServerOptions{settle: time.Hour, clock: clocktest.New(time.Now()), graphTestOptions: graphTestOptions{referencesBound: referencesClosureBound}})
 	createReferenceAPIProject(t, handler, "CORE")
 	createReferenceAPIProject(t, handler, "OPS")
 	issue := createReferenceAPIIssue(t, handler, "CORE")
PATCH
patch --batch --forward --fuzz=0 --no-backup-if-mismatch -p1 -d "$1" <<'PATCH'
--- a/packages/envoy/internal/dispatch/api/agent_interrupts_test.go
+++ b/packages/envoy/internal/dispatch/api/agent_interrupts_test.go
@@ -40,7 +40,6 @@
 	"github.com/sjawhar/envoy/internal/testwait"
 )
 
-const interruptTestSession = "6aa5f170-2fe7-4444-a65a-01da43530be1"
 const otherInterruptTestSession = "d903e748-7771-45f7-a83f-ed0246c7832a"
 
 const interruptTestPath = "/agents/" + interruptTestSession + "/interrupts"
--- a/packages/envoy/internal/dispatch/api/issue_close_rename_ingestion_witness_test.go
+++ b/packages/envoy/internal/dispatch/api/issue_close_rename_ingestion_witness_test.go
@@ -40,7 +40,7 @@
 				Repo: closeRepo, Number: inclusionPull, PullRepositoryID: originalRepo, PullRequestID: originalPull,
 				HeadSHA: headCommit, HeadRef: "topic", BaseRef: "main", State: "open", Title: rig.issue + ": the work",
 				VerifiedHeadRepository: closeRepo,
-				IssueKey: &rig.issue, AttributionSource: "title", AttributionComplete: true,
+				IssueKey:               &rig.issue, AttributionSource: "title", AttributionComplete: true,
 				EventAt: &now, CheckedAt: &now, URL: fmt.Sprintf("https://github.com/%s/pull/%d", closeRepo, inclusionPull),
 			}
 			write := func(head delivery.PullRequestHead) {
--- a/packages/envoy/internal/dispatch/api/issue_design_gates_test.go
+++ b/packages/envoy/internal/dispatch/api/issue_design_gates_test.go
@@ -3,9 +3,7 @@
 package api
 
 import (
-	"bytes"
 	"context"
-	"encoding/json"
 	"net/http"
 	"net/http/httptest"
 	"reflect"
@@ -40,21 +38,6 @@
 	}
 }
 
-func designGateEditRequest(t *testing.T, artifactID, markdown string) *http.Request {
-	t.Helper()
-	body, err := json.Marshal(map[string]any{
-		"actor": adviceSessionActor("session-editor"),
-		"ops":   []map[string]any{{"op": "insert", "markdown": markdown, "after": "end"}},
-	})
-	if err != nil {
-		t.Fatalf("encode the edit: %v", err)
-	}
-	request := httptest.NewRequest(http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", bytes.NewReader(body))
-	request.Header.Set("Content-Type", "application/json")
-	request.Header.Set("Authorization", "Bearer agent-token")
-	return request
-}
-
 func TestDesignGateRecordDecidesTheSupersededApprovalAdvice(t *testing.T) {
 	t.Parallel()
 	handler, database, deps := newTestServer(t, testServerOptions{})
--- a/packages/envoy/internal/dispatch/api/route_callers_world_test.go
+++ b/packages/envoy/internal/dispatch/api/route_callers_world_test.go
@@ -636,5 +636,3 @@
 	}
 	return slices.DeleteFunc(w.strings(t, `select key from projects order by key`), func(key string) bool { return key == callerOtherProject })
 }
-
-var tourPrincipal = auth.Principal{Issuer: "https://issuer.tour.example", Subject: "tour-subject-alice"}
--- a/packages/envoy/internal/dispatch/api/routes_v2_tour_fixtures_test.go
+++ b/packages/envoy/internal/dispatch/api/routes_v2_tour_fixtures_test.go
@@ -34,10 +34,14 @@
 const (
 	tourExclusionProject = "TOURROSTER"
 	tourExclusionService = "roster-reader"
+	interruptTestSession = "6aa5f170-2fe7-4444-a65a-01da43530be1"
+	tourPrincipalLogin   = "verified-alice"
 )
 
 const runReportSubmissionPattern = "/issues/{key}/runs/{run}/reports"
 
+var tourPrincipal = auth.Principal{Issuer: "https://issuer.tour.example", Subject: "tour-subject-alice"}
+
 type routeTour struct {
 	handler                     http.Handler
 	database                    *store.Store
@@ -58,6 +62,17 @@
 	routeRequests               *routeRequests
 }
 
+func roleHolderPublication[T any](issue tourIssue, holders []T) tourRequest {
+	return tourRequest{
+		Path: map[string]string{"key": issue.Key},
+		Body: map[string]any{
+			"holders": holders,
+			"actor":   map[string]any{"kind": "session", "id": legionDaemonSessionOf(issue.Key)},
+		},
+		As: tourBearer("agent-token"),
+	}
+}
+
 func (tour *routeTour) brokerSays(token string, answer ciphertoken.Introspection) {
 	tour.brokerTokens.Says(token, answer)
 	tour.brokerAnswersMu.Lock()
--- a/packages/envoy/internal/dispatch/api/routes_v2_tour_github_account_hooks_test.go
+++ b/packages/envoy/internal/dispatch/api/routes_v2_tour_github_account_hooks_test.go
@@ -26,6 +26,4 @@
 	}}
 }
 
-const tourPrincipalLogin = "verified-alice"
-
 func tourVerifiedPerson() tourCaller { return tourPerson(tourPrincipalLogin) }
--- a/packages/envoy/internal/dispatch/api/routes_v2_tour_role_holders_test.go
+++ b/packages/envoy/internal/dispatch/api/routes_v2_tour_role_holders_test.go
@@ -211,14 +211,3 @@
 	slices.Reverse(turned)
 	return turned
 }
-
-func roleHolderPublication[T any](issue tourIssue, holders []T) tourRequest {
-	return tourRequest{
-		Path: map[string]string{"key": issue.Key},
-		Body: map[string]any{
-			"holders": holders,
-			"actor":   map[string]any{"kind": "session", "id": legionDaemonSessionOf(issue.Key)},
-		},
-		As: tourBearer("agent-token"),
-	}
-}
--- a/packages/envoy/internal/dispatch/api/sight_calls_test.go
+++ b/packages/envoy/internal/dispatch/api/sight_calls_test.go
@@ -1,9 +1,14 @@
 package api
 
 import (
+	"encoding/json"
+	"fmt"
 	"net/http"
 	"net/http/httptest"
 	"net/url"
+	"reflect"
+	"slices"
+	"sort"
 	"strings"
 	"time"
 
@@ -28,6 +33,49 @@
 	file   bool
 }
 
+func sightSameHeaders(a http.Header, callA sightCall, b http.Header, callB sightCall) bool {
+	normalized := func(header http.Header, call sightCall) http.Header {
+		kept := http.Header{}
+		for name, values := range header {
+			switch name {
+			case "Date", "X-Request-Id", "Server-Timing", "Content-Length":
+				continue
+			}
+			for _, value := range values {
+				kept.Add(name, sightNormalized(value, call))
+			}
+		}
+		return kept
+	}
+	return reflect.DeepEqual(normalized(a, callA), normalized(b, callB))
+}
+
+func sightNormalized(body string, call sightCall) string {
+	for i, sent := range call.sent {
+		if sent != "" && sent != "x" {
+			body = strings.ReplaceAll(body, sent, fmt.Sprintf("<value %d>", i))
+		}
+	}
+	return body
+}
+
+func heldMarkers(markers []string, call sightCall, body string) []string {
+	longestFirst := slices.Clone(call.sent)
+	slices.SortFunc(longestFirst, func(a, b string) int { return len(b) - len(a) })
+	for _, sent := range longestFirst {
+		if sent != sightHidden && sent != sightSeen && sent != "x" {
+			body = strings.ReplaceAll(body, sent, "")
+		}
+	}
+	var held []string
+	for _, marker := range markers {
+		if strings.Contains(body, marker) {
+			held = append(held, marker)
+		}
+	}
+	return held
+}
+
 func (f *sightFixture) valuesAt(of projectFixture) map[string]string {
 	switch of.key {
 	case sightHidden:
@@ -201,3 +249,42 @@
 		sightHidden, f.empty.key, "Hidden", "Empty",
 	).Replace(body)
 }
+
+func leakedFields(body string, markers []string, call sightCall) []string {
+	holds := func(text string) bool { return len(heldMarkers(markers, call, text)) > 0 }
+	if !holds(body) {
+		return nil
+	}
+	var decoded any
+	if err := json.Unmarshal([]byte(body), &decoded); err != nil {
+		return []string{"(body)"}
+	}
+	found := map[string]bool{}
+	var walk func(path string, value any)
+	walk = func(path string, value any) {
+		switch value := value.(type) {
+		case map[string]any:
+			for key, inner := range value {
+				if holds(key) {
+					found[path+"{}"] = true
+				}
+				walk(strings.TrimPrefix(path+"."+key, "."), inner)
+			}
+		case []any:
+			for _, inner := range value {
+				walk(path+"[]", inner)
+			}
+		case string:
+			if holds(value) {
+				found[path] = true
+			}
+		}
+	}
+	walk("", decoded)
+	fields := make([]string, 0, len(found))
+	for field := range found {
+		fields = append(fields, field)
+	}
+	sort.Strings(fields)
+	return fields
+}
--- a/packages/envoy/internal/dispatch/api/sight_walk_test.go
+++ b/packages/envoy/internal/dispatch/api/sight_walk_test.go
@@ -3,13 +3,9 @@
 package api
 
 import (
-	"encoding/json"
-	"fmt"
 	"net/http"
 	"net/http/httptest"
-	"reflect"
 	"slices"
-	"sort"
 	"strings"
 	"testing"
 
@@ -18,49 +14,6 @@
 	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
 )
 
-func sightSameHeaders(a http.Header, callA sightCall, b http.Header, callB sightCall) bool {
-	normalized := func(header http.Header, call sightCall) http.Header {
-		kept := http.Header{}
-		for name, values := range header {
-			switch name {
-			case "Date", "X-Request-Id", "Server-Timing", "Content-Length":
-				continue
-			}
-			for _, value := range values {
-				kept.Add(name, sightNormalized(value, call))
-			}
-		}
-		return kept
-	}
-	return reflect.DeepEqual(normalized(a, callA), normalized(b, callB))
-}
-
-func sightNormalized(body string, call sightCall) string {
-	for i, sent := range call.sent {
-		if sent != "" && sent != "x" {
-			body = strings.ReplaceAll(body, sent, fmt.Sprintf("<value %d>", i))
-		}
-	}
-	return body
-}
-
-func heldMarkers(markers []string, call sightCall, body string) []string {
-	longestFirst := slices.Clone(call.sent)
-	slices.SortFunc(longestFirst, func(a, b string) int { return len(b) - len(a) })
-	for _, sent := range longestFirst {
-		if sent != sightHidden && sent != sightSeen && sent != "x" {
-			body = strings.ReplaceAll(body, sent, "")
-		}
-	}
-	var held []string
-	for _, marker := range markers {
-		if strings.Contains(body, marker) {
-			held = append(held, marker)
-		}
-	}
-	return held
-}
-
 var sightKnownLeaks = map[string][]string{
 	"GET /api/v1/issues/{key}":          {"blocked_by[]", "children[].key", "children[].title", "needs[]"},
 	"GET /api/v2/issues/{key}":          {"blocked_by[]", "needs[]"},
@@ -134,45 +87,6 @@
 	return empty
 }
 
-func leakedFields(body string, markers []string, call sightCall) []string {
-	holds := func(text string) bool { return len(heldMarkers(markers, call, text)) > 0 }
-	if !holds(body) {
-		return nil
-	}
-	var decoded any
-	if err := json.Unmarshal([]byte(body), &decoded); err != nil {
-		return []string{"(body)"}
-	}
-	found := map[string]bool{}
-	var walk func(path string, value any)
-	walk = func(path string, value any) {
-		switch value := value.(type) {
-		case map[string]any:
-			for key, inner := range value {
-				if holds(key) {
-					found[path+"{}"] = true
-				}
-				walk(strings.TrimPrefix(path+"."+key, "."), inner)
-			}
-		case []any:
-			for _, inner := range value {
-				walk(path+"[]", inner)
-			}
-		case string:
-			if holds(value) {
-				found[path] = true
-			}
-		}
-	}
-	walk("", decoded)
-	fields := make([]string, 0, len(found))
-	for field := range found {
-		fields = append(fields, field)
-	}
-	sort.Strings(fields)
-	return fields
-}
-
 // TestTheMountedServerHoldsAHiddenViewerOnEveryRow walks every row the registered server mounts but
 // its test hooks, through the server whole:
 //
--- a/packages/envoy/internal/dispatch/api/task_approval_lock_test.go
+++ b/packages/envoy/internal/dispatch/api/task_approval_lock_test.go
@@ -1,6 +1,8 @@
 package api
 
 import (
+	"bytes"
+	"encoding/json"
 	"net/http"
 	"net/http/httptest"
 	"testing"
@@ -8,6 +10,21 @@
 	"github.com/sjawhar/envoy/internal/dispatch/model"
 )
 
+func designGateEditRequest(t *testing.T, artifactID, markdown string) *http.Request {
+	t.Helper()
+	body, err := json.Marshal(map[string]any{
+		"actor": adviceSessionActor("session-editor"),
+		"ops":   []map[string]any{{"op": "insert", "markdown": markdown, "after": "end"}},
+	})
+	if err != nil {
+		t.Fatalf("encode the edit: %v", err)
+	}
+	request := httptest.NewRequest(http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", bytes.NewReader(body))
+	request.Header.Set("Content-Type", "application/json")
+	request.Header.Set("Authorization", "Bearer agent-token")
+	return request
+}
+
 func TestTaskApprovalEditDoesNotWaitForGateList(t *testing.T) {
 	t.Parallel()
 	rig := newTaskWorkflowRig(t)
PATCH
