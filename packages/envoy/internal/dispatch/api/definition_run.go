package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/draftstream"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modelrun"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

const (
	definitionStopped  = "the definition did not finish"
	defineRecoveryRoom = 30 * time.Second
	definitionAttempts = 3
	pendingDefinition  = "d.attempts is not null and d.finished_at is null"

	definitionClaimWait = askrows.RewriteHeartbeatLapse - 2*core.RunHeartbeat
)

type definitionRun struct {
	id, person, project string
	attempt             int16
	started             time.Time
	words               []string
	input               defineInput
	model               reviewer.Model
}

type definitionDraft struct {
	Words   string `json:"words"`
	Meaning string `json:"meaning"`
}

var visibleDefinitionByID = `from definitions where id = $1 and person = $2 and ` + core.DefinitionVisible("definitions", "$3")

func (s *server) checkDefinitionAccess(ctx context.Context, id, person string, caller model.Actor) error {
	viewer, err := s.ViewerOf(ctx, caller)
	if err != nil {
		return err
	}
	defer core.AuthTimeOf(ctx).Span()()
	var visible bool
	if err := s.Deps.Store.Pool.QueryRow(ctx, `select exists (select 1 `+visibleDefinitionByID+`)`,
		id, person, access.VisibilityArgument(viewer)).Scan(&visible); err != nil {
		return err
	}
	if !visible {
		return core.Errorf(apicode.DefinitionNotFound, "you have no definition with the id %s", id)
	}
	return nil
}

func (s *server) runDefinition(run definitionRun, record *reviewer.Record, caller model.Actor) {
	lifetime := s.PostContext()
	ctx, cancel := s.Clock().WithDeadline(lifetime, run.started.Add(s.defineBound()))
	defer cancel()
	stop := modelrun.Beat(ctx, core.RunHeartbeat, s.Clock(), func(ctx context.Context) error {
		_, err := s.Deps.Store.Pool.Exec(ctx, `
			update definitions set heartbeat_at = now() where id = $1 and attempts = $2 and finished_at is null`, run.id, run.attempt)
		return err
	})
	defer stop()

	failure := ""
	if record == nil {
		var err error
		record, err = s.recoverDefinitionRecord(ctx, run)
		if err != nil {
			s.Log().Warn("dispatch: read the words of a stopped Define", append([]any{"definition", run.id}, apirefusal.LogFields(err)...)...)
			failure = "Dispatch could not read the words of this definition"
		}
	} else if err := s.checkDefinitionAccess(ctx, run.id, run.person, caller); err != nil {
		s.Log().Warn("dispatch: check access before a Define's model call", append([]any{"definition", run.id}, apirefusal.LogFields(err)...)...)
		failure = "Dispatch could not read the words of this definition"
	}

	var defined reviewer.Defined
	if failure == "" {
		if err := s.resumeSideQuestion(ctx, run.id); err != nil {
			s.Log().Warn("dispatch: send a definition's side question", append([]any{"definition", run.id}, apirefusal.LogFields(err)...)...)
		}
		drafts := modelrun.NewDrafts(core.RewriteDraftPeriod, s.Clock(), func(ctx context.Context, draft json.RawMessage, first bool) error {
			_, err := s.Deps.Store.Pool.Exec(ctx, `
				update definitions set draft = $3::jsonb,
					first_text_at = case when $4 then coalesce(first_text_at, $5) else first_text_at end
				where id = $1 and attempts = $2 and finished_at is null`, run.id, run.attempt, draft, first, s.Clock().Now())
			return err
		})
		var err error
		defined, err = reviewer.Define(ctx, run.model, s.Deps.RewriteDefine.Config.Rules, *record, run.words, reviewer.Answer{}, func(draft []reviewer.Definition) {
			if len(draft) == 0 {
				drafts.Reset(ctx)
				return
			}
			shown := make([]definitionDraft, 0, len(draft))
			for _, d := range draft {
				shown = append(shown, definitionDraft{Words: lineending.ToLF(d.Words), Meaning: lineending.ToLF(d.Meaning)})
			}
			data, err := json.Marshal(struct {
				Definitions []definitionDraft `json:"definitions"`
			}{shown})
			if err == nil {
				drafts.Put(ctx, data)
			}
		})
		if err := drafts.Flush(ctx); err != nil {
			s.Log().Warn("dispatch: write a definition's draft", append([]any{"definition", run.id}, apirefusal.LogFields(err)...)...)
		}
		var failed *reviewer.ModelError
		switch {
		case errors.As(err, &failed):
			failure = defineFailure(failed)
		case err != nil:
			s.Log().Warn("dispatch: make a definition", append([]any{"definition", run.id}, apirefusal.LogFields(err)...)...)
			failure = "Dispatch could not define these words"
		}
	}
	finish, cancelFinish := context.WithTimeout(lifetime, 5*time.Second)
	defer cancelFinish()
	if err := s.finishDefinition(finish, run, defined, failure); err != nil {
		s.Log().Warn("dispatch: finish a definition", append([]any{"definition", run.id}, apirefusal.LogFields(err)...)...)
	}
}

