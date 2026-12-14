package bustest

import (
	"errors"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// LegacyNamed returns revision and err, an answer of a bucket's jetstream handle, with err also
// named as the bucket's legacy handle names the same answer. A test's jetstream twin of a wrapper
// of the legacy handle answers through it: a write its caller can give up on goes through the
// jetstream handle (bus.KeyValue.CreateWithin, UpdateWithin, PutWithin, DeleteWithin), and what
// reads the wrapper's answers, its own counts or its test, matches nats.go's errors, as it does
// for an answer of the legacy handle. A refusal the server sent (a *jetstream.APIError) is also a
// *natsgo.APIError of the same status, code and description, which natsgo.ErrKeyExists and
// bus.IsCASConflict match by its code, and the jetstream package's refusal of a key outside
// nats.go's alphabet, made before anything is sent, is also natsgo.ErrInvalidKey, the legacy
// handle's refusal of that key before sending it. The answer's text is err's own, and err stays in
// its chain, so whatever matches err matches the answer too. An err that is neither, nil among
// them, is returned as it is.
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

// legacyNamedAnswer is a jetstream answer, errs[0], beside the legacy errors it is (LegacyNamed):
// its text is the answer's own, and it unwraps to every one of them.
type legacyNamedAnswer struct{ errs []error }

func (e legacyNamedAnswer) Error() string   { return e.errs[0].Error() }
func (e legacyNamedAnswer) Unwrap() []error { return e.errs }
