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

// Prover signs the enrolment proof of one TLS connection. The executor's prover signs only
// through the broker client's harness enrolment signer, with its own exporter value for the
// connection, so it refuses a proofURL that is not this connection's enrolment URL for its claim
// at its configured broker.
type Prover interface {
	Prove(state tls.ConnectionState, claim, proofURL string) (string, error)
}

// Enrolment is the executor key's enrolment with the broker.
type Enrolment interface {
	// Pending answers what a log link sends while the key has no enrolment, or ok false once it
	// has one.
	Pending() (enrol Enrol, ok bool, err error)
	// Enrolled keeps the enrolment ID the harness relayed from the daemon.
	Enrolled(enrollmentID string) error
}

// Client opens the executor's links to the harness.
type Client struct {
	// Address is the harness's executor listener, host:port.
	Address string
	// TLS verifies the harness: RootCAs and ServerName. Open requires TLS 1.3 whatever it says.
	TLS        *tls.Config
	Claim      string
	Generation uint64
	Prover     Prover
	// Enrolment is asked on log links that register; nil means the key is enrolled already.
	Enrolment Enrolment
	// Dial opens the TCP connection; nil dials with a net.Dialer.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
}

// Open dials the harness and runs the executor's side of the handshake for one link. incarnation
// is the registration a serve link serves, or a log link resumes; uuid.Nil on a log link that is
// to register. It returns the connection ready for HTTP/2, or a *Refusal when the harness refused.
func (c *Client) Open(ctx context.Context, link string, incarnation uuid.UUID) (*tls.Conn, error) {
	if c.TLS == nil || c.TLS.ServerName == "" || c.TLS.RootCAs == nil {
		return nil, errors.New("tunnel: the harness link needs its CA and its server name")
	}
	if c.Prover == nil {
		return nil, errors.New("tunnel: the harness link needs a prover")
	}
	ctx, cancel := context.WithTimeout(ctx, HandshakeBound)
	defer cancel()
	dial := c.Dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	raw, err := dial(ctx, "tcp", c.Address)
	if err != nil {
		return nil, fmt.Errorf("tunnel: dial the harness at %s: %w", c.Address, err)
	}
	cfg := c.TLS.Clone()
	cfg.MinVersion, cfg.MaxVersion = tls.VersionTLS13, tls.VersionTLS13
	cfg.NextProtos = nil
	conn := tls.Client(raw, cfg)
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	if err := c.handshake(ctx, conn, link, incarnation); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if !stop() {
		_ = conn.Close()
		return nil, fmt.Errorf("tunnel: the handshake outlasted %s", HandshakeBound)
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func (c *Client) handshake(ctx context.Context, conn *tls.Conn, link string, incarnation uuid.UUID) error {
	if err := conn.HandshakeContext(ctx); err != nil {
		return fmt.Errorf("tunnel: TLS handshake with the harness: %w", err)
	}
	hello := Hello{Type: TypeHello, V: Version, Link: link, Claim: c.Claim, Generation: c.Generation}
	if incarnation != uuid.Nil {
		hello.Incarnation = incarnation.String()
	}
	enrolling := false
	if link == LinkLog && incarnation == uuid.Nil && c.Enrolment != nil {
		enrol, pending, err := c.Enrolment.Pending()
		if err != nil {
			return fmt.Errorf("tunnel: read the key's enrolment: %w", err)
		}
		if pending {
			hello.Enrol, enrolling = &enrol, true
		}
	}
	if _, err := hello.check(); err != nil {
		return fmt.Errorf("tunnel: %w", err)
	}
	if err := writeLine(conn, hello); err != nil {
		return fmt.Errorf("tunnel: send the hello: %w", err)
	}
	next, err := readFrame(conn)
	if err != nil {
		return err
	}
	if enrolling {
		enrolled, ok := next.(Enrolled)
		if !ok || enrolled.EnrollmentID == "" {
			return unexpected(next, TypeEnrolled)
		}
		if err := c.Enrolment.Enrolled(enrolled.EnrollmentID); err != nil {
			return fmt.Errorf("tunnel: keep the enrolment: %w", err)
		}
		if next, err = readFrame(conn); err != nil {
			return err
		}
	}
	challenge, ok := next.(Challenge)
	if !ok {
		return unexpected(next, TypeChallenge)
	}
	proof, err := c.Prover.Prove(conn.ConnectionState(), c.Claim, challenge.ProofURL)
	if err != nil {
		return fmt.Errorf("tunnel: refuse to sign the challenge: %w", err)
	}
	if err := writeLine(conn, Proof{Type: TypeProof, Proof: proof}); err != nil {
		return fmt.Errorf("tunnel: send the proof: %w", err)
	}
	next, err = readFrame(conn)
	if err != nil {
		return err
	}
	accepted, ok := next.(Accepted)
	if !ok {
		return unexpected(next, TypeAccepted)
	}
	if want := ExecutorID(c.Claim, c.Generation); accepted.ExecutorID != want {
		return fmt.Errorf("tunnel: the harness accepted executor %q, not %q", accepted.ExecutorID, want)
	}
	return nil
}

// readFrame reads one line from the harness and decodes it by its type.
func readFrame(conn net.Conn) (any, error) {
	line, err := readLine(conn)
	if err != nil {
		return nil, fmt.Errorf("tunnel: read the harness's answer: %w", err)
	}
	kind, err := frameType(line)
	if err != nil {
		return nil, fmt.Errorf("tunnel: %w", err)
	}
	var frame any
	switch kind {
	case TypeEnrolled:
		var f Enrolled
		err = json.Unmarshal(line, &f)
		frame = f
	case TypeChallenge:
		var f Challenge
		err = json.Unmarshal(line, &f)
		frame = f
	case TypeAccepted:
		var f Accepted
		err = json.Unmarshal(line, &f)
		frame = f
	case TypeRefused:
		var f Refused
		if err := json.Unmarshal(line, &f); err != nil {
			return nil, fmt.Errorf("tunnel: the harness's refusal is not JSON: %w", err)
		}
		return nil, &Refusal{Code: f.Code, Reason: f.Reason}
	default:
		return nil, fmt.Errorf("tunnel: the harness sent a %q line", kind)
	}
	if err != nil {
		return nil, fmt.Errorf("tunnel: the harness's %s line: %w", kind, err)
	}
	return frame, nil
}

func unexpected(frame any, want string) error {
	return fmt.Errorf("tunnel: the harness answered %T where the handshake needs %s", frame, want)
}
