package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAKeyedReplayUsesCurrentVisibilityWithoutRepeatingTheWrite: a retry of every keyed content write replays its answer
// without a second write while its caller reads the project. Once the caller has lost the project, the retry answers as
// for a target that does not exist or withholds what became hidden. Each lane drives the writes of one subject, on a
// server and a database of its own.
//
//nolint:paralleltest // beside other tests its lanes pass the 60 seconds that Bazel gives a test case.
func TestAKeyedReplayUsesCurrentVisibilityWithoutRepeatingTheWrite(t *testing.T) {
	var keyed []apiRoute
	modes := map[string]int{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		if !contentSecurityRoute(route) || !keyedMethod(route) {
			continue
		}
		keyed = append(keyed, route)
		switch {
		case route.Reread != nil:
			modes["fresh-reread"]++
		case route.Replay != nil:
			modes["recovery"]++
		default:
			modes["stored-answer"]++
		}
	}
	if len(keyed) == 0 {
		t.Fatal("the mounted table supplied no keyed content route")
	}
	for _, mode := range []string{"stored-answer", "fresh-reread", "recovery"} {
		if modes[mode] == 0 {
			t.Errorf("no mounted content route exercises %s", mode)
		}
	}
	t.Logf("%d mounted keyed content routes; replay modes %v", len(keyed), modes)
	lanes := contentLanes(t, keyed)
	for _, lane := range slices.Sorted(maps.Keys(lanes)) {
		t.Run(lane, func(t *testing.T) {
			t.Parallel()
			tour, steps := newRouteTour(t), tourSteps()
			for _, route := range lanes[lane] {
				t.Run(route.Method+" "+route.Pattern, func(t *testing.T) {
					if route.Pattern == "/api/v1/projects/{key}/results" {
						keyedReplaySpecResult(t)
						return
					}
					keyedReplayOfRoute(t, tour, steps, route)
				})
			}
		})
	}
}

