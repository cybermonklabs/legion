package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/httpoutage"
	"github.com/cybermonklabs/legion/packages/envoy/internal/nettimeout"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
	"github.com/cybermonklabs/legion/packages/envoy/tlsalert"
)

var errNothingSent = errors.New("nothing was sent")

type unreachableError struct {
	what        string
	base        cipheraddr.Address
	method, url string
	cause       error
	route       string
}

func (e *unreachableError) Error() string {
	return fmt.Sprintf("%s: %s %s (%s names %s): %v", e.what, e.method, callWords(e.base, e.url, e.route), brokerURLVar, e.base, e.cause)
}

func (e *unreachableError) Unwrap() error { return e.cause }

func callWords(base cipheraddr.Address, callURL, route string) string {
	if route == "" {
		return base.Call(callURL)
	}
	if !base.Clean() {
		return redact.NotPrinted
	}
	return strings.TrimSuffix(base.String(), "/") + route
}

func withoutTypedID(err error, route string) error {
	var failed routed
	if !errors.As(err, &failed) {
		return err
	}
	typed := failed.withRoute(route)
	if error(failed) == err {
		return typed
	}
	return redact.Masked(err, typed.Error())
}

type routed interface {
	error
	withRoute(route string) error
}

func (e *unreachableError) withRoute(route string) error {
	typed := *e
	typed.route = route
	return &typed
}

func (e *cutOffError) withRoute(route string) error {
	typed := *e
	typed.route = route
	return &typed
}

func unreachable(base cipheraddr.Address, method, callURL string, err error) error {
	cause := base.Cause(err)
	host := brokerHost(base)
	failed := func(what string) error { return &unreachableError{what, base, method, callURL, cause, ""} }
	var dns *net.DNSError
	var op *net.OpError
	switch {
	case errors.As(err, &dns) && dns.IsNotFound:
		return failed("the broker's host " + host + " does not resolve")
	case errors.As(err, &dns):
		return failed("the broker's host " + host + " name resolution failed")
	case errors.Is(err, syscall.ECONNREFUSED):
		return failed("nothing answered at " + host + ": the connection was refused")
	case nettimeout.InChain(err):
		return failed("the broker at " + host + " did not answer in time")
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH),
		errors.As(err, &op) && op.Op == "dial":
		return failed("nothing answered at " + host + ": no connection could be made")
	case peerAnswered(err):
		return failed("the broker at " + host + " answered but the exchange failed")
	default:
		return failed("the request to the broker at " + host + " failed")
	}
}

func peerAnswered(err error) bool {
	var record tls.RecordHeaderError
	var verify *tls.CertificateVerificationError
	var authority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	return errors.As(err, &record) || errors.Is(err, http.ErrSchemeMismatch) || tlsalert.In(err) || errors.As(err, &verify) ||
		errors.As(err, &authority) || errors.As(err, &hostname) || errors.As(err, &invalid) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}

type cutOffError struct {
	base        cipheraddr.Address
	method, url string
	cause       error
	route       string
}

func (e *cutOffError) Error() string {
	return e.method + " " + callWords(e.base, e.url, e.route) + ": read response: " + e.cause.Error()
}

func (e *cutOffError) Unwrap() error { return e.cause }

func retryable(err error) bool {
	var unreached *unreachableError
	if errors.As(err, &unreached) {
		return !errors.Is(err, errNothingSent)
	}
	var refusal *apiError
	if errors.As(err, &refusal) {
		return httpoutage.Is(refusal.Status)
	}
	var cut *cutOffError
	return errors.As(err, &cut)
}

func withoutQuery(err error, query string) error {
	var ue *url.Error
	if query != "" && errors.As(err, &ue) {
		ue.URL = strings.TrimSuffix(ue.URL, "?"+query)
	}
	return err
}
