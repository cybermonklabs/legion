package cipher

import (
	"context"
	"errors"
	"time"
)

// MachineIdentity is the box's own identity at the secrets broker: a subject token and the
// subject_token_type it is presented under. envoy's cipherclient.Source, which
// cipherclient.MachineIdentity answers, is one.
type MachineIdentity interface {
	Token(ctx context.Context) (token, tokenType string, err error)
}

// RegisterPaneSession is not built yet.
func (c *Client) RegisterPaneSession(ctx context.Context, session, thumbprint string, generation int64) (time.Time, error) {
	return time.Time{}, errors.New("RegisterPaneSession is not built")
}

// ReleasePaneSession is not built yet.
func (c *Client) ReleasePaneSession(ctx context.Context, session string, generation int64) error {
	return errors.New("ReleasePaneSession is not built")
}

// NewPaneKey is not built yet.
func NewPaneKey() (keyPEM []byte, thumb string, err error) {
	return nil, "", errors.New("NewPaneKey is not built")
}
