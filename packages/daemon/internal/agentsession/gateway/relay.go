package gateway

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

type relayRefused struct{ detail string }

func (e relayRefused) Error() string { return e.detail }

func (e relayRefused) Unwrap() error { return sessionlog.ErrForbidden }

func relayRefusal(caller event.Actor, endpoint access.Endpoint, grant access.Grant, target event.Actor) error {
	refused := fmt.Sprintf("%s may not set %s to %s", caller, legionacp.KeyActingFor, target)
	switch {
	case endpoint == access.EndpointStdio:
		return relayRefused{refused + ": the stdio endpoint takes no " + legionacp.KeyActingFor}
	case len(grant.Actors) == 0:
		return relayRefused{fmt.Sprintf("%s: it holds no acts_for grant on the %s endpoint", refused, endpoint)}
	case grant.Endpoint != endpoint:
		return relayRefused{fmt.Sprintf("%s: its acts_for grant is for the %s endpoint, not the %s endpoint", refused, grant.Endpoint, endpoint)}
	}
	return relayRefused{fmt.Sprintf("%s: its acts_for grant on the %s endpoint covers only %s", refused, endpoint, strings.Join(grant.Actors, ", "))}
}
