package agenthistory

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type Store interface {
	RegisterConversation(ctx context.Context, c store.AgentConversation) (store.AgentConversation, error)
	ScanConversation(ctx context.Context, c store.AgentConversation) (recorded bool, err error)
	AgentConversations(ctx context.Context, project string) ([]store.AgentConversation, error)
}

func Title(role claim.Role, issue string) string { return "Legion " + string(role) + " · " + issue }

type Recorder struct {
	Store   Store
	Harness func(claim.Role) runtime.Backend
	Now     func() time.Time
	Mirror  *Mirror
	Log     *slog.Logger
}

func (r Recorder) Registered(ctx context.Context, c supervise.Claim) {
	if !claim.IsRole(c.Role) || c.Session == "" {
		return
	}
	now := r.Now().UTC()
	written, err := r.Store.RegisterConversation(ctx, store.AgentConversation{
		Session: c.Session, Project: c.Project, Issue: c.Issue, Role: c.Role, Token: c.Token,
		Harness: r.Harness(c.Role), Location: c.SessionFile, StartedAt: now, RecordedAt: now,
	})
	if err != nil {
		r.Log.Error("legion daemon could not record the registered conversation", "claim", c.Token, "session", c.Session, "error", err)
		return
	}
	if r.Mirror != nil {
		r.Mirror.Put(written)
	}
}
