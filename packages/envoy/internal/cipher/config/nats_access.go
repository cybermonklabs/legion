package config

import (
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/accesswire"
)

// NATSAccessKeysVariable names Dispatch's public keys, by which a broker verifies Dispatch's list of who
// may see which project. Without it the broker judges nobody by that list, and its auth service follows no
// Dispatch.
const NATSAccessKeysVariable = "BROKER_NATS_ACCESS_LIST_KEYS"

func parseDispatchAccessKeys(raw string) (*accesswire.Keys, error) {
	entries := strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
	switch {
	case raw == "":
		return nil, nil
	case len(entries) == 0:
		return nil, fmt.Errorf("%s is set and names no key", NATSAccessKeysVariable)
	}
	public := make([]*ecdsa.PublicKey, 0, len(entries))
	for i, entry := range entries {
		refused := func() (*accesswire.Keys, error) {
			return nil, fmt.Errorf("%s entry %d must be the base64 of a PKIX P-256 public key", NATSAccessKeysVariable, i+1)
		}
		der, err := base64.StdEncoding.Strict().DecodeString(entry)
		if err != nil {
			return refused()
		}
		parsed, err := x509.ParsePKIXPublicKey(der)
		if err != nil {
			return refused()
		}
		key, ok := parsed.(*ecdsa.PublicKey)
		if !ok {
			return refused()
		}
		if _, err := accesswire.NewKeys(key); err != nil {
			return refused()
		}
		public = append(public, key)
	}
	keys, err := accesswire.NewKeys(public...)
	if err != nil {
		return nil, err
	}
	return &keys, nil
}

func loadDispatchAccess(getenv func(string) string, cfg *Config) error {
	keys, err := parseDispatchAccessKeys(getenv(NATSAccessKeysVariable))
	if err != nil || keys == nil {
		return err
	}
	if cfg.ProjectAccessURL == "" {
		return fmt.Errorf("%s needs BROKER_PROJECT_ACCESS_URL and BROKER_PROJECT_ACCESS_TOKEN_FILE", NATSAccessKeysVariable)
	}
	cfg.NATS.AccessKeys = keys
	return nil
}
