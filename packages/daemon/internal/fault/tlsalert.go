package fault

import (
	"crypto/tls"
	"net"
	"slices"
)

// TLSAlert reports whether err carries a TLS alert, the far side's or the client's own, at any point of
// the connection, anywhere in its tree. Over TCP, Go's TLS client returns a fatal alert the far side
// sent as a *net.OpError whose Op is "remote error", and one it sent itself, on a record or a
// handshake message of the far side's it could not take, a record that fails to decrypt among
// them, as a *net.OpError whose Op is "local error", each holding crypto/tls's own unexported alert
// type (crypto/tls/conn.go). Over QUIC, crypto/tls returns a tls.AlertError (crypto/tls/alert.go).
// So the alert is read by that Op or that type, never by the error's text. Each error of the tree
// is read, through Unwrap() error and through each error of Unwrap() []error, where errors.As would
// stop at the first *net.OpError: an error that joins what several addresses or attempts answered
// can hold a refused dial ahead of the alert.
//
// The daemon's StoreOpen policy, NATS authentication, Dispatch, and Cipher use
// this check. The Envoy module has an equivalent check in its own tlsalert package.
func TLSAlert(err error) bool {
	switch err := err.(type) {
	case *net.OpError:
		if err.Op == "remote error" || err.Op == "local error" {
			return true
		}
	case tls.AlertError:
		return true
	}
	switch err := err.(type) {
	case interface{ Unwrap() error }:
		return TLSAlert(err.Unwrap())
	case interface{ Unwrap() []error }:
		return slices.ContainsFunc(err.Unwrap(), TLSAlert)
	}
	return false
}
