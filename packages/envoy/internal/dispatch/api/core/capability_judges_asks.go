package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/inbox"

	apiMoveContext "context"
	"errors"
	"fmt"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"time"
)

var (
	_ = DeclareCapabilityJudge("POST /api/v2/issues/{key}/asks", (*Server).judgeAskCreate)
	_ = DeclareCapabilityJudge("POST /api/v2/artifacts/{id}/asks", (*Server).judgeAskCreate)
)

func (s *Server) judgeAskCreate(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep) (*RuleAtCall, error) {
	input := step.Decoded.Body.(CreateAskInput)
	own := IssueOwner(step.Path.PathValue("key"))
	if step.Path.PathValue("key") == "" {
		_, document, err := s.DocumentOwnerOf(ctx, q, step.Path.PathValue("id"), ApiV2, RefusesDeleted)
		if err != nil {
			return nil, err
		}
		own = document
	}
	if _, err := IssueWriterOf(ctx, q, caller, input.Actor); err != nil {
		return nil, err
	}
	if _, err := normalizeAskKind(input.Kind); err != nil {
		return nil, err
	}
	if sent := step.MemberSent("question"); sent {
		if err := ValidateAskInputLength(input.Question, "question"); err != nil {
			return nil, err
		}
	}
	question, options := pmdoc.LineFeeds(input.Question), AskLineFed(input.Options)
	sent := step.MemberSent("question")
	if sent {
		if err := ValidateAskQuestion(question); err != nil {
			return nil, err
		}
	}
	if err := ValidateAskOptions(options); err != nil {
		return nil, err
	}
	if sent {
		if err := ValidateAskWording(question, options); err != nil {
			return nil, err
		}
	}
	if _, err := NormalizeAskUrgency(input.Urgency); err != nil {
		return nil, err
	}
	if input.AskedOf != nil {
		if _, err := AllowedProjectLogin(ctx, q, *input.AskedOf, askOwnerProject(ctx, q, step.Path, own)); err != nil {
			return nil, err
		}
	}
	if err := OpenOwnerRefusal(ctx, q, own, RefusedWhenClosed); err != nil {
		return nil, err
	}
	if input.Anchor != nil {
		return s.anchorAtCall(ctx, q, own, input.Anchor, false)
	}
	_, err := VisiblePersonMentions(ctx, q, inbox.MentionWrite{IssueKey: own.IssueKey, ArtifactID: own.ArtifactID},
		bodyPersonMentions(question, s.Deps.Origins), nil)
	return nil, err
}

var (
	_ = DeclareCapabilityJudge("PATCH /api/v2/asks/{id}", func(apiMoveServer *Server, arg0 apiMoveContext.Context, arg1 Queryer, arg2 RuleCaller, arg3 RuleStep) (*RuleAtCall, error) {
		return (&(*apiMoveServer)).judgeAskEdit(arg0, arg1, arg2, arg3)
	})
	_ = DeclareCapabilityJudge("PUT /api/v2/asks/{id}/state", func(apiMoveServer *Server, arg0 apiMoveContext.Context, arg1 Queryer, arg2 RuleCaller, arg3 RuleStep) (*RuleAtCall, error) {
		return (&(*apiMoveServer)).judgeAskState(arg0, arg1, arg2, arg3)
	})
)

func (s *Server) judgeAskEdit(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep) (*RuleAtCall, error) {
	input := step.Decoded.Body.(EditAskV2Input)
	if err := AskEditShapeRefusal(input); err != nil {
		return nil, err
	}
	id := step.Path.PathValue("id")
	if input.AskedOf != nil {
		return nil, s.judgeAskHandOn(ctx, q, caller, step, id, *input.AskedOf)
	}
	return s.judgeAskReword(ctx, q, caller, step, id, input.EditAskInput)
}

func (s *Server) judgeAskHandOn(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep, id, named string) error {
	if _, err := StepActingPerson(ctx, q, caller, step); err != nil {
		return err
	}
	if err := PersonPodRefusal(caller.Credential, "handing the ask to another person"); err != nil {
		return err
	}
	if err := AskedOfRefusal(named); err != nil {
		return err
	}
	unlocked, err := s.LoadAsk(ctx, q, id)
	if err != nil {
		return err
	}
	if _, err := AllowedProjectLogin(ctx, q, named, func() (string, error) {
		project, _, err := AskProject(ctx, q, id)
		return project, err
	}); err != nil {
		return err
	}
	if err := OpenOwnerRefusal(ctx, q, OwnerOf(unlocked.IssueKey, unlocked.ArtifactID), RefusedWhenClosed); err != nil {
		return err
	}
	ask, _, _, err := s.ReadAskForTransition(ctx, q, id)
	if err != nil {
		return err
	}
	return HandOnRefusal(ask)
}