func keyedReplayOfRoute(t *testing.T, tour *routeTour, steps []tourStep, route apiRoute) {
	t.Helper()
	step, found := keyedReplayStep(route, steps)
	if !found {
		t.Fatalf("mounted keyed content route has no positive replay fixture: %s %s", route.Method, route.Pattern)
	}
	request := compatibilityStepSetup(t, step)(t, tour)
	if request.As.Cookie != nil {
		restoreIdentity := compatibilityCommandSignIn(tour)
		defer restoreIdentity()
	}
	request = keyedReplayLegacyRequest(t, tour, route, request)
	key := "visibility-" + uuid.NewString()
	var missingPlan *httptest.ResponseRecorder
	if route.Pattern == "/api/v2/going-runs/{id}/plan-review" {
		created := tour.send(t, tour.requireMounted(t, http.MethodPost, "/going-runs"),
			tourRequest{Body: goingRunInput{Words: "A run without a proposed plan"}, As: request.As}, "")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the owned run without a plan: %d %s", created.Code, created.Body)
		}
		missing := request
		missing.Path = map[string]string{"id": decodeBody[struct{ ID string }](t, created).ID}
		missingPlan = tour.send(t, route, missing, key+"-missing-plan")
		if code, _ := refusalOf(t, missingPlan); missingPlan.Code != http.StatusNotFound || code != "GOING_PLAN_NOT_FOUND" {
			t.Fatalf("review the owned run without a plan: %d %s", missingPlan.Code, missingPlan.Body)
		}
		missingPlan.Header().Set(contracts.IdempotencyKeyHeader, key)
	}
	first := tour.send(t, route, request, key)
	if first.Code != step.Status {
		t.Fatalf("initial keyed write: %d %s, want %d", first.Code, first.Body, step.Status)
	}
	before := keyedReplayRowCounts(t, tour)
	authorized := tour.send(t, route, request, key)
	keyedReplayCurrentAnswer(t, tour, route, first, authorized, step.ReplayMoves)
	keyedReplaySameCounts(t, tour, before)
	restore := keyedReplayRevoke(t, tour)
	defer restore()
	before = keyedReplayRowCounts(t, tour)
	hidden := tour.send(t, route, request, key)
	if hidden.Code >= http.StatusInternalServerError {
		t.Fatalf("retry after revoke: %d %s", hidden.Code, hidden.Body)
	}
	if hidden.Code < http.StatusBadRequest {
		if !replayed(hidden) {
			t.Fatalf("the retry ran instead of replaying: %d %s", hidden.Code, hidden.Body)
		}
		if keyedReplayWithheld(hidden) {
			keyedReplayRequireWithheld(t, first, hidden)
		} else {
			keyedReplayVisibleAnswer(t, tour, route, request, first, hidden)
		}
	} else {
		keyedReplayNoPrivateAnswer(t, first, hidden, keyedReplayMissingTwin(t, tour, route, request, key, missingPlan, hidden))
	}
	keyedReplaySameCounts(t, tour, before)
	if hidden.Code == http.StatusNotFound && (route.ProjectOf != projectPathNone || route.Pattern == "/api/v2/me/marks/{kind}/{id}") {
		freshKey := key + "-hidden-path"
		fresh := tour.send(t, route, request, freshKey)
		if fresh.Code != hidden.Code || !bytes.Equal(fresh.Body.Bytes(), hidden.Body.Bytes()) {
			t.Fatalf("hidden keyed replay differs from a fresh hidden request: replay=%d %s fresh=%d %s", hidden.Code, hidden.Body, fresh.Code, fresh.Body)
		}
		var claims int
		if err := tour.database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key = $1`, freshKey).Scan(&claims); err != nil {
			t.Fatal(err)
		}
		if claims != 0 {
			t.Fatalf("the hidden path claimed %d keys", claims)
		}
		keyedReplaySameCounts(t, tour, before)
	}
	restore()
	authorized = tour.send(t, route, request, key)
	keyedReplayCurrentAnswer(t, tour, route, first, authorized, step.ReplayMoves)
	keyedReplaySameCounts(t, tour, before)
	if route.Replay != nil && committedAt(t, tour.database, key) {
		loseAnswer(t, tour.database, key)
		restoreRecovery := keyedReplayRevoke(t, tour)
		beforeRecovery := keyedReplayRowCounts(t, tour)
		recoveredHidden := tour.send(t, route, request, key)
		if recoveredHidden.Code < http.StatusBadRequest {
			if !replayed(recoveredHidden) {
				t.Fatalf("lost-answer retry ran instead of replaying: %d %s", recoveredHidden.Code, recoveredHidden.Body)
			}
			keyedReplayVisibleAnswer(t, tour, route, request, first, recoveredHidden)
		}
		if hidden.Code >= http.StatusBadRequest {
			if recoveredHidden.Code != hidden.Code {
				t.Fatalf("lost-answer recovery changed a revoked write's refusal: %d %s, want %d %s", recoveredHidden.Code, recoveredHidden.Body, hidden.Code, hidden.Body)
			}
			keyedReplayNoPrivateAnswer(t, first, recoveredHidden, keyedReplayMissingTwin(t, tour, route, request, key, missingPlan, recoveredHidden))
		}
		keyedReplaySameCounts(t, tour, beforeRecovery)
		restoreRecovery()
		recovered := tour.send(t, route, request, key)
		if recovered.Code != first.Code || !replayed(recovered) {
			t.Fatalf("authorized lost-answer recovery: %d %s, want replayed %d", recovered.Code, recovered.Body, first.Code)
		}
		keyedReplaySameCounts(t, tour, beforeRecovery)
	}
}

func TestARemovedDocumentReplaysOnlyItsCommittedKey(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	route := tour.requireMounted(t, http.MethodDelete, "/artifacts/{id}")
	issue := tour.issue(t)
	seedExec(t, tour.database, "make another project private", `update projects set visibility = 'private', owner = 'bob' where key = $1`, tour.project(t))
	document := emptyDocument(t, tour.handler, issue.Key, "Removed keyed notes")
	awaitSettled(t, tour.database, document.ID)
	request := tourRequest{Path: map[string]string{"id": document.ID[:8]}, As: tourPerson("alice")}
	key := "removed-" + uuid.NewString()
	first := tour.send(t, route, request, key)
	if first.Code != http.StatusNoContent || first.Body.Len() != 0 || replayed(first) {
		t.Fatalf("remove the document: %d %s replayed=%v", first.Code, first.Body, replayed(first))
	}
	before := keyedReplayRowCounts(t, tour)
	keyedReplaySameAnswer(t, first, tour.send(t, route, request, key), nil)
	keyedReplaySameCounts(t, tour, before)
	for _, wrong := range []struct {
		name, key string
		change    func(tourRequest) tourRequest
		status    int
	}{
		{"new key", key + "-new", func(r tourRequest) tourRequest { return r }, http.StatusNotFound},
		{"other caller", key, func(r tourRequest) tourRequest { r.As = tourPerson("bob"); return r }, http.StatusNotFound},
		{"other original path", key, func(r tourRequest) tourRequest { r.Path = map[string]string{"id": document.ID}; return r }, http.StatusNotFound},
		{"different body", key, func(r tourRequest) tourRequest { r.Body = map[string]any{}; return r }, http.StatusUnprocessableEntity},
		{"invalid body", key, func(r tourRequest) tourRequest { r.Body = map[string]any{"actor": "not an actor"}; return r }, http.StatusBadRequest},
	} {
		t.Run(wrong.name, func(t *testing.T) {
			response := tour.send(t, route, wrong.change(request), wrong.key)
			if response.Code != wrong.status || replayed(response) {
				t.Fatalf("refused removal replay: %d %s replayed=%v, want %d without replay", response.Code, response.Body, replayed(response), wrong.status)
			}
			keyedReplaySameCounts(t, tour, before)
		})
	}
	restore := keyedReplayRevoke(t, tour)
	hiddenCounts := keyedReplayRowCounts(t, tour)
	hidden := tour.send(t, route, request, key)
	fresh := tour.send(t, route, request, key+"-hidden")
	if hidden.Code != http.StatusNotFound || fresh.Code != hidden.Code || !bytes.Equal(hidden.Body.Bytes(), fresh.Body.Bytes()) {
		t.Fatalf("hidden removal replay differs from a missing request: replay=%d %s fresh=%d %s", hidden.Code, hidden.Body, fresh.Code, fresh.Body)
	}
	keyedReplaySameCounts(t, tour, hiddenCounts)
	restore()
	keyedReplaySameAnswer(t, first, tour.send(t, route, request, key), nil)
}

func TestARemovedDocumentReplayMarkerCannotAuthorizeChangedState(t *testing.T) {
	t.Parallel()
	for _, change := range []struct{ name, sql string }{
		{"removed key", `delete from request_keys where idempotency_key = $1`},
		{"expired key", `update request_keys set created_at = now() - interval '25 hours' where idempotency_key = $1`},
		{"uncommitted key", `update request_keys set committed_at = null where idempotency_key = $1`},
		{"changed digest", `update request_keys set request_digest = 'changed' where idempotency_key = $1`},
		{"reappeared source", `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			select source_id::uuid, (select key from issues order by key limit 1), subject_project,
			       'reappeared-notes', 'Reappeared notes', 'doc', '{"kind":"user","id":"alice"}'::jsonb
			from request_keys where idempotency_key = $1`},
	} {
		t.Run(change.name, func(t *testing.T) {
			tour := newRouteTour(t)
			route := tour.requireMounted(t, http.MethodDelete, "/artifacts/{id}")
			seedExec(t, tour.database, "make another project private", `update projects set visibility = 'private', owner = 'bob' where key = $1`, tour.project(t))
			document := emptyDocument(t, tour.handler, tour.issue(t).Key, "Removed marker notes")
			awaitSettled(t, tour.database, document.ID)
			request := tourRequest{Path: map[string]string{"id": document.ID}, As: tourPerson("alice")}
			key := "marker-" + uuid.NewString()
			first := tour.send(t, route, request, key)
			if first.Code != http.StatusNoContent {
				t.Fatalf("remove the marker's document: %d %s", first.Code, first.Body)
			}
			awaitBackgroundWrites(t, tour.served)
			awaitRelayAndOutboxIdle(t, tour.database)
			var response *httptest.ResponseRecorder
			tour.served.routeContext(withMountedRoute(route, loneCRWarner{}, func(_ http.ResponseWriter, r *http.Request) {
				r = withAdmittedCaller(t, tour.served, r)
				for name, value := range request.Path {
					r.SetPathValue(name, value)
				}
				r, err := tour.served.prepareRemovedArtifactReplay(r)
				if err != nil {
					t.Fatal(err)
				}
				removed, found := r.Context().Value(removedArtifactReplayKey{}).(removedArtifactReplay)
				if !found {
					t.Fatal("the committed removal did not prepare its replay marker")
				}
				seedExec(t, tour.database, change.name, change.sql, key)
				before := keyedReplayRowCounts(t, tour)
				response = httptest.NewRecorder()
				tour.served.answerRemovedArtifactReplay(response, r, removed)
				keyedReplaySameCounts(t, tour, before)
			}))(httptest.NewRecorder(), tour.request(t, route, request, key))
			want := http.StatusNotFound
			if change.name == "changed digest" {
				want = http.StatusUnprocessableEntity
			}
			if response.Code != want || replayed(response) {
				t.Fatalf("changed marker state: %d %s replayed=%v, want %d without mutation", response.Code, response.Body, replayed(response), want)
			}
		})
	}
}

func keyedReplaySameAnswer(t *testing.T, first, replay *httptest.ResponseRecorder, volatile []string) {
	t.Helper()
	if replay.Code != first.Code || !replayed(replay) {
		t.Fatalf("authorized replay: %d %s, want replayed %d %s", replay.Code, replay.Body, first.Code, first.Body)
	}
	if bytes.Equal(first.Body.Bytes(), replay.Body.Bytes()) {
		return
	}
	if !jsonEqual(t, withoutMembers(t, replay.Body.Bytes(), volatile), string(withoutMembers(t, first.Body.Bytes(), volatile))) {
		t.Fatalf("authorized replay changed its answer: first=%s replay=%s", first.Body, replay.Body)
	}
}

func keyedReplayCurrentAnswer(t *testing.T, tour *routeTour, route apiRoute, first, replay *httptest.ResponseRecorder, volatile []string) {
	t.Helper()
	var original, current map[string]json.RawMessage
	_ = json.Unmarshal(first.Body.Bytes(), &original)
	_ = json.Unmarshal(replay.Body.Bytes(), &current)
	var message string
	_ = json.Unmarshal(original["id"], &message)
	path := strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2")
	if message != "" && (path == "/agents/{session_id}/messages" || path == "/issues/{key}/messages" ||
		path == "/messages/{id}" && route.Method == http.MethodPatch) {
		var deliveries []json.RawMessage
		if err := json.Unmarshal(current["deliveries"], &deliveries); err != nil {
			t.Fatalf("read current message deliveries: %v", err)
		}
		var count int
		if err := tour.database.Pool.QueryRow(t.Context(), `select count(*) from message_deliveries where message_id = $1`, message).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if len(deliveries) != count {
			t.Fatalf("replay returned %d deliveries, want the message's %d current attempts", len(deliveries), count)
		}
		attempts := make(map[int]bool, len(deliveries))
		for _, raw := range deliveries {
			var identity struct {
				MessageID string `json:"message_id"`
				Attempt   int    `json:"attempt"`
			}
			if err := json.Unmarshal(raw, &identity); err != nil || identity.MessageID != message {
				t.Fatalf("replay returned another message's delivery: %s (%v)", raw, err)
			}
			if attempts[identity.Attempt] {
				t.Fatalf("replay repeated delivery attempt %d", identity.Attempt)
			}
			attempts[identity.Attempt] = true
			stored := readMessageDelivery(t, tour.database, message, identity.Attempt)
			stored.CreatedAt = stored.CreatedAt.UTC()
			if stored.AcceptedAt != nil {
				at := stored.AcceptedAt.UTC()
				stored.AcceptedAt = &at
			}
			if stored.WithdrawnAt != nil {
				at := stored.WithdrawnAt.UTC()
				stored.WithdrawnAt = &at
			}
			want, err := json.Marshal(stored)
			if err != nil {
				t.Fatal(err)
			}
			if !jsonEqual(t, raw, string(want)) {
				t.Errorf("replay delivery differs from its current attempt: got=%s want=%s", raw, want)
			}
		}
		volatile = append(append([]string(nil), volatile...), "deliveries")
	}
	keyedReplaySameAnswer(t, first, replay, volatile)
}

func keyedReplayMissingTwin(t *testing.T, tour *routeTour, route apiRoute, request tourRequest, key string, prepared, refused *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	if refused.Code != http.StatusNotFound && !(refused.Code == http.StatusForbidden && route.Scope == scopeProject && request.As.Broker != nil) {
		return nil
	}
	if prepared != nil {
		keyedReplaySameMissingAnswer(t, refused, prepared)
		return prepared
	}
	twin := request
	twin.Path = maps.Clone(request.Path)
	param, missing := "id", uuid.NewString()
	switch route.ProjectOf {
	case projectPathIssue:
		param = "key"
		project, _, _ := strings.Cut(request.Path[param], "-")
		missing = project + "-2147483647"
	case projectPathProject:
		param, missing = "key", "MISSING"+strings.ToUpper(uuid.NewString()[:8])
	}
	if route.Pattern == "/api/v2/me/marks/{kind}/{id}" && request.Path["kind"] == "issue" {
		project, _, _ := strings.Cut(request.Path["id"], "-")
		missing = project + "-2147483647"
	}
	original := request.Path[param]
	if original == "" {
		return nil
	}
	twin.Path[param] = missing
	twinKey := "missing-" + uuid.NewString()
	answer := tour.send(t, route, twin, twinKey)
	var claims int
	if err := tour.database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key = $1`, twinKey).Scan(&claims); err != nil {
		t.Fatal(err)
	}
	if claims != 0 {
		t.Errorf("the genuinely missing path twin claimed %d keys", claims)
	}
	normalized := httptest.NewRecorder()
	normalized.Code = answer.Code
	for name, values := range answer.Header() {
		for _, value := range values {
			if strings.EqualFold(name, contracts.IdempotencyKeyHeader) && value == twinKey {
				value = key
			}
			normalized.Header().Add(name, strings.ReplaceAll(value, missing, original))
		}
	}
	_, _ = normalized.Body.WriteString(strings.ReplaceAll(answer.Body.String(), missing, original))
	keyedReplaySameMissingAnswer(t, refused, normalized)
	return normalized
}

