package ciphertoken

import (
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/fileerr"
)

const AccountTokenCacheTTL = 30 * time.Second

type Account interface {
	Read() (string, error)
}

type AccountToken struct {
	Setting string
	Path    string
	TTL     time.Duration

	mu     sync.Mutex
	cached string
	readAt time.Time
}

func NewAccountToken(setting, path string) *AccountToken {
	return &AccountToken{Setting: setting, Path: path, TTL: AccountTokenCacheTTL}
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
	if errors.Is(e.Err, errEmptyAccountToken) {
		return head + ": " + e.Err.Error()
	}
	return head + ": its file cannot be read: " + fileerr.Class(e.Err)
}

func (e *AccountTokenError) Unwrap() error { return e.Err }

var errEmptyAccountToken = errors.New("the file is empty")

func (a *AccountToken) Read() (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cached != "" && time.Since(a.readAt) < a.TTL {
		return a.cached, nil
	}
	data, err := os.ReadFile(a.Path)
	if err != nil {
		return "", &AccountTokenError{Setting: a.Setting, Path: a.Path, Err: err}
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", &AccountTokenError{Setting: a.Setting, Path: a.Path, Err: errEmptyAccountToken}
	}
	a.cached, a.readAt = token, time.Now()
	return token, nil
}