func (s *server) recoverDefinitionRecord(ctx context.Context, run definitionRun) (*reviewer.Record, error) {
	person := model.Actor{Kind: "user", ID: run.person}
	viewer, err := access.RecordedViewer(ctx, s.Deps.Store.Pool, person)
	if err != nil {
		return nil, err
	}
	where, err := s.defineSubject(core.WithHeldViewer(ctx, viewer), run.input, run.person, run.words)
	if err != nil {
		return nil, err
	}
	if where.project != run.project {
		return nil, errors.New("the definition's subject moved to another project")
	}
	where.subject.At = run.started
	projectToken := model.Actor{Kind: "session", Owner: &run.person, Credential: &model.Credential{Projects: []string{run.project}}}
	if where.subject.Viewer, err = access.Resolve(ctx, s.Deps.Store.Pool, projectToken); err != nil {
		return nil, err
	}
	record, err := reviewer.BuildRecord(ctx, s.Deps.Store, where.subject)
	return &record, err
}

func (s *server) finishDefinition(ctx context.Context, run definitionRun, defined reviewer.Defined, failure string) error {
	if defined.Definitions == nil {
		defined.Definitions = []reviewer.Definition{}
	}
	lineFeedDefinitions(defined.Definitions)
	definitions, err := core.EncodeJSON(defined.Definitions)
	if err != nil {
		return err
	}
	calls, err := core.EncodeJSON(core.CallsOf(defined.Calls))
	if err != nil {
		return err
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	finished := s.Clock().Now()
	var first *time.Time
	err = tx.QueryRow(ctx, `
		update definitions set definitions = $3, failure = nullif($4, ''), calls = $5, finished_at = $6, draft = null
		where id = $1 and attempts = $2 and finished_at is null
		returning first_text_at`, run.id, run.attempt, definitions, failure, calls, finished).Scan(&first)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(defined.Calls) != 0 {
		call := defined.Calls[len(defined.Calls)-1]
		if err := s.Deps.Store.UpdateDefineUseModel(ctx, tx, run.id, lineending.ToLF(cmp.Or(call.Served, call.Deployment))); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	measurement := s.ModelAidRecord("define", run.id, run.started, defined.Calls)
	measurement.Outcome = core.DefinitionFailed
	if failure == "" {
		measurement.Outcome = core.DefinitionDefined
		measurement.Whole = finished.Sub(run.started)
		measurement.FirstText = measurement.Whole
		if first != nil && first.Before(finished) {
			measurement.FirstText = first.Sub(run.started)
		}
	}
	modelrun.Log(s.Log(), measurement)
	return nil
}

func (s *server) resumeDefinition(ctx context.Context, id, person string) error {
	if s.Deps.RewriteDefine == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("claim a stopped Define: %w", err)
	}
	worker, admitted := s.Detached.Reserve()
	if !admitted {
		return fmt.Errorf("claim a stopped Define: %w", core.ErrShuttingDown)
	}
	defer worker.Release()
	claiming, cancel := s.Clock().WithTimeout(s.PostContext(), definitionClaimWait)
	defer cancel()
	run := definitionRun{id: id, person: person, model: s.Deps.RewriteDefine.Config.Model}
	var ended bool
	err := s.Deps.Store.Pool.QueryRow(claiming, `
		update definitions d set heartbeat_at = now(), draft = null, first_text_at = null,
			attempts = case when d.attempts < $3 and d.started_at + $4::interval > now() then d.attempts + 1 else d.attempts end,
			failure = case when d.attempts >= $3 or d.started_at + $4::interval <= now() then $5 end,
			finished_at = case when d.attempts >= $3 or d.started_at + $4::interval <= now() then now() end
		where d.id = $1 and d.person = $2 and `+pendingDefinition+` and `+core.StoppedRun("d", s.defineBound())+`
		returning d.attempts, d.finished_at is not null, d.started_at,
			coalesce(d.ask_id::text, ''), coalesce(d.artifact_id::text, ''), d.version, d.words, coalesce(d.project, '')`,
		id, person, definitionAttempts, core.IntervalOf(s.defineBound()-defineRecoveryRoom), definitionStopped).
		Scan(&run.attempt, &ended, &run.started, &run.input.AskID, &run.input.Document, &run.input.Version, &run.words, &run.project)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("claim a stopped Define: %w", err)
	}
	if !ended {
		worker.Go(func() { s.runDefinition(run, nil, model.Actor{}) })
	}
	return nil
}

