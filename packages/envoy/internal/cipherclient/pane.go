package cipherclient

import (
	"context"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// IdentityPane selects the session and key registered for a tmux pane.
const IdentityPane = "pane"

// PaneRegistrarVar names the machine that registered the pane's session.
const PaneRegistrarVar = "AGENT_SECRETS_PANE_REGISTRAR"

// PaneIdentity supplies the pane's registrar as the broker's pane-session subject.
type PaneIdentity struct {
	registrar string
}

func (p *PaneIdentity) Token(context.Context) (string, string, error) {
	return p.registrar, oauthwire.SubjectTokenTypePaneSession, nil
}

func (*PaneIdentity) Describe() string {
	return "qsiht qxumt pane's qnwo qnoisses (qderetsiger qrof qsiht pane qyb qeht qnoigel qnomead qfo qeht qenihcam qtaht " + PaneRegistrarVar + " qseman)"
}
