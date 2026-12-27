package main

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const nativeRemovalConnection = "dispatch-native-removal"

var underDispatchsPrefix = map[string]string{
	"ENVOY_MACHINE_ID": "host.example", "DISPATCH_INBOX_PREFIX": "_INBOX_envoy.dispatch.host%2Eexample",
}

func nativeRemovalStartup(t *testing.T, uri string, settings ...map[string]string) *startupState {
	t.Helper()
	values := map[string]string{}
	for _, some := range settings {
		maps.Copy(values, some)
	}
	env := bootEnvironment(values)
	boot, err := resolveBootConfig(env)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	state := &startupState{ctx: ctx, cancel: cancel, env: env, boot: boot, envoyConfig: &config.EnvoyConfig{}, met: metrics.New()}
	state.envoyConfig.Envoy.NatsURLs = []string{uri}
	closeRemoval := state.connectNativeRemoval()
	t.Cleanup(func() {
		cancel()
		closeRemoval()
	})
	return state
}

func openConnectionsNamed(t *testing.T, server *testnats.Server, name string) int {
	t.Helper()
	open := 0
	for _, conn := range server.Connections(t) {
		if conn.Stop == nil && strings.HasPrefix(conn.Name, name) {
			open++
		}
	}
	return open
}

// The server builds the native remover from its inbox prefix alone: under Dispatch's own prefix it
// builds one, and opens its connection, at either value of DISPATCH_NATIVE_REMOVAL_STEP. With no
// prefix, or with NATS disabled, it builds none and opens no connection for one, so it asks catch-up
// nothing, and /healthz reports both probes unknown for that reason.
func TestAServerWithNATSAndNoDispatchPrefixBuildsNoRemover(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"off", "on"} {
		t.Run("the step "+step, func(t *testing.T) {
			t.Parallel()
			server, uri := testnats.Start(t)
			setting := map[string]string{"DISPATCH_NATIVE_REMOVAL_STEP": step}

			withoutPrefix := nativeRemovalStartup(t, uri, setting)
			require.Nil(t, withoutPrefix.nativeRemoval, "a server with no inbox prefix built a remover")
			withoutPrefix.reportProbes(t)().requireUnsent(t, "inbox_prefix_unset")
			withoutNATS := nativeRemovalStartup(t, uri, setting, underDispatchsPrefix, map[string]string{"DISPATCH_NATS_DISABLED": "1"})
			require.Nil(t, withoutNATS.nativeRemoval, "a server with NATS disabled built a remover")
			withoutNATS.reportProbes(t)().requireUnsent(t, "nats_disabled")
			require.Zero(t, openConnectionsNamed(t, server, nativeRemovalConnection))

			require.NotNil(t, nativeRemovalStartup(t, uri, setting, underDispatchsPrefix).nativeRemoval, "a server under Dispatch's prefix built no remover")
			testwait.Eventually(t, "the remover's connection to open", func() bool {
				return openConnectionsNamed(t, server, nativeRemovalConnection) == 1
			})
		})
	}
}

type countingRemoval struct{ calls atomic.Int32 }

func (r *countingRemoval) TransferBucket(context.Context) (time.Time, bool, error) {
	r.calls.Add(1)
	return time.Time{}, false, nil
}

func (r *countingRemoval) Transfer(context.Context, string) (api.TransferState, error) {
	r.calls.Add(1)
	return api.TransferNoBucket, nil
}

func (r *countingRemoval) Remove(context.Context, api.NativeRemovalRequest) (api.NativeRemovalResult, error) {
	r.calls.Add(1)
	return api.NativeRemovalResult{}, api.ErrNoResponders
}

// A subscriber DELETE whose path ends in an empty session id matches no route, so each of the four
// routes' API answers the router's 404 for a path that no route serves, whether or not the native
// removal step is on: the store holds no event of a removal, and the remover the router's
// dependencies hold is never called. With the step on, the same DELETE with a session id calls it.
func TestAnEmptySubscriberSessionIdGetsTheRoutersNotFound(t *testing.T) {
	t.Parallel()
	for _, stepOn := range []bool{true, false} {
		t.Run("the step on "+strconv.FormatBool(stepOn), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			if stepOn {
				writeTurnOnRecord(t, database)
			}
			boot, err := resolveBootConfig(envGetter(headerIdentityEnvironment(map[string]string{
				"ENVOY_URL": startLegacyFollowListener(t).URL, "ENVOY_ACCOUNT_TOKEN_FILE": writeFile(t, "envoy-account-token", "token\n"),
			})))
			require.NoError(t, err)
			remover := &countingRemoval{}
			handler := dispatchHandler(routerFor(t, boot, routes.AppContextOptions{Store: database, NativeRemoval: remover}), metrics.New(), database, nil,
				clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{}, nil, nil, "", nil, nil, issuers{}, nil, nil)
			send := func(method, path, body string) *httptest.ResponseRecorder {
				request := httptest.NewRequest(method, path, strings.NewReader(body))
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("X-Dispatch-User", dispatchTestLogin)
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				return response
			}
			require.Equal(t, http.StatusCreated, send(http.MethodPost, "/api/v1/projects", `{"key":"EMPTY","name":"Empty session id"}`).Code)
			created := send(http.MethodPost, "/api/v1/issues", `{"project":"EMPTY","title":"Followed","spec":"spec"}`)
			require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
			var issue struct {
				Key        string `json:"key"`
				ArtifactID string `json:"primary_artifact_id"`
			}
			require.NoError(t, json.Unmarshal(created.Body.Bytes(), &issue))

			for _, route := range []struct{ path, code string }{
				{"/api/v1/issues/" + issue.Key, "NOT_FOUND"},
				{"/api/v1/artifacts/" + issue.ArtifactID, "NOT_FOUND"},
				{"/api/v2/issues/" + issue.Key, "NO_ROUTE"},
				{"/api/v2/artifacts/" + issue.ArtifactID, "NO_ROUTE"},
			} {
				response := send(http.MethodDelete, route.path+"/subscribers/", "")
				require.Equal(t, http.StatusNotFound, response.Code, "%s: %s", route.path, response.Body.String())
				var refusal struct {
					Code string `json:"code"`
				}
				require.NoError(t, json.Unmarshal(response.Body.Bytes(), &refusal), response.Body.String())
				require.Equal(t, route.code, refusal.Code, route.path)
			}
			var events int
			require.NoError(t, database.Pool.QueryRow(t.Context(), `select count(*) from events where type like 'subscription.%'`).Scan(&events))
			require.Zero(t, events)
			require.Zero(t, remover.calls.Load())

			if stepOn {
				response := send(http.MethodDelete, "/api/v1/issues/"+issue.Key+"/subscribers/"+legacyFollowSession, "")
				require.Equal(t, http.StatusServiceUnavailable, response.Code, response.Body.String())
				require.Positive(t, remover.calls.Load())
			}
		})
	}
}
