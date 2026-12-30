//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// DaemonStepHandler is a test server that sends each daemon record on a broker token that proves
// the session legion-daemon:<P> its body's actor names, with legion-status and project P: the only
// credential Dispatch takes a daemon's steps, plans, attestations and role holders from. Every other
// request it serves as the server does.
type DaemonStepHandler struct {
	http.Handler
	Broker *ciphertokentest.StubBroker
	Caller *BrokerCaller
}

var _ apitest.ProvenDaemon = (*DaemonStepHandler)(nil)

// DaemonRequest is a PUT of body to path on the broker token of the daemon its actor names.
func (h *DaemonStepHandler) DaemonRequest(t *testing.T, path string, body any) *http.Request {
	t.Helper()
	fields, _ := body.(map[string]any)
	actor, _ := fields["actor"].(map[string]any)
	session, _ := actor["id"].(string)
	project, daemon := strings.CutPrefix(session, core.LegionDaemonSessionPrefixForTest)
	if !daemon || project == "" {
		t.Fatalf("daemon request to %s needs a Legion daemon actor, got %q", path, session)
	}
	token := "fixture-daemon-" + project + "-" + h.Caller.Jkt
	h.Broker.Says(token, LiveDaemonTokenOf(h.Caller.Jkt, project))
	return h.Caller.Presenting(t, http.MethodPut, path, token, body)
}

// NewStepTestServer is NewRegisteredTestServer on a stub broker, its handler a DaemonStepHandler.
func NewStepTestServer(t *testing.T, options TestServerOptions) (*DaemonStepHandler, *store.Store, core.Deps, *api.ServerForTest) {
	t.Helper()
	if options.Tracer != nil {
		if options.Store == nil {
			options.Store = storetest.Open(t)
		}
		rig := NewBrokerTokenRigOn(t, options, func(token *ciphertoken.Options) {
			token.Replay = dpopreplay.NewDPoPProofs(options.Store.Pool)
		})
		return rig.Daemon, rig.Database, rig.Deps, rig.Served
	}
	rig := NewBrokerTokenRigOn(t, options)
	return rig.Daemon, rig.Database, rig.Deps, rig.Served
}

func NewStepTestHandler(t *testing.T) *DaemonStepHandler {
	t.Helper()
	handler, _, _, _ := NewStepTestServer(t, TestServerOptions{})
	return handler
}

// DaemonStepSender sends a daemon record as project's daemon on its own broker caller.
func DaemonStepSender(t *testing.T, rig *BrokerTokenRig, project string) func(*testing.T, string, any) *httptest.ResponseRecorder {
	t.Helper()
	caller := NewBrokerCaller(t)
	token := "step-daemon-" + uuid.NewString()
	rig.Broker.Says(token, LiveDaemonTokenOf(caller.Jkt, project))
	return func(t *testing.T, path string, body any) *httptest.ResponseRecorder {
		return rig.Serve(caller.Presenting(t, http.MethodPut, path, token, body))
	}
}
