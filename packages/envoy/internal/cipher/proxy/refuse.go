// packages/envoy/internal/cipher/proxy/refuse.go
// How a refusal of a grant read is answered: the 407 that asks a command for its credential
// again, the one rule a failed read of a grant is answered by (grantRefusal), the codes of
// those answers, and how such a refusal names the password no grant was read for
// (presentedPlaceholder). The writer of every refusal of this port is refuse (bound.go).
package proxy

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/placeholder"
)

// presentedHashChars is how many hexadecimal characters of a password's SHA-256 a refusal's line
// names (presentedPlaceholder): 64 bits, which tell the placeholders a broker holds apart.
const presentedHashChars = 16

// presentedPlaceholder is how the refusal of a request whose proxy password opened no grant names
// that password: the first presentedHashChars hexadecimal characters of its SHA-256
// (placeholder.Hash), which is the key the broker's store holds a placeholder under, and "" for a
// password that is not one whole placeholder under a prefix of the rules the broker holds now
// (placeholderInPrefixes: the default prefix, a minted kind's, and each kind's placeholder_prefix).
//
// The password is the credential itself, so the line never writes it. A placeholder the broker
// minted is 32 random characters of 62 after its prefix (placeholder.Length), so a prefix of its
// hash gives a reader nothing to turn back into it, and still tells one password's refusals from
// another's and finds the store's row of it while the store holds one. Any other password is
// whatever a command put there, which may be text short enough that a dictionary turns its hash
// back into it, so it is named by nothing.
func (s *Server) presentedPlaceholder(password string) string {
	if password == "" || placeholderInPrefixes(password, placeholderPrefixes(s.grants.AirlockRules())) != password {
		return ""
	}
	return placeholder.Hash(password)[:presentedHashChars]
}

// refuseCredential answers 407 and asks for the credential again (refuse, with the challenge a
// client sends its credential again on). Nothing is tunnelled and nothing is dialled: a request
// that reaches here never left the broker.
func (s *Server) refuseCredential(w http.ResponseWriter, r *http.Request, c call, code, why string) {
	w.Header().Set("Proxy-Authenticate", `Basic realm="airlock"`)
	s.refuse(w, r, c, http.StatusProxyAuthRequired, code, why)
}

// refuseRead answers a proxy request whose grant read failed, by the one rule for a failed read
// (grantRefusal), which reads ctx, the context the read ran on. A 407 is the broker's own words
// for why this credential opens nothing - an unknown or ended grant, an enrollment whose lease
// lapsed, a grant every one of whose names is withheld - and never the placeholder itself, which
// a command's own proxy error line would otherwise print and keep. A 503 is a read that did not
// happen, which grantRefusal has logged: a failure of the broker's, and no refusal of the caller.
// Any other status is the broker's own refusal of this grant, in its own words.
func (s *Server) refuseRead(ctx context.Context, w http.ResponseWriter, r *http.Request, c call, read string, err error) {
	status, code, why := s.grantRefusal(ctx, read, err)
	switch status {
	case http.StatusProxyAuthRequired:
		s.refuseCredential(w, r, c, code, why)
	case http.StatusServiceUnavailable:
		fail(w, http.StatusServiceUnavailable, code, why)
	default:
		s.refuse(w, r, c, status, code, why)
	}
}
