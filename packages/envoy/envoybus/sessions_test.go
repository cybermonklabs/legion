//go:build unix

package envoybus_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const dispatchIdentity = "example-dispatch"

type dispatchVector struct {
	Endpoint string          `json:"endpoint"`
	Name     string          `json:"name"`
	Body     json.RawMessage `json:"body"`
}

func connectSessions(t *testing.T, url, seed string) *envoybus.DispatchSessions {
	t.Helper()
	client, err := envoybus.ConnectDispatchSessions(t.Name(), []string{url}, testnats.SeedOnly(seed), natsgrant.DispatchEndpointsReplyPrefix(dispatchIdentity), dispatchIdentity)
	require.NoError(t, err)
	t.Cleanup(client.Close)
	return client
}

func callDispatchVector(t *testing.T, ctx context.Context, client *envoybus.DispatchSessions, row dispatchVector) (any, error) {
	t.Helper()
	switch row.Endpoint {
	case "interests_list":
		var request listenerwire.InterestsListRequest
		require.NoError(t, json.Unmarshal(row.Body, &request))
		return client.Follows(ctx, request.Subject)
	case "interests_unfollow":
		var request listenerwire.InterestsUnfollowRequest
		require.NoError(t, json.Unmarshal(row.Body, &request))
		return client.Unfollow(ctx, request.SessionID, request.Topics, request.Asker)
	case "sends_resolve":
		form, err := listenerwire.DecodeSendsResolveForm(row.Body)
		require.NoError(t, err)
		if form.Act != nil {
			return client.Resolve(ctx, *form.Act)
		}
		if form.Read != nil {
			return client.Read(ctx, *form.Read)
		}
		return client.Read(ctx, listenerwire.SendsResolveReadRequest{ReadOnly: form.Move.ReadOnly, SessionID: form.Move.SessionID})
	case "sessions_successors":
		var request listenerwire.SessionsSuccessorsRequest
		require.NoError(t, json.Unmarshal(row.Body, &request))
		return client.Successors(ctx, request.SessionID)
	case "sessions_roles":
		return client.Roles(ctx)
	default:
		t.Fatalf("unknown endpoint %s", row.Endpoint)
		return nil, nil
	}
}

