// Package ciphertoken verifies Cipher access tokens and their per-request DPoP proofs.
package ciphertoken

import (
	"net"
	"net/http"

	"authelia.com/provider/oauth2/storage"

	"github.com/sjawhar/envoy/internal/ciphertoken"
)

// Options names the broker, its reader credential, and the origin clients sign.
type Options struct {
	BrokerURL string
	Account   func() (string, error)
	Origin    string
	HTTP      *http.Client
}

// Caller is the session identity established by Cipher. Actor fields are empty for a regular session token.
type Caller struct {
	Session           string
	Person            string
	ActorUID          string
	Owner             string
	BindingGeneration int64
	Held              bool
}

// Verifier retains spent proofs in this process. Use a single instance for requests to the same origin on a single replica.
type Verifier struct {
	verifier *ciphertoken.Verifier
}

// New constructs a verifier for a service with one replica and one signed origin.
func New(options Options) (*Verifier, error) {
	client := http.Client{Timeout: ciphertoken.IntrospectTimeout}
	if options.HTTP != nil {
		client = *options.HTTP
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	var account ciphertoken.Account
	if options.Account != nil {
		account = accountReader(options.Account)
	}
	v, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: options.BrokerURL,
		Account:   account,
		Origins:   []string{options.Origin},
		Replay:    storage.NewMemoryStore(),
		Address:   sourceAddress,
		HTTP:      &client,
	})
	if err != nil {
		return nil, err
	}
	return &Verifier{verifier: v}, nil
}

// Verify spends the request's proof and returns the identity from Cipher introspection.
func (v *Verifier) Verify(r *http.Request) (Caller, error) {
	caller, err := v.verifier.Verify(r.Context(), r)
	if err != nil {
		return Caller{}, err
	}
	return Caller{
		Session: caller.Session, Person: caller.Person, Held: caller.Held,
		ActorUID: caller.ActorUID, Owner: caller.Owner, BindingGeneration: caller.BindingGeneration,
	}, nil
}

type accountReader func() (string, error)

func (read accountReader) Read() (string, error) { return read() }

func sourceAddress(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
