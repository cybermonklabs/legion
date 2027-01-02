package cipherclient

import (
	"crypto/ecdsa"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proof"
)

// HarnessEnrollmentExporterLabel is the TLS exporter label that binds a harness enrollment proof to
// one connection between the harness launcher and the daemon.
const HarnessEnrollmentExporterLabel = "EXPORTER-legion-harness-enrollment"

const harnessEnrollmentExporterBytes = 32

var harnessEnrollmentClaim = regexp.MustCompile(`^[a-z][a-z0-9-]{0,127}$`)

// HarnessEnrollmentExporter derives the 32 bytes that both ends of one completed TLS 1.3 connection
// share for claim, so a proof signed over them is good for that connection alone.
func HarnessEnrollmentExporter(state tls.ConnectionState, claim string) ([]byte, error) {
	if !state.HandshakeComplete {
		return nil, errors.New("the harness enrollment exporter needs a completed TLS handshake")
	}
	if state.Version != tls.VersionTLS13 {
		return nil, errors.New("the harness enrollment exporter needs a TLS 1.3 connection")
	}
	if !harnessEnrollmentClaim.MatchString(claim) {
		return nil, errors.New("the harness enrollment exporter needs a valid claim")
	}
	exporter, err := state.ExportKeyingMaterial(HarnessEnrollmentExporterLabel, []byte(claim), harnessEnrollmentExporterBytes)
	if err != nil {
		return nil, err
	}
	if len(exporter) != harnessEnrollmentExporterBytes {
		return nil, errors.New("the TLS connection exported the wrong number of bytes for the harness enrollment")
	}
	return exporter, nil
}

// HarnessEnrollmentNonce is the connection nonce of a harness enrollment proof target: the exporter
// in unpadded base64url, 43 characters for 32 bytes.
func HarnessEnrollmentNonce(exporter []byte) string {
	return base64.RawURLEncoding.EncodeToString(exporter)
}

// SignHarnessEnrollmentProof signs a proof for POST target with the enrolled key only when target is
// the harness enrollment route of broker for claim and the nonce of this connection's exporter.
// Otherwise it signs nothing, so a daemon cannot relay a proof for another connection, claim or broker.
// broker must be an HTTPS URL with no path, kept byte for byte apart from its trailing slashes: the
// broker checks a proof against its own public URL, which has no path, followed by the request's
// path, so a proof for a URL under a path prefix or in another spelling would never verify there.
func SignHarnessEnrollmentProof(key *ecdsa.PrivateKey, enrollmentID, broker, claim, target string, exporter []byte, now time.Time) (string, error) {
	if key == nil || enrollmentID == "" {
		return "", errors.New("the harness enrollment proof needs a live enrollment and its key")
	}
	if len(exporter) != harnessEnrollmentExporterBytes {
		return "", errors.New("the harness enrollment proof needs the 32-byte exporter of its connection")
	}
	base, ok := harnessEnrollmentBroker(broker)
	if !ok {
		return "", errors.New("the harness enrollment proof needs a configured HTTPS broker URL with no path")
	}
	if !harnessEnrollmentClaim.MatchString(claim) {
		return "", errors.New("the harness enrollment proof needs a valid claim")
	}
	if target != base+"/v1/harness-enrollments/"+claim+"/"+HarnessEnrollmentNonce(exporter) {
		return "", errors.New("the harness enrollment challenge does not name this broker, claim and connection")
	}
	return proof.Sign(key, enrollmentID, http.MethodPost, target, now)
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
