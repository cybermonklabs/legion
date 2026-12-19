package daemon

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agenthistory"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// registryWriteTimeout bounds each write to the Envoy listener's Legion agent registry, as
// registrywrite's own default client does.
const registryWriteTimeout = 10 * time.Second

// registryRecorder is the daemon's record of its agents' conversations and that record's mirror in
// the Envoy listener's Legion agent registry: the recorder every registration a claim persists goes
// through (supervise.Deps.Registered), and the mirror it hands each one to, which openSupervision
// runs for the daemon's life. The registry is how Envoy and Dispatch tell, after a session stops,
// whose agent it was: Dispatch holds a send to a stopped session by its id to the reach of the
// agent the registry names. So the mirror runs whether or not an answer loop does, and its
// heartbeat says none does, so the listener hands nothing off to this daemon. With no envoy_url
// there is no listener to write to, and the recorder keeps the table alone.
func registryRecorder(cfg config.Config, p plan, st *store.Store, log *slog.Logger) agenthistory.Recorder {
	recorder := agenthistory.Recorder{Store: st, Harness: cfg.BackendFor, Now: time.Now, Log: log}
	if cfg.EnvoyURL == "" {
		return recorder
	}
	var client *http.Client
	if p.listener.transport != nil {
		client = &http.Client{Transport: p.listener.transport, Timeout: registryWriteTimeout}
	}
	recorder.Mirror = agenthistory.NewMirror(agenthistory.MirrorConfig{
		BaseURL: cfg.EnvoyURL, Token: p.listener.bearer, Project: p.project, Answering: false,
		Store: st, Clock: agenthistory.RealClock{}, Log: log, Client: client,
	})
	return recorder
}