func keyedReplaySameMissingAnswer(t *testing.T, refused, missing *httptest.ResponseRecorder) {
	t.Helper()
	if missing.Code != refused.Code || missing.Body.String() != refused.Body.String() ||
		!reflect.DeepEqual(keyedReplayHeaders(missing.Header()), keyedReplayHeaders(refused.Header())) {
		t.Errorf("hidden replay differs from its genuinely missing target twin: replay=%d headers=%v body=%s missing=%d headers=%v body=%s",
			refused.Code, refused.Header(), refused.Body, missing.Code, missing.Header(), missing.Body)
	}
}

func keyedReplayWithheld(replay *httptest.ResponseRecorder) bool {
	var answer struct {
		Code string `json:"code"`
	}
	return replayed(replay) && json.Unmarshal(replay.Body.Bytes(), &answer) == nil && answer.Code == contracts.IdempotencyAnswerNotKept
}

// The caller saw first, so its repeat keeps that status. A refusal in its place would say that nothing was
// written, and the caller would write again.
func keyedReplayRequireWithheld(t *testing.T, first, replay *httptest.ResponseRecorder) {
	t.Helper()
	if replay.Code != first.Code || !keyedReplayWithheld(replay) {
		t.Fatalf("the repeat of a hidden or missing row: %d replayed=%t %s, want %d %s", replay.Code, replayed(replay), replay.Body, first.Code, contracts.IdempotencyAnswerNotKept)
	}
	keyedReplayNoPrivateAnswer(t, first, replay, nil)
}

