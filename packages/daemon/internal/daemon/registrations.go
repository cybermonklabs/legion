package daemon

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// newRegistrar is the machines' Registrar (supervise.Deps.Registrar) for a deployment whose
// runtime.kubernetes.agent_secrets block is a: the daemon's own agent-secrets client, which
// registers each role's session for its pod at the broker's POST /v1/oauth/exchange/pod-sessions
// under the daemon's own ServiceAccount token, bound to the thumbprint of the role's own key, and
// writes it again, with the same thumbprint, every cipher.RegistrationRenewal while the
// role's process lives; and which releases at POST /v1/oauth/exchange/pod-sessions/release the
// session names an operator's release frees, before it frees them. Only a pod that carries an
// exchange identity trades a token that the registration gates, so with exchange_audience unset it
// is nil, and the daemon makes no registration or release call at all (R9). controllerOnly is
// controller_only_exchange where it applies (config.Config.ExchangeControllerOnly): the
// controller's pod alone carries the identity then, so the registrar registers the controller's
// sessions alone, and no issue pod's session can be traded under, whatever that pod still mounts.
func newRegistrar(a config.AgentSecretsConfig, controllerOnly bool, client *cipher.Client) supervise.Registrar {
	if a.ExchangeAudience == "" {
		return nil
	}
	return brokerRegistrar{client: client, controllerOnly: controllerOnly}
}

// brokerRegistrar is cipher.Client as supervise.Registrar: each field of the machine's
// registration, its thumbprint included, is the renewal's, and the renewal's stop is the
// machine's. A release's error is the client's own: an *cipher.APIError is a
// supervise.PermanentError and a supervise.RouteUnservedError, which is how the machine tells a
// refusal from a broker that did not answer. controllerOnly keeps the registration of every role
// but the controller from the broker (newRegistrar): such a registration writes nothing, and its
// stop has nothing to stop.
type brokerRegistrar struct {
	client         *cipher.Client
	controllerOnly bool
}

func (b brokerRegistrar) KeepPodSession(ctx context.Context, s supervise.PodSession) (func(), error) {
	if b.controllerOnly && s.Role != claim.RoleController {
		return func() {}, nil
	}
	var latest func() int64
	if s.Latest != nil {
		latest = func() int64 { return int64(s.Latest()) }
	}
	return b.client.KeepPodSession(ctx, cipher.PodSessionRenewal{
		PodUID: s.PodUID, Session: s.Session, Thumbprint: s.Thumbprint, Generation: int64(s.Generation), Latest: latest,
		Token: s.Token, After: s.After, Bound: s.Bound,
	})
}

func (b brokerRegistrar) ReleasePodSessions(ctx context.Context, names []string) error {
	return b.client.ReleasePodSessions(ctx, names)
}
