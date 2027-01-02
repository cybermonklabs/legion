package ciphertoken

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/sjawhar/envoy/fileerr"
)

type Account interface {
	Read() (string, error)
}

// ContextAccount is an Account whose token can be read within a context.
type ContextAccount interface {
	Account
	ReadContext(ctx context.Context) (string, error)
}

type AccountToken struct {
	Setting string
	Path    string

	heldToken
}

func NewAccountToken(setting, path string) *AccountToken {
	return &AccountToken{Setting: setting, Path: path}
}

type AccountTokenError struct {
	Setting string
	Path    string
	Err     error
}

func (e *AccountTokenError) Error() string {
	head := "brokertoken: read the ServiceAccount token"
	if e.Setting != "" {
		head += " " + e.Setting + " names"
	}
	var expiry tokenExpiryError
	if errors.Is(e.Err, errEmptyAccountToken) || errors.As(e.Err, &expiry) {
		return head + ": " + e.Err.Error()
	}
	return head + ": its file cannot be read: " + fileerr.Class(e.Err)
}

func (e *AccountTokenError) Unwrap() error { return e.Err }

var errEmptyAccountToken = errors.New("the file is empty")

// ReadContext is Read: a file keeps nobody waiting, so it does not look at the context.
func (a *AccountToken) ReadContext(context.Context) (string, error) { return a.Read() }

func (a *AccountToken) Read() (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if token, held := a.currentLocked(); held {
		return token, nil
	}
	data, err := os.ReadFile(a.Path)
	if err != nil {
		return "", &AccountTokenError{Setting: a.Setting, Path: a.Path, Err: err}
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", &AccountTokenError{Setting: a.Setting, Path: a.Path, Err: errEmptyAccountToken}
	}
	if err := a.keepLocked(token); err != nil {
		return "", &AccountTokenError{Setting: a.Setting, Path: a.Path, Err: err}
	}
	return token, nil
}
