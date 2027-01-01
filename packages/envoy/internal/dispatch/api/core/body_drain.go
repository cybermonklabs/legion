package core

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

var (
	ErrUploadTooLarge = Errorf(apicode.CapExceededTooLarge, "artifact blob exceeds 25 MB")
	ErrJSONTooLarge   = Errorf(apicode.RequestTooLarge, "request body exceeds %d bytes", MaxJSONRequestBytes)
)

func UploadTooLarge(storage string) *apicode.Refused {
	if storage == "" {
		return Errorf(apicode.CapExceededTooLarge, "artifact blob exceeds 25 MB; split the file into parts of at most 25 MiB, or keep it outside Dispatch and link it from the issue")
	}
	return Errorf(apicode.CapExceededTooLarge, "artifact blob exceeds 25 MB; put a larger file in %s, and link it from the issue", storage)
}

func (s *Server) uploadRefusal(err error) error {
	if errors.Is(err, ErrUploadTooLarge) {
		return UploadTooLarge(s.Deps.LargeFileStorage)
	}
	return err
}

// CallerEnded is what a read of a request's body returns once the caller's credential is refused while
// the body still comes. The route's answer is replaced by Refusal, so no log records a body that
// could not be read.
type CallerEnded struct {
	Refusal error `json:"-" dispatch:"private"`
}

func (e CallerEnded) Error() string { return e.Refusal.Error() }

func (e CallerEnded) Unwrap() error { return e.Refusal }

func UnreadableBody(r *http.Request, err error) *apicode.Refused {
	if RequestRefusalForm(r) != apirefusal.V2Problem {
		return Errorf(apicode.RequestBodyUnreadable, "could not read the request body: %v", err)
	}
	if _, ended := errors.AsType[CallerEnded](err); ended {
		return Errorf(apicode.RequestBodyUnreadable, "could not read the request body")
	}
	slog.Warn("dispatch: a request body could not be read",
		append([]any{"code", apicode.RequestBodyUnreadable.Name(), "operation", RouteName(r.Context())}, apirefusal.LogFields(err)...)...)
	return Errorf(apicode.RequestBodyUnreadable, "could not read the request body")
}

type BodyReadFailure struct {
	Cause error `json:"-" dispatch:"private"`
}

func (BodyReadFailure) Error() string { return "could not read the request body" }

func (f BodyReadFailure) Unwrap() error { return f.Cause }
