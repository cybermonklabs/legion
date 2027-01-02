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

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/draftstream"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modelrun"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

const (
	definitionStopped  = "the definition did not finish"
	defineRecoveryRoom = 30 * time.Second
	definitionAttempts = 3
	pendingDefinition  = "d.attempts is not null and d.finished_at is null"
)

type definitionRun struct {
	id, person, project string
	attempt             int16
	started             time.Time
	words               []string
	input               defineInput
	model               reviewer.Model
	harness             bool
	starter             string
}

type definitionDraft struct {
	Words   string `json:"words"`
	Meaning string `json:"meaning"`
}

func definitionDocumentLive(id string) string {
	return `not exists (select 1 from artifact_deletions tombstone
		where tombstone.artifact_id = ` + id + ` and tombstone.deleted_at is not null)`
}

// The issue and document reads use these same owner clauses. The saved project
// also has to remain readable: a moved subject can still have an old draft.
func definitionVisible(alias, viewer string) string {
	return `(` + alias + `.project is null or ` + access.ProjectClause(alias+".project", viewer) + `) and
		(case when ` + alias + `.ask_id is not null then exists (
			select 1 from asks a where a.id = ` + alias + `.ask_id and ` +
		access.ItemOwnerClause("a.issue_key", "a.artifact_id", viewer) + ` and ` +
		definitionDocumentLive(reviewer.AskDocumentIDSQL+"::uuid") + `)
		else exists (
			select 1 from artifacts a where a.id = ` + alias + `.artifact_id and ` +
		access.ItemOwnerClause("a.issue_key", "a.id", viewer) + ` and ` +
		definitionDocumentLive("a.id") + `) end)`
}

var visibleDefinitionByID = `from definitions where id = $1 and person = $2 and ` + definitionVisible("definitions", "$3")

func (s *server) checkDefinitionAccess(ctx context.Context, id, person string, caller model.Actor) error {
	viewer, err := s.viewerOf(ctx, caller)
	if err != nil {
		return err
	}
	var visible bool
	if err := s.deps.Store.Pool.QueryRow(ctx, `select exists (select 1 `+visibleDefinitionByID+`)`,
		id, person, access.VisibilityArgument(viewer)).Scan(&visible); err != nil {
		return err
	}
	if !visible {
		return errorf(apicode.DefinitionNotFound, "you have no definition with the id %s", id)
	}
	return nil
}

func (s *server) runDefinition(run definitionRun, record *reviewer.Record, caller model.Actor) {
	if run.harness {
		s.runHarnessDefinition(run, record)
		return
	}
	if s.deps.RewriteDefine == nil {
		return
	}
	lifetime := s.postContext()
	ctx, cancel := s.clock().WithDeadline(lifetime, run.started.Add(s.defineBound()))
	defer cancel()
	stop := modelrun.Beat(ctx, runHeartbeat, s.clock(), func(ctx context.Context) error {
		_, err := s.deps.Store.Pool.Exec(ctx, `
			update definitions set heartbeat_at = now() where id = $1 and attempts = $2 and finished_at is null`, run.id, run.attempt)
		return err
	})
	defer stop()

	failure := ""
	if record == nil {
		var err error
		record, err = s.recoverDefinitionRecord(ctx, run)
		if err != nil {
			s.log().Warn("dispatch: read the words of a stopped Define", "definition", run.id, "error", err)
			failure = "Dispatch could not read the words of this definition"
		}
	} else if err := s.checkDefinitionAccess(ctx, run.id, run.person, caller); err != nil {
		s.log().Warn("dispatch: check access before a Define's model call", "definition", run.id, "error", err)
		failure = "Dispatch could not read the words of this definition"
	}

	var defined reviewer.Defined
	if failure == "" {
		if err := s.resumeSideQuestion(ctx, run.id); err != nil {
			s.log().Warn("dispatch: send a definition's side question", "definition", run.id, "error", err)
		}
		drafts := modelrun.NewDrafts(rewriteDraftPeriod, s.clock(), func(ctx context.Context, draft json.RawMessage, first bool) error {
			_, err := s.deps.Store.Pool.Exec(ctx, `
				update definitions set draft = $3::jsonb,
					first_text_at = case when $4 then coalesce(first_text_at, $5) else first_text_at end
				where id = $1 and attempts = $2 and finished_at is null`, run.id, run.attempt, draft, first, s.clock().Now())
			return err
		})
		var err error
		defined, err = reviewer.Define(ctx, run.model, s.deps.RewriteDefine.config.Rules, *record, run.words, reviewer.Answer{}, func(draft []reviewer.Definition) {
			if len(draft) == 0 {
				drafts.Reset(ctx)
				return
			}
			shown := make([]definitionDraft, 0, len(draft))
			for _, d := range draft {
				shown = append(shown, definitionDraft{Words: pmdoc.LineFeeds(d.Words), Meaning: pmdoc.LineFeeds(d.Meaning)})
			}
			data, err := json.Marshal(struct {
				Definitions []definitionDraft `json:"definitions"`
			}{shown})
			if err == nil {
				drafts.Put(ctx, data)
			}
		})
		if err := drafts.Flush(ctx); err != nil {
			s.log().Warn("dispatch: write a definition's draft", "definition", run.id, "error", err)
		}
		var failed *reviewer.ModelError
		switch {
		case errors.As(err, &failed):
			failure = defineFailure(failed)
		case err != nil:
			s.log().Warn("dispatch: make a definition", "definition", run.id, "error", err)
			failure = "Dispatch could not define these words"
		}
	}
	// A model deadline may have expired; it must not prevent storing its
	// failure. On process shutdown the lifetime instead leaves recovery owed.
	finish, cancelFinish := context.WithTimeout(lifetime, 5*time.Second)
	defer cancelFinish()
	if err := s.finishDefinition(finish, run, defined, failure); err != nil {
		s.log().Warn("dispatch: finish a definition", "definition", run.id, "error", err)
	}
}

