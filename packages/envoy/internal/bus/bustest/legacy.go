package bustest

import (
	"errors"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func LegacyNamed(revision uint64, err error) (uint64, error) {
	errs := []error{err}
	if api, ok := errors.AsType[*jetstream.APIError](err); ok {
		errs = append(errs, &natsgo.APIError{Code: api.Code, ErrorCode: natsgo.ErrorCode(api.ErrorCode), Description: api.Description})
	}
	if errors.Is(err, jetstream.ErrInvalidKey) {
		errs = append(errs, natsgo.ErrInvalidKey)
	}
	if len(errs) == 1 {
		return revision, err
	}
	return revision, legacyNamedAnswer{errs: errs}
}

type legacyNamedAnswer struct{ errs []error }

func (e legacyNamedAnswer) Error() string   { return e.errs[0].Error() }
func (e legacyNamedAnswer) Unwrap() []error { return e.errs }