func TestEachDispatchOperationRoundTripsItsVectors(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "contracts", "fixtures", "envoy-native", "dispatch-endpoints.json"))
	require.NoError(t, err)
	var vectors struct {
		Requests []dispatchVector `json:"requests"`
		Answers  []dispatchVector `json:"answers"`
	}
	require.NoError(t, json.Unmarshal(raw, &vectors))
	require.NotEmpty(t, vectors.Requests)
	require.NotEmpty(t, vectors.Answers)
	hub := testnats.StartGranted(t)
	endpoint := testnats.Connect(t, hub.AdminURL)
	client := connectSessions(t, hub.AdminURL, "")
	firstRequest, firstAnswer := map[string]dispatchVector{}, map[string]dispatchVector{}
	for _, request := range vectors.Requests {
		if _, held := firstRequest[request.Endpoint]; !held {
			firstRequest[request.Endpoint] = request
		}
	}
	for _, answer := range vectors.Answers {
		if _, held := firstAnswer[answer.Endpoint]; !held {
			firstAnswer[answer.Endpoint] = answer
		}
	}
	roundTrip := func(t *testing.T, request, answer dispatchVector, checkRequest bool) {
		t.Helper()
		subject, err := native.DispatchEndpointSubject(request.Endpoint, dispatchIdentity)
		require.NoError(t, err)
		heard := make(chan *nats.Msg, 1)
		sub, err := endpoint.Subscribe(subject, func(m *nats.Msg) {
			heard <- m
			var body map[string]json.RawMessage
			_ = json.Unmarshal(answer.Body, &body)
			if string(body["request_id"]) != `""` {
				body["request_id"], _ = json.Marshal(listenerwire.ReadDispatchRequestNames(m.Data).RequestID)
			}
			encoded, _ := json.Marshal(body)
			_ = m.Respond(encoded)
		})
		require.NoError(t, err)
		defer sub.Unsubscribe()
		require.NoError(t, endpoint.Flush())
		result, callErr := callDispatchVector(t, testwait.Context(t), client, request)
		m := testwait.Receive(t, "the endpoint to hear its request", heard)
		require.Contains(t, m.Reply, natsgrant.DispatchEndpointsReplyPrefix(dispatchIdentity)+".")
		if checkRequest {
			var actual map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(m.Data, &actual))
			require.NotEmpty(t, listenerwire.ReadDispatchRequestNames(m.Data).RequestID)
			require.NotEqual(t, "req-1", listenerwire.ReadDispatchRequestNames(m.Data).RequestID)
			actual["request_id"] = json.RawMessage(`"req-1"`)
			rewritten, err := json.Marshal(actual)
			require.NoError(t, err)
			require.JSONEq(t, string(request.Body), string(rewritten))
		}
		var expected map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(answer.Body, &expected))
		switch string(expected["outcome"]) {
		case `"unavailable"`:
			var unavailable *envoybus.ErrUnavailable
			var reason string
			require.NoError(t, json.Unmarshal(expected["reason"], &reason))
			if reason == listenerwire.DispatchUnavailableMaybeStored {
				var acted *envoybus.ErrMayHaveActed
				require.ErrorAs(t, callErr, &acted)
				require.NotErrorAs(t, callErr, &unavailable, "a send after this answer is no first one")
				return
			}
			require.ErrorAs(t, callErr, &unavailable)
			require.Equal(t, reason, unavailable.Reason)
			return
		case `"bad_request"`:
			if string(expected["request_id"]) == `""` {
				var unavailable *envoybus.ErrUnavailable
				require.ErrorAs(t, callErr, &unavailable)
			} else {
				var refused *envoybus.ErrBadRequest
				require.ErrorAs(t, callErr, &refused)
				words, err := json.Marshal(refused.Words)
				require.NoError(t, err)
				require.JSONEq(t, string(expected["error"]), string(words))
			}
			return
		}
		require.NoError(t, callErr)
		field := map[string]string{"interests_list": "interests", "interests_unfollow": "removed", "sessions_successors": "successors"}[request.Endpoint]
		want := answer.Body
		switch whole := result.(type) {
		case listenerwire.SendsResolveAnswer:
			whole.RequestID = "req-1"
			result = whole
		case listenerwire.SessionsRolesAnswer:
			whole.RequestID = "req-1"
			result = whole
		default:
			want = expected[field]
		}
		got, err := json.Marshal(result)
		require.NoError(t, err)
		require.JSONEq(t, string(want), string(got))
	}
	for _, row := range vectors.Requests {
		t.Run("requests/"+row.Endpoint+"/"+row.Name, func(t *testing.T) { roundTrip(t, row, firstAnswer[row.Endpoint], true) })
	}
	reads := map[string]string{
		listenerwire.DispatchOutcomeSession:             "read for a send of a public item",
		listenerwire.DispatchOutcomeRegistration:        "read for a live move",
		listenerwire.DispatchOutcomeNotFound:            "read for a live move",
		listenerwire.DispatchOutcomeOwner:               "read for a stopped move",
		listenerwire.DispatchOutcomeStillRegistered:     "read for a stopped move",
		listenerwire.DispatchOutcomeStoppedRegistration: "read for a stopped move's registration",
	}
	for _, row := range vectors.Answers {
		var answer struct {
			Outcome string `json:"outcome"`
		}
		require.NoError(t, json.Unmarshal(row.Body, &answer))
		request := firstRequest[row.Endpoint]
		if read, ok := reads[answer.Outcome]; ok {
			at := slices.IndexFunc(vectors.Requests, func(held dispatchVector) bool { return held.Name == read })
			require.GreaterOrEqual(t, at, 0, "no request is named %q", read)
			request = vectors.Requests[at]
		}
		t.Run("answers/"+row.Endpoint+"/"+row.Name, func(t *testing.T) { roundTrip(t, request, row, false) })
	}
}

func TestAReadForAMoveRefusesAProject(t *testing.T) {
	t.Parallel()
	project := "TEST"
	client := connectSessions(t, testnats.StartGranted(t).AdminURL, "")
	for _, word := range []string{listenerwire.ResolveReadLiveMove, listenerwire.ResolveReadStoppedMove, listenerwire.ResolveReadStoppedMoveRegistration} {
		_, err := client.Read(t.Context(), listenerwire.SendsResolveReadRequest{ReadOnly: word, SessionID: "ses_a", Project: &project})
		var refused *envoybus.ErrBadRequest
		require.ErrorAs(t, err, &refused, word)
	}
}

func TestAReadForAMoveRefusesAProject(t *testing.T) {
	t.Parallel()
	project := "TEST"
	client := connectSessions(t, testnats.StartGranted(t).AdminURL, "")
	for _, word := range []string{listenerwire.ResolveReadLiveMove, listenerwire.ResolveReadStoppedMove, listenerwire.ResolveReadStoppedMoveRegistration} {
		_, err := client.Read(t.Context(), listenerwire.SendsResolveReadRequest{ReadOnly: word, SessionID: "ses_a", Project: &project})
		var refused *envoybus.ErrBadRequest
		require.ErrorAs(t, err, &refused, word)
	}
}
