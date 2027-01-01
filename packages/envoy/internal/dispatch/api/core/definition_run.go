package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/access"

	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"

	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modelrun"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"time"
)

func definitionDocumentLive(id string) string {
	return `not exists (select 1 from artifact_deletions tombstone
		where tombstone.artifact_id = ` + id + ` and tombstone.deleted_at is not null)`
}

func DefinitionVisible(alias, viewer string) string {
	return DefinitionSourceVisible(alias, viewer) + ` and
		(case when ` + alias + `.ask_id is not null then exists (
			select 1 from ` + askrows.Judged(askrows.ID, askrows.ArtifactID, askrows.BlockArtifactID, askrows.BlockID, askrows.Anchor) + ` a where a.id = ` + alias + `.ask_id and ` +
		definitionDocumentLive(reviewer.AskDocumentIDSQL+"::uuid") + `)
		else ` + definitionDocumentLive(alias+".artifact_id") + ` end)`
}

func DefinitionSourceVisible(alias, viewer string) string {
	return `(` + alias + `.project is null or ` + access.ProjectClause(alias+".project", viewer) + `) and
		(case when ` + alias + `.ask_id is not null then exists (
			select 1 from ` + askrows.Seen(viewer, askrows.ID) + ` a where a.id = ` + alias + `.ask_id)
		else exists (
			select 1 from artifacts a where a.id = ` + alias + `.artifact_id and ` +
		access.ItemOwnerClause("a.issue_key", "a.id", viewer) + `) end)`
}

const (
	definitionStopped  = "the definition did not finish"
	defineRecoveryRoom = 30 * time.Second
	definitionAttempts = 3
	PendingDefinition  = "d.attempts is not null and d.finished_at is null"

	definitionClaimWait = askrows.RewriteHeartbeatLapse - 2*RunHeartbeat
)

type DefinitionRun struct {
	Id, Person, project string    `json:"-" dispatch:"private"`
	Attempt             int16     `json:"-" dispatch:"private"`
	Started             time.Time `json:"-" dispatch:"private"`
	Words               []string  `json:"-" dispatch:"private"`
	input               DefineInput
	Model               reviewer.Model `json:"-" dispatch:"private"`
}

type definitionDraft struct {
	Words   string `json:"words"`
	Meaning string `json:"meaning"`
}

var visibleDefinitionByID = `from definitions where id = $1 and person = $2 and ` + DefinitionVisible("definitions", "$3")

func (s *Server) CheckDefinitionAccess(ctx context.Context, id, person string, caller model.Actor) error {
	viewer, err := s.ViewerOf(ctx, caller)
	if err != nil {
		return err
	}
	defer AuthTimeOf(ctx).Span()()
	var visible bool
	if err := s.Deps.Store.Pool.QueryRow(ctx, `select exists (select 1 `+visibleDefinitionByID+`)`,
		id, person, access.VisibilityArgument(viewer)).Scan(&visible); err != nil {
		return err
	}
	if !visible {
		return Errorf(apicode.DefinitionNotFound, "you have no definition with the id %s", id)
	}
	return nil
}

