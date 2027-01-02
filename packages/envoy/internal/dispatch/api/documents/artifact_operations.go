package documents

import (
	"github.com/sjawhar/envoy/dispatchops/artifacts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// ArtifactOperations binds the operations of the artifacts to handlers that run on the server that
// server answers.
func ArtifactOperations(server func() *core.Server) []routing.Binding {
	handle := artifactHandlers{server}
	return []routing.Binding{routing.Bind(artifacts.Create, handle.create, routing.Hooks{
		Recovery: routing.Recover(handle.createdBefore, routing.ReplaysLost),
	})}
}

type artifactHandlers struct{ server func() *core.Server }
