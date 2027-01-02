package access

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/dispatchops/issuedlogins"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// IssuedLoginOperations binds the broker's record of a login to a handler that runs on the server that
// server answers.
func IssuedLoginOperations(server func() *core.Server) []routing.Binding {
	record := func(ctx context.Context, in *issuedlogins.RecordInput) (*struct{}, error) {
		login := in.Body
		if login.Session == "" || len(login.Session) > store.MaxSessionIDBytes || len(login.Projects) == 0 || slices.Contains(login.Projects, "") {
			return nil, apicode.Refuse(apicode.InvalidBody, "session and projects are required: the session of the login, and each project that it names")
		}
		if _, err := server().ReadyPool(); err != nil {
			return nil, err
		}
		return nil, server().RecordIssuedLogin(ctx, login)
	}
	return []routing.Binding{routing.Bind(issuedlogins.Record, record, routing.Hooks{})}
}
