// Package ownhttp is what the broker's own calls to an upstream share: the transport a caller that
// sends on one of its own builds (NewTransport), as the minters and the GitHub meter do, and the
// class a failed call is named by (Failure).
package ownhttp

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/nettimeout"
	"github.com/sjawhar/envoy/internal/tlsalert"
)

// NewTransport builds a transport with the settings net/http documents for
// http.DefaultTransport, rather than a clone of it: a clone carries whatever other code set on
// http.DefaultTransport before its caller started, TLSNextProto callbacks among them, and those
// can send a request in a way no trace reports. Each call builds a new one, which its caller alone
// holds.
func NewTransport() *http.Transport {
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

// Failure names the class of a failed call or body read on ctx, never its text, since Go's client
// quotes a malformed status line, which an upstream can fill with the credential the call carried:
// the request was cancelled or ran out of time, the upstream's name did not resolve, its TLS
// handshake failed, it answered with a TLS alert or met one this side sent (tlsalert.In, which
// reads the *net.OpError crypto/tls returns one as over TCP: its Op is no dial's), it could not be
// reached, or its answer ended early. Any other failure, such as a status line that is not HTTP,
// "gave no usable HTTP answer". The minters name their failed calls by it, and so do the group
// reader (groups.Reader), whose calls carry the reader account's token, and the GitHub meter.
func Failure(ctx context.Context, err error) string {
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
