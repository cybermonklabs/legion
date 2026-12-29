package onepassword

import (
	"context"
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
)

const (
	tagReadPermission   = "read access to the vault (read_items for a service account, View Items for a person)"
	valueReadPermission = "read access to the vault's values (read_items for a service account, View and Copy Passwords for a person)"
)

func failure(call string, err error) error { return failureWithin(call, err, 0) }

func failureWithin(call string, err error, deadline secretstore.CallDeadline) error {
	if err == nil {
		return nil
	}
	var already secretstore.Failure
	if errors.As(err, &already) {
		return err
	}
	return secretstore.Failure{Call: call, Words: failureWords(err, deadline), Err: err}
}

func failureWords(err error, deadline secretstore.CallDeadline) string {
	switch {
	case errors.Is(err, ErrDenied):
		return ErrDenied.Error() + "; the vault's permissions decide what it may do"
	case errors.Is(err, ErrStale):
		return ErrStale.Error() + "; read it again, and write once more"
	case errors.Is(err, ErrRateLimited):
		return ErrRateLimited.Error() + "; try again once the limit has room"
	case errors.Is(err, secretstore.ErrNotFound):
		return "1Password holds no such item"
	case errors.Is(err, ErrUnreadPut):
		return "the write was refused before any call: " + ErrUnreadPut.Error()
	case errors.Is(err, context.DeadlineExceeded):
		if deadline <= 0 {
			return "1Password did not answer before the call's deadline"
		}
		return "1Password did not answer within " + deadline.String()
	case errors.Is(err, context.Canceled):
		return "the call was stopped before 1Password answered"
	}
	var op *opError
	if errors.As(err, &op) {
		return op.Error() + "; run the same op command yourself to read op's message"
	}
	return "the call failed, and what 1Password answered is not printed"
}

func definiteRefusal(err error) bool {
	return errors.Is(err, ErrDenied) || errors.Is(err, ErrRateLimited) || errors.Is(err, ErrStale) || errors.Is(err, ErrUnreadPut)
}

func (w *Writer) AccessDenied(err error) bool { return errors.Is(err, ErrDenied) }

func (w *Writer) DefiniteRefusal(err error) bool { return definiteRefusal(err) }

func (w *Writer) MissingPermission(error) string { return "" }

func (w *Writer) TagReadPermission() string   { return tagReadPermission }
func (w *Writer) ValueReadPermission() string { return valueReadPermission }
