package supervise

// AgentSecretsIdentity is what a shim's hello says of its agent-secrets key: the thumbprint of the key the
// process holds, and the projected token it read.
type AgentSecretsIdentity struct {
	Thumbprint, PodToken string
}

type helloKey struct {
	incarnation, thumbprint string
}

func (m *Machine) pinHelloKey(incarnation, thumbprint string) {
	switch {
	case thumbprint == "":
	case m.helloKey.incarnation != incarnation || m.helloKey.thumbprint == "":
		m.helloKey = helloKey{incarnation: incarnation, thumbprint: thumbprint}
	case thumbprint != m.helloKey.thumbprint:
		m.log.Warn("supervise: agent-secrets: a later hello of the same process names another key; the one that the first hello named stays",
			"incarnation", incarnation, "first", m.helloKey.thumbprint, "named", thumbprint)
	}
}

// ProcessKey is the thumbprint of the key that the claim's present process named in its hello, or "" when
// no hello of this process named one. It takes no lock, so a look at every claim waits for no decision.
func (m *Machine) ProcessKey() string {
	view := m.view.Load()
	if loc := view.Claim.Locator; loc == nil || view.key.incarnation != loc.Incarnation {
		return ""
	}
	return view.key.thumbprint
}
