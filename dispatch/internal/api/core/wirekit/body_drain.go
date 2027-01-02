package wirekit

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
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

type BodyReadFailure struct {
	Cause error `json:"-" dispatch:"private"`
}

func (BodyReadFailure) Error() string { return "could not read the request body" }

func (f BodyReadFailure) Unwrap() error { return f.Cause }
