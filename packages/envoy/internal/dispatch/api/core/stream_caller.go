package core

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/draftstream"
)

func (s *Server) WhileCallerStands(r *http.Request, read draftstream.Source) draftstream.Source {
	return func(ctx context.Context) (json.RawMessage, bool, error) {
		draft, done, err := read(ctx)
		if err == nil {
			err = s.CallerStillResolves(r)
		}
		return draft, done, err
	}
}
