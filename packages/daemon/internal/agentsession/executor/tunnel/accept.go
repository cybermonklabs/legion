//go:build linux

package tunnel

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/google/uuid"
)

// HandshakeBound is how long one side waits for the whole handshake. It outlasts the harness's
// wait for the claim's start before it checks the pod.
const HandshakeBound = 2 * time.Minute

// Verifier is the harness's side of the proof.
//
// Enrol relays an executor's enrolment to the daemon on the claim's link and answers the broker's
// enrolment ID. Accept calls it only for a log link whose hello carries Enrol, before the
// challenge. It relays at most once per claim, generation and pod of the claim's current start,
// one call at a time: a repeat with the same thumbprint answers the same ID, so an executor whose
// executor_enrolled line was lost on a dropped link can still enrol; another thumbprint is a
// *Refusal with CodeEnrolled; a relay the daemon refused does not count.
//
// ProofURL is the broker's enrolment URL for claim and nonce, from the harness's own broker.
//
// Verify checks proof through the broker and against the pod of the claim's current start for
// that generation, refusing an older generation with CodeStale and another pod with CodePod, and
// answers the verified pod UID.
//
// Admit checks the verified peer against the harness's registrations before the link is
// accepted. A serve link, and a log link that resumes, must name the live incarnation of its
// executor; otherwise Admit answers a *Refusal with CodeIncarnation, which tells the executor to
// register again.
type Verifier interface {
	Enrol(ctx context.Context, claim string, generation uint64, thumbprint, podToken string) (enrollmentID string, err error)
	ProofURL(claim, nonce string) (string, error)
	Verify(ctx context.Context, claim string, generation uint64, nonce, proof string) (podUID string, err error)
	Admit(ctx context.Context, peer Peer) error
}

// Peer is an accepted link.
type Peer struct {
	Link       string
	Claim      string
	Generation uint64
	// ExecutorID is "<claim>/<generation>".
	ExecutorID string
	// Incarnation is the registration a serve link, or a resumed log link, names; the harness
	// checks it against its own registration. uuid.Nil on a log link that will register.
	Incarnation uuid.UUID
	PodUID      string
	// Conn is the TLS connection, with the handshake done and HTTP/2 to follow.
	Conn net.Conn
}

// Accept runs the harness's side of the handshake on conn. It completes the TLS handshake,
// refuses anything but TLS 1.3, reads the hello, relays an enrolment, sends the challenge for this
// connection's nonce, verifies the proof and admits the peer. It answers executor_accepted and
// returns the peer, or answers executor_refused, closes conn and returns the refusal.
func Accept(ctx context.Context, conn *tls.Conn, v Verifier) (Peer, error) {
	ctx, cancel := context.WithTimeout(ctx, HandshakeBound)
	defer cancel()
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	peer, err := accept(ctx, conn, v)
	if err != nil {
		var refusal *Refusal
		if !errors.As(err, &refusal) {
			refusal = refuse(CodeUnavailable, "%v", err)
		}
		_ = writeLine(conn, Refused{Type: TypeRefused, Code: refusal.Code, Reason: refusal.Reason})
		_ = conn.Close()
		return Peer{}, refusal
	}
	if !stop() {
		_ = conn.Close()
		return Peer{}, refuse(CodeUnavailable, "the handshake outlasted %s", HandshakeBound)
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		_ = conn.Close()
		return Peer{}, err
	}
	return peer, nil
}

func accept(ctx context.Context, conn *tls.Conn, v Verifier) (Peer, error) {
	if err := conn.HandshakeContext(ctx); err != nil {
		return Peer{}, refuse(CodeMalformed, "TLS handshake: %v", err)
	}
	state := conn.ConnectionState()
	if state.Version != tls.VersionTLS13 {
		return Peer{}, refuse(CodeMalformed, "the link needs TLS 1.3")
	}
	line, err := readLine(conn)
	if err != nil {
		return Peer{}, refuse(CodeMalformed, "read the hello: %v", err)
	}
	var hello Hello
	if err := json.Unmarshal(line, &hello); err != nil {
		return Peer{}, refuse(CodeMalformed, "the hello is not JSON: %v", err)
	}
	incarnation, err := hello.check()
	if err != nil {
		return Peer{}, refuse(CodeMalformed, "%v", err)
	}
	if hello.Enrol != nil {
		id, err := v.Enrol(ctx, hello.Claim, hello.Generation, hello.Enrol.Thumbprint, hello.Enrol.PodToken)
		if err != nil {
			return Peer{}, err
		}
		if id == "" {
			return Peer{}, refuse(CodeUnavailable, "the daemon answered the enrolment with no ID")
		}
		if err := writeLine(conn, Enrolled{Type: TypeEnrolled, EnrollmentID: id}); err != nil {
			return Peer{}, err
		}
	}
	nonce, err := Nonce(state, hello.Claim)
	if err != nil {
		return Peer{}, refuse(CodeMalformed, "%v", err)
	}
	proofURL, err := v.ProofURL(hello.Claim, nonce)
	if err != nil {
		return Peer{}, err
	}
	if err := writeLine(conn, Challenge{Type: TypeChallenge, ProofURL: proofURL}); err != nil {
		return Peer{}, err
	}
	line, err = readLine(conn)
	if err != nil {
		return Peer{}, refuse(CodeMalformed, "read the proof: %v", err)
	}
	var proof Proof
	if err := json.Unmarshal(line, &proof); err != nil || proof.Type != TypeProof || proof.Proof == "" {
		return Peer{}, refuse(CodeMalformed, "the line after the challenge is no proof")
	}
	podUID, err := v.Verify(ctx, hello.Claim, hello.Generation, nonce, proof.Proof)
	if err != nil {
		return Peer{}, err
	}
	if podUID == "" {
		return Peer{}, refuse(CodeProof, "the verified enrolment names no pod")
	}
	peer := Peer{
		Link: hello.Link, Claim: hello.Claim, Generation: hello.Generation,
		ExecutorID: ExecutorID(hello.Claim, hello.Generation), Incarnation: incarnation, PodUID: podUID,
	}
	if err := v.Admit(ctx, peer); err != nil {
		return Peer{}, err
	}
	if err := writeLine(conn, Accepted{Type: TypeAccepted, ExecutorID: peer.ExecutorID}); err != nil {
		return Peer{}, fmt.Errorf("answer the accepted link: %w", err)
	}
	peer.Conn = conn
	return peer, nil
}
