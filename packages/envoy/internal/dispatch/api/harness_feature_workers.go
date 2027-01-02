package api

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/legionsession"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modelrun"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

const harnessDefineTool = "mcp__dispatch__record_definitions"
const harnessRewriteTool = "mcp__dispatch__submit_rewrite"

func (s *server) harnessReviewerRules() []reviewer.RuleSet {
	if s.deps.RewriteDefine != nil {
		return s.deps.RewriteDefine.config.Rules
	}
	return nil
}

func (s *server) runHarnessDefinition(run definitionRun, record *reviewer.Record) {
	lifetime := s.postContext()
	ctx, cancel := s.clock().WithDeadline(lifetime, run.started.Add(s.defineBound()))
	defer cancel()
	stop := modelrun.Beat(ctx, runHeartbeat, s.clock(), func(ctx context.Context) error {
		_, err := s.deps.Store.Pool.Exec(ctx, `update definitions set heartbeat_at=now()
			where id=$1 and attempts=$2 and finished_at is null`, run.id, run.attempt)
		return err
	})
	defer stop()
	id := uuid.MustParse(run.id)
	fail := func(reason string) {
		if lifetime.Err() != nil {
			return
		}
		finish, done := context.WithTimeout(lifetime, 5*time.Second)
		defer done()
		if err := s.finishDefinition(finish, run, reviewer.Defined{}, reason); err != nil {
			s.log().Warn("dispatch: finish harness Define", "definition", run.id, "error", err)
		}
		s.sweepHarnessRunEnds(finish)
	}
	if s.deps.HarnessSessions == nil {
		fail("Dispatch no longer has a harness for this definition")
		return
	}
	feature, err := s.startFeatureHarnessSession(ctx, id, "define")
	run.starter = feature.starter
	if err != nil {
		if errors.Is(err, errHarnessRunNotOwned) || errors.Is(err, legionsession.ErrDisconnected) || lifetime.Err() != nil {
			return
		}
		fail("Dispatch could not start the harness for this definition")
		return
	}
	defer feature.close()
	grant, err := s.harnessRunGrant(feature.ctx, id, feature.starter)
	if err != nil {
		fail("the definition's authority is no longer valid")
		return
	}
	actor, err := s.actorForGrant(feature.ctx, grant)
	if err == nil {
		err = s.checkDefinitionAccess(feature.ctx, run.id, run.person, actor)
	}
	if err != nil {
		fail("Dispatch could not read the words of this definition")
		return
	}
	if record == nil {
		record, err = s.recoverDefinitionRecord(feature.ctx, run)
		if err != nil {
			fail("Dispatch could not recover the words of this definition")
			return
		}
	}
	answer := s.harnessDefinitionSideAnswer(feature.ctx, run)
	text, err := reviewer.HarnessInput(reviewer.PurposeDefine, s.harnessReviewerRules(), *record, answer, "", run.words)
	if err != nil {
		fail("Dispatch could not build the definition prompt")
		return
	}
	drafts := modelrun.NewDrafts(rewriteDraftPeriod, s.clock(), func(ctx context.Context, draft json.RawMessage, first bool) error {
		_, err := s.deps.Store.Pool.Exec(ctx, `update definitions set draft=$3::jsonb,
			first_text_at=case when $4 then coalesce(first_text_at,$5) else first_text_at end
			where id=$1 and attempts=$2 and finished_at is null`, run.id, run.attempt, draft, first, s.clock().Now())
		return err
	})
	err = s.promptHarnessFeature(feature, "define:"+run.id, text, harnessDefineTool, func(raw json.RawMessage) {
		var input mcpDefinitionsInput
		if json.Unmarshal(raw, &input) == nil && len(input.Definitions) > 0 {
			lineFeedDefinitions(input.Definitions)
			if data, err := json.Marshal(input); err == nil {
				drafts.Put(feature.ctx, data)
			}
		}
	})
	if err := drafts.Flush(feature.ctx); err != nil {
		s.log().Warn("dispatch: flush harness Define draft", "definition", run.id, "error", err)
	}
	var finished bool
	finish, done := context.WithTimeout(lifetime, 5*time.Second)
	defer done()
	if readErr := s.deps.Store.Pool.QueryRow(finish, `select finished_at is not null from definitions where id=$1`, id).Scan(&finished); readErr != nil {
		s.log().Warn("dispatch: read harness Define result", "definition", run.id, "error", readErr)
		return
	}
	if finished {
		s.sweepHarnessRunEnds(finish)
		return
	}
	if !errors.Is(err, legionsession.ErrDisconnected) {
		fail("the harness finished without definitions")
	}
}

