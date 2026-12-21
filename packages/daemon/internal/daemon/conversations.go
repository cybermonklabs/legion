package daemon

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agenthistory"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ompdirs"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/sessionproxy"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type conversationHistory struct {
	recorder agenthistory.Recorder
	mirror   *agenthistory.Mirror
	backfill func(context.Context) error
	log      *slog.Logger
}

// newConversationHistory records every registration locally. A daemon with no loop
// still sends the negative heartbeat when it has an Envoy credential.
func newConversationHistory(cfg config.Config, p plan, st *store.Store, environ []string, answering bool, log *slog.Logger) *conversationHistory {
	h := &conversationHistory{
		recorder: agenthistory.Recorder{Store: st, Harness: cfg.BackendFor, Now: p.clock.Now, Log: log},
		log:      log,
	}
	registry := agenthistory.MirrorConfig{
		BaseURL: cfg.EnvoyURL, Token: p.listener.bearer, Project: p.project, Answering: answering,
		Clock: agenthistory.RealClock{}, Log: log,
	}
	if p.listener.transport != nil {
		registry.Client = &http.Client{Transport: p.listener.transport, Timeout: 10 * time.Second}
	}
	if cfg.Answers == nil {
		if registry.BaseURL != "" && (registry.Token != "" || registry.Client != nil) {
			h.mirror = agenthistory.NewMirror(registry)
		}
		return h
	}
	registry.Store = st
	h.mirror = agenthistory.NewMirror(registry)
	h.recorder.Mirror = h.mirror
	if !answering {
		return h
	}
	backfill := agenthistory.Backfill{Project: p.project, Store: st, Now: p.clock.Now, Log: log}
	h.backfill = func(ctx context.Context) error {
		if dsn := p.answers.backfillDSN; dsn != "" {
			conn, err := ompsessions.ConnectURL(ctx, dsn)
			if err != nil {
				return fmt.Errorf("open the conversation store: %w", err)
			}
			defer conn.Close(context.Background())
			return backfill.Table(ctx, conn)
		}
		if cfg.Runtime.Name != "tmux" {
			return nil
		}
		sessions, err := ompdirs.SessionsDir(tmux.PaneEnvironment(environ, cfg.StateDir), cfg.StateDir)
		if err != nil {
			return fmt.Errorf("resolve the panes' Oh My Pi sessions directory: %w", err)
		}
		return backfill.Files(ctx, sessions)
	}
	return h
}

// start runs the backfill and the registry mirror. The returned stop waits for them
// to leave the store before shutdown closes it.
func (h *conversationHistory) start(ctx context.Context) (stop func()) {
	if h.mirror == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if h.backfill != nil {
			if err := h.backfill(ctx); err != nil && ctx.Err() == nil {
				h.log.Error("legion daemon could not backfill its conversation history by title; the next boot tries again", "error", err)
			}
		}
		h.mirror.Run(ctx)
	}()
	return func() { cancel(); <-done }
}

type startConversationProxy func(context.Context, sessionproxy.Config) (io.Closer, error)

// openCloudSQLConversations starts the daemon's own proxy under parent. The engine reads the agent
// URL from a private file beside the socket. The backfill and the loop's session lookup use the
// client URL instead.
func openCloudSQLConversations(ctx context.Context, parent string, database ompsessions.Database, start startConversationProxy) (file, clientURL string, stop func(), err error) {
	if start == nil {
		start = func(ctx context.Context, cfg sessionproxy.Config) (io.Closer, error) {
			return sessionproxy.Start(ctx, cfg)
		}
	}
	dir, err := os.MkdirTemp(parent, "conv-")
	if err != nil {
		return "", "", nil, fmt.Errorf("make the conversation store proxy's directory: %w", err)
	}
	endpoint := ompsessions.Endpoint{SocketDir: dir, Database: database.Name, User: database.User}
	proxy, err := start(ctx, sessionproxy.Config{Socket: endpoint.Socket(), Instance: database.Instance, ProofTimeout: 30 * time.Second})
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", "", nil, err
	}
	closeProxy := func() {
		_ = proxy.Close()
		_ = os.RemoveAll(dir)
	}
	file = filepath.Join(dir, "session-dsn")
	if err := os.WriteFile(file, []byte(endpoint.AgentURL()+"\n"), 0o600); err != nil {
		closeProxy()
		return "", "", nil, fmt.Errorf("write the conversation store proxy's DSN file: %w", err)
	}
	return file, endpoint.ClientURL(), closeProxy, nil
}

// answerConversationStore keeps the backfill URL separate from the loop's Cloud SQL
// lookup URL. For Cloud SQL it sets the engine's proxy DSN file on a copy of Answers.
func answerConversationStore(ctx context.Context, cfg config.Config, backfillDSN string, start startConversationProxy) (settled config.Config, backfillURL, sessionTableURL string, stop func(), err error) {
	database := cfg.Answers.ConversationStore.Database
	if database == (ompsessions.Database{}) {
		return cfg, backfillDSN, "", func() {}, nil
	}
	parent := cfg.StateDir
	if socket := cfg.Answers.RunnerSocket; socket != "" {
		// The runner reads both the DSN file and the socket it names under the shared volume.
		parent = filepath.Dir(socket)
	}
	parent, err = filepath.Abs(parent)
	if err != nil {
		return cfg, "", "", nil, fmt.Errorf("resolve the conversation store proxy's parent directory: %w", err)
	}
	file, clientURL, stop, err := openCloudSQLConversations(ctx, parent, database, start)
	if err != nil {
		return cfg, "", "", nil, err
	}
	answers := *cfg.Answers
	answers.ConversationStore.DSNFile = file
	cfg.Answers = &answers
	return cfg, clientURL, clientURL, stop, nil
}