func (s *Server) judgeAskReword(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep, id string, input EditAskInput) (*RuleAtCall, error) {
	if err := RewordInputRefusal(input); err != nil {
		return nil, err
	}
	input = input.LineFed()
	writer, err := IssueWriterOf(ctx, q, caller, input.Actor)
	if err != nil {
		return nil, err
	}
	if input.Question != nil {
		if err := ValidateAskQuestion(*input.Question); err != nil {
			return nil, err
		}
	}
	if input.Options != nil {
		if err := ValidateAskOptions(*input.Options); err != nil {
			return nil, err
		}
	}
	var urgency string
	if input.Urgency != nil {
		if urgency, err = NormalizeAskUrgency(*input.Urgency); err != nil {
			return nil, err
		}
	}
	var asThePerson *model.Actor
	if caller.Credential.IsPerson() {
		person, err := StepActingPerson(ctx, q, caller, step)
		if err != nil {
			return nil, err
		}
		if person, err = ActSessionOf(ctx, q, person, input.Actor); err != nil {
			return nil, err
		}
		asThePerson = &person
	}
	unlocked, err := s.LoadAsk(ctx, q, id)
	if err != nil {
		return nil, err
	}
	ask, err := s.judgeAskUnderOwner(ctx, q, unlocked)
	if err != nil {
		return nil, err
	}
	if _, err := RewordRefusal(ask, writer.Actor, caller.Credential.Holds(model.ScopePerson), asThePerson); err != nil {
		return nil, err
	}
	edited := input.Wording(urgency).ApplyTo(ask)
	if err := ValidateAskWording(edited.Question, edited.Options); err != nil {
		return nil, err
	}
	if ask.BlockID != nil {
		return RuleAtCallOf(apicode.AskBlockText,
			"a block ask's wording is written into its `:::ask` block by the document service, which only the call itself writes"), nil
	}
	return nil, nil
}

