package policy

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"

	jose "github.com/go-jose/go-jose/v4"
)

func readSealKey(spki string) (*rsa.PublicKey, error) {
	der, err := base64.StdEncoding.Strict().DecodeString(spki)
	if err != nil {
		return nil, errors.New("must be a base64-encoded RSA-4096 public key in SPKI form")
	}
	pub, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, errors.New("must be a base64-encoded RSA-4096 public key in SPKI form")
	}
	key, ok := pub.(*rsa.PublicKey)
	if !ok || key.N.BitLen() != 4096 {
		return nil, errors.New("must be a base64-encoded RSA-4096 public key in SPKI form")
	}
	return key, nil
}

// Seal uses the public key from the profile, never a key supplied by the caller.
func (b *GitHubBlock) Seal(payload []byte) (string, error) {
	if b == nil || b.sealKey == nil {
		return "", errors.New("the profile has no sealed delivery key")
	}
	enc, err := jose.NewEncrypter(jose.A256GCM, jose.Recipient{Algorithm: jose.RSA_OAEP_256, Key: b.sealKey}, nil)
	if err != nil {
		return "", fmt.Errorf("initialize JWE encryption: %w", err)
	}
	jwe, err := enc.Encrypt(payload)
	if err != nil {
		return "", fmt.Errorf("encrypt the JWE envelope: %w", err)
	}
	return jwe.CompactSerialize()
}
