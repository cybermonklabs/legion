package daemon

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agenthistory"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// registryRecorder is the daemon's record of its agents' conversations and that record's mirror in
// the Envoy listener's Legion agent registry: the recorder every registration a claim persists goes
// through (supervise.Deps.Registered), and the operator's controller's (api.Options.
// ControllerRegistered), and the mirror it hands each one to, which openSupervision runs for the
// daemon's life. The registry is how Envoy and Dispatch tell, after a session stops, whose agent it
// was: Dispatch holds a send to a stopped session by its id to the reach of the agent the registry
// names. So the mirror runs whether or not an answer loop does, and its heartbeat says none does,
// so the listener hands nothing off to this daemon. With no envoy_url there is no listener to write
// to, and the recorder keeps the table alone. A registration is recorded on the harness its role
// runs on for its issue (backends, roleBackends), or, where the read of the issue's plan fails, on
// the harness the deployment names for the role; the boot's restore records the deployment's
// (cfg.BackendFor), which reads nothing.
func registryRecorder(cfg config.Config, p plan, st *store.Store, backends roleBackend, log *slog.Logger) agenthistory.Recorder {
	harness := func(ctx context.Context, issue string, role claim.Role) runtime.Backend {
		backend, err := backends(ctx, issue, role)
		if err != nil {
			log.Warn("legion daemon could not read the harness of a role to record its conversation; it records the harness the deployment names",
				"issue", issue, "role", role, "error", err)
			return cfg.BackendFor(role)
		}
		return backend
	}
	recorder := agenthistory.Recorder{Store: st, Harness: harness, RoleHarness: cfg.BackendFor, Roles: cfg.IssueRoles(), Now: time.Now, Log: log}
	if cfg.EnvoyURL == "" {
		return recorder
	}
	recorder.Mirror = agenthistory.NewMirror(agenthistory.MirrorConfig{
		BaseURL: cfg.EnvoyURL, Token: p.listener.bearer, Project: p.project, Answering: false,
		Store: st, Clock: agenthistory.RealClock{}, Log: log, Transport: p.listener.transport,
	})
	return recorder
}

// controllerOfRecord is the project's controller as its controllers row records it, the session the
// operator's controller registered with the capability `legion controller start` bought (api's
// registerController), as a claim of the controller for the boot's restore
// (agenthistory.Recorder.Restore), started when that session registered: none where no session has
// registered. Under `controller: daemon` the row records the controller claim's own session, which
// the claim gives Restore already. A failed read is logged, as Restore's own are: the boot does not
// stop for it.
func controllerOfRecord(ctx context.Context, st *store.Store, project string, log *slog.Logger) []supervise.Claim {
	record, found, err := st.Controller(ctx, project)
	if err != nil {
		log.Error("legion daemon could not read its controller record to restore its controller's session", "error", err)
		return nil
	}
	if !found || record.Session == "" {
		return nil
	}
	return []supervise.Claim{{Token: claim.ControllerToken(project), Project: project, Role: claim.RoleController,
		Session: record.Session, LastReady: record.RegisteredAt}}
}
