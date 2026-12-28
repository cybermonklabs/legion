package daemon

import (
	"context"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agenthistory"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func registryRecorder(cfg config.Config, p plan, st *store.Store, log *slog.Logger) agenthistory.Recorder {
	recorder := agenthistory.Recorder{
		Store: st, Harness: cfg.BackendFor, Now: time.Now, Log: log,
		HarnessForIssue: func(ctx context.Context, issue string, role claim.Role) (runtime.Backend, error) {
			if role == claim.RoleImplementer {
				kept, err := p.codexIssues.wasAdmitted(ctx, issue)
				if err != nil {
					return "", err
				}
				if kept {
					return runtime.BackendCodex, nil
				}
			}
			return cfg.BackendFor(role), nil
		},
	}
	if cfg.EnvoyURL == "" {
		return recorder
	}
	recorder.Mirror = agenthistory.NewMirror(agenthistory.MirrorConfig{
		BaseURL: cfg.EnvoyURL, Token: p.listener.bearer, Project: p.project, Answering: false,
		Store: st, Clock: agenthistory.RealClock{}, Log: log, Transport: p.listener.transport,
	})
	return recorder
}

func everyClaimOf(ctx context.Context, st *store.Store, project string, log *slog.Logger) []supervise.Claim {
	claims, err := st.EveryClaimOfProject(ctx, project)
	if err != nil {
		if ctx.Err() == nil {
			log.Error("legion daemon could not read its claims to restore their sessions", "error", err)
		}
		return nil
	}
	return claims
}

func controllerOfRecord(ctx context.Context, st *store.Store, project string, log *slog.Logger) []supervise.Claim {
	record, found, err := st.Controller(ctx, project)
	if err != nil {
		if ctx.Err() == nil {
			log.Error("legion daemon could not read its controller record to restore its controller's session", "error", err)
		}
		return nil
	}
	if !found || record.Session == "" {
		return nil
	}
	return []supervise.Claim{{Token: claim.ControllerToken(project), Project: project, Role: claim.RoleController,
		Session: record.Session, LastReady: record.RegisteredAt}}
}