func (s *server) recoverDefinitionRecord(ctx context.Context, run definitionRun) (*reviewer.Record, error) {
	// The committed definition names the reader, not an HTTP credential.
	// Check the reader's current access before sending the record again.
	person := model.Actor{Kind: "user", ID: run.person}
	viewer, err := access.RecordedViewer(ctx, s.deps.Store.Pool, person)
	if err != nil {
		return nil, err
	}
	where, err := s.defineSubject(withHeldViewer(ctx, viewer), run.input, run.person, run.words)
	if err != nil {
		return nil, err
	}
	if where.project != run.project {
		return nil, errors.New("the definition's subject moved to another project")
	}
	where.subject.At = run.started
	record, err := reviewer.BuildRecord(ctx, s.deps.Store, where.subject)
	return &record, err
}

func (s *server) finishDefinition(ctx context.Context, run definitionRun, defined reviewer.Defined, failure string) error {
	if defined.Definitions == nil {
		defined.Definitions = []reviewer.Definition{}
	}
	lineFeedDefinitions(defined.Definitions)
	definitions, err := encodeJSON(defined.Definitions)
	if err != nil {
		return err
	}
	calls, err := encodeJSON(callsOf(defined.Calls))
	if err != nil {
		return err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	finished := s.clock().Now()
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
	if run.harness {
		// Lock the endpoint's authority after locking the feature row. A stale
		// worker cannot commit a terminal failure between lease expiry and
		// the next feature-attempt claim.
		if err := lockLiveFeatureStarter(ctx, tx, run.id, run.starter); err != nil {
			return err
		}
	}
	if len(defined.Calls) != 0 {
		call := defined.Calls[len(defined.Calls)-1]
		if err := s.deps.Store.UpdateDefineUseModel(ctx, tx, run.id, pmdoc.LineFeeds(cmp.Or(call.Served, call.Deployment))); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	measurement := s.modelAidRecord("define", run.id, run.started, defined.Calls)
	measurement.Outcome = definitionFailed
	if failure == "" {
		measurement.Outcome = definitionDefined
		measurement.Whole = finished.Sub(run.started)
		measurement.FirstText = measurement.Whole
		if first != nil && first.Before(finished) {
			measurement.FirstText = first.Sub(run.started)
		}
	}
	modelrun.Log(s.log(), measurement)
	return nil
}

func lockLiveFeatureStarter(ctx context.Context, tx pgx.Tx, id, starter string) error {
	if starter == "" {
		return errHarnessRunNotOwned
	}
	var locked string
	if err := tx.QueryRow(ctx, `select id::text from harness_runs where id=$1 for update`, id).Scan(&locked); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errHarnessRunNotOwned
		}
		return err
	}
	var held bool
	if err := tx.QueryRow(ctx, `select coalesce(state='open' and consumer=$2 and consumer_expires_at > clock_timestamp()
		and ends_at > clock_timestamp(),false) from harness_runs where id=$1`, id, starter).Scan(&held); err != nil {
		return err
	}
	if !held {
		return errHarnessRunNotOwned
	}
	return nil
}

