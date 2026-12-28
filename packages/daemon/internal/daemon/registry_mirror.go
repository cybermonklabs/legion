package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agenthistory"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func registryRecorder(cfg config.Config, p plan, st *store.Store, log *slog.Logger) agenthistory.Recorder {
	recorder := agenthistory.Recorder{Store: st, Harness: cfg.BackendFor, Now: time.Now, Log: log}
	if cfg.EnvoyURL == "" {
		return recorder
	}
	recorder.Mirror = agenthistory.NewMirror(agenthistory.MirrorConfig{
		BaseURL: cfg.EnvoyURL, Token: p.listener.bearer, Project: p.project, Answering: false,
		Store: st, Clock: agenthistory.RealClock{}, Log: log, Transport: p.listener.transport,
	})
	return recorder
}

func recordedClaims(ctx context.Context, st *store.Store, project string) ([]supervise.Claim, error) {
	claims, err := st.EveryClaimOfProject(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("read the project's claims for conversation restore: %w", err)
	}
	controller, found, err := st.Controller(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("read the controller for conversation restore: %w", err)
	}
	if found && controller.Session != "" {
		claims = append(claims, supervise.Claim{Token: claim.ControllerToken(project), Project: project,
			Role: claim.RoleController, Session: controller.Session, LastReady: controller.RegisteredAt})
	}
	return claims, nil
}