func (s *Server) RunDefinition(run DefinitionRun, record *reviewer.Record, caller model.Actor) {
	lifetime := s.PostContext()
	ctx, cancel := s.Clock().WithDeadline(lifetime, run.Started.Add(s.DefineBound()))
	defer cancel()
	stop := modelrun.Beat(ctx, RunHeartbeat, s.Clock(), func(ctx context.Context) error {
		_, err := s.Deps.Store.Pool.Exec(ctx, `
			update definitions set heartbeat_at = now() where id = $1 and attempts = $2 and finished_at is null`, run.Id, run.Attempt)
		return err
	})
	defer stop()

	failure := ""
	if record == nil {
		var err error
		record, err = s.recoverDefinitionRecord(ctx, run)
		if err != nil {
			s.Log().Warn("dispatch: read the words of a stopped Define", append([]any{"definition", run.Id}, apirefusal.LogFields(err)...)...)
			failure = "Dispatch could not read the words of this definition"
		}
	} else if err := s.CheckDefinitionAccess(ctx, run.Id, run.Person, caller); err != nil {
		s.Log().Warn("dispatch: check access before a Define's model call", append([]any{"definition", run.Id}, apirefusal.LogFields(err)...)...)
		failure = "Dispatch could not read the words of this definition"
	}

	var defined reviewer.Defined
	if failure == "" {
		if err := s.ResumeSideQuestion(ctx, ctx, run.Id); err != nil {
			s.Log().Warn("dispatch: send a definition's side question", append([]any{"definition", run.Id}, apirefusal.LogFields(err)...)...)
		}
		drafts := modelrun.NewDrafts(RewriteDraftPeriod, s.Clock(), func(ctx context.Context, draft json.RawMessage, first bool) error {
			_, err := s.Deps.Store.Pool.Exec(ctx, `
				update definitions set draft = $3::jsonb,
					first_text_at = case when $4 then coalesce(first_text_at, $5) else first_text_at end
				where id = $1 and attempts = $2 and finished_at is null`, run.Id, run.Attempt, draft, first, s.Clock().Now())
			return err
		})
		var err error
		defined, err = reviewer.Define(ctx, run.Model, s.Deps.RewriteDefine.Config.Rules, *record, run.Words, reviewer.Answer{}, func(draft []reviewer.Definition) {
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
			s.Log().Warn("dispatch: write a definition's draft", append([]any{"definition", run.Id}, apirefusal.LogFields(err)...)...)
		}
		var failed *reviewer.ModelError
		switch {
		case errors.As(err, &failed):
			failure = defineFailure(failed)
		case err != nil:
			s.Log().Warn("dispatch: make a definition", append([]any{"definition", run.Id}, apirefusal.LogFields(err)...)...)
			failure = "Dispatch could not define these words"
		}
	}
	finish, cancelFinish := context.WithTimeout(lifetime, 5*time.Second)
	defer cancelFinish()
	if err := s.finishDefinition(finish, run, defined, failure); err != nil {
		s.Log().Warn("dispatch: finish a definition", append([]any{"definition", run.Id}, apirefusal.LogFields(err)...)...)
	}
}

func (s *Server) recoverDefinitionRecord(ctx context.Context, run DefinitionRun) (*reviewer.Record, error) {
	person := model.Actor{Kind: "user", ID: run.Person}
	viewer, err := access.RecordedViewer(ctx, s.Deps.Store.Pool, person)
	if err != nil {
		return nil, err
	}
	where, err := s.DefineSubject(WithHeldViewer(ctx, viewer), run.input, run.Person, run.Words)
	if err != nil {
		return nil, err
	}
	if where.Project != run.project {
		return nil, errors.New("the definition's subject moved to another project")
	}
	where.Subject.At = run.Started
	projectToken := model.Actor{Kind: "session", Owner: &run.Person, Credential: &model.Credential{Projects: []string{run.project}}}
	if where.Subject.Viewer, err = access.Resolve(ctx, s.Deps.Store.Pool, projectToken); err != nil {
		return nil, err
	}
	record, err := reviewer.BuildRecord(ctx, s.Deps.Store, where.Subject)
	return &record, err
}

func (s *Server) finishDefinition(ctx context.Context, run DefinitionRun, defined reviewer.Defined, failure string) error {
	if defined.Definitions == nil {
		defined.Definitions = []reviewer.Definition{}
	}
	lineFeedDefinitions(defined.Definitions)
	definitions, err := EncodeJSON(defined.Definitions)
	if err != nil {
		return err
	}
	calls, err := EncodeJSON(CallsOf(defined.Calls))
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
		returning first_text_at`, run.Id, run.Attempt, definitions, failure, calls, finished).Scan(&first)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(defined.Calls) != 0 {
		call := defined.Calls[len(defined.Calls)-1]
		if err := s.Deps.Store.UpdateDefineUseModel(ctx, tx, run.Id, lineending.ToLF(cmp.Or(call.Served, call.Deployment))); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	measurement := s.ModelAidRecord("define", run.Id, run.Started, defined.Calls)
	measurement.Outcome = DefinitionFailed
	if failure == "" {
		measurement.Outcome = DefinitionDefined
		measurement.Whole = finished.Sub(run.Started)
		measurement.FirstText = measurement.Whole
		if first != nil && first.Before(finished) {
			measurement.FirstText = first.Sub(run.Started)
		}
	}
	modelrun.Log(s.Log(), measurement)
	return nil
}

func (s *Server) ResumeDefinition(ctx context.Context, id, person string) error {
	if s.Deps.RewriteDefine == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("claim a stopped Define: %w", err)
	}
	worker, admitted := s.Detached.Reserve()
	if !admitted {
		return fmt.Errorf("claim a stopped Define: %w", ErrShuttingDown)
	}
	defer worker.Release()
	claiming, cancel := s.Clock().WithTimeout(s.PostContext(), definitionClaimWait)
	defer cancel()
	waiting, stopWaiting := context.WithCancel(claiming)
	defer stopWaiting()
	defer context.AfterFunc(ctx, stopWaiting)()
	conn, err := s.Deps.Store.Pool.AcquireJudged(waiting)
	if err == nil {
		defer conn.Release()
		if SweepStopped(ctx) {
			err = ErrSweepCutoff
		}
	}
	if err != nil {
		return fmt.Errorf("claim a stopped Define: %w", cmp.Or(ctx.Err(), err))
	}
	run := DefinitionRun{Id: id, Person: person, Model: s.Deps.RewriteDefine.Config.Model}
	var ended bool
	err = conn.QueryRow(claiming, `
		update definitions d set heartbeat_at = now(), draft = null, first_text_at = null,
			attempts = case when d.attempts < $3 and d.started_at + $4::interval > now() then d.attempts + 1 else d.attempts end,
			failure = case when d.attempts >= $3 or d.started_at + $4::interval <= now() then $5 end,
			finished_at = case when d.attempts >= $3 or d.started_at + $4::interval <= now() then now() end
		where d.id = $1 and d.person = $2 and `+PendingDefinition+` and `+StoppedRun("d", s.DefineBound())+`
		returning d.attempts, d.finished_at is not null, d.started_at,
			coalesce(d.ask_id::text, ''), coalesce(d.artifact_id::text, ''), d.version, d.words, coalesce(d.project, '')`,
		id, person, definitionAttempts, IntervalOf(s.DefineBound()-defineRecoveryRoom), definitionStopped).
		Scan(&run.Attempt, &ended, &run.Started, &run.input.AskID, &run.input.Document, &run.input.Version, &run.Words, &run.project)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return ownTimeError{fmt.Errorf("claim a stopped Define: %w", err)}
	}
	if !ended {
		worker.Go(func() { s.RunDefinition(run, nil, model.Actor{}) })
	}
	return nil
}
