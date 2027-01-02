package cipherclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proof"
)

// harnessEnrollmentExporterLabel is the TLS exporter label that binds a harness enrollment proof to
// one connection between the harness launcher and the daemon. It is not exported, so that
// HarnessEnrollmentNonce stays the one derivation of a nonce, at either end.
const harnessEnrollmentExporterLabel = "EXPORTER-legion-harness-enrollment"

const harnessEnrollmentExporterBytes = 32

var harnessEnrollmentClaim = regexp.MustCompile(`^[a-z][a-z0-9-]{0,127}$`)

// HarnessEnrollmentClientConn is the client end of a TLS 1.3 connection that this package
// opened and verified for a configured server name. Only DialHarnessEnrollmentConn makes one,
// so the server end of a connection can never sign.
//
// A *tls.Conn cannot carry this alone: it does not say which end it is, and the server end of a
// mutual-TLS connection also holds a verified chain whose leaf is valid for the configured name
// when the client presented a certificate for that name. The fields are unexported, so code
// outside this package can build only the zero value, which SignHarnessEnrollmentProof refuses.
type HarnessEnrollmentClientConn struct {
	conn       *tls.Conn
	serverName string
}

// DialHarnessEnrollmentConn runs the TLS client handshake on raw. It clones cfg (nil means an
// empty config), then sets ServerName = serverName, InsecureSkipVerify = false and
// MinVersion = tls.VersionTLS13, and clears Time and KeyLogWriter. It keeps RootCAs,
// Certificates, NextProtos and the rest. It refuses an empty serverName, a handshake error,
// anything but TLS 1.3, empty VerifiedChains, or a leaf that is not valid for serverName
// (VerifyHostname). On a refusal it closes the TLS conn.
//
// It sets those fields itself because each one decides whom a proof is signed for: a ServerName
// from the caller's config could name another server, InsecureSkipVerify would let an unverified
// peer take the proof, only TLS 1.3 binds the exporter behind the nonce to the whole handshake, a
// Time of the caller's choice would let an expired certificate verify, and a KeyLogWriter would
// write out the secrets of the connection that the proof binds. It clones cfg so that the caller's
// config is not changed. The checks after the handshake repeat what the handshake enforces with
// these settings, so that a change to the settings alone cannot hand out an unverified connection.
// It also closes raw when it refuses an empty serverName, so the caller holds nothing open after
// any refusal.
func DialHarnessEnrollmentConn(ctx context.Context, raw net.Conn, cfg *tls.Config, serverName string) (*HarnessEnrollmentClientConn, error) {
	if raw == nil {
		return nil, errors.New("the harness enrollment connection needs a network connection to run its TLS handshake on")
	}
	if serverName == "" {
		_ = raw.Close()
		return nil, errors.New("the harness enrollment connection needs a configured server name to verify the server's certificate for")
	}
	config := &tls.Config{}
	if cfg != nil {
		config = cfg.Clone()
	}
	config.ServerName = serverName
	config.InsecureSkipVerify = false
	config.MinVersion = tls.VersionTLS13
	config.Time = nil
	config.KeyLogWriter = nil
	conn := tls.Client(raw, config)
	if err := conn.HandshakeContext(ctx); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("the harness enrollment connection's TLS handshake with %q failed: %w", serverName, err)
	}
	if err := harnessEnrollmentVerified(conn, serverName); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &HarnessEnrollmentClientConn{conn: conn, serverName: serverName}, nil
}

// Conn is the connection, for the caller's traffic after the handshake.
func (c *HarnessEnrollmentClientConn) Conn() *tls.Conn {
	if c == nil {
		return nil
	}
	return c.conn
}

// harnessEnrollmentVerified checks that conn completed a TLS 1.3 handshake and verified a chain
// whose leaf is valid for serverName. It takes a nil conn without a panic, so a caller that skips
// its own check of the conn still gets a refusal.
func harnessEnrollmentVerified(conn *tls.Conn, serverName string) error {
	if conn == nil {
		return errors.New("the harness enrollment connection has no TLS connection")
	}
	state := conn.ConnectionState()
	if !state.HandshakeComplete {
		return errors.New("the harness enrollment connection's TLS handshake is not complete")
	}
	if state.Version != tls.VersionTLS13 {
		return fmt.Errorf("the harness enrollment connection negotiated %s, not TLS 1.3", tls.VersionName(state.Version))
	}
	if len(state.VerifiedChains) == 0 || len(state.VerifiedChains[0]) == 0 {
		return errors.New("the harness enrollment connection has no verified certificate chain for its server")
	}
	if err := state.VerifiedChains[0][0].VerifyHostname(serverName); err != nil {
		return fmt.Errorf("the harness enrollment connection's server certificate is not valid for %q: %w", serverName, err)
	}
	return nil
}

