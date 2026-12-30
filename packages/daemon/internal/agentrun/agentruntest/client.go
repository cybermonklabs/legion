package agentruntest

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
)

type deaf struct{}

func (deaf) Update(acpclient.Update) {}

func (deaf) Permission(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return acp.RequestPermissionResponse{}, errors.New("nobody answers here")
}

func (deaf) Extension(_ context.Context, method string, _ json.RawMessage) (any, *acp.RequestError) {
	return nil, acp.NewMethodNotFound(method)
}

// Connect serves the agent to a client that takes no update and answers no request, until the test ends.
func (a *Agent) Connect(t testing.TB) *acpclient.Conn {
	t.Helper()
	client, served := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = a.Serve(served)
	}()
	conn, err := acpclient.Connect(t.Context(), client, acpclient.Options{
		Client: acp.Implementation{Name: "test", Version: "1"}, Handler: deaf{},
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
