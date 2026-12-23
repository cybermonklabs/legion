// Package placeholder is the airlock's placeholders: the strings the broker hands a command in
// place of a value its proxy holds, how they are drawn, and the one form of them any query
// carries. A secret's release (internal/cipher/requests) and a grant of a capability the broker
// mints and holds (requests.MintedKind) mint them, and the broker's log mask
// (internal/cipher/logmask) reads them out of every line. Their form is cipheraddr's (its package
// doc says why), and each form name here is one of cipheraddr's.
package placeholder

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"

	"github.com/sjawhar/envoy/cipheraddr"
)

// Prefix is cipheraddr.PlaceholderPrefix.
const Prefix = cipheraddr.PlaceholderPrefix

// MaxMintedWord is cipheraddr.MaxMintedWord.
const MaxMintedWord = cipheraddr.MaxMintedWord

// MintedPrefix is cipheraddr.MintedPlaceholderPrefix.
func MintedPrefix(word string) string { return cipheraddr.MintedPlaceholderPrefix(word) }

// Alphabet and Length are cipheraddr.PlaceholderAlphabet and cipheraddr.PlaceholderLength.
const (
	Alphabet = cipheraddr.PlaceholderAlphabet
	Length   = cipheraddr.PlaceholderLength
)

// ProxyPasswordPrefix identifies proxy passwords for redaction.
const ProxyPasswordPrefix = "airlock-"

// Basic authentication must fit on one Base64 line in clients that wrap at 76 characters.
var _ [57 - len(cipheraddr.AirlockProxyUser) - 1 - len(ProxyPasswordPrefix) - Length - len("-a-")]struct{}

// Mint draws one placeholder opening with prefix, Prefix or a MintedPrefix, from crypto/rand.
//
// Each character takes its own uniform 64-bit draw reduced modulo 62. 62 does not divide 2^64, so
// the first 2^64 mod 62 characters of the alphabet are favoured by about one part in 2^58 — a
// difference nothing can observe — where the obvious byte-per-character reduction would favour
// the first eight characters by one part in four. Reducing a wide draw rejects nothing and so
// always costs one read of the random source, where redrawing a byte until it falls below 248
// loops an unbounded number of times.
func Mint(prefix string) (string, error) {
	draws := make([]byte, 8*Length)
	if _, err := rand.Read(draws); err != nil {
		return "", fmt.Errorf("mint an airlock placeholder: %w", err)
	}
	out := make([]byte, 0, len(prefix)+Length)
	out = append(out, prefix...)
	for i := range Length {
		out = append(out, Alphabet[binary.BigEndian.Uint64(draws[8*i:])%uint64(len(Alphabet))])
	}
	return string(out), nil
}

// Whole is cipheraddr.WholePlaceholder.
func Whole(text, prefix string) bool { return cipheraddr.WholePlaceholder(text, prefix) }

// MintedFromProxyPassword reads the kind and random part of a compact OAuth
// password. The final hyphen distinguishes it from every application
// placeholder, including those with custom prefixes, and from stored grants'
// proxy passwords: they all end in a letter or digit.
func MintedFromProxyPassword(password string) (word, random string) {
	const bodyEnd = len(ProxyPasswordPrefix) + Length
	if len(password) != bodyEnd+len("-a-") || !Whole(password[:bodyEnd], ProxyPasswordPrefix) {
		return "", ""
	}
	switch password[bodyEnd:] {
	case "-a-":
		return "approve", password[len(ProxyPasswordPrefix):bodyEnd]
	case "-r-":
		return "result", password[len(ProxyPasswordPrefix):bodyEnd]
	default:
		return "", ""
	}
}

// Hash is a placeholder's SHA-256 in hex: the key airlock_placeholders and result_grants hold it
// under, and the only form of it any query carries, so the plaintext a command holds never
// reaches a statement log, pg_stat_statements or a database error.
func Hash(placeholder string) string {
	sum := sha256.Sum256([]byte(placeholder))
	return hex.EncodeToString(sum[:])
}

// ASCIILetterOrDigit is whether b is an ASCII letter or digit, the left-boundary rule for a
// kind's own placeholder_prefix: a kind prefix right after one of these does not open a
// placeholder. The proxy's leftover scan and the broker's log mask both call this function for
// the one rule.
func ASCIILetterOrDigit(b byte) bool {
	return 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9'
}
