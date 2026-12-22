package agentwire

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"strings"
	"time"
)

// ErrPrivateTransport marks a private call interrupted on the wire, not a server refusal.
var ErrPrivateTransport = errors.New("interrupted private worker call")

// Client calls the private Dispatch listener. Path and Secret serve local Unix fixtures only.
type Client struct {
	Path string
	// Secret is what the server wrote to the agent's standard input, SecretSize bytes.
	Secret  []byte
	private *privateEndpoint
}

type privateEndpoint struct {
	address   string
	tokenFile string
	tls       *tls.Config
}

// NewTLSClient dials the given IP without DNS and verifies the certificate against serverName.
// A nil roots uses the system trust store. Each call reads the projected token file again.
func NewTLSClient(address, serverName, tokenFile string, roots *x509.CertPool) (Client, error) {
	target, err := netip.ParseAddrPort(address)
	if err != nil || target.Port() == 0 || target.Addr().Zone() != "" || target.Addr().IsUnspecified() {
		return Client{}, errors.New("the private worker endpoint needs a numeric IP and port")
	}
	if serverName == "" || net.ParseIP(serverName) != nil || strings.ContainsAny(serverName, " /:\\\t\r\n") {
		return Client{}, errors.New("the private worker endpoint needs a TLS DNS name")
	}
	if tokenFile == "" {
		return Client{}, errors.New("the private worker endpoint needs a projected token file")
	}
	return Client{private: &privateEndpoint{address: target.String(), tokenFile: tokenFile,
		tls: &tls.Config{MinVersion: tls.VersionTLS13, ServerName: serverName, RootCAs: roots}}}, nil
}

// Private reports whether this client uses the private worker endpoint.
func (c Client) Private() bool { return c.private != nil }

// Chat obtains the scoped gateway credential. An active run names its lease on each attempt.
func (c Client) Chat(ctx context.Context, lease Lease) (string, error) {
	var answer ChatAnswer
	if err := c.do(ctx, CallChat, lease, &answer); err != nil {
		return "", err
	}
	return answer.Token, nil
}

// PrivateRenewWait is how long the server holds a successful renewal open.
// The client's deadline includes time to dial, authenticate and read the answer.
const PrivateRenewWait = 6 * time.Second

func privateCallTimeout(call string) time.Duration {
	switch call {
	case CallHello, CallRenew, CallChat:
		return 8 * time.Second
	default:
		return 75 * time.Second
	}
}

// Hello says the agent started under request's instance id.
func (c Client) Hello(ctx context.Context, request HelloRequest) (HelloAnswer, error) {
	var answer HelloAnswer
	err := c.do(ctx, CallHello, request, &answer)
	return answer, err
}

// Claim waits for a ready run and takes it; a nil Run is none within the server's wait.
func (c Client) Claim(ctx context.Context, request ClaimRequest) (ClaimAnswer, error) {
	var answer ClaimAnswer
	err := c.do(ctx, CallClaim, request, &answer)
	return answer, err
}

// Renew renews the instance's leases, and is answered once the server's wait ends or a run of
// them is stopped.
func (c Client) Renew(ctx context.Context, request RenewRequest) (RenewAnswer, error) {
	var answer RenewAnswer
	err := c.do(ctx, CallRenew, request, &answer)
	return answer, err
}

func (c Client) Step(ctx context.Context, request StepRequest) (StepAnswer, error) {
	var answer StepAnswer
	err := c.do(ctx, CallStep, request, &answer)
	return answer, err
}

// Frames appends frames to a run's events, saving no step.
func (c Client) Frames(ctx context.Context, request FramesRequest) (FramesAnswer, error) {
	var answer FramesAnswer
	err := c.do(ctx, CallFrames, request, &answer)
	return answer, err
}

func (c Client) Call(ctx context.Context, request CallRequest) (CallAnswer, error) {
	var answer CallAnswer
	err := c.do(ctx, CallCall, request, &answer)
	return answer, err
}

func (c Client) End(ctx context.Context, request EndRequest) error {
	var answer EndAnswer
	return c.do(ctx, CallEnd, request, &answer)
}

func (c Client) do(ctx context.Context, call string, request, answer any) error {
	secret := c.Secret
	if c.private != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, privateCallTimeout(call))
		defer cancel()
		raw, err := os.ReadFile(c.private.tokenFile)
		if err != nil {
			return errors.New("could not read the projected worker token file")
		}
		secret = bytes.TrimSpace(raw)
	}
	body, err := json.Marshal(request)
	if err != nil {
		return fmt.Errorf("encode the %s request: %w", call, err)
	}
	frame, err := json.Marshal(Request{Version: Version, Secret: secret, Call: call, Body: body})
	if err != nil {
		return fmt.Errorf("encode the %s request: %w", call, err)
	}
	var dialer net.Dialer
	var conn net.Conn
	if c.private != nil {
		tlsDialer := tls.Dialer{NetDialer: &dialer, Config: c.private.tls}
		conn, err = tlsDialer.DialContext(ctx, "tcp", c.private.address)
	} else {
		conn, err = dialer.DialContext(ctx, "unix", c.Path)
	}
	if err != nil {
		return c.cut(ctx, call, "dial the server for", err)
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if deadline, bounded := ctx.Deadline(); bounded {
		_ = conn.SetDeadline(deadline)
	}
	if err := WriteFrame(conn, frame, RequestLimit(call)); err != nil {
		return c.cut(ctx, call, "send", err)
	}
	payload, err := ReadFrame(conn, AnswerLimit(call))
	if err != nil {
		return c.cut(ctx, call, "read the answer of", err)
	}
	var envelope Answer
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return fmt.Errorf("decode the %s answer: %w", call, err)
	}
	if envelope.Error != nil {
		return envelope.Error
	}
	if err := json.Unmarshal(envelope.Body, answer); err != nil {
		return fmt.Errorf("decode the %s answer: %w", call, err)
	}
	return nil
}

// cut is the error of a call whose frame could not be sent or read: the context's own error where
// it ended the call, and a separate marker for a private connection failure.
func (c Client) cut(ctx context.Context, call, what string, err error) error {
	cause := fmt.Errorf("%s %s: %w", what, call, err)
	var op *net.OpError
	var socket net.Error
	if c.Private() && (errors.As(err, &op) || errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.ErrShortWrite) ||
		(errors.As(err, &socket) && socket.Timeout())) {
		cause = errors.Join(ErrPrivateTransport, cause)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return errors.Join(ctxErr, cause)
	}
	return cause
}
