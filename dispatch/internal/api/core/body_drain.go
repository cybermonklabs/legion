package core

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/apirefusal"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/refusalform"
)

func (s *Server) uploadRefusal(err error) error {
	if errors.Is(err, ErrUploadTooLarge) {
		return UploadTooLarge(s.Deps.LargeFileStorage)
	}
	return err
}

// UnreadableBody logs nothing for a body that the server refused: the refusal has its own line.
func UnreadableBody(r *http.Request, err error) *apicode.Refused {
	if RequestRefusalForm(r) != refusalform.V2Problem {
		return Errorf(apicode.RequestBodyUnreadable, "could not read the request body: %v", err)
	}
	if !BodyRefused(err) {
		slog.Warn("dispatch: a request body could not be read",
			append([]any{"code", apicode.RequestBodyUnreadable.Name(), "operation", RouteName(r.Context())}, apirefusal.LogFields(err)...)...)
	}
	return Errorf(apicode.RequestBodyUnreadable, "could not read the request body")
}