func (s *server) streamDefinition(w http.ResponseWriter, r *http.Request) {
	person, ok := s.ActingPerson(w, r)
	if !ok || !core.RequireUUIDPath(w, r, "definition", apicode.DefinitionNotFound) {
		return
	}
	id := r.PathValue("id")
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if err := s.checkDefinitionAccess(r.Context(), id, person.ID, caller); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	r = core.ObserveAndClearAuthTime(r)
	options := draftstream.Options{Poll: draftstream.Poll, Bound: s.defineBound(), Clock: s.Clock()}
	statement := `
		select draft, ` + pendingDefinition + `, (` + pendingDefinition + ` and ` + core.StoppedRun("d", options.Bound) + `)
		from definitions d where id = $1 and person = $2 and ` + core.DefinitionVisible("d", "$3")
	var claimed chan error
	draftstream.Serve(w, r, options, s.WhileCallerStands(r, func(ctx context.Context) (json.RawMessage, bool, error) {
		select {
		case err := <-claimed:
			if err != nil {
				return nil, false, err
			}
			claimed = nil
		default:
		}
		var draft json.RawMessage
		var pending, stopped bool
		viewer, err := s.ViewerOf(ctx, caller)
		if err != nil {
			return nil, false, err
		}
		err = s.Deps.Store.Pool.QueryRow(ctx, statement,
			id, person.ID, access.VisibilityArgument(viewer)).Scan(&draft, &pending, &stopped)
		if err != nil || !pending {
			return nil, !pending, err
		}
		if stopped && claimed == nil {
			if err := s.CallerStillResolves(r); err != nil {
				return nil, false, err
			}
			claim := make(chan error, 1)
			claimed = claim
			s.Detached.Go(func() {
				err := s.resumeDefinition(ctx, id, person.ID)
				if err != nil && ctx.Err() == nil && s.PostContext().Err() == nil {
					s.Log().Warn("dispatch: resume a stopped Define for its stream", "definition", id, "error", err)
				}
				claim <- err
			})
		}
		return draft, false, nil
	}))
}

func (s *server) resumeStoppedDefinitions(ctx context.Context) {
	if s.Deps.RewriteDefine == nil || sweepStopped(ctx) {
		return
	}
	type stopped struct{ ID, Person string }
	rows, err := s.Deps.Store.Pool.Query(ctx, `
		select id::text, person from definitions d where `+pendingDefinition+` and `+core.StoppedRun("d", s.defineBound())+`
		order by heartbeat_at limit $1`, s.sweepBatchSize())
	var batch []stopped
	if err == nil {
		batch, err = pgx.CollectRows(rows, pgx.RowToStructByPos[stopped])
	}
	if err != nil {
		if err := sweepPassError(ctx, err); err != nil {
			slog.Warn("dispatch: read the stopped Defines to resume", "error", err)
		}
		return
	}
	for _, row := range batch {
		if sweepStopped(ctx) {
			return
		}
		if err := s.resumeDefinition(ctx, row.ID, row.Person); err != nil {
			slog.Warn("dispatch: resume a stopped Define", append([]any{"definition", row.ID}, apirefusal.LogFields(err)...)...)
		}
	}
}
