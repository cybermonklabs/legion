package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type mcpRewriteInput struct {
	Body     string            `json:"body"`
	Options  []model.AskOption `json:"options"`
	Multiple bool              `json:"multiple"`
}

type mcpDefinitionsInput struct {
	Definitions []reviewer.Definition `json:"definitions"`
}

// The feature binds the exact wording shown to the model, not wording read anew when the model replies.
// A refinement also binds the timestamp returned by the first guarded apply and the writer's side answer.
type harnessRewriteBasis struct {
	Run           uuid.UUID
	Original      reviewer.Text
	Instructions  string
	AppliedAt     string
	SideAnswer    string
	SideMessage   string
	SideQuestion  string
	EndAfterApply bool
}

func (s *server) setHarnessRewriteBasis(ctx context.Context, id uuid.UUID, starter string, basis harnessRewriteBasis) error {
	if basis.Run != id || basis.Original.Body == "" || (basis.AppliedAt == "") != (basis.SideAnswer == "") {
		return errors.New("incomplete harness rewrite basis")
	}
	var appliedAt *time.Time
	if basis.AppliedAt != "" {
		at, err := time.Parse(time.RFC3339Nano, basis.AppliedAt)
		if err != nil {
			return errors.New("invalid committed rewrite edit time")
		}
		appliedAt = &at
	}
	tx, err := s.lockHarnessRunOwner(ctx, id, starter)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	set, err := tx.Exec(ctx, `update harness_runs r set rewrite_basis = $2
		where r.id = $1 and r.kind = 'rewrite' and r.state = 'open' and r.ends_at > clock_timestamp()
			and r.consumer = $3 and r.consumer_expires_at > clock_timestamp()
			and exists (select 1 from ask_rewrites w join asks a on a.id = w.ask_id
				where w.ask_id = r.ref::uuid and w.run = r.id and a.state = 'open'
					and (($4::timestamptz is null and w.state = 'rewriting')
						or (w.state = 'rewritten' and w.refined_at is null and a.edited_at = $4
							and r.applied_edited_at = $4 and r.result = '"applied"'::jsonb)))
			and (r.rewrite_basis = $2 or (r.rewrite_basis is null and $4 is null)
				or (r.rewrite_basis ->> 'AppliedAt' = '' and $4 is not null
					and r.rewrite_basis - 'AppliedAt' - 'SideAnswer' - 'SideMessage' - 'SideQuestion' =
						$2::jsonb - 'AppliedAt' - 'SideAnswer' - 'SideMessage' - 'SideQuestion'))`, id, basis, starter, appliedAt)
	if err != nil {
		return err
	}
	if set.RowsAffected() != 1 {
		return errors.New("the rewrite basis no longer matches the current question, phase, or starter")
	}
	return tx.Commit(ctx)
}

func mcpResultTool(kind string) *mcp.Tool {
	if kind == "rewrite" {
		return &mcp.Tool{Name: "submit_rewrite", Description: "Submit the rewritten question and options for this run.", InputSchema: reviewer.AskRewriteToolSchema()}
	}
	return &mcp.Tool{Name: "record_definitions", Description: "Record the definitions of the selected words for this run.", InputSchema: reviewer.DefinitionsToolSchema()}
}

func (s *server) mountMCPRunTools() {
	for _, tool := range []struct {
		name    string
		body    any
		handler http.HandlerFunc
	}{
		{"submit_rewrite", mcpRewriteInput{}, s.submitMCPRewrite},
		{"record_definitions", mcpDefinitionsInput{}, s.recordMCPDefinitions},
	} {
		row := routeRow{
			Method: http.MethodPost, Pattern: "/mcp-internal/{run}/" + tool.name, Versions: onlyV2,
			Auth: authAny, Sight: sightFiltered, Handler: tool.handler, Scope: scopeSession,
			OAuthScopes: v2PersonScope, Body: requestBody{Kind: bodyJSON, Type: tool.body},
		}
		route := mountRow(row)[0]
		s.mcpRoutes.HandleFunc(route.Method+" "+route.Pattern, s.authorizeMCPRunResult(s.routeHandler(route)))
	}
}

func (s *server) authorizeMCPRunResult(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller := r.Context().Value(mcpCallerKey{}).(mcpCaller)
		ctx := r.Context()
		var err error
		if caller.run.Kind == "define" {
			err = s.checkDefinitionAccess(ctx, caller.run.Ref, caller.run.Grant.Login, caller.actor)
		} else {
			err = mcpAskAccess(ctx, s.deps.Store.Pool, caller.actor, caller.run.Ref)
		}
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

func mcpAskAccess(ctx context.Context, q queryer, actor model.Actor, id string) error {
	viewer, err := access.Resolve(ctx, q, actor)
	if err != nil {
		return err
	}
	var allowed bool
	if err := q.QueryRow(ctx, `select exists (select 1 from asks a where a.id = $1 and `+access.ItemOwnerClause("a.issue_key", "a.artifact_id", "$2")+`)`, id, access.VisibilityArgument(viewer)).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return errorf(apicode.NotFound, "the ask is no longer available to the run's requester")
	}
	return nil
}