// SignHarnessEnrollmentProof refuses a nil conn or one with zero fields. It re-checks that the
// handshake is complete, is TLS 1.3 and has VerifiedChains. It signs POST target only when
// target == HarnessEnrollmentTarget(broker, conn.Conn(), claim).
//
// It takes a HarnessEnrollmentClientConn rather than exporter bytes or a *tls.Conn, so that the
// nonce it signs is that of a connection whose client end this process dialled and whose server
// certificate it verified for the configured name: a daemon cannot relay a proof for another
// connection, claim or broker, and the server end of a connection cannot sign at all. It re-checks
// the connection's state, the server name included, in case a caller in this package built the
// value another way. broker keeps its spelling because the broker checks a proof against its own
// public URL, which has no path, followed by the request's path, so a proof for a URL under a path
// prefix or in another spelling would never verify there.
func SignHarnessEnrollmentProof(key *ecdsa.PrivateKey, enrollmentID, broker string, conn *HarnessEnrollmentClientConn, claim, target string, now time.Time) (string, error) {
	if key == nil || enrollmentID == "" {
		return "", errors.New("the harness enrollment proof needs a live enrollment and its key")
	}
	if conn == nil || conn.conn == nil || conn.serverName == "" {
		return "", errors.New("the harness enrollment proof needs a connection that DialHarnessEnrollmentConn opened and verified")
	}
	if err := harnessEnrollmentVerified(conn.conn, conn.serverName); err != nil {
		return "", fmt.Errorf("the harness enrollment proof refuses its connection: %w", err)
	}
	want, err := HarnessEnrollmentTarget(broker, conn.conn, claim)
	if err != nil {
		return "", err
	}
	if target != want {
		return "", errors.New("the harness enrollment challenge does not name this broker, claim and connection")
	}
	return proof.Sign(key, enrollmentID, http.MethodPost, target, now)
}

// HarnessEnrollmentTarget is the one URL that a harness enrollment proof for broker, claim and
// conn signs: broker (https, a host, no user, path, query or fragment; trailing slashes trimmed;
// host case and port kept byte for byte) + "/v1/harness-enrollments/" + claim + "/" +
// HarnessEnrollmentNonce(conn, claim). It refuses a broker, a claim or a connection that those
// rules or HarnessEnrollmentNonce refuse.
//
// SignHarnessEnrollmentProof compares its target with this URL, and a caller that checks a
// challenge's URL before it asks for a proof compares with it as well, so that no caller keeps a
// copy of these rules that could drift from the signer's.
func HarnessEnrollmentTarget(broker string, conn *tls.Conn, claim string) (string, error) {
	base, ok := harnessEnrollmentBroker(broker)
	if !ok {
		return "", errors.New("the harness enrollment proof needs a configured HTTPS broker URL with no path")
	}
	if !harnessEnrollmentClaim.MatchString(claim) {
		return "", errors.New("the harness enrollment proof needs a valid claim, one that matches ^[a-z][a-z0-9-]{0,127}$")
	}
	nonce, err := HarnessEnrollmentNonce(conn, claim)
	if err != nil {
		return "", fmt.Errorf("the harness enrollment proof has no nonce for its connection: %w", err)
	}
	return base + "/v1/harness-enrollments/" + claim + "/" + nonce, nil
}

// HarnessEnrollmentNonce is the one nonce derivation, for either end (the verifier calls it on
// its own server end). It refuses a nil conn, an incomplete handshake, anything but TLS 1.3, and
// a claim that does not match ^[a-z][a-z0-9-]{0,127}$. It returns base64.RawURLEncoding of
// ExportKeyingMaterial("EXPORTER-legion-harness-enrollment", []byte(claim), 32).
//
// Both ends of one TLS 1.3 connection export the same bytes for the label and the claim, and no
// other connection or claim gives the same bytes, so a nonce names one connection and one claim.
// It needs TLS 1.3 because a TLS 1.2 exporter is bound to the whole handshake only when both ends
// negotiated the extended master secret, and a TLS 1.3 exporter always is.
func HarnessEnrollmentNonce(conn *tls.Conn, claim string) (string, error) {
	if conn == nil {
		return "", errors.New("the harness enrollment nonce has no TLS connection")
	}
	state := conn.ConnectionState()
	if !state.HandshakeComplete {
		return "", errors.New("the harness enrollment nonce needs a TLS connection whose handshake is complete")
	}
	if state.Version != tls.VersionTLS13 {
		return "", fmt.Errorf("the harness enrollment nonce needs TLS 1.3, and the connection negotiated %s", tls.VersionName(state.Version))
	}
	if !harnessEnrollmentClaim.MatchString(claim) {
		return "", errors.New("the harness enrollment nonce needs a claim that matches ^[a-z][a-z0-9-]{0,127}$")
	}
	exporter, err := state.ExportKeyingMaterial(harnessEnrollmentExporterLabel, []byte(claim), harnessEnrollmentExporterBytes)
	if err != nil {
		return "", fmt.Errorf("the harness enrollment nonce could not export keying material from the TLS connection: %w", err)
	}
	if len(exporter) != harnessEnrollmentExporterBytes {
		return "", errors.New("the TLS connection exported the wrong number of bytes for the harness enrollment nonce")
	}
	return base64.RawURLEncoding.EncodeToString(exporter), nil
}

func harnessEnrollmentBroker(raw string) (string, bool) {
	broker := strings.TrimRight(raw, "/")
	u, err := url.Parse(broker)
	if err != nil || !u.IsAbs() || u.Scheme != "https" || u.Opaque != "" || u.Host == "" || u.Hostname() == "" ||
		u.User != nil || u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		strings.ContainsAny(broker, "?#") {
		return "", false
	}
	return broker, true
}
