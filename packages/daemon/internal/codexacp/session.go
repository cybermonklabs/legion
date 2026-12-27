package codexacp

import (
	"context"
	"errors"
	"fmt"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/envoy/acpclient"
)

const codeAppServerLost = 1001

// ErrStayed tells that a move did not begin: the session is open in the directory that it had.
var ErrStayed = errors.New("the Codex session stayed where it was")

// OpenSession is the session that Move closes.
type OpenSession interface {
	ID() acp.SessionId
	Close(context.Context) error
}

// Reopener opens a session that the agent has stored.
type Reopener interface {
	Resume(context.Context, acp.SessionId, acpclient.ReopenRequest) (*acpclient.Session, error)
}

// Move continues the conversation of session in dir. A Codex session has one directory, and a resume of an open
// session answers well and keeps the old one, so the session closes first. The close ends the session's background
// commands and children: move only while no turn runs and Wakes.Running is empty. After an
// error that is ErrStayed, session goes on where it was: a checkout that does not exist yet is such an error, and
// fs.ErrNotExist too. After any other error session is closed, and a session beside that error is one that Codex holds
// open, as Resume answers it.
func Move(ctx context.Context, agent Reopener, session OpenSession, home, dir string) (*acpclient.Session, error) {
	if err := enterCheckout(home, dir); err != nil {
		return nil, errors.Join(ErrStayed, err)
	}
	if err := session.Close(ctx); err != nil {
		return nil, errors.Join(ErrStayed, fmt.Errorf("close the Codex session before its move: %w", err))
	}
	moved, err := agent.Resume(ctx, session.ID(), acpclient.ReopenRequest{Cwd: dir})
	if err != nil {
		return moved, fmt.Errorf("reopen the Codex session in its new directory: %w", err)
	}
	return moved, nil
}

// AgentLost tells whether err is the adapter's answer that its Codex process died. The adapter itself lives on and
// starts another Codex for the next prompt, so its own exit is no sign of Codex's.
func AgentLost(err error) bool {
	var answer *acp.RequestError
	return errors.As(err, &answer) && answer.Code == codeAppServerLost
}
