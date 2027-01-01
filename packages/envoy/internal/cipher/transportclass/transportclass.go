// Package transportclass names the class of a failed HTTP exchange, never its error's text.
package transportclass

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"

	"github.com/cybermonklabs/legion/packages/envoy/internal/nettimeout"
	"github.com/cybermonklabs/legion/packages/envoy/tlsalert"
)

// Of is the class of err, the failure of an HTTP request, of the read of its answer or of its
// close under ctx, such as "could not be reached" or "did not answer in time". The error itself
// can carry a host, a signed query or a token; the class carries none of them.
func Of(ctx context.Context, err error) string {
	var dns *net.DNSError
	var op *net.OpError
	var certificate *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	switch {
	case errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled):
		return "was cancelled before it answered"
	case nettimeout.InChain(err):
		return "did not answer in time"
	case errors.As(err, &dns):
		return "could not be resolved"
	case errors.As(err, &certificate) || errors.As(err, &record):
		return "failed its TLS handshake"
	case tlsalert.In(err):
		return "answered, but the TLS exchange failed"
	case errors.As(err, &op):
		return "could not be reached"
	case errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF):
		return "ended its answer early"
	}
	return "gave no usable HTTP answer"
}
