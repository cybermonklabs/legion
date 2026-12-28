package oauthstore

import (
	"errors"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

var ErrMintedGrantNotLive = errors.New("oauthstore: no live minted grant")

type MintedGrant struct {
	ID                          string
	PlaceholderSHA256           string
	Subject, Session, Principal string

	Scopes []string

	Claims oauthwire.Claims

	ExpiresAt time.Time

	EntryDigest string
}