func (s *server) runHarnessAskRewrite(lifetime context.Context, run askRewriteRun) {
	id := uuid.MustParse(run.run)
	ctx, cancel := s.clock().WithDeadline(lifetime, run.started.Add(askRewriteBound()))
	defer cancel()
	fail := func(reason string) {
		if lifetime.Err() != nil {
			return
		}
		finish, done := context.WithTimeout(lifetime, 5*time.Second)
		defer done()
		s.failAskRewrite(finish, run, reason)
		if err := s.sweepHarnessRunEnds(finish); err != nil {
			s.log().Warn("dispatch: sweep failed harness rewrite", "run", id, "error", err)
		}
	}
	feature, err := s.startFeatureHarnessSession(ctx, id, "rewrite")
	run.starter = feature.starter
	if feature.starter == "" || errors.Is(err, errHarnessRunNotOwned) || errors.Is(err, legionsession.ErrDisconnected) || lifetime.Err() != nil {
		return
	}
	if err != nil {
		fail("Dispatch could not start the rewrite harness")
		return
	}
	defer feature.close()
	stopBeat := modelrun.Beat(ctx, runHeartbeat, s.clock(), func(ctx context.Context) error {
		_, err := s.deps.Store.Pool.Exec(ctx, `update ask_rewrites set heartbeat_at=now()
			where ask_id=$1 and run=$2 and finished_at is null`, run.askID, run.run)
		return err
	})
	defer stopBeat()
	grant, err := s.harnessRunGrant(feature.ctx, id, feature.starter)
	if err != nil {
		fail("the rewrite's authority is no longer valid")
		return
	}
	actor, err := s.actorForGrant(feature.ctx, grant)
	if err == nil {
		err = mcpAskAccess(feature.ctx, s.deps.Store.Pool, actor, run.askID)
	}
	if err != nil {
		fail("Dispatch could not read the question")
		return
	}
	subject, err := reviewer.AskSubject(feature.ctx, s.deps.Store, run.askID)
	if err != nil {
		fail("Dispatch could not read the question")
		return
	}
	var original model.TextWording
	if err := s.deps.Store.Pool.QueryRow(feature.ctx, `select original from ask_rewrites where ask_id=$1 and run=$2`, run.askID, id).Scan(&original); err != nil {
		fail("Dispatch could not read the original question")
		return
	}
	subject.Reader = actor.ID
	subject.Text.Body, subject.Text.Options, subject.Text.Multiple = original.Body, original.Options, original.Multiple
	record, err := reviewer.BuildRecord(feature.ctx, s.deps.Store, subject)
	if err != nil {
		fail("Dispatch could not read the record of the question")
		return
	}
	var applied *time.Time
	var saved json.RawMessage
	if err := s.deps.Store.Pool.QueryRow(feature.ctx, `select applied_edited_at, rewrite_basis from harness_runs where id=$1`, id).Scan(&applied, &saved); err != nil {
		return
	}
	basis := harnessRewriteBasis{Run: id, Original: subject.Text, Instructions: run.instructions,
		EndAfterApply: subject.Writer == ""}
	if len(saved) > 0 && json.Unmarshal(saved, &basis) != nil {
		fail("Dispatch could not recover the rewrite basis")
		return
	}
	deadline := run.started.Add(sideQuestionWait)
	answers := s.harnessRewriteSideAnswer(feature.ctx, run, subject, deadline)
	var errPrompt error
	if applied == nil {
		if err := s.setHarnessRewriteBasis(feature.ctx, id, feature.starter, basis); err != nil {
			fail("the original question is no longer available to rewrite")
			return
		}
		text, err := reviewer.HarnessInput(reviewer.PurposeRewrite, s.harnessReviewerRules(), record, reviewer.Answer{}, run.instructions, nil)
		if err != nil {
			fail("Dispatch could not build the rewrite prompt")
			return
		}
		drafts := s.newAskRewriteDrafts(run)
		errPrompt = s.promptHarnessFeature(feature, "rewrite:"+run.run, text, harnessRewriteTool, func(raw json.RawMessage) {
			var input mcpRewriteInput
			if json.Unmarshal(raw, &input) == nil && input.Body != "" {
				drafts.put(feature.ctx, reviewer.Text{Kind: subject.Text.Kind, Body: input.Body, Options: input.Options, Multiple: input.Multiple})
			}
		})
		if err := drafts.writer.Flush(feature.ctx); err != nil {
			s.log().Warn("dispatch: flush harness rewrite draft", "ask", run.askID, "error", err)
		}
		if err := s.deps.Store.Pool.QueryRow(feature.ctx, `select applied_edited_at from harness_runs where id=$1`, id).Scan(&applied); err != nil {
			return
		}
		if applied == nil {
			if !errors.Is(errPrompt, legionsession.ErrDisconnected) && feature.ctx.Err() == nil {
				fail("the harness finished without a rewrite")
			}
			return
		}
	}
	if basis.EndAfterApply {
		s.endFeatureHarnessSoon(lifetime, id, feature.starter)
		return
	}
	var side sideAnswer
	if basis.SideAnswer != "" {
		side = sideAnswer{answer: reviewer.Answer{Question: basis.SideQuestion, Text: basis.SideAnswer}, message: basis.SideMessage}
	} else {
		select {
		case side = <-answers:
		case <-feature.ctx.Done():
			return
		}
		if side.answer.Text == "" {
			s.endFeatureHarnessSoon(lifetime, id, feature.starter)
			return
		}
		basis.AppliedAt, basis.SideAnswer, basis.SideMessage, basis.SideQuestion = applied.UTC().Format(time.RFC3339Nano), side.answer.Text, side.message, side.answer.Question
		if err := s.setHarnessRewriteBasis(feature.ctx, id, feature.starter, basis); err != nil {
			s.endFeatureHarnessSoon(lifetime, id, feature.starter)
			return
		}
	}
	text, err := reviewer.HarnessInput(reviewer.PurposeRewrite, s.harnessReviewerRules(), record, side.answer, run.instructions, nil)
	if err != nil {
		return
	}
	if err := s.promptHarnessFeature(feature, "rewrite-refine:"+run.run, text, harnessRewriteTool, nil); err != nil {
		s.log().Info("dispatch: the harness refinement did not finish", "ask", run.askID, "error", err)
		if errors.Is(err, legionsession.ErrDisconnected) || feature.ctx.Err() != nil {
			return
		}
	}
	s.endFeatureHarnessSoon(lifetime, id, feature.starter)
}

