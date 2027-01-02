package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/legionsession"
	"github.com/sjawhar/envoy/internal/dispatch/modelrun"
)

type featureHarnessAuthorization struct {
	grant      runGrant
	definition string
}

func (s *server) featureHarnessGrant(r *http.Request) (*featureHarnessAuthorization, error) {
	definition, err := s.requestHarnessTestAgent(r)
	if err != nil {
		return nil, err
	}
	if s.deps.HarnessSessions == nil {
		return nil, nil
	}
	actor, human, err := s.optionalActor(r)
	if err != nil {
		return nil, err
	}
	grant, err := s.runGrantFor(r, actor, human)
	if err != nil {
		return nil, err
	}
	return &featureHarnessAuthorization{grant: grant, definition: definition}, nil
}

// Store the authority with the feature's accepted write. If Dispatch dies
// after that transaction, a recovered Define can start the same run without
// recovering an HTTP credential or a plaintext bearer.
func insertFeatureHarnessRun(ctx context.Context, tx pgx.Tx, auth *featureHarnessAuthorization, id, kind, ref string, endsAt time.Time) error {
	if auth == nil {
		return nil
	}
	definition := auth.definition
	if definition == "" {
		var err error
		definition, err = legionsession.Definition("dispatch-"+kind, legionsession.Settings{})
		if err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `insert into harness_runs (id,kind,ref,actor_grant,ends_at,definition_body)
		values ($1,$2,$3,$4,$5,$6)`, id, kind, ref, auth.grant, endsAt, definition)
	return err
}

type runningHarnessFeature struct {
	id, session uuid.UUID
	starter     string
	ctx         context.Context
	close       func()
}

func (s *server) startFeatureHarnessSession(ctx context.Context, runID uuid.UUID, kind string) (feature runningHarnessFeature, err error) {
	starter := uuid.NewString()
	claimed, err := s.claimHarnessRunStarter(ctx, runID, starter)
	if err != nil {
		return feature, err
	}
	if !claimed {
		return feature, errHarnessRunNotOwned
	}
	running, cancel := context.WithCancel(ctx)
	beat := modelrun.Beat(running, harnessRunLease/6, s.clock(), func(ctx context.Context) error {
		held, err := s.claimHarnessRunStarter(ctx, runID, starter)
		if err != nil || !held {
			cancel()
			if err == nil {
				err = errHarnessRunNotOwned
			}
		}
		return err
	})
	cleanup := func() { cancel(); beat() }
	defer func() {
		if err != nil {
			cleanup()
		}
	}()
	feature = runningHarnessFeature{id: runID, starter: starter, ctx: running, close: cleanup}
	feature.session, err = s.recoverHarnessRunSession(running, runID, starter)
	if !errors.Is(err, pgx.ErrNoRows) {
		return feature, err
	}
	name := "dispatch-" + kind
	var definition string
	if err := s.deps.Store.Pool.QueryRow(running, `select definition_body from harness_runs where id=$1`, runID).Scan(&definition); err != nil {
		return feature, err
	}
	attempt, bearer, err := s.beginHarnessRunAttempt(running, runID, starter)
	if err != nil {
		return feature, err
	}
	_, startErr := s.deps.HarnessSessions.Start(running, legionsession.StartRequest{
		Run: runID, Name: name, Definition: definition, Bearer: bearer, CreationAttempt: attempt,
	})
	// Even an errored RPC can have committed. Bind only the attempt that won
	// in the harness database, never the UUID (or bearer) of a losing retry.
	feature.session, err = s.recoverHarnessRunSession(running, runID, starter)
	if errors.Is(err, pgx.ErrNoRows) && startErr != nil {
		err = startErr
	}
	return feature, err
}

func (s *server) promptHarnessFeature(feature runningHarnessFeature, delivery, text, resultTool string, draft func(json.RawMessage)) error {
	phase := "initial"
	if delivery == "rewrite-refine:"+feature.id.String() {
		phase = "refine"
	}
	// Keep the same input bytes when a new starter replays the delivery.
	// The gateway correlates Prompt's reply with that committed input.
	if err := s.deps.Store.Pool.QueryRow(feature.ctx, `update harness_runs set
		prompt_inputs = case when prompt_inputs ? $3 then prompt_inputs
			else jsonb_set(prompt_inputs,array[$3::text],to_jsonb($4::text)) end
		where id=$1 and state='open' and session=$5 and consumer=$2 and consumer_expires_at > clock_timestamp()
		returning prompt_inputs ->> $3`, feature.id, feature.starter, phase, text, feature.session).Scan(&text); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errHarnessRunNotOwned
		}
		return err
	}
	ctx, cancel := context.WithCancel(feature.ctx)
	defer cancel()
	if draft != nil {
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = s.deps.HarnessSessions.Follow(ctx, feature.session, 0, func(update legionsession.Update) error {
				if update.Kind == "tool_input" && update.ToolName == resultTool {
					draft(update.RawInput)
				}
				return nil
			})
		}()
		defer func() { cancel(); <-done }()
	}
	_, err := s.deps.HarnessSessions.Prompt(ctx, feature.session, legionsession.Input{DeliveryID: delivery, Text: text})
	return err
}

func (s *server) endFeatureHarnessSoon(ctx context.Context, run uuid.UUID, starter string) {
	// Do not strand the durable end record when the model's deadline has elapsed.
	settle, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.endHarnessRun(settle, run, starter); err != nil && !errors.Is(err, errHarnessRunNotOwned) {
		s.log().Warn("dispatch: record harness run closure", "run", run, "error", err)
		return
	}
	if err := s.sweepHarnessRunEnds(settle); err != nil {
		s.log().Warn("dispatch: try harness run closure", "run", run, "error", err)
	}
}
