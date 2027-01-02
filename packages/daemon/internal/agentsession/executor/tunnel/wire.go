//go:build linux

// Package tunnel is the link between an executor in an issue pod and the central harness. The
// executor dials out, over TLS 1.3 only, and proves itself with an enrolment proof bound to the
// TLS connection; after that the connection carries HTTP/2. On a serve link the executor is the
// HTTP/2 server and the harness reaches the executor protocol through it. On a log link the
// executor is the client and the harness writes the harness log on its behalf, so the pod holds no
// database credential.
package tunnel

import (
	"bytes"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"

	"github.com/google/uuid"
)

// Link kinds, as the hello names them.
const (
	LinkServe = "serve"
	LinkLog   = "log"
)

// Frame types of the handshake.
const (
	TypeHello     = "executor_hello"
	TypeEnrolled  = "executor_enrolled"
	TypeChallenge = "executor_challenge"
	TypeProof     = "executor_proof"
	TypeAccepted  = "executor_accepted"
	TypeRefused   = "executor_refused"
)

// Refusal codes.
const (
	CodeMalformed   = "malformed"
	CodeProof       = "proof"
	CodePod         = "pod"
	CodeStale       = "stale"
	CodeNoStart     = "no-start"
	CodeUnavailable = "unavailable"
	CodeEnrolled    = "enrolled"
	CodeIncarnation = "incarnation"
)

const (
	// Version is the handshake's version; a side refuses another.
	Version = 1
	// MaxLine bounds one handshake line, newline included.
	MaxLine = 64 << 10
	// ExporterLabel is the TLS exporter label of the enrolment nonce. It is the one the broker's
	// client package uses for the same nonce, so the proof binds this connection.
	ExporterLabel = "EXPORTER-legion-harness-enrollment"
	exporterBytes = 32
)

var claimToken = regexp.MustCompile(`^[a-z][a-z0-9-]{0,127}$`)

// Hello opens a link. A serve link names the incarnation that the log link registered. A log
// link names it when it resumes a registration, and carries Enrol while the executor's key has no
// enrolment.
type Hello struct {
	Type        string `json:"type"`
	V           int    `json:"v"`
	Link        string `json:"link"`
	Claim       string `json:"claim"`
	Generation  uint64 `json:"generation"`
	Incarnation string `json:"incarnation,omitempty"`
	Enrol       *Enrol `json:"enrol,omitempty"`
}

// Enrol is what the daemon needs to enrol the executor's key with the broker, as a launcher sends
// it today: the key's thumbprint and the pod's projected token.
type Enrol struct {
	Thumbprint string `json:"thumbprint"`
	PodToken   string `json:"podToken"`
}

// Enrolled answers an Enrol with the broker's enrolment ID.
type Enrolled struct {
	Type         string `json:"type"`
	EnrollmentID string `json:"enrollmentId"`
}

// Challenge names the enrolment URL the executor signs, for this connection's nonce.
type Challenge struct {
	Type     string `json:"type"`
	ProofURL string `json:"proofURL"`
}

// Proof is the signed enrolment proof.
type Proof struct {
	Type  string `json:"type"`
	Proof string `json:"proof"`
}

// Accepted ends the handshake; HTTP/2 follows on the same connection.
type Accepted struct {
	Type       string `json:"type"`
	ExecutorID string `json:"executorId"`
}

// Refused ends the handshake and the connection.
type Refused struct {
	Type   string `json:"type"`
	Code   string `json:"code"`
	Reason string `json:"reason"`
}

// Refusal is a refusal with its code. A Verifier returns one, or wraps one, to choose the code
// Accept sends; the dialing side returns one when the harness refused.
type Refusal struct {
	Code   string
	Reason string
}

func (r *Refusal) Error() string {
	return fmt.Sprintf("executor link refused (%s): %s", r.Code, r.Reason)
}

func refuse(code, format string, args ...any) *Refusal {
	return &Refusal{Code: code, Reason: fmt.Sprintf(format, args...)}
}

