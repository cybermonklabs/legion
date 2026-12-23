package cipher

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// The pane-session routes are the daemon's half of a tmux pane's own Dispatch identity under
// dispatch_token_broker. Before a pane opens, the tmux runtime registers at the secrets broker that
// the box's machine identity, proved with the pane's own key, may trade under the Oh My Pi session
// the pane runs (RegisterPaneSession); it writes that again while the pane runs, and releases it at
// the pane's end (ReleasePaneSession). Each call presents the box's machine identity — the subject
// token the daemon's own exchange trade presents — as its Authorization bearer, beside that token's
// subject_token_type (subjectTokenTypeHeader), and no launcher proof: the broker verifies it as its
// exchange verifies a subject token, and the machine it names is the registrar, which
// BROKER_PANE_REGISTRARS must list, and which every row of the registration is keyed by.
const (
	paneSessionsPath = "/v1/oauth/exchange/pane-sessions"
	paneReleasePath  = "/v1/oauth/exchange/pane-sessions/release"
	// subjectTokenTypeHeader carries the subject_token_type of the machine identity token a
	// pane-session call presents as its bearer.
	subjectTokenTypeHeader = "X-Subject-Token-Type"
)

// MachineIdentity is the box's own identity at the secrets broker: a subject token and the
// subject_token_type it is presented under. envoy's cipherclient.Source, which
// cipherclient.MachineIdentity answers, is one.
type MachineIdentity interface {
	Token(ctx context.Context) (token, tokenType string, err error)
}

// paneSessionBody is POST /v1/oauth/exchange/pane-sessions's body: the session a pane runs, the
// RFC 7638 thumbprint of the pane's own key, which binds the registration to that key, and the
// launch generation, by which the broker orders two launches' writes of one session. Every field is
// sent, generation 0 included.
type paneSessionBody struct {
	Session    string `json:"session"`
	Thumbprint string `json:"thumbprint"`
	Generation int64  `json:"generation"`
}

// paneReleaseBody is POST /v1/oauth/exchange/pane-sessions/release's body: the session and the
// generation of the launch whose registration ends; the broker leaves a later launch's alone.
type paneReleaseBody struct {
	Session    string `json:"session"`
	Generation int64  `json:"generation"`
}

// PaneSessionRow is a pane registration as the broker stored it: Machine, the registrar the broker
// read from the machine identity the write presented, which keys the row and which the pane names
// in its trades (the tmux runtime tells it as AGENT_SECRETS_PANE_REGISTRAR), and ExpiresAt, when the
// broker stops honouring the registration unless it is written again.
type PaneSessionRow struct {
	Machine   string
	ExpiresAt time.Time
}

// RegisterPaneSession is POST /v1/oauth/exchange/pane-sessions: it records at the broker that a
// pane proving the key thumbprint names may trade under session for the box's machine, at the
// launch generation generation, and answers the row as stored (PaneSessionRow). It sends nothing
// for an empty thumbprint — a registration with none would leave the session to every process of
// the box — and answers a *MissingThumbprintError, permanent; nor with no machine identity, or one
// that cannot be read.
//
// The broker answers the row as it stands after the write. An answer for another session or another
// key is an *AnswerMismatchError, and one at a later generation a *SupersededError (a later launch's
// row, which the broker kept): each permanent. An answer naming no machine or no expiry is an error
// too. Any other answer than 200 is an *APIError carrying the broker's code: a registrar the broker
// does not list yet (PANE_REGISTRAR_NOT_LISTED) is no permanent refusal (APIError.Permanent). A
// transport failure is a plain error. None repeats a token. A 503 with a Retry-After is such an
// *APIError, never permanent, and no registration goes to the broker before its wait has passed (a
// call that arrives first waits for it inside ctx where ctx's deadline leaves room, and otherwise
// answers the outage at once, sending nothing: awaitRoute).
func (c *Client) RegisterPaneSession(ctx context.Context, session, thumbprint string, generation int64) (PaneSessionRow, error) {
	if thumbprint == "" {
		return PaneSessionRow{}, &MissingThumbprintError{Session: session}
	}
	present, err := c.machineBearer(ctx)
	if err != nil {
		return PaneSessionRow{}, fmt.Errorf("agent-secrets pane registration: %w", err)
	}
	if err := c.awaitRoute(ctx, http.MethodPost, paneSessionsPath); err != nil {
		return PaneSessionRow{}, err
	}
	status, _, raw, cut, err := c.do(ctx, http.MethodPost, paneSessionsPath, paneSessionBody{Session: session, Thumbprint: thumbprint, Generation: generation}, answerBytes, present)
	if err != nil {
		return PaneSessionRow{}, err
	}
	if status != http.StatusOK {
		return PaneSessionRow{}, refusal(status, raw, cut)
	}
	var answer struct {
		Machine    string    `json:"machine"`
		Session    string    `json:"session"`
		Thumbprint string    `json:"thumbprint"`
		Generation int64     `json:"generation"`
		ExpiresAt  time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return PaneSessionRow{}, fmt.Errorf("broker answered %d with a body that is not the contract's shape: %w", status, err)
	}
	switch {
	case answer.Session != session:
		return PaneSessionRow{}, &AnswerMismatchError{Field: "session", Session: session, Sent: session, Answered: answer.Session}
	case answer.Generation > generation:
		return PaneSessionRow{}, &SupersededError{Session: session, Sent: generation, Answered: answer.Generation}
	case answer.Thumbprint != thumbprint:
		return PaneSessionRow{}, &AnswerMismatchError{Field: "thumbprint", Session: session, Sent: thumbprint, Answered: answer.Thumbprint}
	case answer.Machine == "":
		return PaneSessionRow{}, fmt.Errorf("broker answered %d with no machine, the registrar a pane-session row is keyed by", status)
	case answer.ExpiresAt.IsZero():
		return PaneSessionRow{}, fmt.Errorf("broker answered %d with no expires_at", status)
	}
	return PaneSessionRow{Machine: answer.Machine, ExpiresAt: answer.ExpiresAt}, nil
}

