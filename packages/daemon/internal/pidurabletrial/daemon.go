package pidurabletrial

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/answer"
	"github.com/sjawhar/legion/daemon/internal/answerloop"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const project = "legion"

const asker = "person@example.com"

func openStore(ctx context.Context, dsnFile string) (*store.Store, error) {
	dsn, err := ompsessions.ReadDSN(dsnFile)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", dsnFile, err)
	}
	return store.Open(ctx, dsn)
}

func register(ctx context.Context, st *store.Store, session, issue, role string) error {
	token, err := claim.NewToken(project, issue, claim.Role(role))
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	_, err = st.RegisterConversation(ctx, store.AgentConversation{
		Session: session, Project: project, Issue: issue, Role: claim.Role(role), Token: token,
		Harness: runtime.BackendOmp, StartedAt: now, RecordedAt: now,
	})
	return err
}

type daemonConfig struct {
	toolConfig
	StoreDSNFile   string
	SessionDSNFile string
	OMP            string
	Sweep          time.Duration
}

type daemon struct {
	st     *store.Store
	engine *answer.Engine
	loop   *answerloop.Loop
	log    *slog.Logger
}

func newDaemon(ctx context.Context, cfg daemonConfig, log *slog.Logger) (*daemon, error) {
	if !filepath.IsAbs(cfg.SessionDSNFile) {
		return nil, fmt.Errorf("--session-dsn-file %q is not an absolute path", cfg.SessionDSNFile)
	}
	st, err := openStore(ctx, cfg.StoreDSNFile)
	if err != nil {
		return nil, err
	}
	d := &daemon{st: st, log: log}
	if err := d.start(ctx, cfg); err != nil {
		st.Close()
		return nil, err
	}
	return d, nil
}

func (d *daemon) start(ctx context.Context, cfg daemonConfig) error {
	box, err := newToolbox(cfg.toolConfig, d.st, d.log)
	if err != nil {
		return err
	}
	price, err := cfg.price()
	if err != nil {
		return err
	}
	routes, err := writeRoutes(cfg.toolConfig)
	if err != nil {
		return err
	}
	answers := config.Answers{
		RoutesFile: routes, Providers: map[config.AnswerProvider]config.AnswerEndpoint{config.AnswerAnthropic: cfg.endpoint()},
		Prices: map[string]config.AnswerPrice{cfg.Model: price}, ConversationStore: config.ConversationStore{DSNFile: cfg.SessionDSNFile},
		Bounds: bounds, WebSearch: &config.AnswerWebSearch{Model: cfg.Model, PricePerSearch: pricePerSearch},
	}
	engineDir := filepath.Join(cfg.Dir, "engine")
	home := filepath.Join(engineDir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	environ := map[string]string{"LEGION_OMP_PATH": cfg.OMP, "PATH": "/usr/bin:/bin", "HOME": home}
	host, err := answer.ReadHostOMP(ctx, "", func(name string) string { return environ[name] }, procgroup.NoReaper)
	if err != nil {
		return err
	}
	d.engine, err = answer.New(answer.Config{
		OMP: host, Dir: engineDir, Answers: answers, Environ: []string{"PATH=" + environ["PATH"]}, Start: procgroup.NoReaper, Log: d.log,
	})
	if err != nil {
		return err
	}
	to := ports{newDestination(cfg.Destination, "daemon")}
	d.loop, err = answerloop.New(answerloop.Config{
		Project: project, Answers: answers, Store: d.st, Dispatch: to, Envoy: to, Gate: stoppedAgent{}, Issues: stoppedAgent{},
		Tools: box.gh, DispatchTools: box.dispatch, WebSearchTools: box.search, PassOn: to, Decisions: to, Wakes: to,
		Answer: d.engine.Answer, Now: time.Now, Log: d.log, Sweep: cfg.Sweep,
	})
	return err
}

func writeRoutes(cfg toolConfig) (string, error) {
	routes, err := yaml.Marshal(map[string]any{"providers": map[string]any{
		string(config.AnswerAnthropic): map[string]any{"baseUrl": cfg.endpoint().BaseURL, "apiKey": placeholderSecret},
	}})
	if err != nil {
		return "", err
	}
	path := filepath.Join(cfg.Dir, "models.yml")
	return path, os.WriteFile(path, routes, 0o600)
}

func (d *daemon) run(ctx context.Context, at serving) error {
	ctx, cancel := context.WithCancel(ctx)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		d.loop.Run(ctx)
	}()
	err := serve(ctx, at, d.handler(), d.log)
	cancel()
	<-ended
	return err
}

