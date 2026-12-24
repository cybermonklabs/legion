package cipherclient

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const (
	ActorBootstrapPath        = oauthwire.ActorBootstrapPath
	ActorBootstrapHeader      = oauthwire.ActorBootstrapHeader
	ActorBootstrapPlaceholder = "actor-jwt"
	ActorBootstrapAudience    = oauthwire.ActorBootstrapAudience
)

// ActorBootstrapConfig names the two broker origins and the actor's already registered key.
type ActorBootstrapConfig struct {
	BrokerURL  cipheraddr.Address
	RenewalURL cipheraddr.Address
	Key        *ecdsa.PrivateKey
	HTTP       *http.Client
	Log        *slog.Logger
}

type actorBootstrap struct {
	renewal cipheraddr.Address
	// Protected by the client's trade mutex; retained after Drop so a refusal cannot trigger bootstrap.
	id, owner  string
	generation int64
}

// NewActorBootstrap uses the gateway's assertion on the first exchange and only a fresh proof
// of the same registered key for subsequent renewals on the ordinary broker API.
func NewActorBootstrap(cfg ActorBootstrapConfig) (*Client, error) {
	bootstrap, err := actorOrigin(cfg.BrokerURL)
	if err != nil {
		return nil, err
	}
	renewal, err := actorOrigin(cfg.RenewalURL)
	if err != nil {
		return nil, err
	}
	if bootstrap.Raw() == renewal.Raw() || cfg.Key == nil {
		return nil, errors.New("cipherclient: actor bootstrap requires distinct origins and a registered key")
	}
	if cfg.HTTP == nil {
		cfg.HTTP = http.DefaultClient
	}
	return &Client{brokerURL: bootstrap, key: cfg.Key, http: cfg.HTTP, log: cfg.Log,
		bootstrap: &actorBootstrap{renewal: renewal}, wake: make(chan struct{}, 1), now: time.Now, after: time.After}, nil
}

func actorOrigin(address cipheraddr.Address) (cipheraddr.Address, error) {
	raw := WithoutTrailingSlashes(strings.TrimSpace(address.Raw()))
	u, err := url.Parse(raw)
	if err != nil || !TrustedBrokerURL(raw) || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return cipheraddr.Address{}, errors.New("cipherclient: actor bootstrap requires an HTTPS origin or a loopback HTTP origin")
	}
	return cipheraddr.New(raw), nil
}

func (c *Client) identityDescription() string {
	if c.bootstrap != nil {
		return "this actor's registered key"
	}
	return c.subject.Describe()
}

func (c *Client) tradeActor(ctx context.Context) (*Token, error) {
	b := c.bootstrap
	origin, path, assertion := c.brokerURL, ActorBootstrapPath, ActorBootstrapPlaceholder
	if b.id != "" {
		origin, path, assertion = b.renewal, "/v1/oauth/exchange/actor-bindings/"+url.PathEscape(b.id)+"/renew", ""
	}
	token, err := c.postAt(ctx, origin, path, assertion, nil)
	if err != nil {
		return nil, err
	}
	if token.BindingID == "" || strings.ContainsAny(token.BindingID, "/\\") || token.Owner == "" || token.BindingGeneration <= 0 {
		return nil, errors.New("cipherclient: actor exchange omitted binding metadata")
	}
	if b.id != "" && (token.BindingID != b.id || token.Owner != b.owner || token.BindingGeneration != b.generation) {
		return nil, errors.New("cipherclient: actor renewal changed the binding")
	}
	b.id, b.owner, b.generation = token.BindingID, token.Owner, token.BindingGeneration
	return token, nil
}
