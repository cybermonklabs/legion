package core

import (
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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

// writeHandlerError passes every error through it, so the handlers, the keyed layer (refuseKeyed)
func (s *Server) uploadRefusal(err error) error {
	if errors.Is(err, ErrUploadTooLarge) {
		return UploadTooLarge(s.Deps.LargeFileStorage)
	}
	return err
}
