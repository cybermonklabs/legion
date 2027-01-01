package ciphertoken

import (
	"net"
	"net/url"
	"strings"
	"time"

	"authelia.com/provider/oauth2/handler/rfc9449"
)

// RequestProof is what the proof of one HTTP request says, once its signature holds.
type RequestProof struct {
	// Thumbprint names the key that signed the proof.
	Thumbprint string
	ID         string
	Nonce      string
	IssuedAt   time.Time
}

// ReadRequestProof reads a DPoP proof (RFC 9449) that was signed for a request of this method and URL, and
// that stands alone: it goes with no access token. The caller decides whose key it is, whether the proof
// is recent, whether it answers the caller's own nonce, and whether it was used before.
func ReadRequestProof(proof, method, target string) (RequestProof, error) {
	parsed, err := rfc9449.ParseProof(proof, proofAlgorithms)
	if err != nil {
		return RequestProof{}, &ProofClaimError{Claim: parseRefusalClaim(proof, err)}
	}
	switch {
	case parsed.Method != method:
		return RequestProof{}, &ProofClaimError{Claim: "htm"}
	case !sameTarget(parsed.URL, target):
		return RequestProof{}, &ProofClaimError{Claim: "htu"}
	case parsed.AccessTokenHash != "":
		return RequestProof{}, &ProofClaimError{Claim: "ath"}
	}
	return RequestProof{Thumbprint: parsed.Thumbprint, ID: parsed.ID, Nonce: parsed.Nonce, IssuedAt: parsed.IssuedAt}, nil
}

// sameTarget reports whether two URLs name one HTTP resource. A client may write the scheme's own port or leave it out.
func sameTarget(signed, target string) bool {
	a, aErr := url.Parse(signed)
	b, bErr := url.Parse(target)
	if aErr != nil || bErr != nil || a.Host == "" || a.RawQuery != "" || a.Fragment != "" || a.User != nil {
		return false
	}
	return strings.EqualFold(a.Scheme, b.Scheme) && a.EscapedPath() == b.EscapedPath() && strings.EqualFold(hostPort(a), hostPort(b))
}

func hostPort(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[strings.ToLower(u.Scheme)]
	}
	return net.JoinHostPort(u.Hostname(), port)
}