func TestARepeatedIssueCreateKeepsItsAnswerUntilAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour})
			seedMember(t, rig.database, rig.deps, "bob", "full", "")
			send := func(project, name string) *httptest.ResponseRecorder {
				return keyedRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/issues",
					map[string]any{"project": project, "title": "The " + name + " issue", "force": true}, "bob", "create-"+name)
			}
			hidden, gone, refused := send(privateTestProject, "hidden"), send(brokerTestProject, "gone"), send(brokerTestProject, "refused")
			for _, first := range []*httptest.ResponseRecorder{hidden, gone, refused} {
				requireTaken(t, "file an issue under a key", first, http.StatusCreated)
			}
			keyOf := func(first *httptest.ResponseRecorder) string {
				return decodeBody[struct {
					Key string `json:"key"`
				}](t, first).Key
			}
			graphStoredRestamp(t, rig.database, `delete from issues where key = $1`, keyOf(gone))
			refusal := httptest.NewRecorder()
			WriteJSON(refusal, http.StatusConflict, issueDuplicateError{Code: apicode.PossibleDuplicate.Name(), Error: "possible duplicate of " + keyOf(hidden)})
			seedExec(t, rig.database, "keep a refusal that names the issue to hide",
				`update request_keys set status = $1, response = $2 where idempotency_key = 'create-refused'`, refusal.Code, refusal.Body.Bytes())
			issues := func() int64 { return countRows(t, rig.database, `select count(*) from issues`) }
			before := issues()

			volatile := []string{"write_recipients"}
			keyedReplaySameAnswer(t, hidden, send(privateTestProject, "hidden"), volatile)
			keyedReplaySameAnswer(t, gone, send(brokerTestProject, "gone"), volatile)
			keyedReplaySameAnswer(t, refusal, send(brokerTestProject, "refused"), nil)

			rig.makePrivate(t)
			hiddenAgain, goneAgain, refusedAgain := send(privateTestProject, "hidden"), send(brokerTestProject, "gone"), send(brokerTestProject, "refused")
			keyedReplayRequireWithheld(t, hidden, hiddenAgain)
			keyedReplayRequireWithheld(t, gone, goneAgain)
			goneAgain.Header().Set(contracts.IdempotencyKeyHeader, "create-hidden")
			keyedReplaySameMissingAnswer(t, hiddenAgain, goneAgain)
			if code, text := refusalOf(t, refusedAgain); refusedAgain.Code != http.StatusConflict || code != apicode.PossibleDuplicate.Name() || text != keptRefusalWithheld || !replayed(refusedAgain) {
				t.Errorf("the refusal that names the hidden issue: %d replayed=%t %s, want its status and code alone", refusedAgain.Code, replayed(refusedAgain), refusedAgain.Body)
			}
			if after := issues(); after != before {
				t.Errorf("the repeats brought the issues from %d to %d", before, after)
			}
		})
	}
}

