package agentruntest

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/cybermonklabs/legion/packages/envoy/acpclient"
)

// Deaf answers no request of an agent.
type Deaf struct{}

// Update does nothing.
func (Deaf) Update(acpclient.Update) {}

// Permission refuses to answer.
func (Deaf) Permission(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return acp.RequestPermissionResponse{}, errors.New("nobody answers here")
}

// Extension knows no method.
func (Deaf) Extension(_ context.Context, method string, _ json.RawMessage) (any, *acp.RequestError) {
	return nil, acp.NewMethodNotFound(method)
}

// Connect gives a connection to the agent, on which nobody answers the agent's own requests. The test
// ends both.
func Connect(t *testing.T, agent *Agent) *acpclient.Conn {
	t.Helper()
	client, served := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = agent.Serve(served)
	}()
	conn, err := acpclient.Connect(t.Context(), client, acpclient.Options{
		Client: acp.Implementation{Name: "test", Version: "1"}, Handler: Deaf{},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = conn.Close()
		_ = served.Close()
		<-done
	})
	return conn
}
