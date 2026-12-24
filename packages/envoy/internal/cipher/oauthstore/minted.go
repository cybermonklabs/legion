package oauthstore

import (
	"errors"
	"time"
)

var ErrMintedGrantNotLive = errors.New("oauthstore: no live minted grant")

type MintedGrant struct {
	ID                          string
	PlaceholderSHA256           string
	Subject, Session, Principal string
	Scopes                      []string
	Extra                       map[string]any
	ExpiresAt                   time.Time
	EntryDigest                 string
}
