package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func holdPlantedRefusal(t *testing.T, logged *logBuffer, route apiRoute, canary string, code apicode.Code,
	write func(w http.ResponseWriter, r *http.Request)) {
	t.Helper()
	from := len(logged.String())
	path := strings.NewReplacer("{key}", "PLNT-1", "{id}", uuid.NewString()).Replace(route.Pattern)
	response := httptest.NewRecorder()
	withMountedRoute(route, loneCRWarner{}, write)(response, httptest.NewRequest(route.Method, path, nil))
	name, status, _ := apirefusal.VersionPair(route.refusalForm(), code)
	answered, _ := refusalOf(t, response)
	if response.Code != status || answered != name || response.Header().Get("Content-Type") != route.refusalForm().ContentType() {
		t.Errorf("answered %d %s under %q, want %d %s under %s", response.Code, response.Body.String(),
			response.Header().Get("Content-Type"), status, name, route.refusalForm().ContentType())
	}
	if strings.Contains(response.Body.String(), canary) {
		t.Errorf("the refusal names the upstream's words: %s", response.Body.String())
	}
	logs := logged.String()[from:]
	if strings.Contains(logs, canary) {
		t.Errorf("the API's log names the upstream's words: %s", logs)
	}
	for _, field := range []string{"code=" + code.Name(), fmt.Sprintf("operation=%q", route.Method+" "+route.Pattern)} {
		if !strings.Contains(logs, field) {
			t.Errorf("the API's log lacks %s: %s", field, logs)
		}
	}
}

// A role-holder lookup that the Envoy listener fails is refused 503 ENVOY_UNAVAILABLE in
// Dispatch's own words on /api/v1 and /api/v2. The listener's reason reaches neither the answer
// nor the API's log, and the log records the code, the operation and the error's fields. Each
// lookup is held: the holder of a role and the successors of a session that a reply names
// (lookUpRoleHolderReply), and the holder of a role that a kept delivery names (keptRoleHolder).
//
//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestAListenerFailureOfARoleHolderLookupNamesNoneOfItsWords(t *testing.T) {
	const canary = "ghs_" + "canaryOfTheListenersFailure"
	var asked atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprintf(w, `{"error":%q}`, canary)
	}))
	testcleanup.Add(t, listener.Close)
	logged := captureDebugLog(t)
	s := directServer(Deps{Envoy: dispatchenvoy.New(listener.URL, dispatchenvoy.WithLogger(slog.New(slog.DiscardHandler)))})
	actor := model.Actor{Kind: "session", ID: "session-replier"}
	replaced := "session-replaced"
	lookups := []struct {
		name   string
		lookup func(ctx context.Context) error
	}{
		{"the holder of a role a reply names", func(ctx context.Context) error {
			_, err := s.lookUpRoleHolderReply(ctx, "role:planner", nil, actor, "")
			return err
		}},
		{"the successors of a session a reply names", func(ctx context.Context) error {
			_, err := s.lookUpRoleHolderReply(ctx, "session:"+replaced, &replaced, actor, "")
			return err
		}},
		{"the holder of a role a kept delivery names", func(ctx context.Context) error {
			_, err := s.keptRoleHolder(ctx, "role:planner")
			return err
		}},
	}
	for _, pattern := range []string{"/api/v1/messages/{id}", "/api/v2/messages/{id}"} {
		route := tableRoute(t, http.MethodGet+" "+pattern)
		for _, lookup := range lookups {
			t.Run(lookup.name+" on "+pattern, func(t *testing.T) {
				before := asked.Load()
				holdPlantedRefusal(t, logged, route, canary, apicode.EnvoyUnavailable, func(w http.ResponseWriter, r *http.Request) {
					s.writeHandlerError(w, r, lookup.lookup(r.Context()))
				})
				if asked.Load() == before {
					t.Error("the lookup never asked the listener, so this held nothing")
				}
			})
		}
	}
}

type plantedCIEvidence struct{ canary string }

func (p plantedCIEvidence) Read(context.Context, string, string) (cievents.Head, error) {
	return cievents.Head{}, errors.New("the CI record did not answer: " + p.canary)
}

// A result of a check CI proves, whose CI record cannot be read, is refused 409
// CHECK_PROVED_BY_CI in Dispatch's own words on /api/v1 and /api/v2. The record's error reaches
// neither the answer nor the API's log, and the log records the code, the operation and the
// error's fields.
//
//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestAnUnreadCIRecordOfAnAbsentJobResultNamesNoneOfItsWords(t *testing.T) {
	const canary = "ghs_" + "canaryOfAnUnreadCIRecord"
	logged := captureDebugLog(t)
	s := directServer(Deps{CIEvidence: plantedCIEvidence{canary: canary}})
	var check resolvedCheck
	check.BlockID, check.Attributes.CICheck = "c1", "test"
	subject := checkStateSubject{repo: "acme/widgets", head: strings.Repeat("ab", 20)}
	for _, pattern := range []string{"/api/v1/issues/{key}/results", "/api/v2/issues/{key}/results"} {
		t.Run(pattern, func(t *testing.T) {
			holdPlantedRefusal(t, logged, tableRoute(t, http.MethodPost+" "+pattern), canary, apicode.CheckProvedByCI,
				func(w http.ResponseWriter, r *http.Request) {
					s.writeHandlerError(w, r, s.requireCIAbsence(r.Context(), check, subject))
				})
		})
	}
}

// A test-hook call that no process answered is refused 503 TEST_HOOK_UNAVAILABLE naming what was
// not answered, and the failure's own words reach neither the answer nor the API's log, which
// records the code, the operation and the error's fields.
//
//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestAnUnansweredTestHookCallNamesNoneOfItsFailuresWords(t *testing.T) {
	const canary = "ghs_" + "canaryOfAnUnansweredTestHook"
	logged := captureDebugLog(t)
	var hook apiRoute
	for _, route := range readOnlyTable() {
		if strings.HasPrefix(route.Pattern, "/api/v2/_test/") {
			hook = route
			break
		}
	}
	if hook.Pattern == "" {
		t.Fatal("the route table holds no test hook")
	}
	holdPlantedRefusal(t, logged, hook, canary, apicode.TestHookUnavailable, func(w http.ResponseWriter, r *http.Request) {
		status, body := (&testHookFanout{}).unanswered(r.Context(), errors.New("closed pool: "+canary), "the call was not sent")
		apirefusal.Relay(w, status, body)
	})
}
