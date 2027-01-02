package dispatchhttp

import (
	"errors"
	"net"
	"strconv"
	"syscall"
	"unicode/utf8"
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
	if utf8.Valid(body) {
		return string(body)
	}
	out := make([]byte, 0, len(body))
	for at := 0; at < len(body); {
		r, size := utf8.DecodeRune(body[at:])
		if r != utf8.RuneError || size > 1 {
			out = append(out, body[at:at+size]...)
			at += size
			continue
		}
		out = utf8.AppendRune(out, utf8.RuneError)
		at += maximalSubpart(body[at:])
	}
	return string(out)
}

func maximalSubpart(b []byte) int {
	lead := b[0]
	var need int
	lower, upper := byte(0x80), byte(0xbf)
	switch {
	case lead >= 0xc2 && lead <= 0xdf:
		need = 1
	case lead == 0xe0:
		need, lower = 2, 0xa0
	case lead >= 0xe1 && lead <= 0xec, lead == 0xee, lead == 0xef:
		need = 2
	case lead == 0xed:
		need, upper = 2, 0x9f
	case lead == 0xf0:
		need, lower = 3, 0x90
	case lead >= 0xf1 && lead <= 0xf3:
		need = 3
	case lead == 0xf4:
		need, upper = 3, 0x8f
	default:
		return 1
	}
	at := 1
	for ; at <= need && at < len(b); at++ {
		if b[at] < lower || b[at] > upper {
			break
		}
		lower, upper = 0x80, 0xbf
	}
	return at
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
