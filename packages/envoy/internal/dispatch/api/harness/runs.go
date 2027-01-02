// Package harness is Dispatch's MCP server for the runs of Rewrite and Define on Legion harness
// sessions: POST /api/v2/mcp, the run grants its calls carry, and the run tools through which such a
// run's model writes its result.
package harness

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Server struct{ *core.Server }

func Of(s *core.Server) *Server { return &Server{Server: s} }

// The kinds of a harness run (harness_runs.kind).
const (
	kindRewrite = "rewrite"
	kindDefine  = "define"
)

// Run is one harness run as a call of its bearer finds it.
type Run struct {
	ID        uuid.UUID
	Kind, Ref string
	// Session is the root session the run is bound to, the only session whose calls its bearer takes.
	Session uuid.UUID
	Grant   RunGrant
	// Basis is the run's rewrite_basis, which Rewrite writes before the model's turn (RewriteBasis).
	Basis  json.RawMessage
	EndsAt time.Time
}

// RunGrant is the person a harness run acts for, as harness_runs.actor_grant keeps it: the credential
// the run was started with, by reference. Kind is "signin" (Generation and ExpiresAt of the sign-in),
// "token" (TokenID, the agent token's id), "iap" or "header". Each call resolves it again
// (going.Server.RunGrantCaller).
type RunGrant struct {
	Kind       string
	Login      string
	Generation *int64     `json:",omitempty"`
	ExpiresAt  *time.Time `json:",omitempty"`
	TokenID    *string    `json:",omitempty"`
}

var grantKinds = map[string]string{
	"signin": core.GoingGrantSignIn, "token": core.GoingGrantToken, "iap": core.GoingGrantIAP, "header": core.GoingGrantHeader,
}

func (g RunGrant) going() (core.GoingGrant, error) {
	kind, known := grantKinds[g.Kind]
	if !known || g.Login == "" {
		return core.GoingGrant{}, fmt.Errorf("a harness run's grant of kind %q for %q names no person Dispatch can resolve", g.Kind, g.Login)
	}
	return core.GoingGrant{Kind: kind, Login: model.CanonicalLogin(g.Login), Generation: g.Generation, Expires: g.ExpiresAt, Token: g.TokenID}, nil
}

// errNoRun is a bearer that authenticates no call: no run holds its hash as its bound bearer, or the
// run ended, expired, or its feature's row no longer goes on.
var errNoRun = core.Errorf(apicode.Unauthorized, "the bearer names no open harness run")

// runLive holds a run to its feature's row, at each call: Define's definition, the run person's, while
// it is unfinished or once this run's tool finished it; Rewrite's ask, open, whose row names this run,
// while it rewrites, once it is rewritten, or once this run's tool wrote its result. So a run's tool
// call sent again after its write reaches the answer its key keeps, and another call is told the
// write is made, while a run that another run or Dispatch's own Rewrite or Define overtook is ended.
const runLive = `(case r.kind
	when 'define' then exists (select from definitions d
		where d.id::text = r.ref and d.person = r.actor_grant->>'Login' and (d.finished_at is null or r.result is not null))
	when 'rewrite' then exists (select from ask_rewrites w join asks a on a.id = w.ask_id
		where w.ask_id::text = r.ref and w.run = r.id and a.state = 'open'
		and (w.state = 'rewriting' or (w.state = 'rewritten' and (w.refined_at is null or r.result is not null))))
	else false end)`

// RunOfBearer reads the run whose bound bearer bearer is: only the bearer whose SHA-256 equals
// harness_runs.bearer_sha256, while the run is open, bound, before its end, and its feature's row
// still goes on (runLive). It answers errNoRun for any other bearer.
func (s *Server) RunOfBearer(ctx context.Context, bearer string) (Run, error) {
	if s.Deps.Store == nil {
		return Run{}, errNoRun
	}
	digest := sha256.Sum256([]byte(bearer))
	var run Run
	var grant []byte
	err := store.AsOwnerIn(store.WithOwnerRules(ctx, "POST "+core.HarnessMCPPattern, []store.OwnerRule{store.OwnerReadsHarnessRun}),
		s.Deps.Store.Pool, store.OwnerReadsHarnessRun, func(q store.Queryer) error {
			return q.QueryRow(ctx, `
				select r.id, r.kind, r.ref, r.session, r.actor_grant, r.rewrite_basis, r.ends_at
				from harness_runs r
				where r.bearer_sha256 = $1 and r.state = 'open' and r.session is not null
				and r.ends_at > clock_timestamp() and `+runLive, digest[:]).Scan(
				&run.ID, &run.Kind, &run.Ref, &run.Session, &grant, &run.Basis, &run.EndsAt)
		})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Run{}, errNoRun
	case err != nil:
		return Run{}, fmt.Errorf("read the harness run of a bearer: %w", err)
	}
	if err := json.Unmarshal(grant, &run.Grant); err != nil {
		return Run{}, fmt.Errorf("read the grant of harness run %s: %w", run.ID, err)
	}
	return run, nil
}

// CallerOf resolves the run's grant to the person it acts for, with every check a command-bar run's
// grant gets (going.Server.RunGrantCaller). A grant that no longer stands is 401, naming why.
func (s *Server) CallerOf(ctx context.Context, run Run) (core.ResolvedCaller, error) {
	ctx = store.WithOwnerRules(ctx, "POST "+core.HarnessMCPPattern, []store.OwnerRule{store.OwnerReadsHarnessRun})
	return s.callerIn(ctx, s.Deps.Store.Pool, run)
}

func (s *Server) callerIn(ctx context.Context, q core.Queryer, run Run) (core.ResolvedCaller, error) {
	grant, err := run.Grant.going()
	if err != nil {
		return core.ResolvedCaller{}, err
	}
	caller, err := going.Of(s.Server).RunGrantCaller(ctx, q, store.OwnerReadsHarnessRun, grant,
		model.ActAgentHarnessRun, run.ID.String(), run.EndsAt)
	var ended going.GoingGrantEnded
	if errors.As(err, &ended) {
		return core.ResolvedCaller{}, core.Errorf(apicode.Unauthorized, "%s", ended.Error())
	}
	return caller, err
}

// stands is how a write of the run's tool checks its caller again, before it writes and before it
// commits (core.CallerStands): the run is still open and before its end, and its grant still names
// its person. The run-tool rows declare the owner rule these reads take (RunToolRows).
func (s *Server) stands(run Run) core.CallerStands {
	return func(ctx context.Context, q core.Queryer) error {
		var open bool
		if err := store.AsOwnerIn(ctx, q, store.OwnerReadsHarnessRun, func(q store.Queryer) error {
			return q.QueryRow(ctx, `select exists (select from harness_runs r
				where r.id = $1 and r.state = 'open' and r.ends_at > clock_timestamp())`, run.ID).Scan(&open)
		}); err != nil {
			return fmt.Errorf("read harness run %s again: %w", run.ID, err)
		}
		if !open {
			return errNoRun
		}
		_, err := s.callerIn(ctx, q, run)
		return err
	}
}

type runKey struct{}

func withRun(ctx context.Context, run Run) context.Context { return context.WithValue(ctx, runKey{}, run) }

// runOf is the run whose tool call r is, as ServeMCP found it, only where r's path names that run.
func runOf(r *http.Request) (Run, bool) {
	run, ok := r.Context().Value(runKey{}).(Run)
	return run, ok && r.PathValue("run") == run.ID.String()
}