func (s *Server) judgeAskState(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep) (*RuleAtCall, error) {
	ask, err := s.LoadAsk(ctx, q, step.Path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	switch body := step.Decoded.Body.(type) {
	case AnswerAskStateInput:
		return s.judgeAskAnswer(ctx, q, caller, step, ask, body)
	case ResolveAskStateInput:
		return s.judgeAskResolve(ctx, q, caller, step, ask, body)
	case DeclineAskStateInput:
		return s.judgeAskDecline(ctx, q, caller, step, ask, body)
	}
	return nil, fmt.Errorf("the check of PUT /api/v2/asks/{id}/state decoded a body of state %s, which no state of an ask is", step.Decoded.Members["state"])
}

func (s *Server) judgeAskUnderOwner(ctx context.Context, q Queryer, ask model.Ask) (model.Ask, error) {
	if err := OpenOwnerRefusal(ctx, q, OwnerOf(ask.IssueKey, ask.ArtifactID), RefusedWhenClosed); err != nil {
		return model.Ask{}, err
	}
	locked, document, _, err := s.ReadAskForTransition(ctx, q, ask.ID)
	if err != nil {
		return model.Ask{}, err
	}
	if err := document.DeletedError(); err != nil {
		return model.Ask{}, err
	}
	return locked, nil
}

func (s *Server) judgeAskTransition(ctx context.Context, q Queryer, ask model.Ask, eventType string, replacesAnswer *time.Time) (model.Ask, error) {
	locked, err := s.judgeAskUnderOwner(ctx, q, ask)
	if err != nil {
		return model.Ask{}, err
	}
	if err := AskStateRefusal(locked.State, eventType, replacesAnswer); err != nil {
		return model.Ask{}, err
	}
	return locked, nil
}

func (s *Server) judgeAskResolve(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep, ask model.Ask, body ResolveAskStateInput) (*RuleAtCall, error) {
	writer, err := IssueWriterOf(ctx, q, caller, body.Actor)
	if err != nil {
		return nil, err
	}
	if AskCloserActsAsPerson(writer.Actor, caller.Credential.IsPerson()) && !ask.Author.SameAs(writer.Actor) {
		person, err := StepActingPerson(ctx, q, caller, step)
		if err != nil {
			return nil, err
		}
		if person, err = ActSessionOf(ctx, q, person, body.Actor); err != nil {
			return nil, err
		}
		writer.Actor = person
	}
	reasonSent := step.MemberSent("reason")
	if reasonSent && ResolveChangesNothing(ask, body, writer.Actor) {
		return nil, nil
	}
	if !reasonSent && ask.Resolution != nil {
		stored := body
		stored.Reason = ask.Resolution.Reason
		if ResolveChangesNothing(ask, stored, writer.Actor) {
			return s.judgeAskSetterAtCall(ctx, q, ask)
		}
	}
	if reasonSent {
		if err := ResolutionInputRefusal(ResolutionInput(body.State, body.Reason)); err != nil {
			return nil, err
		}
	}
	locked, err := s.judgeAskTransition(ctx, q, ask, "ask.resolved", nil)
	if err != nil {
		return nil, err
	}
	if err := ApprovalCloseRefusal(locked, writer.Actor, caller.PersonPod()); err != nil {
		return nil, err
	}
	return blockStateAtCall(locked), nil
}

func blockStateAtCall(ask model.Ask) *RuleAtCall {
	if ask.BlockID == nil {
		return nil
	}
	return RuleAtCallOf(apicode.CapExceededTooLarge,
		"a block ask's state is written into its `:::ask` block in the live document, which only the call itself writes")
}

func (s *Server) judgeAskSetterAtCall(ctx context.Context, q Queryer, ask model.Ask) (*RuleAtCall, error) {
	const detail = "the setter's repeat is a no-op only where it sends the reason the ask holds, which the check leaves out"
	locked, err := s.judgeAskUnderOwner(ctx, q, ask)
	if err != nil {
		return askOwnerAtCall(err, detail)
	}
	if err := AskStateRefusal(locked.State, "ask.resolved", nil); err != nil {
		if locked.State != "resolved" {
			return nil, err
		}
		return RuleAtCallOf(apicode.AskResolved, detail), nil
	}
	return nil, nil
}

func askOwnerAtCall(err error, detail string) (*RuleAtCall, error) {
	var deleted *ArtifactDeletedRefusal
	switch {
	case errors.Is(err, ErrIssueClosed):
		return RuleAtCallOf(apicode.IssueClosed, detail), nil
	case errors.As(err, &deleted):
		return RuleAtCallOf(apicode.ArtifactDeleted, detail), nil
	}
	return nil, err
}

func (s *Server) judgeAskDecline(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep, ask model.Ask, body DeclineAskStateInput) (*RuleAtCall, error) {
	person, err := StepActingPerson(ctx, q, caller, step)
	if err != nil {
		return nil, err
	}
	if err := PersonPodRefusal(caller.Credential, "a decline"); err != nil {
		return nil, err
	}
	if DeclineChangesNothing(ask, body, person) {
		return nil, nil
	}
	if _, err := ActSessionOf(ctx, q, person, body.Actor); err != nil {
		return nil, err
	}
	if err := AskEventBodyRefusal("note", DeclineNote(body.Reason)); err != nil {
		return nil, err
	}
	locked, err := s.judgeAskTransition(ctx, q, ask, "ask.resolved", nil)
	if err != nil {
		return nil, err
	}
	if err := DeclineKindRefusal(locked); err != nil {
		return nil, err
	}
	return blockStateAtCall(locked), nil
}

func (s *Server) judgeAskAnswer(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep, ask model.Ask, body AnswerAskStateInput) (*RuleAtCall, error) {
	person, err := StepActingPerson(ctx, q, caller, step)
	if err != nil {
		return nil, err
	}
	if err := PersonPodRefusal(caller.Credential, "an answer"); err != nil {
		return nil, err
	}
	approveOnly := caller.Credential != nil && caller.Credential.ApproveOnly
	if ask.State == "answered" && ask.Answer != nil {
		if err := ApproveOnlyAnswerRefusal(approveOnly, ask.Kind); err != nil {
			return nil, err
		}
		if err := ApprovalAnswerRefusal(ask, person); err != nil {
			return nil, err
		}
		if AnswerChangesNothing(ask, body, person) {
			return nil, nil
		}
	}
	if person, err = ActSessionOf(ctx, q, person, body.Actor); err != nil {
		return nil, err
	}
	text, err := AnswerTextOf(body.Text)
	if err != nil {
		return nil, err
	}
	editedAt, replacesAnswer, err := AnswerPreconditions(body.AnswerAskInput)
	if err != nil {
		return nil, err
	}
	locked, err := s.judgeAskTransition(ctx, q, ask, "ask.answered", replacesAnswer)
	if err != nil {
		return nil, err
	}
	if err := ApproveOnlyAnswerRefusal(approveOnly, locked.Kind); err != nil {
		return nil, err
	}
	if err := ApprovalAnswerRefusal(locked, person); err != nil {
		return nil, err
	}
	if err := AnswerRefusal(locked, person, body.Selected, text, &AnswerRevision{EditedAt: editedAt}, replacesAnswer); err != nil {
		return nil, err
	}
	named := AnswerPartiesOf(text, approveOnly, s.Deps.Origins)
	if _, err := VisiblePersonMentions(ctx, q, inbox.MentionWrite{IssueKey: locked.IssueKey, ArtifactID: locked.ArtifactID}, named.People, nil); err != nil {
		return nil, err
	}
	if locked.Kind == "approval" {
		state, _, err := ReviewFromAnswer(body.Selected, text)
		if err != nil {
			return nil, err
		}
		artifact, err := s.LoadArtifact(ctx, q, locked.Approval.ArtifactID)
		if err != nil {
			return nil, err
		}
		lead := locked.Approval.Document(artifact.ID)
		if lead == nil {
			return nil, fmt.Errorf("the approval request %s names no entry for the document %s it was opened on", locked.ID, artifact.ID)
		}
		if _, err := s.Deps.SpecForm.OnSnapshot().ApprovalDocuments(ctx, q, locked.Approval, *lead, state); err != nil {
			return nil, err
		}
		if cited, err := judgeTaskSpecCitations(ctx, q, artifact); err != nil || cited != nil {
			return cited, err
		}
	}
	return blockStateAtCall(locked), nil
}
