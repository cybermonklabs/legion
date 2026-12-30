package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agenthistory"
	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

func (s *supervision) startRegistry() {
	ctx := s.supervisor.ctx
	var ready <-chan struct{}
	if restore := s.restoreRegistry; restore != nil {
		restored := make(chan struct{})
		ready = restored
		s.wg.Go(func() {
			for attempt := 1; ctx.Err() == nil; attempt++ {
				err := restore(ctx)
				if err == nil {
					close(restored)
					return
				}
				if ctx.Err() != nil {
					return
				}
				delay := min(backoff.Wait(2*time.Second, attempt), time.Minute)
				s.log.Warn("conversation history could not be restored; trying again", "error", err, "retryIn", delay)
				if backoff.Sleep(ctx, delay) != nil {
					return
				}
			}
		})
	}
	if mirror := s.recorder.Mirror; mirror != nil {
		s.wg.Go(func() { mirror.Run(ctx, ready) })
	}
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