func (d *daemon) close() {
	d.engine.Close()
	d.st.Close()
}

func (d *daemon) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthy)
	mux.HandleFunc("POST /handoff", d.handoff)
	mux.HandleFunc("GET /question", d.question)
	return mux
}

func (d *daemon) handoff(w http.ResponseWriter, r *http.Request) {
	var asked struct {
		Session string `json:"session"`
		Message string `json:"message"`
		Text    string `json:"text"`
	}
	if !readJSON(w, r, &asked) {
		return
	}
	dropped, err := d.receive(context.WithoutCancel(r.Context()), asked.Session, asked.Message, asked.Text)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	respond(w, d.log, http.StatusOK, struct {
		Dropped bool `json:"dropped"`
	}{dropped})
}

func (d *daemon) receive(ctx context.Context, session, message, text string) (dropped bool, err error) {
	conversation, ok, err := d.st.AgentConversation(ctx, session)
	switch {
	case err != nil:
		return false, err
	case !ok:
		return false, fmt.Errorf("session %q is not registered (answer-trial register)", session)
	case message == "" || text == "":
		return false, errors.New("the hand-off names no message or no text")
	}
	handoff, raw, err := messageHandoff(conversation, message, text)
	if err != nil {
		return false, err
	}
	return d.loop.Receive(ctx, handoff, raw)
}

func messageHandoff(conversation store.AgentConversation, message, text string) (intake.Handoff, []byte, error) {
	payload, err := json.Marshal(map[string]any{
		"event": map[string]any{
			"type": "message.created", "actor": map[string]any{"kind": "user", "id": asker}, "issue_key": conversation.Issue,
			"project": claim.ProjectOfKey(conversation.Issue),
			"payload": map[string]any{"id": message, "issue_key": conversation.Issue, "body": text, "target": "session:" + conversation.Session},
		},
		"delivery": map[string]any{"attempt": 1, "mode": "btw"},
	})
	if err != nil {
		return intake.Handoff{}, nil, err
	}
	topic, event := "notifications.agent."+conversation.Session, "dispatch-"+message
	handoff := intake.Handoff{
		OriginalTopic: topic, TargetSession: conversation.Session, RoleToken: string(conversation.Token), Project: project,
		Envelope: intake.HandoffEnvelope{EventID: event, Source: "dispatch", SourceEventID: message, Topic: topic, DedupeKey: event,
			PayloadSummary: conversation.Issue, Payload: string(payload), TraceID: event},
	}
	raw, err := json.Marshal(handoff)
	return handoff, raw, err
}

type questionView struct {
	Found      bool                `json:"found"`
	ID         string              `json:"id"`
	State      store.QuestionState `json:"state"`
	Kind       string              `json:"kind"`
	Text       string              `json:"text"`
	Reason     string              `json:"reason"`
	Deliveries int                 `json:"deliveries"`
}

func (d *daemon) question(w http.ResponseWriter, r *http.Request) {
	view, err := d.view(r.Context(), r.URL.Query().Get("message"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	respond(w, d.log, http.StatusOK, view)
}

func (d *daemon) view(ctx context.Context, message string) (questionView, error) {
	ids, err := store.ReadOnly(ctx, d.st.Pool(), "find the question of a message", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		rows, err := tx.Query(ctx, `select id from answer_questions where project = $1 and identity = $2`, project, "dispatch:"+message)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	})
	if err != nil || len(ids) == 0 {
		return questionView{}, err
	}
	q, found, err := d.st.Question(ctx, ids[0])
	if err != nil || !found {
		return questionView{}, err
	}
	return questionView{Found: true, ID: q.ID, State: q.State, Kind: q.ReplyKind, Text: q.ReplyText, Reason: q.PassReason, Deliveries: q.Deliveries}, nil
}
