package daemon

import (
	"context"

	"github.com/cybermonklabs/legion/packages/daemon/internal/cipher"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func newRegistrar(a config.AgentSecretsConfig, client *cipher.Client) supervise.Registrar {
	if a.ExchangeAudience == "" {
		return nil
	}
	return brokerRegistrar{client: client}
}

type brokerRegistrar struct{ client *cipher.Client }

func (b brokerRegistrar) KeepPodSession(ctx context.Context, s supervise.PodSession) (func(), error) {
	var latest func() int64
	if s.Latest != nil {
		latest = func() int64 { return int64(s.Latest()) }
	}
	return b.client.KeepPodSession(ctx, cipher.PodSessionRenewal{
		PodUID: s.PodUID, Session: s.Session, Thumbprint: s.Thumbprint, Generation: int64(s.Generation), Latest: latest,
		Token: s.Token, After: s.After, Now: s.Now, Binding: s.Binding, Taken: s.Taken, Bound: s.Bound,
	})
}

func (b brokerRegistrar) ReleasePodSessions(ctx context.Context, names []string) error {
	return b.client.ReleasePodSessions(ctx, names)
}
