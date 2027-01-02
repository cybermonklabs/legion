package access

import (
	"github.com/sjawhar/envoy/dispatchops/credentialrequests"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// CredentialRequestOperations binds the operations on a person's credential requests to handlers that run
// on the server that server answers.
func CredentialRequestOperations(server func() *core.Server) []routing.Binding {
	handle := credentialRequestHandlers{server}
	return []routing.Binding{
		routing.Bind(credentialrequests.List, handle.list, routing.Hooks{}),
	}
}

type credentialRequestHandlers struct{ server func() *core.Server }