// ExecutorID is the id of the executor of one claim's generation.
func ExecutorID(claim string, generation uint64) string {
	return claim + "/" + strconv.FormatUint(generation, 10)
}

// Exporter is the 32-byte keying material that binds an enrolment proof to one TLS 1.3
// connection and one claim. Both sides derive it from their own side of the connection.
func Exporter(state tls.ConnectionState, claim string) ([]byte, error) {
	if !state.HandshakeComplete || state.Version != tls.VersionTLS13 {
		return nil, errors.New("tunnel: the connection is not a completed TLS 1.3 handshake")
	}
	if !claimToken.MatchString(claim) {
		return nil, fmt.Errorf("tunnel: %q is not a claim token", claim)
	}
	return state.ExportKeyingMaterial(ExporterLabel, []byte(claim), exporterBytes)
}

// Nonce is the enrolment nonce of one connection and claim: its exporter in base64url without
// padding, 43 characters.
func Nonce(state tls.ConnectionState, claim string) (string, error) {
	exporter, err := Exporter(state, claim)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(exporter), nil
}

func (h Hello) check() (uuid.UUID, error) {
	switch {
	case h.Type != TypeHello:
		return uuid.Nil, fmt.Errorf("the first line is %q, not %s", h.Type, TypeHello)
	case h.V != Version:
		return uuid.Nil, fmt.Errorf("handshake version %d, not %d", h.V, Version)
	case h.Link != LinkServe && h.Link != LinkLog:
		return uuid.Nil, fmt.Errorf("link %q is neither %s nor %s", h.Link, LinkServe, LinkLog)
	case !claimToken.MatchString(h.Claim):
		return uuid.Nil, fmt.Errorf("%q is not a claim token", h.Claim)
	case h.Generation == 0:
		return uuid.Nil, errors.New("the hello names no generation")
	case h.Enrol != nil && h.Link != LinkLog:
		return uuid.Nil, errors.New("only a log link enrols")
	case h.Enrol != nil && (h.Enrol.Thumbprint == "" || h.Enrol.PodToken == ""):
		return uuid.Nil, errors.New("an enrolment needs the thumbprint and the pod token")
	case h.Enrol != nil && h.Incarnation != "":
		return uuid.Nil, errors.New("a link that resumes a registration does not enrol")
	}
	if h.Incarnation == "" {
		if h.Link == LinkServe {
			return uuid.Nil, errors.New("a serve link names the incarnation that its log link registered")
		}
		return uuid.Nil, nil
	}
	incarnation, err := uuid.Parse(h.Incarnation)
	if err != nil || incarnation == uuid.Nil {
		return uuid.Nil, fmt.Errorf("incarnation %q is not a UUID", h.Incarnation)
	}
	return incarnation, nil
}

// writeLine writes one handshake line.
func writeLine(w io.Writer, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(raw)+1 > MaxLine {
		return fmt.Errorf("tunnel: a %d-byte handshake line is longer than %d bytes", len(raw)+1, MaxLine)
	}
	_, err = w.Write(append(raw, '\n'))
	return err
}

// readLine reads one handshake line a byte at a time, so that nothing of the HTTP/2 stream that
// follows the last line is read into a buffer here.
func readLine(r io.Reader) ([]byte, error) {
	var line bytes.Buffer
	one := make([]byte, 1)
	for {
		if _, err := io.ReadFull(r, one); err != nil {
			if errors.Is(err, io.ErrUnexpectedEOF) {
				err = io.EOF
			}
			return nil, err
		}
		if one[0] == '\n' {
			return line.Bytes(), nil
		}
		if line.Len()+2 > MaxLine {
			return nil, fmt.Errorf("tunnel: a handshake line is longer than %d bytes", MaxLine)
		}
		line.WriteByte(one[0])
	}
}

// frameType reads the type of a line without its other fields.
func frameType(line []byte) (string, error) {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(line, &head); err != nil {
		return "", fmt.Errorf("a handshake line is not a JSON object: %w", err)
	}
	return head.Type, nil
}
