package dispatchsettings

import (
	"crypto"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	dpopAlgorithm    = "ES256"
	sessionProofType = "agent-secrets-proof+jwt"
)

type dpopKey struct {
	private *ecdsa.PrivateKey
	x, y    string
}

func (k *dpopKey) jwkText() string {
	return `{"kty":"EC","crv":"P-256","x":` + hookkit.QuoteJS(k.x) + `,"y":` + hookkit.QuoteJS(k.y) + `}`
}

func base64URL(raw []byte) string { return base64.RawURLEncoding.EncodeToString(raw) }

func targetURI(raw string) (string, error) {
	parsed, err := hookkit.ParseURL(raw, nil)
	if err != nil {
		return "", &namedError{message: "Invalid URL", name: "TypeError"}
	}
	return parsed.Protocol() + "//" + parsed.Host() + parsed.Pathname(), nil
}

func (k *dpopKey) signed(header string, claims string) (string, error) {
	input := base64URL([]byte(header)) + "." + base64URL([]byte(claims))
	digest := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, k.private, digest[:])
	if err != nil {
		return "", err
	}
	signature := make([]byte, 64)
	r.FillBytes(signature[:32])
	s.FillBytes(signature[32:])
	return input + "." + base64URL(signature), nil
}

func proofTime() string { return strconv.FormatInt(time.Now().UnixMilli()/1000, 10) }

func (k *dpopKey) proof(method, url, nonce, accessToken string) (string, error) {
	target, err := targetURI(url)
	if err != nil {
		return "", err
	}
	claims := `{"jti":` + hookkit.QuoteJS(hookkit.RandomUUID()) + `,"htm":` + hookkit.QuoteJS(strings.ToUpper(method)) + `,"htu":` + hookkit.QuoteJS(target) + `,"iat":` + proofTime()
	if nonce != "" {
		claims += `,"nonce":` + hookkit.QuoteJS(nonce)
	}
	if accessToken != "" {
		digest := sha256.Sum256([]byte(accessToken))
		claims += `,"ath":` + hookkit.QuoteJS(base64URL(digest[:]))
	}
	claims += "}"
	return k.signed(`{"typ":"dpop+jwt","alg":"`+dpopAlgorithm+`","jwk":`+k.jwkText()+`}`, claims)
}

func dpopKeyOf(private *ecdsa.PrivateKey) *dpopKey {
	point, _ := private.PublicKey.ECDH()
	raw := point.Bytes()
	return &dpopKey{private: private, x: base64URL(raw[1:33]), y: base64URL(raw[33:65])}
}

func newDPoPKey() *dpopKey {
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	return dpopKeyOf(private)
}

func keyRefusal(message string, setting bool) error {
	if setting {
		return newSettingError(message)
	}
	return errors.New(message)
}

func privateKeyOf(pkcs8PEM string) (crypto.PrivateKey, bool) {
	rest := []byte(pkcs8PEM)
	for {
		block, next := pem.Decode(rest)
		if block == nil {
			return nil, false
		}
		rest = next
		switch block.Type {
		case "PRIVATE KEY":
			key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
			return key, err == nil
		case "EC PRIVATE KEY":
			key, err := x509.ParseECPrivateKey(block.Bytes)
			return key, err == nil
		case "RSA PRIVATE KEY":
			key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
			return key, err == nil
		case "ENCRYPTED PRIVATE KEY":
			return nil, false
		}
	}
}

func curveText(key crypto.PrivateKey) string {
	switch typed := key.(type) {
	case *ecdsa.PrivateKey:
		switch typed.Curve {
		case elliptic.P224():
			return "EC P-224"
		case elliptic.P384():
			return "EC P-384"
		case elliptic.P521():
			return "EC P-521"
		}
		return "EC with no curve"
	case *rsa.PrivateKey:
		return "RSA with no curve"
	case ed25519.PrivateKey:
		return "OKP Ed25519"
	case *ecdh.PrivateKey:
		return "OKP X25519"
	}
	return "undefined with no curve"
}

func p256Key(key crypto.PrivateKey, name string, setting bool) (*dpopKey, error) {
	if private, ok := key.(*ecdsa.PrivateKey); ok && private.Curve == elliptic.P256() {
		return dpopKeyOf(private), nil
	}
	return nil, keyRefusal(name+" is not a P-256 key ("+curveText(key)+"), and a DPoP proof is signed "+dpopAlgorithm, setting)
}

func importDPoPKey(pkcs8PEM, name string, setting bool) (*dpopKey, error) {
	key, ok := privateKeyOf(pkcs8PEM)
	if !ok {
		return nil, keyRefusal("read "+name+": it does not parse as a PKCS#8 PEM private key", setting)
	}
	return p256Key(key, name, setting)
}

func sessionProof(pkcs8PEM, name, enrollmentID, method, url string, setting bool) (string, error) {
	if enrollmentID == "" {
		return "", errors.New(name + " names no enrollment to prove")
	}
	key, err := importDPoPKey(pkcs8PEM, name, setting)
	if err != nil {
		return "", err
	}
	target, err := targetURI(url)
	if err != nil {
		return "", err
	}
	header := `{"alg":"` + dpopAlgorithm + `","jwk":` + key.jwkText() + `,"typ":"` + sessionProofType + `"}`
	claims := `{"jti":` + hookkit.QuoteJS(hookkit.RandomUUID()) + `,"iat":` + proofTime() + `,"htm":` + hookkit.QuoteJS(strings.ToUpper(method)) + `,"htu":` + hookkit.QuoteJS(target) + `,"eid":` + hookkit.QuoteJS(enrollmentID) + `}`
	return key.signed(header, claims)
}
