package placeholder

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"

	"github.com/sjawhar/envoy/cipheraddr"
)

const Prefix = cipheraddr.PlaceholderPrefix

const MaxMintedWord = cipheraddr.MaxMintedWord

func MintedPrefix(word string) string { return cipheraddr.MintedPlaceholderPrefix(word) }

const (
	Alphabet = cipheraddr.PlaceholderAlphabet
	Length   = cipheraddr.PlaceholderLength
)

const ProxyPasswordPrefix = "airlock-"

var _ [57 - len(cipheraddr.AirlockProxyUser) - 1 - len(ProxyPasswordPrefix) - Length - len("-a-")]struct{}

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

func Whole(text, prefix string) bool { return cipheraddr.WholePlaceholder(text, prefix) }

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

func Hash(placeholder string) string {
	sum := sha256.Sum256([]byte(placeholder))
	return hex.EncodeToString(sum[:])
}

func ASCIILetterOrDigit(b byte) bool {
	return 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9'
}
