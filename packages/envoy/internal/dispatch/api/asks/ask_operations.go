package asks

import (
	askops "github.com/sjawhar/envoy/dispatchops/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// AskOperations binds the operations on asks to handlers that run on the server that server answers.
func AskOperations(server func() *core.Server) []routing.Binding {
	handle := askHandlers{server}
	return []routing.Binding{
		routing.Bind(askops.Create, handle.create, routing.Hooks{
			AuthorizeStoredSuccess: handle.mayRepeat, Recovery: routing.Recover(handle.reopened, routing.ReplaysEach),
		}),
	}
}

type askHandlers struct{ server func() *core.Server }