// ReleasePaneSession is POST /v1/oauth/exchange/pane-sessions/release: it tells the broker that the
// registration of session written at generation ends, so from the release's commit on the broker
// refuses every trade it admitted; a registration a later launch wrote stays. It is sent under the
// box's machine identity as RegisterPaneSession is, and nothing is sent with no identity, or one that
// cannot be read. It answers nil only for a 200 naming session and a count of the rows it released,
// 0 or 1: either way nothing of this launch's registration is live after it. A 200 of any other
// shape is an answer it cannot read and an error. Any other answer is an *APIError carrying the
// broker's code (a 404 or a 405 is a broker with no such route, RouteUnserved), and a transport
// failure is a plain error; none releases anything, and a repeat of the call after any of them is
// safe. A 503 with a Retry-After closes the route as it does the registration's (awaitRoute).
func (c *Client) ReleasePaneSession(ctx context.Context, session string, generation int64) error {
	present, err := c.machineBearer(ctx)
	if err != nil {
		return fmt.Errorf("agent-secrets pane release: %w", err)
	}
	if err := c.awaitRoute(ctx, http.MethodPost, paneReleasePath); err != nil {
		return err
	}
	status, _, raw, cut, err := c.do(ctx, http.MethodPost, paneReleasePath, paneReleaseBody{Session: session, Generation: generation}, answerBytes, present)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return refusal(status, raw, cut)
	}
	var answer struct {
		Session  *string `json:"session"`
		Released *int    `json:"released"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return fmt.Errorf("broker answered %d with a body that is not the contract's shape: %w", status, err)
	}
	if answer.Session == nil || *answer.Session != session || answer.Released == nil {
		return fmt.Errorf("broker answered %d to the release of the pane session %s without naming that session and a count of the rows it released: an answer it cannot read, so it takes the session as not released", status, session)
	}
	return nil
}

// machineBearer reads the box's machine identity once and answers what a pane-session call carries
// of it: its subject token as the Authorization bearer and that token's type beside it. With no
// identity, or one that cannot be read, nothing is sent; the error names the identity's failure,
// never a token.
func (c *Client) machineBearer(ctx context.Context) (func(*http.Request), error) {
	if c.Machine == nil {
		return nil, errors.New("the daemon holds no machine identity to present")
	}
	token, tokenType, err := c.Machine.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the box's machine identity: %w", err)
	}
	return func(req *http.Request) {
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(subjectTokenTypeHeader, tokenType)
	}, nil
}

// NewPaneKey is a fresh key of a tmux pane's own: the PKCS#8 P-256 PEM `agent-secrets keygen` writes
// as a key directory's key.pem, which the pane's `dispatch` proves its trades with, and the RFC 7638
// thumbprint of its public half, which the pane's registration binds (RegisterPaneSession). The
// caller writes the key into the pane's key directory and keeps no copy.
func NewPaneKey() (keyPEM []byte, thumb string, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, "", fmt.Errorf("generate the pane's key: %w", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, "", fmt.Errorf("encode the pane's key: %w", err)
	}
	if thumb, err = thumbprint(&key.PublicKey); err != nil {
		return nil, "", fmt.Errorf("the pane's key's thumbprint: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), thumb, nil
}
