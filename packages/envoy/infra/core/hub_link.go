package core

import (
	"fmt"
	"net"
	"strconv"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/natslayout"
)

// HubLink is one side of the link over which the message log and the stores beside it move from the old servers to
// the new ones. Key is on the new servers, which have an account layout: the public key that the old ones sign in
// with. NewServers is on the old servers, which have none: the host and the port at which the new ones take the link.
//
// The old servers open the connection, since nats-server takes a new connection of this kind by a reload and a new
// listener only when it starts, and the new servers start again for a new file anyway.
type HubLink struct {
	Key, NewServers string
}

const hubLinkInput = "hubLink"

func (a Authorization) refuseLink() error {
	l := a.Link
	if l == nil {
		return nil
	}
	if a.Layout == natslayout.StepNone {
		host, port, err := net.SplitHostPort(l.NewServers)
		if n, notANumber := strconv.ParseUint(port, 10, 16); err != nil || host == "" || notANumber != nil || n == 0 || l.Key != "" {
			return InputErrorf(hubLinkInput, "hubLink: servers without accountLayout are the old ones, and need the new servers' host and port alone")
		}
		return nil
	}
	if !nkeys.IsValidPublicUserKey(l.Key) || l.NewServers != "" {
		return InputErrorf(hubLinkInput, "hubLink: servers with accountLayout %q are the new ones, and need the public user key that the old servers sign in with alone", a.Layout)
	}
	return nil
}

func (a Authorization) linked(l natslayout.Layout) (natslayout.Layout, error) {
	if a.Link == nil {
		return l, nil
	}
	linked, err := l.Linked(natslayout.MovedStores())
	if err != nil {
		return natslayout.Layout{}, InputErrorf(hubLinkInput, "hubLink: %w", err)
	}
	return linked, nil
}

func (a Authorization) linkText() string {
	switch {
	case a.Link == nil:
		return ""
	case a.Layout == natslayout.StepNone:
		return fmt.Sprintf(`mappings {
  "%s.>": "%s>"
}
leafnodes {
  remotes: [
    {
      url: %q
      nkey: $%s
    }
  ]
}
`, natslayout.OldHubAPI, jsAPIPrefix, "nats-leaf://"+a.Link.NewServers, natslayout.HubLinkSeedVariable)
	}
	return fmt.Sprintf(`leafnodes {
  port: %d
  authorization {
    nkey: %q
    account: %q
  }
}
`, natslayout.HubLinkPort, a.Link.Key, natslayout.HubLinkAccount)
}

func linkVariables() map[string]natslayout.ConfVariable {
	return map[string]natslayout.ConfVariable{"leafnodes.remotes.[].nkey": {Name: natslayout.HubLinkSeedVariable, Value: `"validation-seed"`}}
}