func TestARereadKeepsTheFirstAnswersHeadersAtAnySize(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	issue := rig.issue(t, brokerTestProject, "An issue whose comment grows", nil)
	comment := createdID(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A comment."}, "bob"))
	const key = "edit-that-grows"
	edit := func() *httptest.ResponseRecorder {
		return keyedRequest(t, rig.handler, http.MethodPatch, "/api/v1/comments/"+comment, map[string]any{"body": "An edited comment."}, "bob", key)
	}
	requireTaken(t, "edit the comment under a key", edit(), http.StatusOK)
	seedExec(t, rig.database, "keep a header that only the first answer had",
		`update request_keys set headers = headers || '{"X-First-Answer": ["kept"]}' where idempotency_key = $1`, key)
	for _, private := range []bool{false, true} {
		if private {
			rig.makePrivate(t)
		}
		for _, size := range []int{100, keyedAnswerKept + 1} {
			t.Run(fmt.Sprintf("private=%t/%d", private, size), func(t *testing.T) {
				graphStoredRestamp(t, rig.database, `update comments set body = repeat('x', $2::integer) where id = $1::uuid`, comment, size)
				again := edit()
				if again.Code != http.StatusOK || !replayed(again) || again.Header().Get("X-First-Answer") != "kept" {
					t.Errorf("the repeat: %d replayed=%t headers=%v, want 200 with the first answer's headers", again.Code, replayed(again), again.Header())
				}
				if !strings.Contains(again.Body.String(), strings.Repeat("x", size)) {
					t.Errorf("the repeat has %d bytes, want the comment as it stands", again.Body.Len())
				}
			})
		}
	}
}

func keyedReplayHeaders(headers http.Header) http.Header {
	normalized := headers.Clone()
	var vary []string
	for _, value := range normalized.Values("Vary") {
		for _, field := range strings.Split(value, ",") {
			if field = strings.TrimSpace(field); field != "" {
				vary = append(vary, strings.ToLower(field))
			}
		}
	}
	if len(vary) != 0 {
		slices.Sort(vary)
		normalized["Vary"] = []string{strings.Join(slices.Compact(vary), ",")}
	}
	return normalized
}

func keyedReplayNoPrivateAnswer(t *testing.T, first, refused, missing *httptest.ResponseRecorder) {
	t.Helper()
	var root map[string]json.RawMessage
	_ = json.Unmarshal(first.Body.Bytes(), &root)
	for _, name := range []string{"id", "key", "body", "question", "title", "words", "artifact_id", "issue_key"} {
		var marker string
		if json.Unmarshal(root[name], &marker) == nil && marker != "" &&
			(strings.Contains(refused.Body.String(), marker) && (missing == nil || !strings.Contains(missing.Body.String(), marker)) ||
				strings.Contains(fmt.Sprint(refused.Header()), marker) && (missing == nil || !strings.Contains(fmt.Sprint(missing.Header()), marker))) {
			t.Errorf("withheld answer disclosed %s %q: headers=%v body=%s", name, marker, refused.Header(), refused.Body)
		}
	}
	for _, header := range []string{"Location", "ETag"} {
		if first.Header().Get(header) != "" && refused.Header().Get(header) == first.Header().Get(header) {
			t.Errorf("withheld answer retained its %s header", header)
		}
	}
	var answer, absent map[string]json.RawMessage
	_ = json.Unmarshal(refused.Body.Bytes(), &answer)
	if missing != nil {
		_ = json.Unmarshal(missing.Body.Bytes(), &absent)
	}
	for _, name := range []string{"recovery", "changed", "pointChanged", "pointMoved", "write_recipients"} {
		if value, found := answer[name]; found && !bytes.Equal(value, absent[name]) {
			t.Errorf("withheld answer returned stored %s: %s", name, refused.Body)
		}
	}
}

func keyedReplayRowCounts(t *testing.T, tour *routeTour) map[string]int {
	t.Helper()
	awaitNoSettlementPending(t, tour.database)
	awaitBackgroundWrites(t, tour.served)
	awaitRelayAndOutboxIdle(t, tour.database)
	rows, err := tour.database.Pool.Query(t.Context(), `select tablename from pg_tables
		where schemaname = 'public' and tablename not in ('duty_holds', 'dpop_proofs', 'session_owners')
		order by tablename`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(tables) == 0 {
		t.Fatal("the schema has no tables to count")
	}
	statements := make([]string, len(tables))
	for index, table := range tables {
		statements[index] = `(select count(*) from ` + pgx.Identifier{table}.Sanitize() + `)`
	}
	var values []int64
	if err := tour.database.Pool.QueryRow(t.Context(), "select array["+strings.Join(statements, ",")+"]").Scan(&values); err != nil {
		t.Fatal(err)
	}
	counts := make(map[string]int, len(tables))
	for index, table := range tables {
		counts[table] = int(values[index])
	}
	return counts
}

func keyedReplaySameCounts(t *testing.T, tour *routeTour, before map[string]int) {
	t.Helper()
	for table, count := range keyedReplayRowCounts(t, tour) {
		if count != before[table] {
			t.Errorf("keyed retry changed %s from %d rows to %d", table, before[table], count)
		}
	}
}

func keyedReplayRevoke(t *testing.T, tour *routeTour) func() {
	t.Helper()
	var projects []byte
	if err := tour.database.Pool.QueryRow(t.Context(), `select coalesce(jsonb_agg(jsonb_build_object('key', key, 'owner', owner, 'visibility', visibility)), '[]') from projects`).Scan(&projects); err != nil {
		t.Fatal(err)
	}
	seedExec(t, tour.database, "revoke the writer's project access", `update projects set owner = 'bob', visibility = 'private'`)
	seedMember(t, tour.database, tour.served.deps, "alice", "restricted", "")
	restored := false
	return func() {
		if restored {
			return
		}
		restored = true
		seedExec(t, tour.database, "restore the writer's project access", `update projects p set owner = original.owner, visibility = original.visibility
			from jsonb_to_recordset($1::jsonb) original(key text, owner text, visibility text) where p.key = original.key`, projects)
		seedMember(t, tour.database, tour.served.deps, "alice", "full", "")
	}
}

func keyedReplayStep(route apiRoute, steps []tourStep) (tourStep, bool) {
	path := strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2")
	method, target, name := route.Method, path, ""
	if route.Version == apiV1 && route.Successor.Pattern != "" {
		method, target = route.Successor.Method, route.Successor.Pattern
	}
	switch {
	case route.Version == apiV1 && path == "/issues/{key}/status-change":
		return tourStep{Status: route.Shape.Status, Setup: compatibilityExtraSetup(route)}, true
	case strings.HasPrefix(path, "/me/inbox/"), path == "/artifacts/{id}/blocks/{block_id}/keep" || strings.HasSuffix(path, "/premortem-convert"):
		return keyedReplayExtraStep(route)
	case path == "/projects/{key}/artifacts/{slug}/edits" || path == "/projects/{key}/artifacts/{slug}/versions":
		step, found := keyedReplayStep(apiRoute{routeRow: routeRow{Method: route.Method, Pattern: "/api/v2" + target}, Version: apiV2}, steps)
		if found {
			step.Setup = func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"id": tour.document(t)}, Body: map[string]any{"summary": "A keyed project document version."}, As: tourPerson("alice")}
			}
			if strings.HasSuffix(path, "/edits") {
				step.Setup = func(t *testing.T, tour *routeTour) tourRequest {
					return tourRequest{Path: map[string]string{"id": tour.document(t)}, Body: map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A keyed project document edit."}}}, As: tourPerson("alice")}
				}
			}
		}
		return step, found
	case path == "/projects/{key}/architecture-sources/{owner}/{repo}/sync":
		method, target = http.MethodPost, "/projects/{key}/architecture-syncs"
	case strings.HasSuffix(path, "/comments/{id}/resolve"):
		method, target, name = http.MethodPut, "/comments/{id}/state", "resolved"
	case strings.HasSuffix(path, "/comments/{id}/reopen"):
		method, target, name = http.MethodPut, "/comments/{id}/state", "open"
	case strings.HasSuffix(path, "/comments/{id}/accept"):
		method, target, name = http.MethodPut, "/comments/{id}/state", "accepted"
	case strings.HasSuffix(path, "/comments/{id}/reject"):
		method, target, name = http.MethodPut, "/comments/{id}/state", "rejected"
	case strings.HasSuffix(path, "/asks/{id}/answer"):
		method, target, name = http.MethodPut, "/asks/{id}/state", "answered"
	case strings.HasSuffix(path, "/asks/{id}/resolve"):
		method, target, name = http.MethodPut, "/asks/{id}/state", "resolved"
	case strings.HasSuffix(path, "/asks/{id}/decline"):
		method, target, name = http.MethodPut, "/asks/{id}/state", "declined"
	case path == "/me/marks/{kind}/{id}":
		name = "issue"
	}
	for _, step := range steps {
		if step.Method == method && step.Pattern == target && (name == "" || step.Name == name) && step.Status >= 200 && step.Status < 300 {
			if path == "/results/{id}/retract" {
				step.Status = http.StatusCreated
			}
			if path == "/asks/{id}" && route.Method == http.MethodPatch && route.Version == apiV1 {
				step.Setup = func(t *testing.T, tour *routeTour) tourRequest {
					return tourRequest{Path: map[string]string{"id": tour.ask(t, tour.issue(t))},
						Body: map[string]any{"question": "Which way does the keyed replay go?", "urgency": "high"}, As: tourPerson("alice")}
				}
			}
			return step, true
		}
	}
	if method == http.MethodPost && target == "/artifacts/{id}/restores" {
		for _, step := range steps {
			if step.Method == method && step.Pattern == target {
				return step, true
			}
		}
	}
	return keyedReplayExtraStep(route)
}

