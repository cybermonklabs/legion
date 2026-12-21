// Package placeholder is the airlock's placeholders: the strings the broker hands a command in
// place of a value its proxy holds, how they are drawn, and the one form of them any query
// carries. A secret's release (internal/cipher/requests) and a grant of a capability the broker
// mints and holds (requests.MintedKind) mint them, and the broker's log mask
// (internal/cipher/logmask) reads them out of every line. Their form (the prefixes, the length,
// the alphabet and the whole-string check) is cipheraddr's, which a client that checks a
// placeholder reads without linking the drawing; each form name here is cipheraddr's.
package placeholder

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"

	"github.com/sjawhar/envoy/cipheraddr"
)

// Prefix opens every placeholder of a kind that sets no placeholder_prefix, so a value that leaks
// into a log or a bug report is recognizable for what it is: a string that stands for a secret
// rather than a secret. A kind of the profiles file that sets one opens its placeholders with that
// prefix in place of this one (proxyrules.Kind.PlaceholderPrefix, logmask.AddPrefixes). It is
// cipheraddr.PlaceholderPrefix, which packages/daemon, outside this module's internal packages,
// reads too.
const Prefix = cipheraddr.PlaceholderPrefix

// MaxMintedWord is cipheraddr.MaxMintedWord: the longest word a minted kind's prefix may hold.
const MaxMintedWord = cipheraddr.MaxMintedWord

// MintedPrefix is cipheraddr.MintedPlaceholderPrefix: the prefix of a grant of a capability the
// broker mints and holds (requests.MintedKind), Prefix, the kind's word and a hyphen.
func MintedPrefix(word string) string { return cipheraddr.MintedPlaceholderPrefix(word) }

// Alphabet and Length are cipheraddr.PlaceholderAlphabet and cipheraddr.PlaceholderLength: what
// follows a prefix, and what Mint draws.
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

// Whole is cipheraddr.WholePlaceholder: whether text is a placeholder Mint(prefix) can draw and
// nothing more, prefix then Length characters of Alphabet.
func Whole(text, prefix string) bool { return cipheraddr.WholePlaceholder(text, prefix) }

// ProxyPasswordForMintedPlaceholder changes the public prefix and keeps every
// random character. Only the encoded password authenticates a newly issued
// OAuth grant; the original string still identifies the value to swap.
func ProxyPasswordForMintedPlaceholder(held string) string {
	switch {
	case Whole(held, Prefix+"approve-"):
		return ProxyPasswordPrefix + held[len(held)-Length:] + "-a-"
	case Whole(held, Prefix+"result-"):
		return ProxyPasswordPrefix + held[len(held)-Length:] + "-r-"
	default:
		return ""
	}
}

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

// ASCIILetterOrDigit is cipheraddr.ASCIILetterOrDigit: the left-boundary rule for a kind's own
// placeholder_prefix, which the proxy's leftover scan and the broker's log mask both call.
func ASCIILetterOrDigit(b byte) bool { return cipheraddr.ASCIILetterOrDigit(b) }
