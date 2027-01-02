package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/contracts"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCapturePinnedSearchProducerWithoutGate(t *testing.T) {
	path := os.Getenv("ENVOY_PINNED_SEARCH_REQUEST")
	require.NotEmpty(t, path)
	const recipient = "ses_dispatch_writer_floor"
	const text = "Search captured by the old Dispatch writer"
	ctx := testwait.Context(t)
	rig := newRoleRouteRig(t)
	rig.register(t, recipient, "Old Search destination")
	captured := make(chan []byte, 1)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read the pinned producer's request: %v", err)
				http.Error(w, "could not read the request", http.StatusBadRequest)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			var wire map[string]any
			if err := json.Unmarshal(body, &wire); err != nil {
				t.Errorf("decode the pinned producer's request: %v", err)
			}
			if wire["message"] == text {
				select {
				case captured <- body:
				default:
				}
			}
		}
		rig.listener.ServeHTTP(w, r)
	}))
	t.Cleanup(listener.Close)
	token := accountTokenFile(t, rig.issuer.token(t, rigDispatchPrincipal))
	database := migratedDispatchDatabase(t)
	dispatch := &dispatchRig{database: database}
	dispatch.dispatch = roleRouteDispatchMux(t, database, listener.URL, rig.warm.client, func(input *dispatchapi.DepsInput) {
		presentAccountToken(input, token)
		input.NewIssueSession = recipient
		input.ControllerHolders = func(context.Context) (map[string]struct{}, error) { return nil, nil }
	})
	issue := dispatch.issueKey(t, "Capture the pinned Search producer")
	testwait.Until(t, "the pinned Search relay to acquire its lease", func() (string, bool) {
		token, _, err := duty.HoldToken(ctx, database.Pool, "dispatch-outbox")
		return token, err == nil && strings.HasPrefix(token, model.SearchIntakeRelayTokenPrefix)
	})
	response := dispatch.asHuman(t, http.MethodPost, "/api/internal/issues/"+issue+"/search-intake",
		map[string]string{"session": recipient, "body": text})
	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
	body := testwait.Receive(t, "the old Dispatch Search send", captured)
	var wire map[string]any
	require.NoError(t, json.Unmarshal(body, &wire))
	require.Equal(t, "dispatch", wire["source"])
	require.Equal(t, recipient, wire["target_session"])
	require.NotContains(t, wire, "search_intake")
	require.NotContains(t, wire, "controller_delivery")
	require.NoError(t, os.WriteFile(path, body, 0o600))
}

func TestPinnedSearchListenerDecodesTheActualNewSearchBody(t *testing.T) {
	path := os.Getenv("ENVOY_SEARCH_REQUEST_CAPTURE")
	require.NotEmpty(t, path)
	pin := os.Getenv("ENVOY_PINNED_SEARCH_LISTENER")
	require.Contains(t, []string{"pre-search", "flag-aware"}, pin)
	body, err := os.ReadFile(path)
	require.NoError(t, err)
	var wire map[string]any
	require.NoError(t, json.Unmarshal(body, &wire))
	require.Equal(t, "ses_search_wire_floor", wire["target_session"])
	require.Equal(t, true, wire["search_intake"])
	require.Equal(t, "search", wire["controller_delivery"])
	const recipient = "ses_search_wire_floor"
	ctx := testwait.Context(t)
	rig := newRoleRouteRig(t)
	rig.register(t, recipient, "Pinned Search destination")
	reader := rig.warm.client
	subject := contracts.LegacyAgentSubject(recipient)
	token := rig.issuer.token(t, rigDispatchPrincipal)
	copies := func() int {
		t.Helper()
		stored, err := readStored(ctx, reader, subject)
		require.NoError(t, err)
		return len(stored)
	}

	versioned := postMessage(rig.listener, "send/search-v1", token, body)
	require.Equal(t, http.StatusNotFound, versioned.Code, versioned.Body.String())
	require.Empty(t, versioned.Header().Get("Envoy-Search-Send"))
	require.Zero(t, copies())

	unversioned := postMessage(rig.listener, "send", token, body)
	if pin == "flag-aware" {
		require.Equal(t, http.StatusServiceUnavailable, unversioned.Code, unversioned.Body.String())
		require.Zero(t, copies())
		delete(wire, "search_intake")
		unversioned = postMessage(rig.listener, "send", token, mustJSON(t, wire))
	}
	require.Equal(t, http.StatusOK, unversioned.Code, unversioned.Body.String())
	stored, err := readStored(ctx, reader, subject)
	require.NoError(t, err)
	require.Len(t, stored, 1)
	var envelope map[string]any
	require.NoError(t, json.Unmarshal(stored[0].Data, &envelope))
	require.Equal(t, "An automated Search offer", envelope["payload_summary"])
	require.NotContains(t, envelope, "controller_delivery")
}