func keyedReplayLegacyRequest(t *testing.T, tour *routeTour, route apiRoute, request tourRequest) tourRequest {
	t.Helper()
	if route.Version != apiV1 {
		return request
	}
	request.Path = maps.Clone(request.Path)
	switch route.Pattern {
	case "/api/v1/asks/{id}/answer", "/api/v1/asks/{id}/resolve", "/api/v1/asks/{id}/decline",
		"/api/v1/comments/{id}/resolve", "/api/v1/comments/{id}/reopen",
		"/api/v1/comments/{id}/accept", "/api/v1/comments/{id}/reject":
		if body, ok := request.Body.(map[string]any); ok {
			body = maps.Clone(body)
			if route.Pattern == "/api/v1/asks/{id}/resolve" {
				body["kind"] = body["state"]
			}
			delete(body, "state")
			request.Body = body
		}
	}
	if route.Pattern == "/api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync" {
		repo := request.Path["owner"] + "/" + request.Path["repo"]
		tour.github.answer(http.MethodGet, "/repos/"+repo+"/commits/main", func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Accept") == "application/vnd.github.sha" {
				w.Header().Set("Content-Type", "application/vnd.github.sha")
				_, _ = fmt.Fprint(w, shaOne)
				return
			}
			WriteJSON(w, http.StatusOK, map[string]string{"sha": shaOne})
		})
		for _, directory := range []string{".dispatch", ".dispatch/architecture"} {
			tour.github.answer(http.MethodGet, "/repos/"+repo+"/git/trees/"+shaOne+":"+directory,
				func(w http.ResponseWriter, _ *http.Request) {
					WriteJSON(w, http.StatusOK, map[string]any{"sha": shaOne, "truncated": false, "tree": []any{}})
				})
		}
	}
	if strings.Contains(route.Pattern, "/handoffs/{phase}") {
		request.Path["phase"] = "plan"
	}
	if strings.Contains(route.Pattern, "/versions/{number}/reviews") {
		request.Path["number"] = strconv.Itoa(tour.latestVersion(t, request.Path["id"]))
	}
	if strings.Contains(route.Pattern, "/artifacts/{slug}/") && !strings.HasSuffix(route.Pattern, "/premortem-convert") {
		id := request.Path["id"]
		var slug, issue, project string
		if err := tour.database.Pool.QueryRow(t.Context(), `select slug, coalesce(issue_key, ''), coalesce(project_key, '') from artifacts where id = $1`, id).Scan(&slug, &issue, &project); err != nil {
			t.Fatal(err)
		}
		request.Path["slug"] = slug
		if strings.Contains(route.Pattern, "/issues/{key}/") {
			request.Path["key"] = issue
		} else {
			request.Path["key"] = project
		}
	}
	return request
}

