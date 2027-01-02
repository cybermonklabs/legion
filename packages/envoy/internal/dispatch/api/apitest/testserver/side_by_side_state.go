//go:build testhooks

package testserver

import (
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire"
)

// worldParts are what a drive's Setup sets outside a request and the database: its world's server's
// memory, and the fakes that hold what a drive gives them.
type WorldParts struct {
	Served   *api.ServerForTest
	Listener *envoytest.Envoy
	Secrets  *apitest.TourSecretsBroker
	Stream   *agentstream.Memory
}

// set sets one state. The recorder's worlds and the served ones set it by this code, so that a side
// holds what the recorder held.
func (w WorldParts) Set(t *testing.T, state sidebyside.State) {
	t.Helper()
	switch {
	case state.Interests != nil:
		w.Listener.Follow(state.Interests.Session, state.Interests.Topics...)
	case state.Secret != nil:
		w.Secrets.Put(*state.Secret)
	case state.History != nil:
		w.Stream.SetHistory(state.History.Session, state.History.Before, agentstream.Frame(state.History.Frame))
	case state.Receiving != nil:
		of := state.Receiving
		arriving := io.NopCloser(strings.NewReader(strings.Repeat("a", int(of.Length))))
		key := *core.NewReceivingKeyForTest(core.ReceivingKeyFieldsForTest{Login: model.CanonicalLogin(of.Login), Key: of.Key})
		body, stop := core.ReceivingBodiesStartForTest(api.ServerReceivingForTest(w.Served), key, arriving, of.Length)
		testcleanup.Add(t, stop)
		if _, err := io.CopyN(io.Discard, body, of.Read); err != nil {
			t.Fatalf("read the body keyed %s: %v", of.Key, err)
		}
	case state.Evicted != "":
		if err := api.ServerDepsForTest(w.Served).Docs.Evict(t.Context(), state.Evicted); err != nil {
			t.Fatalf("close the room of the document %s: %v", state.Evicted, err)
		}
	case state.Move != nil:
		encoded, err := json.Marshal(state.Move.Registration)
		if err != nil {
			t.Fatalf("encode the registration of %s: %v", state.Move.Session, err)
		}
		var registration listenerwire.LiveMoveRegistration
		if err := json.Unmarshal(encoded, &registration); err != nil {
			t.Fatalf("read the registration of %s: %v", state.Move.Session, err)
		}
		w.Listener.SetLiveMove(state.Move.Session, registration)
	case state.MergeWindow != nil:
		api.ServerDepsForTest(w.Served).MergeWindowRepos = state.MergeWindow.Repositories
	default:
		t.Fatalf("the state %+v sets nothing", state)
	}
}

func (tour *RouteTour) Set(t *testing.T, state sidebyside.State) {
	t.Helper()
	if tour.Note != nil {
		tour.Note(state)
	}
	WorldParts{Served: tour.Served, Listener: tour.Listener, Secrets: tour.Secrets, Stream: tour.AgentStream}.Set(t, state)
}
