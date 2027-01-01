package ciphertoken

import (
	"errors"
	"os"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/fileerr"
)

type Account interface {
	Read() (string, error)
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