func (s *server) resumeDefinition(ctx context.Context, id, person string) error {
	if s.deps.RewriteDefine == nil && s.deps.HarnessSessions == nil {
		return nil
	}
	run := definitionRun{id: id, person: person}
	if s.deps.RewriteDefine != nil {
		run.model = s.deps.RewriteDefine.config.Model
	}
	var ended bool
	// A single update either takes the next attempt or ends a run that is
	// out of time or attempts. An older worker cannot write past this claim.
	// Feature heartbeats lapse after 15 seconds, but a harness starter may
	// still hold its 30-second lease. Wait without counting a new attempt;
	// the feature's terminal deadline or exhausted-attempt branch still wins.
	err := s.deps.Store.Pool.QueryRow(ctx, `
		update definitions d set heartbeat_at = now(), draft = null, first_text_at = null,
			attempts = case when d.attempts < $3 and d.started_at + $4::interval > now() then d.attempts + 1 else d.attempts end,
			failure = case when d.attempts >= $3 or d.started_at + $4::interval <= now() then $5 end,
			finished_at = case when d.attempts >= $3 or d.started_at + $4::interval <= now() then now() end
		where d.id = $1 and d.person = $2 and `+pendingDefinition+` and `+stoppedRun("d", s.defineBound())+`
			and (d.attempts >= $3 or d.started_at + $4::interval <= now() or not exists (
				select 1 from harness_runs h where h.id=d.id and h.state='open'
					and h.consumer_expires_at > clock_timestamp()))
		returning d.attempts, d.finished_at is not null, d.started_at,
			coalesce(d.ask_id::text, ''), coalesce(d.artifact_id::text, ''), d.version, d.words, coalesce(d.project, ''),
			exists (select 1 from harness_runs h where h.id=d.id)`,
		id, person, definitionAttempts, intervalOf(s.defineBound()-defineRecoveryRoom), definitionStopped).
		Scan(&run.attempt, &ended, &run.started, &run.input.AskID, &run.input.Document, &run.input.Version, &run.words, &run.project, &run.harness)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("claim a stopped Define: %w", err)
	}
	if !ended {
		s.detached.Go(func() { s.runDefinition(run, nil, model.Actor{}) })
	}
	return nil
}

func (s *server) streamDefinition(w http.ResponseWriter, r *http.Request) {
	person, ok := s.actingPerson(w, r)
	if !ok || !requireUUIDPath(w, r, "definition", apicode.DefinitionNotFound) {
		return
	}
	id := r.PathValue("id")
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if err := s.checkDefinitionAccess(r.Context(), id, person.ID, caller); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	options := draftstream.Options{Poll: draftStreamPoll, Bound: s.defineBound(), Clock: s.clock()}
	statement := `
		select draft, ` + pendingDefinition + `, (` + pendingDefinition + ` and ` + stoppedRun("d", options.Bound) + `)
		from definitions d where id = $1 and person = $2 and ` + definitionVisible("d", "$3")
	draftstream.Serve(w, r, options, func(ctx context.Context) (json.RawMessage, bool, error) {
		var draft json.RawMessage
		var pending, stopped bool
		// Resolve the caller anew; a request's cached viewer outlives revocation.
		viewer, err := s.viewerOf(ctx, caller)
		if err != nil {
			return nil, false, err
		}
		err = s.deps.Store.Pool.QueryRow(ctx, statement,
			id, person.ID, access.VisibilityArgument(viewer)).Scan(&draft, &pending, &stopped)
		if err != nil || !pending {
			return nil, !pending, err
		}
		if stopped {
			return nil, false, s.resumeDefinition(ctx, id, person.ID)
		}
		return draft, false, nil
	})
}

func (s *server) resumeStoppedDefinitions(ctx context.Context) error {
	if s.deps.RewriteDefine == nil && s.deps.HarnessSessions == nil {
		return nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select id::text, person from definitions d where `+pendingDefinition+` and `+stoppedRun("d", s.defineBound())+`
		order by heartbeat_at limit $1`, s.sweepBatchSize())
	if err != nil {
		return err
	}
	type stopped struct{ ID, Person string }
	batch, err := pgx.CollectRows(rows, pgx.RowToStructByPos[stopped])
	if err != nil {
		return err
	}
	for _, row := range batch {
		if err := s.resumeDefinition(ctx, row.ID, row.Person); err != nil {
			slog.Warn("dispatch: resume a stopped Define", "definition", row.ID, "error", err)
		}
	}
	return nil
}
