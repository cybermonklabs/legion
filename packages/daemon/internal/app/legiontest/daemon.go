// Package legiontest holds the fixtures the tests of the legion command line and of the commands
// legiond runs for it share: a fake daemon `legion controller start` and `legion issue status`
// reach, and the configuration and registry homes those tests write.
package legiontest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/controller"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// SeenRequest is one request that reached the daemon, and what the daemon answered it.
type SeenRequest struct {
	Method, Path, Query, Authorization, ContentType string
	Body                                            []byte
	Status                                          int
	Answer                                          []byte
}

const (
	ControllerProject       = "demo"
	ControllerOperatorToken = "op-tok-7f3a"
)

// memoryController is the project's controller record held in memory: what the daemon's store
// holds, with every capability hash it was handed kept in order.
type memoryController struct {
	mu     sync.Mutex
	record controller.Record
	Minted [][]byte
}

func (m *memoryController) mint(hash []byte) uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.record = controller.Record{Generation: m.record.Generation + 1, CapabilityHash: hash}
	m.Minted = append(m.Minted, hash)
	return m.record.Generation
}

// MintControllerThen is the in-memory mint's committed continuation.
func (m *memoryController) MintControllerThen(_ context.Context, _ string, hash []byte, onCommit func(generation uint64)) (uint64, error) {
	if onCommit == nil {
		return 0, errors.New("a controller mint needs its commit hook")
	}
	generation := m.mint(hash)
	onCommit(generation)
	return generation, nil
}

func (m *memoryController) Controller(context.Context, string) (controller.Record, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.record, m.record.Generation != 0, nil
}

func (m *memoryController) RegisterController(_ context.Context, _ string, generation uint64, session string, secretHash []byte, at time.Time, pluginContract int) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if generation != m.record.Generation {
		return false, nil
	}
	m.record.Session, m.record.SecretHash, m.record.RegisteredAt, m.record.PluginContract = session, secretHash, at, pluginContract
	return true, nil
}

// statusWrites is Dispatch as the issue status route reaches it: every status it was asked to
// set, as `<issue>=<status>`, and in sequences the sequence of the reading each of those writes
// was fenced on, in the same order. Each issue stands at a last_seq (StandsAt; the issues these
// tests write start where statusWritesAtTheirReadings places them), the sequence a read answers,
// and a write fenced on any other sequence is refused ISSUE_CHANGED and keeps none of it, as
// Dispatch does. An issue placed nowhere is one Dispatch does not have. Any other Dispatch call is
// a test failure: a read-back fails t (IssueEvent), and every other call panics on the embedded
// nil Client.
type statusWrites struct {
	dispatch.Client
	mu        sync.Mutex
	Writes    []string
	Sequences []int64
	lastSeq   map[string]int64
	t         testing.TB
}

func (s *statusWrites) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(s.t, "statusWrites", key, id)
}

// statusWritesAtTheirReadings is the Dispatch every controller daemon of these tests starts with:
// LEGSMOKE-3 at last_seq 5 and DEMO-1 at last_seq 3, the sequences the operator read each at.
func statusWritesAtTheirReadings(t testing.TB) *statusWrites {
	return &statusWrites{t: t, lastSeq: map[string]int64{"LEGSMOKE-3": 5, "DEMO-1": 3}}
}

// StandsAt has Dispatch hold issue at lastSeq from here on.
func (s *statusWrites) StandsAt(issue string, lastSeq int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastSeq == nil {
		s.lastSeq = map[string]int64{}
	}
	s.lastSeq[issue] = lastSeq
}

func (s *statusWrites) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.lastSeq[key]
	if !ok {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusNotFound, Code: dispatch.IssueNotFound, Message: "issue not found"}
	}
	return dispatch.Issue{Key: key, LastSeq: at}, nil
}

func (s *statusWrites) SetStatusAtKeyed(_ context.Context, reading dispatch.Issue, status, _ string) (dispatch.Issue, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if at := s.lastSeq[reading.Key]; reading.LastSeq != at {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHANGED", Message: "the issue changed since the sequence you read"}
	}
	s.Writes = append(s.Writes, reading.Key+"="+status)
	s.Sequences = append(s.Sequences, reading.LastSeq)
	return dispatch.Issue{}, nil
}

// SetStatusMarked is this stand-in's own SetStatusAt too: the marked write is a status write.
func (s *statusWrites) SetStatusMarked(ctx context.Context, reading dispatch.Issue, status, _ string, _ int) (dispatch.Issue, error) {
	return s.SetStatusAt(ctx, reading, status)
}

