package dispatchclient

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

const (
	proxyCodeHeader      = "Cipher-Proxy-Code"
	proxyForwardedHeader = "Cipher-Proxy-Forwarded"
)

// AirlockRefusedCode identifies a refusal written by the egress proxy.
const AirlockRefusedCode = "AIRLOCK_REFUSED"

// AirlockRefusal is the proxy's status, optional refusal code, and printable explanation.
type AirlockRefusal struct {
	Status int     `json:"status"`
	Code   *string `json:"code"`
	Said   string  `json:"said"`
}

// CheckProxyConnectResponse is a callback for http.Transport.OnProxyConnectResponse.
// It preserves the proxy's refusal before net/http reduces it to a status reason.
func CheckProxyConnectResponse(_ context.Context, _ *url.URL, connect *http.Request, answer *http.Response) error {
	if answer.StatusCode == http.StatusOK {
		return nil
	}
	said := "AIRLOCK_TUNNEL_REFUSED: the airlock proxy refused the connection (" + proxyWords(answer.Status, connect) + "); nothing was sent to Dispatch"
	return airlockError(answer.StatusCode, proxyCode(answer.Header), said, NotApplied, false)
}

func proxyDisposition(header http.Header) (own, mayHaveForwarded bool) {
	switch strings.ToLower(strings.TrimSpace(header.Get(proxyForwardedHeader))) {
	case "true":
		return false, false
	case "false":
		return true, false
	case "unknown":
		return true, true
	default:
		coded := strings.TrimSpace(header.Get(proxyCodeHeader)) != ""
		return coded, coded
	}
}

func proxyProblem(resp *http.Response, body []byte, method string) *Error {
	own, mayHaveForwarded := proxyDisposition(resp.Header)
	if !own || resp.StatusCode < http.StatusBadRequest {
		return nil
	}
	said := proxyWords(string(body), resp.Request)
	if said == "" {
		said = proxyWords(resp.Status, resp.Request)
	}
	code := proxyCode(resp.Header)
	if code != nil {
		said = *code + ": " + said
	}
	outcome := NotApplied
	if !mayHaveForwarded {
		said += "; nothing was stored"
	} else if !isRead(method) {
		outcome = Unknown
	}
	return airlockError(resp.StatusCode, code, said, outcome, mayHaveForwarded)
}

func airlockError(status int, code *string, said string, outcome Outcome, sent bool) *Error {
	failure := localError(AirlockRefusedCode, status, outcome, sent, said)
	failure.Airlock = &AirlockRefusal{Status: status, Code: code, Said: said}
	return failure
}

func asAirlockError(err error) *Error {
	var failure *Error
	if errors.As(err, &failure) && failure.Airlock != nil {
		return failure
	}
	return nil
}

var airlockCode = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

func proxyCode(header http.Header) *string {
	code := strings.TrimSpace(header.Get(proxyCodeHeader))
	if airlockCode.MatchString(code) {
		return &code
	}
	return nil
}

func proxyWords(text string, req *http.Request) string {
	if req != nil {
		for _, name := range [...]string{"Authorization", "Proxy-Authorization"} {
			schemeAndCredential := strings.Fields(req.Header.Get(name))
			if len(schemeAndCredential) == 2 {
				text = strings.ReplaceAll(text, schemeAndCredential[1], "[redacted]")
			}
		}
	}
	text = strings.Join(strings.FieldsFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
	const excerptRunes = 160
	count := 0
	for i := range text {
		if count == excerptRunes {
			return text[:i] + "…"
		}
		count++
	}
	return text
}
