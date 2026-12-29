package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func holdPlantedRefusal(t *testing.T, logged *logBuffer, route apiRoute, canary, message string, code apicode.Code,
	write func(w http.ResponseWriter, r *http.Request)) {
	t.Helper()
	from := len(logged.String())
	path := strings.NewReplacer("{key}", "PLNT-1", "{id}", uuid.NewString()).Replace(route.Pattern)
	response := httptest.NewRecorder()
	withMountedRoute(route, loneCRWarner{}, write)(response, httptest.NewRequest(route.Method, path, nil))
	name, status, _ := apirefusal.VersionPair(route.refusalForm(), code)
	wire := code.Name()
	if code.IsServer() {
		name, status, wire = code.ServerName(), code.ServerStatus(), code.ServerName()
	}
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
	holdConversionLine(t, logs, message, wire, route.Method+" "+route.Pattern)
}

func holdConversionLine(t *testing.T, logs, message, code, operation string) {
	t.Helper()
	var lines []string
	for line := range strings.Lines(logs) {
		if strings.Contains(line, fmt.Sprintf("msg=%q", message)) {
			lines = append(lines, strings.TrimRight(line, "\n")+" ")
		}
	}
	if len(lines) == 0 {
		t.Errorf("the API's log holds no line %q: %s", message, logs)
	}
	for _, line := range lines {
		for _, field := range []string{" code=" + code + " ", fmt.Sprintf(" operation=%q ", operation)} {
			if !strings.Contains(line, field) {
				t.Errorf("the API's line %q lacks%s: %s", message, strings.TrimRight(field, " "), line)
			}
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
		name    string
		message string
		lookup  func(ctx context.Context) error
	}{
		{"the holder of a role a reply names", "dispatch: the Envoy listener did not say who holds a role", func(ctx context.Context) error {
			_, err := s.lookUpRoleHolderReply(ctx, "role:planner", nil, actor, "")
			return err
		}},
		{"the successors of a session a reply names", "dispatch: the Envoy listener did not say which sessions replaced a session", func(ctx context.Context) error {
			_, err := s.lookUpRoleHolderReply(ctx, "session:"+replaced, &replaced, actor, "")
			return err
		}},
		{"the holder of a role a kept delivery names", "dispatch: the Envoy listener did not say who holds a role", func(ctx context.Context) error {
			_, err := s.keptRoleHolder(ctx, "role:planner")
			return err
		}},
	}
	if _, err := s.deps.Envoy.Role(context.Background(), "planner"); err == nil || !strings.Contains(err.Error(), canary) {
		t.Fatalf("the listener's failure reads %v, want it to carry the canary", err)
	}
	for _, pattern := range []string{"/api/v1/messages/{id}", "/api/v2/messages/{id}"} {
		route := tableRoute(t, http.MethodGet+" "+pattern)
		for _, lookup := range lookups {
			t.Run(lookup.name+" on "+pattern, func(t *testing.T) {
				before := asked.Load()
				holdPlantedRefusal(t, logged, route, canary, lookup.message, apicode.EnvoyUnavailable, func(w http.ResponseWriter, r *http.Request) {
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
			holdPlantedRefusal(t, logged, tableRoute(t, http.MethodPost+" "+pattern), canary,
				"dispatch: read the CI record for an absent-job result", apicode.CheckProvedByCI,
				func(w http.ResponseWriter, r *http.Request) {
					s.writeHandlerError(w, r, s.requireCIAbsence(r.Context(), check, subject))
				})
		})
	}
}

type plantedCIRecords struct{ canary string }

func (p plantedCIRecords) Head(context.Context, string, string, string, string) (cistore.State, bool, error) {
	return cistore.State{}, false, errors.New("the listener's CI bucket did not answer: " + p.canary)
}

// A result of a check CI proves is refused 409 CHECK_PROVED_BY_CI in Dispatch's own words on
// /api/v1 and /api/v2 when Dispatch serves CI from the listener's records and cannot read the
// head's record. The record's error reaches neither the answer nor the API's log, and the log
// records the code, the operation and the error's fields.
//
//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestAnUnreadListenerCIRecordOfAnAbsentJobResultNamesNoneOfItsWords(t *testing.T) {
	const canary = "ghs_" + "canaryOfAnUnreadListenerCIRecord"
	_, database, _ := newTestServer(t, testServerOptions{})
	logged := captureDebugLog(t)
	s := directServer(Deps{Store: database, StagedCI: true, CIRecords: plantedCIRecords{canary: canary}})
	var check resolvedCheck
	check.BlockID, check.Attributes.CICheck = "c1", "test"
	subject := checkStateSubject{repo: "acme/widgets", head: strings.Repeat("cd", 20), pullRequests: []checkStatePullRequest{{number: 7}}}
	bucket := readHeadCIRecords(context.Background(), s.deps.CIRecords, checkStateHead{repo: subject.repo, sha: subject.head, pullRequests: subject.pullRequests})
	if bucket.readErr == nil || !strings.Contains(bucket.readErr.Error(), canary) {
		t.Fatalf("the listener's record read failed with %v, want it to carry the canary", bucket.readErr)
	}
	for _, pattern := range []string{"/api/v1/issues/{key}/results", "/api/v2/issues/{key}/results"} {
		t.Run(pattern, func(t *testing.T) {
			holdPlantedRefusal(t, logged, tableRoute(t, http.MethodPost+" "+pattern), canary,
				"dispatch: read the listener's CI record for an absent-job result", apicode.CheckProvedByCI,
				func(w http.ResponseWriter, r *http.Request) {
					s.writeHandlerError(w, r, s.requireCIAbsence(r.Context(), check, subject))
				})
		})
	}
}

// A test-hook call that no process answered is refused 503 TEST_HOOK_UNAVAILABLE naming what was
// not answered, on the disconnect hook of /api/v1 and /api/v2, and the failure's own words reach
// neither the answer nor the API's log, which records the code, the operation and the error's
// fields.
//
//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestAnUnansweredTestHookCallNamesNoneOfItsFailuresWords(t *testing.T) {
	const canary = "ghs_" + "canaryOfAnUnansweredTestHook"
	logged := captureDebugLog(t)
	fanout := &testHookFanout{server: directServer(Deps{})}
	const disconnect = "/api/v1/live/_test/disconnect"
	hooked := readOnlyTable()
	for _, pattern := range []string{disconnect, testHookV2Pattern(disconnect)} {
		t.Run(pattern, func(t *testing.T) {
			index := slices.IndexFunc(hooked, func(route apiRoute) bool {
				return route.Method == http.MethodPost && route.Pattern == pattern
			})
			if index < 0 {
				t.Fatalf("the route table with test hooks holds no POST %s", pattern)
			}
			holdPlantedRefusal(t, logged, hooked[index], canary,
				"dispatch: a test-hook call was not answered", apicode.TestHookUnavailable,
				func(w http.ResponseWriter, r *http.Request) {
					status, body := fanout.unanswered(r.Context(), errors.New("closed pool: "+canary), "the call was not sent")
					apirefusal.Relay(w, status, body)
				})
		})
	}
}

// A test-hook call whose notification does not decode is acknowledged 500 TEST_HOOK_FAILED, and
// the API's log line records the code and the listener's fixed operation, with the error's fields
// and none of the decoder's words.
//
//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestAnUndecodedTestHookCallLogsItsCodeAndTheListenersOperation(t *testing.T) {
	logged := captureDebugLog(t)
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{logger: slog.Default()})
	fanout := &testHookFanout{server: served, lifetime: context.Background(),
		partial: make(map[string]*testHookParts), waiting: make(map[string]*testHookWait)}
	const undecoded = `{"hook":ghs_undecoded}`
	var call testHookCall
	decodeErr := json.Unmarshal([]byte(undecoded), &call)
	if decodeErr == nil {
		t.Fatalf("%s decodes, so this holds nothing", undecoded)
	}
	from := len(logged.String())
	fanout.heard("call-1 1 1 " + undecoded)
	logs := logged.String()[from:]
	if strings.Contains(logs, decodeErr.Error()) {
		t.Errorf("the API's log names the decoder's words %q: %s", decodeErr.Error(), logs)
	}
	holdConversionLine(t, logs, "dispatch: a test-hook call could not be read", apicode.TestHookFailed.Name(), "LISTEN "+testHooksChannel)
}