func (s *server) submitMCPRewrite(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller := ctx.Value(mcpCallerKey{}).(mcpCaller)
	run := caller.run
	var basis harnessRewriteBasis
	if json.Unmarshal(run.RewriteBasis, &basis) != nil || basis.Run == uuid.Nil {
		http.Error(w, "the run has no bound rewrite wording", http.StatusConflict)
		return
	}
	input := v2Body[mcpRewriteInput](r)
	rewrite := reviewer.Text{Kind: basis.Original.Kind, Body: input.Body, Options: input.Options, Multiple: input.Multiple}
	if strings.TrimSpace(rewrite.Body) == "" {
		http.Error(w, "a rewrite must give a question", http.StatusBadRequest)
		return
	}
	if refusal := reviewer.Preserve(reviewer.Record{Text: basis.Original}, basis.SideAnswer, rewrite); refusal != nil {
		http.Error(w, string(refusal.Rule)+": "+refusal.Reason, http.StatusUnprocessableEntity)
		return
	}
	ctx = store.WithBeforeCommit(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := mcpAskAccess(ctx, tx, caller.actor, run.Ref); err != nil {
			return err
		}
		var previous *string
		next := "applied"
		if basis.AppliedAt != "" {
			p := "applied"
			previous = &p
			next = "refined"
		}
		changed, err := tx.Exec(ctx, `update harness_runs set result = to_jsonb($4::text),
			applied_edited_at = case when $4 = 'applied' then (select edited_at from asks where id=$5) else applied_edited_at end
			where id = $1 and rewrite_basis = $2 and state = 'open' and ends_at > clock_timestamp()
			and result is not distinct from to_jsonb($3::text)`, run.ID, run.RewriteBasis, previous, next, run.Ref)
		if err == nil && changed.RowsAffected() != 1 {
			return errorf(apicode.Unauthorized, "the rewrite run expired, ended, or already applied this phase")
		}
		return err
	})
	feature := askRewriteRun{askID: run.Ref, run: basis.Run.String(), person: caller.actor, instructions: basis.Instructions}
	edit := model.AskRewriteEdit{By: model.RewriteByPerson, AskedBy: caller.actor, Reason: basis.Instructions}
	var wrote askRewriteWrite
	var reason string
	var err error
	if basis.AppliedAt == "" {
		wrote, reason, err = s.applyAskRewrite(ctx, feature, basis.Original, rewrite, edit)
	} else {
		original := model.TextWording{Body: basis.Original.Body, Options: basis.Original.Options, Multiple: basis.Original.Multiple}
		edit.AgentAnswer, edit.QuestionMessage, edit.Original = true, basis.SideMessage, &original
		wrote, reason, err = s.applyAskRewriteRefine(ctx, feature, askRewriteWrite{editedAt: basis.AppliedAt, original: original}, rewrite, edit)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if reason != "" || wrote.at.IsZero() {
		if reason == "" {
			reason = "another rewrite holds this question or this rewrite already applied"
		}
		http.Error(w, reason, http.StatusConflict)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]string{"edited_at": wrote.editedAt})
}

func (s *server) recordMCPDefinitions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller := ctx.Value(mcpCallerKey{}).(mcpCaller)
	run := caller.run
	input := v2Body[mcpDefinitionsInput](r)
	if len(input.Definitions) == 0 {
		http.Error(w, "the reply defines none of the words", http.StatusBadRequest)
		return
	}
	for _, definition := range input.Definitions {
		if strings.TrimSpace(definition.Words) == "" || strings.TrimSpace(definition.Meaning) == "" {
			http.Error(w, "each definition needs words and a meaning", http.StatusBadRequest)
			return
		}
	}
	lineFeedDefinitions(input.Definitions)
	err := s.finishMCPDefinitions(ctx, caller, run, input.Definitions)
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "the definition is no longer unfinished or available to its requester", http.StatusConflict)
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, input)
}

func (s *server) finishMCPDefinitions(ctx context.Context, caller mcpCaller, run *harnessRun, definitions []reviewer.Definition) error {
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	viewer, err := access.Resolve(ctx, tx, caller.actor)
	if err != nil {
		return err
	}
	var count int
	err = tx.QueryRow(ctx, `with written as (
		update definitions set definitions = $4, finished_at = clock_timestamp(), draft = null
		where id = $1 and person = $2 and finished_at is null and `+definitionVisible("definitions", "$3")+`
		returning id
	) select count(*) from written`, run.Ref, run.Grant.Login, access.VisibilityArgument(viewer), definitions).Scan(&count)
	if err != nil {
		return err
	}
	if count != 1 {
		return pgx.ErrNoRows
	}
	changed, err := tx.Exec(ctx, `update harness_runs set result = $2 where id = $1 and state = 'open' and ends_at > clock_timestamp() and result is null`, run.ID, definitions)
	if err != nil {
		return err
	}
	if changed.RowsAffected() != 1 {
		return errorf(apicode.Unauthorized, "the definition run expired, ended, or already recorded a result")
	}
	return tx.Commit(ctx)
}
