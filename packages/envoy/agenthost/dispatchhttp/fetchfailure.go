package dispatchhttp

import (
	"errors"
	"net"
	"strconv"
	"syscall"
	"unicode/utf8"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

var errnoNames = map[syscall.Errno]string{
	syscall.ECONNREFUSED:  "ECONNREFUSED",
	syscall.ECONNRESET:    "ECONNRESET",
	syscall.EHOSTUNREACH:  "EHOSTUNREACH",
	syscall.ENETUNREACH:   "ENETUNREACH",
	syscall.ETIMEDOUT:     "ETIMEDOUT",
	syscall.EPIPE:         "EPIPE",
	syscall.EADDRNOTAVAIL: "EADDRNOTAVAIL",
	syscall.EACCES:        "EACCES",
	syscall.EPERM:         "EPERM",
}

var notConnected = map[string]bool{"ECONNREFUSED": true, "EHOSTUNREACH": true, "ENETUNREACH": true}

func fetchFailureClass(err error) (string, bool) {
	var header *hookkit.FetchHeaderError
	if errors.As(err, &header) {
		return "TypeError (message withheld)", false
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		if dns.IsNotFound {
			return "getaddrinfo ENOTFOUND", true
		}
		return "getaddrinfo EAI_AGAIN", true
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		var errno syscall.Errno
		if errors.As(err, &errno) {
			if name, ok := errnoNames[errno]; ok {
				return name, notConnected[name]
			}
		}
		return "ECONNREFUSED", true
	}
	return "ECONNRESET", false
}

func decodeText(body []byte) string {
	if len(body) >= 3 && body[0] == 0xef && body[1] == 0xbb && body[2] == 0xbf {
		body = body[3:]
	}
	return hookkit.DecodeUTF8(body)
}

func decodeURIComponentOr(text string) string {
	out := make([]byte, 0, len(text))
	for at := 0; at < len(text); at++ {
		if text[at] != '%' {
			out = append(out, text[at])
			continue
		}
		if at+2 >= len(text) {
			return text
		}
		value, err := strconv.ParseUint(text[at+1:at+3], 16, 8)
		if err != nil {
			return text
		}
		out = append(out, byte(value))
		at += 2
	}
	if !utf8.Valid(out) {
		return text
	}
	return string(out)
}