// ControllerDaemon is the daemon's HTTP surface as `legion controller start` and `legion issue status`
// reach it: the real api.NewServer over an in-memory controller record, grants, and Dispatch, on
// a loopback port, with every request that reached it recorded.
type ControllerDaemon struct {
	t          *testing.T
	URL        string
	Port       int
	Controller *memoryController
	Dispatch   *statusWrites

	mu   sync.Mutex
	seen []SeenRequest
}

func NewControllerDaemon(t *testing.T) *ControllerDaemon {
	return NewControllerDaemonGated(t, config.DesignGateRootIssues.Steps())
}

// NewControllerDaemonGated is NewControllerDaemon for a project whose `gates.design` gates steps.
func NewControllerDaemonGated(t *testing.T, steps []record.DesignStep) *ControllerDaemon {
	return NewControllerDaemonWithOptions(t, ControllerDaemonOptions{Steps: steps})
}

// NewControllerDaemonWithTokens is NewControllerDaemon whose GitHub credential route mints review
// App tokens from tokens for a project under two owners, acme and sjawhar, for the tests of the
// controller's GitHub credential fetch and refresh loop.
func NewControllerDaemonWithTokens(t *testing.T, tokens appauth.Source) *ControllerDaemon {
	return NewControllerDaemonWithOptions(t, ControllerDaemonOptions{Steps: config.DesignGateRootIssues.Steps(), Tokens: tokens,
		Repos: []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion"), ghrepo.MustParse("acme/widgets")}})
}

// ControllerDaemonOptions configures NewControllerDaemonWithOptions: the design-gate steps the
// project gates, the workflows it watches, the repositories the project's live records name (for
// the state route), and, for the tests of the controller's GitHub credential route, a Tokens fake,
// the repositories the daemon serves, which are also the project's repositories the controller's
// bundle names (api.Options.ProjectRepositories), and the deployment's configured renames, which
// decide the directories its bundle holds of the owners the fake says the App is installed on.
type ControllerDaemonOptions struct {
	Steps        []record.DesignStep
	Tokens       appauth.Source
	Repos        []ghrepo.Repository
	Renames      ghrepo.Renames
	Repositories []string
	// RawStateBody, set, replaces GET /legion/v1/state's whole response body verbatim (for a
	// malformed or structurally invalid body a real projection never produces: `{}`, `null`, a
	// missing repositories field, or an invalid live entry).
	RawStateBody string
	// StateStatus, set, replaces GET /legion/v1/state's HTTP status (for a transient failure, e.g.
	// 503), leaving RawStateBody (or the real handler's own body) as the body.
	StateStatus int
	// ControllerRepository reads the controller's repository role file and skills.
	ControllerRepository func(ctx context.Context) (api.ControllerRepository, error)
}

// ServesOneOf is the `served` predicate of a daemon serving repos (api.Options.Served): whether
// GitHub answered both role Apps installed on a repository, which here is whether it is one of
// repos, compared as GitHub compares names, regardless of case.
func ServesOneOf(repos []ghrepo.Repository) func(ghrepo.Repository) bool {
	return func(repo ghrepo.Repository) bool {
		return slices.ContainsFunc(repos, func(served ghrepo.Repository) bool { return strings.EqualFold(served.String(), repo.String()) })
	}
}

// fakeTx is the no-op pgx.Tx the controller test daemon's state route opens: fixedStateSource
// never reads from it, so the only calls it sees are the route's own — the bound it puts on its
// statements, and its Commit and deferred Rollback.
type fakeTx struct{}

func (fakeTx) Begin(context.Context) (pgx.Tx, error) { return fakeTx{}, nil }

func (fakeTx) Commit(context.Context) error { return nil }

func (fakeTx) Rollback(context.Context) error { return nil }

func (fakeTx) CopyFrom(context.Context, pgx.Identifier, []string, pgx.CopyFromSource) (int64, error) {
	return 0, errors.New("unexpected copy")
}

func (fakeTx) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults { return nil }

func (fakeTx) LargeObjects() pgx.LargeObjects { return pgx.LargeObjects{} }

func (fakeTx) Prepare(context.Context, string, string) (*pgconn.StatementDescription, error) {
	return nil, errors.New("unexpected prepare")
}

// Exec takes the one statement the state route runs of its own on this transaction, the bound on
// its statements, and refuses anything else by name: every other statement would be a state
// source's, and this daemon's source runs none.
func (fakeTx) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	if strings.HasPrefix(sql, "set local statement_timeout = ") {
		return pgconn.CommandTag{}, nil
	}
	return pgconn.CommandTag{}, errors.New("unexpected exec: " + sql)
}

func (fakeTx) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected query")
}