func (s *server) harnessRewriteSideAnswer(ctx context.Context, run askRewriteRun, subject reviewer.Subject, deadline time.Time) <-chan sideAnswer {
	target, harness := s.harnessWriter(ctx, subject.Writer)
	if !harness {
		return s.askRewriteSideQuestion(s.postContext(), ctx, run, subject, deadline)
	}
	answers := make(chan sideAnswer, 1)
	s.detached.Go(func() {
		defer close(answers)
		remaining := deadline.Sub(s.clock().Now())
		if target == uuid.Nil || remaining <= 0 {
			return
		}
		question, err := reviewer.RewriteQuestion(s.askAddress(ctx, run.askID), subject.Text)
		if err != nil {
			return
		}
		answer, _, err := s.askFork(ctx, target, legionsession.BTWQuestion{
			Question: question, DeliveryID: "side:" + run.run, ActingFor: "person:" + run.person.ID, Deadline: remaining,
		}, "text")
		if err == nil && s.clock().Now().Before(deadline) {
			answers <- sideAnswer{answer: reviewer.Answer{Question: question, Text: answer}}
		}
	})
	return answers
}

func (s *server) harnessDefinitionSideAnswer(ctx context.Context, run definitionRun) reviewer.Answer {
	var writer, question string
	var created time.Time
	if err := s.deps.Store.Pool.QueryRow(ctx, `select coalesce(writer,''),coalesce(agent_question,''),created_at from definitions where id=$1`, run.id).Scan(&writer, &question, &created); err != nil || writer == "" || question == "" {
		return reviewer.Answer{}
	}
	target, harness := s.harnessWriter(ctx, writer)
	if !harness {
		if err := s.resumeSideQuestion(ctx, run.id); err != nil {
			s.log().Warn("dispatch: send a definition's side question", "definition", run.id, "error", err)
		}
		return reviewer.Answer{}
	}
	deadline := created.Add(sideQuestionWait)
	remaining := deadline.Sub(s.clock().Now())
	if target == uuid.Nil || remaining <= 0 {
		return reviewer.Answer{}
	}
	answer, _, err := s.askFork(ctx, target, legionsession.BTWQuestion{
		Question: question, DeliveryID: "definition:" + run.id, ActingFor: "person:" + run.person, Deadline: remaining,
	}, "text")
	if err != nil || answer == "" || !s.clock().Now().Before(deadline) {
		return reviewer.Answer{}
	}
	if _, err := s.deps.Store.Pool.Exec(ctx, `update definitions set agent_answer = $2, agent_answered_at=clock_timestamp()
		where id=$1 and writer=$3 and agent_answer is null`, run.id, answer, writer); err != nil {
		s.log().Warn("dispatch: record harness writer's answer", "definition", run.id, "error", err)
		return reviewer.Answer{}
	}
	return reviewer.Answer{Question: question, Text: answer}
}