func keyedReplayExtraStep(route apiRoute) (tourStep, bool) {
	path := strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2")
	if strings.HasPrefix(path, "/me/inbox/") {
		return tourStep{Status: http.StatusOK, Setup: func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			tour.comment(t, issue)
			body := map[string]any{"issue": issue.Key}
			if strings.Contains(path, "dismiss") {
				body["dismiss_through"] = time.Now().UTC().Format(time.RFC3339Nano)
			} else {
				body["read_through"] = time.Now().UTC().Format(time.RFC3339Nano)
			}
			if strings.Contains(path, "by-type") {
				body["type"] = []string{"comment"}
			}
			return tourRequest{Body: body, As: tourPerson("alice")}
		}}, true
	}
	if strings.Contains(path, "/artifacts/{slug}/premortem-convert") {
		return tourStep{Status: http.StatusOK, Setup: func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			document := tour.issueDocument(t, issue.Key, "replay-premortem.md", readPremortemCapture(t).Document.Markdown)
			entries := make([]PremortemEntry, 11)
			for i := range entries {
				entries[i] = PremortemEntry{Risk: i, Checks: []string{}, Reason: "No check is claimed for this risk."}
			}
			return tourRequest{Path: map[string]string{"key": issue.Key, "slug": document.Slug}, Body: map[string]any{"prevented_by": entries}, As: tourPerson("alice")}
		}}, true
	}
	if strings.HasSuffix(path, "/artifacts/{id}/blocks/{block_id}/keep") {
		return tourStep{Status: http.StatusOK, Setup: func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			block, sum := tour.decision(t, issue)
			var id string
			if err := tour.database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and name = 'choices.md'`, issue.Key).Scan(&id); err != nil {
				t.Fatal(err)
			}
			return tourRequest{Path: map[string]string{"id": id, "block_id": block}, Body: map[string]any{"text_sha256": sum}, As: tourPerson("alice")}
		}}, true
	}
	return tourStep{}, false
}

func keyedReplaySpecResult(t *testing.T) {
	t.Helper()
	rig := newSpecResultsRig(t)
	token := rig.token(nil)
	key := "spec-result-replay"
	send := func(token string) *httptest.ResponseRecorder {
		request := rig.caller.presenting(t, http.MethodPost, "/api/v1/projects/"+specResultsProject+"/results", token, passOf(probeCheck))
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.serve(request)
	}
	first := send(token)
	requireTaken(t, "record the keyed CI result", first, http.StatusCreated)
	if stored := rig.stored(t); stored != 1 {
		t.Fatalf("the first write stored %d results, want one", stored)
	}
	keyedReplaySameAnswer(t, first, send(token), nil)
	other := rig.token(func(answer *ciphertoken.Introspection) { answer.Projects = []string{"OTHER"} })
	refused := send(other)
	requireTaken(t, "a CI credential that lost the project cannot replay its result", refused, http.StatusForbidden)
	keyedReplayNoPrivateAnswer(t, first, refused, nil)
	keyedReplaySameAnswer(t, first, send(token), nil)
	if stored := rig.stored(t); stored != 1 {
		t.Fatalf("the retries stored %d results, want one", stored)
	}
}

var keyedReplayIdentity = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9_.:@-]*`)

func keyedReplayVisibleAnswer(t *testing.T, tour *routeTour, route apiRoute, request tourRequest, first, replay *httptest.ResponseRecorder) {
	t.Helper()
	var original, current any
	if len(first.Body.Bytes()) != 0 {
		if err := json.Unmarshal(first.Body.Bytes(), &original); err != nil {
			t.Fatalf("decode the original answer for authorization: %v", err)
		}
	}
	if len(replay.Body.Bytes()) != 0 {
		if err := json.Unmarshal(replay.Body.Bytes(), &current); err != nil {
			t.Fatalf("decode the replay for authorization: %v", err)
		}
	}
	stringsOf := func(value any) []string {
		var values []string
		var visit func(any)
		visit = func(value any) {
			switch value := value.(type) {
			case string:
				values = append(values, value)
			case []any:
				for _, item := range value {
					visit(item)
				}
			case map[string]any:
				for _, item := range value {
					visit(item)
				}
			case map[string]string:
				for _, item := range value {
					values = append(values, item)
				}
			}
		}
		visit(value)
		return values
	}
	sending := tour.request(t, route, request, "")
	exposed := stringsOf(current)
	for _, values := range replay.Header() {
		exposed = append(exposed, values...)
	}
	input := append(stringsOf(request.Body), sending.URL.Path)
	input = append(input, stringsOf(request.Path)...)
	candidates := map[string]bool{}
	for _, value := range append(append(stringsOf(original), exposed...), input...) {
		candidates[value] = true
		for _, identity := range keyedReplayIdentity.FindAllString(value, -1) {
			candidates[identity] = true
		}
	}
	identities := make([]string, 0, len(candidates))
	for identity := range candidates {
		identities = append(identities, identity)
	}
	denied := map[string]bool{}
	checked := 0
	tour.served.routeContext(func(_ http.ResponseWriter, r *http.Request) {
		r = withAdmittedCaller(t, tour.served, r)
		r, viewer, resolved, err := tour.served.requestViewerOf(r)
		if err != nil || !resolved {
			t.Fatalf("resolve the revoked caller for the authorization oracle: resolved=%v error=%v", resolved, err)
		}
		sees := viewer.Sees
		listed, scoped, err := tour.served.callerProject(r)
		if err != nil {
			t.Fatal(err)
		}
		if scoped {
			// A credential that lists a project writes there by its list, whatever its person sees (holdToSight).
			sees = append(slices.Clone(sees), listed)
		}
		ctx := store.WithViewer(r.Context(), store.Viewer{
			Sees: sees, Person: viewer.Person, Session: viewer.Session, HeldTo: viewer.HeldTo, Open: viewer.Open,
		})
		for _, source := range []struct{ table, column string }{
			{"projects", "key"}, {"issues", "key"}, {"artifacts", "id"}, {"artifact_reviews", "id"},
			{"asks", "id"}, {"comments", "id"}, {"messages", "id"}, {"broadcasts", "id"},
			{"definitions", "id"}, {"check_results", "id"}, {"spec_check_results", "id"},
			{"handoffs", "id"}, {"going_requests", "id"}, {"going_runs", "id"}, {"search_records", "id"},
		} {
			column := pgx.Identifier{source.column}.Sanitize()
			read := `select ` + column + `::text from ` + pgx.Identifier{source.table}.Sanitize() + ` where ` + column
			rows, err := tour.database.Pool.Query(t.Context(), read+`::text = any($1::text[])`, identities)
			if err != nil {
				t.Fatalf("read %s identities for the authorization oracle: %v", source.table, err)
			}
			stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			if len(stored) == 0 {
				continue
			}
			rows, err = tour.served.deps.Store.Pool.Query(ctx, read+` = any($1)`, stored)
			if err != nil {
				t.Fatalf("authorize %s under the revoked request role: %v", source.table, err)
			}
			visible, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			allowed := map[string]bool{}
			for _, identity := range visible {
				allowed[identity] = true
			}
			for _, identity := range stored {
				checked++
				if !allowed[identity] {
					denied[identity] = true
				}
			}
		}
		var eventIDs []int64
		var receipts func(any)
		receipts = func(value any) {
			switch value := value.(type) {
			case []any:
				for _, item := range value {
					receipts(item)
				}
			case map[string]any:
				for name, item := range value {
					if name == "event_ids" {
						if ids, ok := item.([]any); ok {
							for _, id := range ids {
								if number, ok := id.(float64); ok {
									eventIDs = append(eventIDs, int64(number))
								}
							}
						}
					}
					receipts(item)
				}
			}
		}
		receipts(current)
		for _, id := range eventIDs {
			var visible bool
			if err := tour.served.deps.Store.Pool.QueryRow(ctx, `select exists (select 1 from events where id = $1)`, id).Scan(&visible); err != nil {
				t.Fatal(err)
			}
			checked++
			if !visible {
				t.Errorf("successful replay exposed event receipt %d denied by current request RLS", id)
			}
		}
	})(httptest.NewRecorder(), sending)
	for _, value := range exposed {
		for _, identity := range keyedReplayIdentity.FindAllString(value, -1) {
			if denied[identity] {
				t.Errorf("successful replay exposed identity %q denied by current request RLS: %s", identity, value)
			}
		}
	}
	var privateText func(any)
	privateText = func(value any) {
		switch value := value.(type) {
		case []any:
			for _, item := range value {
				privateText(item)
			}
		case map[string]any:
			hidden := false
			for _, name := range []string{"id", "key", "issue_key", "artifact_id", "ask_id", "comment_id", "message_id", "project", "session_id"} {
				identity, _ := value[name].(string)
				hidden = hidden || denied[identity]
			}
			if hidden {
				for _, name := range []string{"body", "title", "name", "question", "words", "snippet", "quote", "href", "ref_key"} {
					if marker, ok := value[name].(string); ok && marker != "" {
						for _, text := range exposed {
							if strings.Contains(text, marker) {
								t.Errorf("successful replay retained hidden %s %q", name, marker)
							}
						}
					}
				}
			}
			for _, item := range value {
				privateText(item)
			}
		}
	}
	privateText(original)
	if counts, object := current.(map[string]any); object {
		for _, name := range []string{"updated", "marked", "dismissed"} {
			if count, ok := counts[name].(float64); ok && count > 0 && len(denied) != 0 {
				t.Errorf("successful replay retained %s=%v for targets hidden from the revoked viewer", name, count)
			}
		}
	}
	if len(denied) != 0 {
		for _, name := range []string{"ETag", "Location"} {
			if value := first.Header().Get(name); value != "" && replay.Header().Get(name) == value {
				t.Errorf("successful replay retained the unprojected %s header %q", name, value)
			}
		}
	}
	if checked == 0 {
		t.Fatalf("%s %s has no current row or receipt authorization proof for its successful replay", route.Method, route.Pattern)
	}
}
