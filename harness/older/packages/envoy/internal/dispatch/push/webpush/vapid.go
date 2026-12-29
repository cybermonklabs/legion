package webpush

import (
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
)

// ParsePrivateKey reads the raw base64url P-256 scalar in the VAPID key setting.
func ParsePrivateKey(b64 string) (*ecdh.PrivateKey, *ecdsa.PrivateKey, error) {
	var raw [32]byte
	encoding := base64.RawURLEncoding.Strict()
	if len(b64) != encoding.EncodedLen(len(raw)) {
		return nil, nil, errors.New("VAPID key must be an unpadded base64url-encoded 32-byte P-256 scalar")
	}
	n, err := encoding.Decode(raw[:], []byte(b64))
	if err != nil {
		return nil, nil, fmt.Errorf("decode VAPID key: %w", err)
	}
	signing, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), raw[:n])
	if err != nil {
		return nil, nil, fmt.Errorf("parse VAPID key: %w", err)
	}
	key, err := signing.ECDH()
	if err != nil {
		return nil, nil, fmt.Errorf("parse VAPID key: %w", err)
	}
	return key, signing, nil
}

// PublicKey returns the unpadded base64url uncompressed point for push subscriptions.
func PublicKey(key *ecdh.PrivateKey) string {
	return base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes())
}

// Authorization signs a VAPID token for the push service, not the individual subscription URL.
func Authorization(endpoint string, key *ecdsa.PrivateKey, subject string, now time.Time) (string, error) {
	audience, err := endpointOrigin(endpoint)
	if err != nil {
		return "", err
	}
	public, err := key.PublicKey.Bytes()
	if err != nil {
		return "", err
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(struct {
		Audience string `json:"aud"`
		Expiry   int64  `json:"exp"`
		Subject  string `json:"sub"`
	}{audience, now.Add(12 * time.Hour).Unix(), subject})
	if err != nil {
		return "", err
	}
	signed, err := signer.Sign(payload)
	if err != nil {
		return "", err
	}
	token, err := signed.CompactSerialize()
	if err != nil {
		return "", err
	}
	return "vapid t=" + token + ", k=" + base64.RawURLEncoding.EncodeToString(public), nil
}

func endpointOrigin(endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" {
		return "", errors.New("invalid web push endpoint URL")
	}
	host := strings.ToLower(u.Hostname())
	if port := u.Port(); port != "" {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			return "", errors.New("invalid web push endpoint port")
		}
		if !(u.Scheme == "https" && number == 443 || u.Scheme == "http" && number == 80) {
			return u.Scheme + "://" + net.JoinHostPort(host, strconv.FormatUint(number, 10)), nil
		}
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return u.Scheme + "://" + host, nil
}
