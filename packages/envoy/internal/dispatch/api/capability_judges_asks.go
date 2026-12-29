package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var (
	_ = declareCapabilityJudge("POST /api/v2/issues/{key}/asks", (*server).judgeAskCreate)
	_ = declareCapabilityJudge("POST /api/v2/artifacts/{id}/asks", (*server).judgeAskCreate)
	_ = declareCapabilityJudge("PATCH /api/v2/asks/{id}", (*server).judgeAskEdit)
	_ = declareCapabilityJudge("PUT /api/v2/asks/{id}/state", (*server).judgeAskState)
	_ = declareCapabilityJudge("PUT /api/v2/asks/{id}/followers/{session_id}", (*server).judgeAskFollower)
	_ = declareCapabilityJudge("DELETE /api/v2/asks/{id}/followers/{session_id}", (*server).judgeAskFollower)
)

func (s *server) judgeAskCreate(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(createAskInput)
	own := issueOwner(step.path.PathValue("key"))
	if step.path.PathValue("key") == "" {
		_, document, err := s.documentOwnerOf(ctx, q, step.path.PathValue("id"), apiV2, refusesDeleted)
		if err != nil {
			return nil, err
		}
		own = document
	}
	if _, err := issueWriterOf(ctx, q, caller, input.Actor); err != nil {
		return nil, err
	}
	if _, err := normalizeAskKind(input.Kind); err != nil {
		return nil, err
	}
	if sent := step.memberSent("question"); sent {
		if err := validateAskInputLength(input.Question, "question"); err != nil {
			return nil, err
		}
	}
	question, options := pmdoc.LineFeeds(input.Question), askLineFed(input.Options)
	sent := step.memberSent("question")
	if sent {
		if err := validateAskQuestion(question); err != nil {
			return nil, err
		}
	}
	if err := validateAskOptions(options); err != nil {
		return nil, err
	}
	if sent {
		if err := validateAskWording(question, options); err != nil {
			return nil, err
		}
	}
	if _, err := normalizeAskUrgency(input.Urgency); err != nil {
		return nil, err
	}
	if input.AskedOf != nil {
		if _, err := allowedProjectLogin(ctx, q, *input.AskedOf, askOwnerProject(ctx, q, step.path, own)); err != nil {
			return nil, err
		}
	}
	if err := openOwnerRefusal(ctx, q, own, refusedWhenClosed); err != nil {
		return nil, err
	}
	if input.Anchor != nil {
		return s.anchorAtCall(ctx, q, own, input.Anchor, false)
	}
	_, err := visiblePersonMentions(ctx, q, inbox.MentionWrite{IssueKey: own.IssueKey, ArtifactID: own.ArtifactID},
		bodyPersonMentions(question, s.deps.Origins), nil)
	return nil, err
}

func (s *server) judgeAskEdit(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(editAskV2Input)
	if err := askEditShapeRefusal(input); err != nil {
		return nil, err
	}
	id := step.path.PathValue("id")
	if input.AskedOf != nil {
		return nil, s.judgeAskHandOn(ctx, q, caller, step, id, *input.AskedOf)
	}
	return s.judgeAskReword(ctx, q, caller, step, id, input.editAskInput)
}

func (s *server) judgeAskHandOn(ctx context.Context, q queryer, caller ruleCaller, step ruleStep, id, named string) error {
	if _, err := stepActingPerson(ctx, q, caller, step); err != nil {
		return err
	}
	if err := personPodRefusal(caller.credential, "handing the ask to another person"); err != nil {
		return err
	}
	if err := askedOfRefusal(named); err != nil {
		return err
	}
	unlocked, err := s.loadAsk(ctx, q, id)
	if err != nil {
		return err
	}
	if _, err := allowedProjectLogin(ctx, q, named, func() (string, error) {
		project, _, err := askProject(ctx, q, id)
		return project, err
	}); err != nil {
		return err
	}
	if err := openOwnerRefusal(ctx, q, ownerOf(unlocked.IssueKey, unlocked.ArtifactID), refusedWhenClosed); err != nil {
		return err
	}
	ask, _, _, err := s.readAskForTransition(ctx, q, id)
	if err != nil {
		return err
	}
	return handOnRefusal(ask)
}

