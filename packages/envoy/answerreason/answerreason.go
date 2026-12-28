// Package answerreason says why a service's answer could not be used, in fixed words and none of
// the answer's or the network's: a service may echo a credential in its answer, and Go's decoder
// and net/http quote the bytes they could not read. Each client whose failures operators read says
// a decoding failure with Decode and a failed request with Request, so the same failure reads the
// same from each service.
package answerreason

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"syscall"
)

// Decode is why Go's JSON decoder could not read an answer, from err, the decoder's error: the
// kind of failure, and the byte the decoder stopped at or the Go type it wanted. The decoder's own
// message is not used: it can quote the answer (a syntax error names the byte it stopped at, a
// type error the number it found).
func Decode(err error) string {
	var syntax *json.SyntaxError
	var kind *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syntax):
		return fmt.Sprintf("its answer is not JSON: the decoder stopped at byte %d", syntax.Offset)
	case errors.As(err, &kind):
		return fmt.Sprintf("its answer is JSON of another shape: the decoder wanted a %s", kind.Type)
	}
	return "its answer could not be decoded (the decoder's error is not printed)"
}

// Kind is a kind of failed request.
type Kind int

const (
	// RedirectedElsewhere is an answer that redirects to another origin, which is not followed.
	RedirectedElsewhere Kind = iota + 1
	// LocationUnparsed is an answer that redirects to a Location that does not parse as a URL.
	LocationUnparsed
	// Unread is an answer that came and could not be read: its status line, a header or trailer
	// line, or its body.
	Unread
	// Unanswered is a request that got no answer.
	Unanswered
)

// Failure is a request that failed for a reason of Kind. Err is the transport's own error, which
// can quote the answer or the network: Failure's text never holds it.
type Failure struct {
	Kind Kind
	Err  error
}

func (f *Failure) Error() string {
	reason, _ := Request(f)
	return reason
}

func (f *Failure) Unwrap() error { return f.Err }

// Request is why a request failed, for the Failure in err's chain: its kind, and for an unanswered
// request the kind of the network's failure, in fixed words. It reports false when err holds no
// Failure.
func Request(err error) (string, bool) {
	var failure *Failure
	if !errors.As(err, &failure) {
		return "", false
	}
	switch failure.Kind {
	case RedirectedElsewhere:
		return "its answer redirects to another origin, which is not followed (the Location is not printed)", true
	case LocationUnparsed:
		return "its answer redirects to a Location that does not parse as a URL (the Location is not printed)", true
	case Unread:
		return "its answer could not be read (the reader's error quotes the answer, and is not printed)", true
	case Unanswered:
		return unanswered(failure.Err), true
	}
	return "the request failed (its error is not printed)", true
}

func unanswered(err error) string {
	var dns *net.DNSError
	var certificate *tls.CertificateVerificationError
	var dial *net.OpError
	var timeout interface{ Timeout() bool }
	switch {
	case errors.Is(err, context.Canceled):
		return "it got no answer: the request was canceled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return "it got no answer in time"
	case errors.As(err, &dns):
		return "it got no answer: its host name does not resolve"
	case errors.As(err, &certificate):
		return "it got no answer: its TLS certificate does not verify (the certificate's names are not printed)"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "it got no answer: it refused the connection"
	case errors.As(err, &dial) && dial.Op == "dial":
		return "it got no answer: no connection could be made"
	}
	return "it got no answer (the network's error is not printed)"
}
