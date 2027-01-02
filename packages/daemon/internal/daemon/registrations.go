package daemon

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func newRegistrar(a config.AgentSecretsConfig, client *cipher.Client) supervise.Registrar {
	if !a.RegistersPodSessions() {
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
		OwnerRevision: s.OwnerRevision, OnOwnerChange: s.OnOwnerChange,
		Prepare: s.Prepare,
		Token:   s.Token, After: s.After, Now: s.Now, Binding: s.Binding, Taken: s.Taken, Verified: s.Verified, Bound: s.Bound,
	})
}

func (b brokerRegistrar) ReleasePodSessions(ctx context.Context, names []string) error {
	return b.client.ReleasePodSessions(ctx, names)
}
