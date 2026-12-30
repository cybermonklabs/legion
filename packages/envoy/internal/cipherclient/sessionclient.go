package cipherclient

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
)

// ErrNoBrokerRoute is that the environment names no broker trade: no AGENT_SECRETS_URL, or no
// identity this machine proves. The error that wraps it says which.
var ErrNoBrokerRoute = errors.New("no broker trade")

var errSessionClientSkeleton = errors.New("session client: skeleton")

// ReadTrade narrows a trade to the scope read, at the cut AsOf where it is set.
type ReadTrade struct {
	AsOf string
}

type SessionClientOptions struct {
	HTTP      *http.Client
	UserAgent string
	Log       *slog.Logger
}

// SessionClient is the client of one session's broker trade. Session is the name the trade
// names, "" for none. TokenFile is that the token is read from CIPHER_TOKEN_FILE and never traded.
type SessionClient struct {
	Client    *Client
	Session   string
	TokenFile bool
}

// BrokerRoute reads only the environment. It returns nil where it names a broker trade, and an
// error wrapping ErrNoBrokerRoute where it does not.
func BrokerRoute(getenv func(string) string) error { return errSessionClientSkeleton }

// SessionPrincipal names who a trade made from this environment trades as, from the environment
// and local files only: the same text in two processes means the same principal.
func SessionPrincipal(getenv func(string) string) (string, error) {
	return "", errSessionClientSkeleton
}

// NewSessionClient makes the client that trades for the session own ("" for the environment's
// rules), narrowed to reading where read is not nil.
func NewSessionClient(ctx context.Context, getenv func(string) string, own string, read *ReadTrade, opts SessionClientOptions) (*SessionClient, error) {
	return nil, errSessionClientSkeleton
}