func (s *server) judgeAskReword(ctx context.Context, q queryer, caller ruleCaller, step ruleStep, id string, input editAskInput) (*ruleAtCall, error) {
	if err := rewordInputRefusal(input); err != nil {
		return nil, err
	}
	input = input.lineFed()
	writer, err := issueWriterOf(ctx, q, caller, input.Actor)
	if err != nil {
		return nil, err
	}
	if input.Question != nil {
		if err := validateAskQuestion(*input.Question); err != nil {
			return nil, err
		}
	}
	if input.Options != nil {
		if err := validateAskOptions(*input.Options); err != nil {
			return nil, err
		}
	}
	var urgency string
	if input.Urgency != nil {
		if urgency, err = normalizeAskUrgency(*input.Urgency); err != nil {
			return nil, err
		}
	}
	var asThePerson *model.Actor
	if caller.credential.IsPerson() {
		person, err := stepActingPerson(ctx, q, caller, step)
		if err != nil {
			return nil, err
		}
		if person, err = actSessionOf(ctx, q, person, input.Actor); err != nil {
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
	if _, err := rewordRefusal(ask, writer.actor, caller.credential.Holds(model.ScopePerson), asThePerson); err != nil {
		return nil, err
	}
	edited := input.wording(urgency).applyTo(ask)
	if err := validateAskWording(edited.Question, edited.Options); err != nil {
		return nil, err
	}
	if ask.BlockID != nil {
		return ruleAtCallOf(apicode.AskBlockText,
			"a block ask's wording is written into its `:::ask` block by the document service, which only the call itself writes"), nil
	}
	return nil, nil
}

func (s *server) judgeAskState(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	ask, err := s.loadAsk(ctx, q, step.path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	switch body := step.decoded.body.(type) {
	case answerAskStateInput:
		return s.judgeAskAnswer(ctx, q, caller, step, ask, body)
	case resolveAskStateInput:
		return s.judgeAskResolve(ctx, q, caller, step, ask, body)
	case declineAskStateInput:
		return s.judgeAskDecline(ctx, q, caller, step, ask, body)
	}
	return nil, fmt.Errorf("the check of PUT /api/v2/asks/{id}/state decoded a body of state %s, which no state of an ask is", step.decoded.members["state"])
}

func (s *server) judgeAskUnderOwner(ctx context.Context, q queryer, ask model.Ask) (model.Ask, error) {
	if err := openOwnerRefusal(ctx, q, ownerOf(ask.IssueKey, ask.ArtifactID), refusedWhenClosed); err != nil {
		return model.Ask{}, err
	}
	locked, document, _, err := s.readAskForTransition(ctx, q, ask.ID)
	if err != nil {
		return model.Ask{}, err
	}
	if err := document.deletedError(); err != nil {
		return model.Ask{}, err
	}
	return locked, nil
}

func (s *server) judgeAskTransition(ctx context.Context, q queryer, ask model.Ask, eventType string, replacesAnswer *time.Time) (model.Ask, error) {
	locked, err := s.judgeAskUnderOwner(ctx, q, ask)
	if err != nil {
		return model.Ask{}, err
	}
	if err := askStateRefusal(locked.State, eventType, replacesAnswer); err != nil {
		return model.Ask{}, err
	}
	return locked, nil
}

func (s *server) judgeAskResolve(ctx context.Context, q queryer, caller ruleCaller, step ruleStep, ask model.Ask, body resolveAskStateInput) (*ruleAtCall, error) {
	writer, err := issueWriterOf(ctx, q, caller, body.Actor)
	if err != nil {
		return nil, err
	}
	if askCloserActsAsPerson(writer.actor, caller.credential.IsPerson()) && !ask.Author.SameAs(writer.actor) {
		person, err := stepActingPerson(ctx, q, caller, step)
		if err != nil {
			return nil, err
		}
		if person, err = actSessionOf(ctx, q, person, body.Actor); err != nil {
			return nil, err
		}
		writer.actor = person
	}
	reasonSent := step.memberSent("reason")
	if reasonSent && resolveChangesNothing(ask, body, writer.actor) {
		return nil, nil
	}
	if !reasonSent && ask.Resolution != nil {
		stored := body
		stored.Reason = ask.Resolution.Reason
		if resolveChangesNothing(ask, stored, writer.actor) {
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
	if err := approvalCloseRefusal(locked, writer.actor, caller.personPod()); err != nil {
		return nil, err
	}
	return blockStateAtCall(locked), nil
}

func blockStateAtCall(ask model.Ask) *ruleAtCall {
	if ask.BlockID == nil {
		return nil
	}
	return ruleAtCallOf(apicode.CapExceededTooLarge,
		"a block ask's state is written into its `:::ask` block in the live document, which only the call itself writes")
}

func (s *server) judgeAskSetterAtCall(ctx context.Context, q queryer, ask model.Ask) (*ruleAtCall, error) {
	const detail = "the setter's repeat is a no-op only where it sends the reason the ask holds, which the check leaves out"
	locked, err := s.judgeAskUnderOwner(ctx, q, ask)
	if err != nil {
		return askOwnerAtCall(err, detail)
	}
	if err := askStateRefusal(locked.State, "ask.resolved", nil); err != nil {
		if locked.State != "resolved" {
			return nil, err
		}
		return ruleAtCallOf(apicode.AskResolved, detail), nil
	}
	return nil, nil
}

func askOwnerAtCall(err error, detail string) (*ruleAtCall, error) {
	var deleted *artifactDeletedRefusal
	switch {
	case errors.Is(err, errIssueClosed):
		return ruleAtCallOf(apicode.IssueClosed, detail), nil
	case errors.As(err, &deleted):
		return ruleAtCallOf(apicode.ArtifactDeleted, detail), nil
	}
	return nil, err
}

func (s *server) judgeAskDecline(ctx context.Context, q queryer, caller ruleCaller, step ruleStep, ask model.Ask, body declineAskStateInput) (*ruleAtCall, error) {
	person, err := stepActingPerson(ctx, q, caller, step)
	if err != nil {
		return nil, err
	}
	if err := personPodRefusal(caller.credential, "a decline"); err != nil {
		return nil, err
	}
	if declineChangesNothing(ask, body, person) {
		return nil, nil
	}
	if _, err := actSessionOf(ctx, q, person, body.Actor); err != nil {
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

func (s *server) judgeAskAnswer(ctx context.Context, q queryer, caller ruleCaller, step ruleStep, ask model.Ask, body answerAskStateInput) (*ruleAtCall, error) {
	person, err := stepActingPerson(ctx, q, caller, step)
	if err != nil {
		return nil, err
	}
	if err := personPodRefusal(caller.credential, "an answer"); err != nil {
		return nil, err
	}
	approveOnly := caller.credential != nil && caller.credential.ApproveOnly
	if ask.State == "answered" && ask.Answer != nil {
		if err := approveOnlyAnswerRefusal(approveOnly, ask.Kind); err != nil {
			return nil, err
		}
		if err := approvalAnswerRefusal(ask, person); err != nil {
			return nil, err
		}
		if answerChangesNothing(ask, body, person) {
			return nil, nil
		}
	}
	if person, err = actSessionOf(ctx, q, person, body.Actor); err != nil {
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
	if err := answerRefusal(locked, person, body.Selected, text, &answerRevision{EditedAt: editedAt}, replacesAnswer); err != nil {
		return nil, err
	}
	named := answerPartiesOf(text, approveOnly, s.deps.Origins)
	if _, err := visiblePersonMentions(ctx, q, inbox.MentionWrite{IssueKey: locked.IssueKey, ArtifactID: locked.ArtifactID}, named.people, nil); err != nil {
		return nil, err
	}
	if locked.Kind == "approval" {
		state, _, err := reviewFromAnswer(body.Selected, text)
		if err != nil {
			return nil, err
		}
		artifact, err := s.loadArtifact(ctx, q, locked.Approval.ArtifactID)
		if err != nil {
			return nil, err
		}
		lead := locked.Approval.Document(artifact.ID)
		if lead == nil {
			return nil, fmt.Errorf("the approval request %s names no entry for the document %s it was opened on", locked.ID, artifact.ID)
		}
		if _, err := s.deps.SpecForm.onSnapshot().approvalDocuments(ctx, q, locked.Approval, *lead, state); err != nil {
			return nil, err
		}
		if cited, err := judgeTaskSpecCitations(ctx, q, artifact); err != nil || cited != nil {
			return cited, err
		}
	}
	return blockStateAtCall(locked), nil
}

func (s *server) judgeAskFollower(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	askID := step.path.PathValue("id")
	sessionID, refusal := followerSessionOf(step.path.PathValue("session_id"), step.route.Method != http.MethodDelete)
	if refusal != nil {
		return nil, refusal
	}
	if !caller.human {
		input, _ := step.decoded.body.(actorInput)
		named := input.Actor
		asTheSession, sessionErr := sessionActorOf(ctx, q, caller.actor, named)
		if askFollowerActsAsPerson(asTheSession, sessionErr, caller.credential.Holds(model.ScopePerson), sessionID) {
			acting, err := stepActingPerson(ctx, q, caller, step)
			if err != nil {
				return nil, err
			}
			if err := pathSessionPersonRefusal(ctx, q, acting, sessionID); err != nil {
				return nil, err
			}
			if _, err := actSessionOf(ctx, q, acting, named); err != nil {
				return nil, err
			}
		} else if sessionErr != nil {
			return nil, sessionErr
		}
	}
	if _, _, err := s.loadAskOwnerAndScope(ctx, q, askID); err != nil {
		return nil, missingTargetUnreadable(err)
	}
	if step.route.Method != http.MethodDelete {
		return nil, nil
	}
	followers, err := asks.Followers(ctx, q, askID)
	if err != nil {
		return nil, err
	}
	return nil, unfollowRefusal(slices.ContainsFunc(followers, func(follower model.AskFollower) bool { return follower.SessionID == sessionID }))
}
