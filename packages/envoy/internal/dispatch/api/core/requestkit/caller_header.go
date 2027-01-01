package requestkit

import (
	"net/http"

	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
)

const CallerHeader = "Dispatch-Caller"

func CallerAllowsNotModified(r *http.Request) bool {
	if r.Header.Get("Authorization") == "" && r.Header.Get("Cookie") == "" &&
		r.Header.Get(identity.UserHeader) == "" && r.Header.Get(identity.IAPAssertionHeader) == "" {
		return true
	}
	held := core.HeldCallerOf(r.Context())
	if held == nil {
		return true
	}
	_, _, resolved := held.Caller()
	return resolved
}

func AppendSFText(field []byte, text string) []byte {
	printable := true
	for index := range len(text) {
		if text[index] < 0x20 || text[index] > 0x7e {
			printable = false
			break
		}
	}
	if printable {
		field = append(field, '"')
		for index := range len(text) {
			if text[index] == '"' || text[index] == '\\' {
				field = append(field, '\\')
			}
			field = append(field, text[index])
		}
		return append(field, '"')
	}
	const lowerHex = "0123456789abcdef"
	field = append(field, '%', '"')
	for _, char := range text {
		var encoded [utf8.UTFMax]byte
		for _, octet := range encoded[:utf8.EncodeRune(encoded[:], char)] {
			if octet < 0x20 || octet > 0x7e || octet == '%' || octet == '"' {
				field = append(field, '%', lowerHex[octet>>4], lowerHex[octet&0x0f])
				continue
			}
			field = append(field, octet)
		}
	}
	return append(field, '"')
}
