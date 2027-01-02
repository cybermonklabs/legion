package dispatch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
)

type readFailure struct {
	path  string
	cause string
	err   error
}

func (f *readFailure) Error() string { return f.err.Error() }
func (f *readFailure) Unwrap() error { return f.err }

func failedRead(path, cause string, err error) error {
	return &readFailure{path: path, cause: cause, err: err}
}

func InvalidRead(path, cause string) error {
	return failedRead(path, cause, errors.New(cause))
}

func ReadFailureDetail(err error) string {
	var failure *readFailure
	if errors.As(err, &failure) {
		if failure.path != "" {
			return "GET " + failure.path + ": " + failure.cause
		}
		return failure.cause
	}
	return safeReadCause(err)
}

func safeReadCause(err error) string {
	var response *Error
	var system syscall.Errno
	var dns *net.DNSError
	var network net.Error
	switch {
	case errors.As(err, &response):
		if response.Status == http.StatusConflict && response.Code == "DOC_NEWER_CONTENT" {
			return readHTTPStatus(response.Status) + " DOC_NEWER_CONTENT"
		}
		return readHTTPStatus(response.Status)
	case errors.Is(err, ErrStoredFile):
		return ErrStoredFile.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded.Error()
	case errors.Is(err, context.Canceled):
		return context.Canceled.Error()
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		return "the connection closed before Dispatch finished its response"
	case errors.As(err, &system):
		return system.Error()
	case errors.As(err, &dns):
		return "DNS lookup failed"
	case errors.Is(err, http.ErrSchemeMismatch):
		return http.ErrSchemeMismatch.Error()
	case TransportRefusal(err):
		return "TLS negotiation or certificate verification failed"
	case errors.As(err, &network) && network.Timeout():
		return "the HTTP transport timed out"
	default:
		return "no further detail is available"
	}
}

func readHTTPStatus(status int) string {
	return strings.TrimSpace(fmt.Sprintf("HTTP %d %s", status, http.StatusText(status)))
}