func (fakeTx) QueryRow(context.Context, string, ...any) pgx.Row { return nil }

func (fakeTx) Conn() *pgx.Conn { return nil }

// fixedStateTransactions always opens the same no-op tx.
type fixedStateTransactions struct{}

func (fixedStateTransactions) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	return fakeTx{}, nil
}

// fixedStateSource is the controller test daemon's api.StateSource: a state holding only the
// repositories the live records name, each with both role Apps installed, as `GET
// /legion/v1/state` serves them for the read `legion controller start` makes before the mint
// (checkControllerRepositories), in the order given, as the daemon serves them sorted. A nil
// repositories (the zero value, most tests' default) stands in for a normally configured daemon
// and answers one fixed repository; a non-nil empty slice is the explicit "no record is live" case
// a test must ask for by name. The controller's addressing names none of them: it names the owners
// of its gh bundle, which these repositories do not decide. It answers no claims: this daemon
// knows no caller's pod, so the route reads none.
type fixedStateSource struct{ repositories []string }

func (f fixedStateSource) State(context.Context, pgx.Tx) (api.State, []supervise.Claim, error) {
	repos := f.repositories
	if repos == nil {
		repos = []string{"acme/widgets"}
	}
	live := make([]api.LiveRepositoryView, len(repos))
	for i, repo := range repos {
		live[i] = api.LiveRepositoryView{Repo: repo, Apps: &api.AppInstallationsView{Implement: true, Review: true}}
	}
	return api.State{Repositories: api.RepositoriesView{Live: live}}, nil, nil
}

// Record is the state's record of one issue, answered as State answers the whole state.
func (f fixedStateSource) Record(ctx context.Context, tx pgx.Tx, _ string, _ *runtime.CallerPod) (api.State, []supervise.Claim, error) {
	return f.State(ctx, tx)
}

// ObservedState answers the empty state for the observed view: `legion controller start` reads the
// whole state.
func (fixedStateSource) ObservedState(context.Context, pgx.Tx) (api.State, []supervise.Claim, error) {
	return api.State{}, nil, nil
}

// Claim answers no claim: the state this source answers holds none.
func (fixedStateSource) Claim(context.Context, pgx.Tx, legionclaim.Token) (supervise.Claim, bool, error) {
	return supervise.Claim{}, false, nil
}

// NewControllerDaemonWithOptions is the daemon's HTTP surface as `legion controller start` and
// `legion issue status` reach it: the real api.NewServer over an in-memory controller record, grants,
// and Dispatch, on a loopback port, with every request that reached it recorded.
func NewControllerDaemonWithOptions(t *testing.T, opts ControllerDaemonOptions) *ControllerDaemon {
	t.Helper()
	d := &ControllerDaemon{t: t, Controller: &memoryController{}, Dispatch: statusWritesAtTheirReadings(t)}
	handler := api.NewServer("127.0.0.1", 0, api.Options{
		Project: ControllerProject, OperatorToken: ControllerOperatorToken, Controller: d.Controller,
		Steps: opts.Steps, Dispatch: d.Dispatch, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		ControllerRepository: opts.ControllerRepository,
		Tokens:               opts.Tokens, Served: ServesOneOf(opts.Repos), RepositoryRenames: opts.Renames,
		ProjectRepositories: func() []ghrepo.Repository { return opts.Repos },
		State:               fixedStateSource{repositories: opts.Repositories}, StateTransactions: fixedStateTransactions{},
	}).Handler
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the request body: %v", err)
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, r)
		code, answer := recorder.Code, recorder.Body.Bytes()
		if r.Method == http.MethodGet && r.URL.Path == "/legion/v1/state" {
			if opts.RawStateBody != "" {
				answer = []byte(opts.RawStateBody)
			}
			if opts.StateStatus != 0 {
				code = opts.StateStatus
			}
		}
		d.mu.Lock()
		d.seen = append(d.seen, SeenRequest{
			Method: r.Method, Path: r.URL.Path, Authorization: r.Header.Get("Authorization"),
			ContentType: r.Header.Get("Content-Type"), Body: body, Status: code, Answer: answer,
		})
		d.mu.Unlock()
		for name, values := range recorder.Header() {
			w.Header()[name] = values
		}
		w.WriteHeader(code)
		_, _ = w.Write(answer)
	}))
	t.Cleanup(server.Close)
	d.URL = server.URL
	d.Port = server.Listener.Addr().(*net.TCPAddr).Port
	return d
}

func (d *ControllerDaemon) Requests() []SeenRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.seen)
}
