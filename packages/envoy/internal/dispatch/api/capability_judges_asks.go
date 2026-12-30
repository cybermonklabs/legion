package api

import (
	"context"
	apiMoveContext "context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var (
	_ = core.DeclareCapabilityJudge("PATCH /api/v2/asks/{id}", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeAskEdit(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("PUT /api/v2/asks/{id}/state", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeAskState(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("PUT /api/v2/asks/{id}/followers/{session_id}", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeAskFollower(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("DELETE /api/v2/asks/{id}/followers/{session_id}", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeAskFollower(arg0, arg1, arg2, arg3)
	})
)

func (s *server) judgeAskEdit(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(editAskV2Input)
	if err := askEditShapeRefusal(input); err != nil {
		return nil, err
	}
	id := step.Path.PathValue("id")
	if input.AskedOf != nil {
		return nil, s.judgeAskHandOn(ctx, q, caller, step, id, *input.AskedOf)
	}
	return s.judgeAskReword(ctx, q, caller, step, id, input.editAskInput)
}

func (s *server) judgeAskHandOn(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep, id, named string) error {
	if _, err := stepActingPerson(ctx, q, caller, step); err != nil {
		return err
	}
	if err := personPodRefusal(caller.Credential, "handing the ask to another person"); err != nil {
		return err
	}
	if err := askedOfRefusal(named); err != nil {
		return err
	}
	unlocked, err := s.loadAsk(ctx, q, id)
	if err != nil {
		return err
	}
	if _, err := core.AllowedProjectLogin(ctx, q, named, func() (string, error) {
		project, _, err := askProject(ctx, q, id)
		return project, err
	}); err != nil {
		return err
	}
	if err := core.OpenOwnerRefusal(ctx, q, core.OwnerOf(unlocked.IssueKey, unlocked.ArtifactID), core.RefusedWhenClosed); err != nil {
		return err
	}
	ask, _, _, err := s.readAskForTransition(ctx, q, id)
	if err != nil {
		return err
	}
	return handOnRefusal(ask)
}

func (s *server) judgeAskReword(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep, id string, input editAskInput) (*core.RuleAtCall, error) {
	if err := rewordInputRefusal(input); err != nil {
		return nil, err
	}
	input = input.lineFed()
	writer, err := core.IssueWriterOf(ctx, q, caller, input.Actor)
	if err != nil {
		return nil, err
	}
	if input.Question != nil {
		if err := core.ValidateAskQuestion(*input.Question); err != nil {
			return nil, err
		}
	}
	if input.Options != nil {
		if err := core.ValidateAskOptions(*input.Options); err != nil {
			return nil, err
		}
	}
	var urgency string
	if input.Urgency != nil {
		if urgency, err = core.NormalizeAskUrgency(*input.Urgency); err != nil {
			return nil, err
		}
	}
	var asThePerson *model.Actor
	if caller.Credential.IsPerson() {
		person, err := stepActingPerson(ctx, q, caller, step)
		if err != nil {
			return nil, err
		}
		if person, err = core.ActSessionOf(ctx, q, person, input.Actor); err != nil {
			return nil, err
		}
		asThePerson = &person
	}
	unlocked, err := s.loadAsk(ctx, q, id)
	if err != nil {
		return nil, err
	}
	ask, err := s.judgeAskUnderOwner(ctx, q, unlocked)
	if err != nil {
		return nil, err
	}
	if _, err := rewordRefusal(ask, writer.Actor, caller.Credential.Holds(model.ScopePerson), asThePerson); err != nil {
		return nil, err
	}
	edited := input.wording(urgency).applyTo(ask)
	if err := core.ValidateAskWording(edited.Question, edited.Options); err != nil {
		return nil, err
	}
	if ask.BlockID != nil {
		return core.RuleAtCallOf(apicode.AskBlockText,
			"a block ask's wording is written into its `:::ask` block by the document service, which only the call itself writes"), nil
	}
	return nil, nil
}

func (s *server) judgeAskState(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	ask, err := s.loadAsk(ctx, q, step.Path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	switch body := step.Decoded.Body.(type) {
	case answerAskStateInput:
		return s.judgeAskAnswer(ctx, q, caller, step, ask, body)
	case resolveAskStateInput:
		return s.judgeAskResolve(ctx, q, caller, step, ask, body)
	case declineAskStateInput:
		return s.judgeAskDecline(ctx, q, caller, step, ask, body)
	}
	return nil, fmt.Errorf("the check of PUT /api/v2/asks/{id}/state decoded a body of state %s, which no state of an ask is", step.Decoded.Members["state"])
}

func (s *server) judgeAskUnderOwner(ctx context.Context, q core.Queryer, ask model.Ask) (model.Ask, error) {
	if err := core.OpenOwnerRefusal(ctx, q, core.OwnerOf(ask.IssueKey, ask.ArtifactID), core.RefusedWhenClosed); err != nil {
		return model.Ask{}, err
	}
	locked, document, _, err := s.readAskForTransition(ctx, q, ask.ID)
	if err != nil {
		return model.Ask{}, err
	}
	if err := document.DeletedError(); err != nil {
		return model.Ask{}, err
	}
	return locked, nil
}

func (s *server) judgeAskTransition(ctx context.Context, q core.Queryer, ask model.Ask, eventType string, replacesAnswer *time.Time) (model.Ask, error) {
	locked, err := s.judgeAskUnderOwner(ctx, q, ask)
	if err != nil {
		return model.Ask{}, err
	}
	if err := core.AskStateRefusal(locked.State, eventType, replacesAnswer); err != nil {
		return model.Ask{}, err
	}
	return locked, nil
}

func (s *server) judgeAskResolve(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep, ask model.Ask, body resolveAskStateInput) (*core.RuleAtCall, error) {
	writer, err := core.IssueWriterOf(ctx, q, caller, body.Actor)
	if err != nil {
		return nil, err
	}
	if askCloserActsAsPerson(writer.Actor, caller.Credential.IsPerson()) && !ask.Author.SameAs(writer.Actor) {
		person, err := stepActingPerson(ctx, q, caller, step)
		if err != nil {
			return nil, err
		}
		if person, err = core.ActSessionOf(ctx, q, person, body.Actor); err != nil {
			return nil, err
		}
		writer.Actor = person
	}
	reasonSent := step.MemberSent("reason")
	if reasonSent && resolveChangesNothing(ask, body, writer.Actor) {
		return nil, nil
	}
	if !reasonSent && ask.Resolution != nil {
		stored := body
		stored.Reason = ask.Resolution.Reason
		if resolveChangesNothing(ask, stored, writer.Actor) {
			return s.judgeAskSetterAtCall(ctx, q, ask)
		}
	}
	if reasonSent {
		if err := resolutionInputRefusal(resolutionInput(body.State, body.Reason)); err != nil {
			return nil, err
		}
	}
	locked, err := s.judgeAskTransition(ctx, q, ask, "ask.resolved", nil)
	if err != nil {
		return nil, err
	}
	if err := approvalCloseRefusal(locked, writer.Actor, caller.PersonPod()); err != nil {
		return nil, err
	}
	return blockStateAtCall(locked), nil
}

func blockStateAtCall(ask model.Ask) *core.RuleAtCall {
	if ask.BlockID == nil {
		return nil
	}
	return core.RuleAtCallOf(apicode.CapExceededTooLarge,
		"a block ask's state is written into its `:::ask` block in the live document, which only the call itself writes")
}

func (s *server) judgeAskSetterAtCall(ctx context.Context, q core.Queryer, ask model.Ask) (*core.RuleAtCall, error) {
	const detail = "the setter's repeat is a no-op only where it sends the reason the ask holds, which the check leaves out"
	locked, err := s.judgeAskUnderOwner(ctx, q, ask)
	if err != nil {
		return askOwnerAtCall(err, detail)
	}
	if err := core.AskStateRefusal(locked.State, "ask.resolved", nil); err != nil {
		if locked.State != "resolved" {
			return nil, err
		}
		return core.RuleAtCallOf(apicode.AskResolved, detail), nil
	}
	return nil, nil
}

func askOwnerAtCall(err error, detail string) (*core.RuleAtCall, error) {
	var deleted *core.ArtifactDeletedRefusal
	switch {
	case errors.Is(err, core.ErrIssueClosed):
		return core.RuleAtCallOf(apicode.IssueClosed, detail), nil
	case errors.As(err, &deleted):
		return core.RuleAtCallOf(apicode.ArtifactDeleted, detail), nil
	}
	return nil, err
}

func (s *server) judgeAskDecline(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep, ask model.Ask, body declineAskStateInput) (*core.RuleAtCall, error) {
	person, err := stepActingPerson(ctx, q, caller, step)
	if err != nil {
		return nil, err
	}
	if err := personPodRefusal(caller.Credential, "a decline"); err != nil {
		return nil, err
	}
	if declineChangesNothing(ask, body, person) {
		_, err := core.UnchangedActSessionOf(ctx, q, person, body.Actor)
		return nil, err
	}
	if _, err := core.ActSessionOf(ctx, q, person, body.Actor); err != nil {
		return nil, err
	}
	if err := askEventBodyRefusal("note", declineNote(body.Reason)); err != nil {
		return nil, err
	}
	locked, err := s.judgeAskTransition(ctx, q, ask, "ask.resolved", nil)
	if err != nil {
		return nil, err
	}
	if err := declineKindRefusal(locked); err != nil {
		return nil, err
	}
	return blockStateAtCall(locked), nil
}

func (s *server) judgeAskAnswer(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep, ask model.Ask, body answerAskStateInput) (*core.RuleAtCall, error) {
	person, err := stepActingPerson(ctx, q, caller, step)
	if err != nil {
		return nil, err
	}
	if err := personPodRefusal(caller.Credential, "an answer"); err != nil {
		return nil, err
	}
	approveOnly := caller.Credential != nil && caller.Credential.ApproveOnly
	if ask.State == "answered" && ask.Answer != nil {
		if err := approveOnlyAnswerRefusal(approveOnly, ask.Kind); err != nil {
			return nil, err
		}
		if err := approvalAnswerRefusal(ask, person); err != nil {
			return nil, err
		}
		if answerChangesNothing(ask, body, person) {
			_, err := core.UnchangedActSessionOf(ctx, q, person, body.Actor)
			return nil, err
		}
	}
	if person, err = core.ActSessionOf(ctx, q, person, body.Actor); err != nil {
		return nil, err
	}
	text, err := answerTextOf(body.Text)
	if err != nil {
		return nil, err
	}
	editedAt, replacesAnswer, err := answerPreconditions(body.answerAskInput)
	if err != nil {
		return nil, err
	}
	locked, err := s.judgeAskTransition(ctx, q, ask, "ask.answered", replacesAnswer)
	if err != nil {
		return nil, err
	}
	if err := approveOnlyAnswerRefusal(approveOnly, locked.Kind); err != nil {
		return nil, err
	}
	if err := approvalAnswerRefusal(locked, person); err != nil {
		return nil, err
	}
	if err := core.AnswerRefusal(locked, person, body.Selected, text, &core.AnswerRevision{EditedAt: editedAt}, replacesAnswer); err != nil {
		return nil, err
	}
	named := answerPartiesOf(text, approveOnly, s.Deps.Origins)
	if _, err := core.VisiblePersonMentions(ctx, q, inbox.MentionWrite{IssueKey: locked.IssueKey, ArtifactID: locked.ArtifactID}, named.People, nil); err != nil {
		return nil, err
	}
	if locked.Kind == "approval" {
		state, _, err := core.ReviewFromAnswer(body.Selected, text)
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

func (s *server) judgeAskFollower(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	askID := step.Path.PathValue("id")
	sessionID, refusal := core.FollowerSessionOf(step.Path.PathValue("session_id"), step.Route.Method != http.MethodDelete)
	if refusal != nil {
		return nil, refusal
	}
	if !caller.Human {
		input, _ := step.Decoded.Body.(core.ActorInput)
		named := input.Actor
		asTheSession, sessionErr := core.SessionActorOf(ctx, q, caller.Actor, named)
		if core.AskFollowerActsAsPerson(asTheSession, sessionErr, caller.Credential.Holds(model.ScopePerson), sessionID) {
			acting, err := stepActingPerson(ctx, q, caller, step)
			if err != nil {
				return nil, err
			}
			if err := core.PathSessionPersonRefusal(ctx, q, acting, sessionID); err != nil {
				return nil, err
			}
			if _, err := core.ActSessionOf(ctx, q, acting, named); err != nil {
				return nil, err
			}
		} else if sessionErr != nil {
			return nil, sessionErr
		}
	}
	if _, _, err := s.loadAskOwnerAndScope(ctx, q, askID); err != nil {
		return nil, missingTargetUnreadable(err)
	}
	if step.Route.Method != http.MethodDelete {
		return nil, nil
	}
	followers, err := asks.Followers(ctx, q, askID)
	if err != nil {
		return nil, err
	}
	return nil, unfollowRefusal(slices.ContainsFunc(followers, func(follower model.AskFollower) bool { return follower.SessionID == sessionID }))
}
