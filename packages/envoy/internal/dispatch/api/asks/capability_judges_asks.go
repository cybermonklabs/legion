package asks

import (
	"context"
	apicontext "context"
	"time"

	"github.com/google/uuid"

	apiMoveContext "context"
	"errors"
	"fmt"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/inbox/threads"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/usecases/asking"
	"net/http"
)

var (
	_ = core.DeclareCapabilityJudge("POST /api/v2/issues/{key}/asks", func(s *core.Server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
		return Of(s).judgeAskCreate(ctx, q, caller, step)
	})
	_ = core.DeclareCapabilityJudge("POST /api/v2/artifacts/{id}/asks", func(s *core.Server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
		return Of(s).judgeAskCreate(ctx, q, caller, step)
	})
)

func (s *Server) judgeAskCreate(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(askroutes.CreateAskInput)
	own := core.IssueOwner(step.Path.PathValue("key"))
	if step.Path.PathValue("key") == "" {
		_, document, err := s.DocumentOwnerOf(ctx, q, step.Path.PathValue("id"), core.ApiV2, core.RefusesDeleted)
		if err != nil {
			return nil, err
		}
		own = document
	}
	if _, err := issuekit.IssueWriterOf(ctx, q, caller, input.Actor); err != nil {
		return nil, err
	}
	ask, err := askroutes.NewAskOf(input, step.MemberSent("question"))
	if err != nil {
		return nil, err
	}
	if input.AskedOf != nil {
		if _, err := issuekit.AllowedProjectLogin(ctx, q, *input.AskedOf, func() (string, error) {
			return s.AskReads().In(q).OwnerProject(ctx, own.IssueKey, own.ArtifactID)
		}); err != nil {
			return nil, err
		}
	}
	under, err := askroutes.UnderOf(asking.Owner{IssueKey: own.IssueKey, ArtifactID: own.ArtifactID}, input)
	if err != nil {
		return nil, err
	}
	if err := core.OpenOwnerRefusal(ctx, q, own, core.RefusedWhenClosed); err != nil {
		return nil, err
	}
	if under != nil {
		under.Reader = caller.Reader(ctx)
		if _, err := conversationkit.PlaceAskUnder(ctx, q, *own.IssueKey, *under, uuid.NewString(), time.Now()); err != nil {
			return nil, err
		}
	}
	if input.Anchor != nil {
		return conversationkit.Of(s.Server).AnchorAtCall(ctx, q, own, input.Anchor, false)
	}
	_, err = core.VisiblePersonMentions(ctx, q, threads.Write{IssueKey: own.IssueKey, ArtifactID: own.ArtifactID},
		threads.PeopleIn(ask.Question, s.Deps.Origins), nil)
	return nil, err
}

var (
	_ = core.DeclareCapabilityJudge("PATCH /api/v2/asks/{id}", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: apiMoveServer}).judgeAskEdit(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("PUT /api/v2/asks/{id}/state", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: apiMoveServer}).judgeAskState(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("PUT /api/v2/asks/{id}/followers/{session_id}", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: apiMoveServer}).judgeAskFollower(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("DELETE /api/v2/asks/{id}/followers/{session_id}", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: apiMoveServer}).judgeAskFollower(arg0, arg1, arg2, arg3)
	})
)

func (s *Server) judgeAskEdit(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(askroutes.EditAskV2Input)
	if err := askroutes.RefuseTwoEdits(input); err != nil {
		return nil, err
	}
	id := step.Path.PathValue("id")
	if input.AskedOf != nil {
		return nil, judgeAskHandOn(ctx, q, caller, step, id, *input.AskedOf)
	}
	return s.judgeAskReword(ctx, q, caller, step, id, input)
}

func (s *Server) judgeAskReword(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep, id string, input askroutes.EditAskV2Input) (*core.RuleAtCall, error) {
	if err := askroutes.RefuseEmptyEdit(input.EditAskInput); err != nil {
		return nil, err
	}
	writer, err := core.WriterOrPersonOf(ctx, q, caller, input.Actor)
	if err != nil {
		return nil, err
	}
	edit, err := askroutes.EditOf(input.EditAskInput)
	if err != nil {
		return nil, err
	}
	editor := asking.Editor{Who: writer.Actor, HoldsPerson: caller.Credential.Holds(model.ScopePerson)}
	if caller.Credential.IsPerson() {
		person, err := requestkit.StepActingPerson(ctx, q, caller, step)
		if err != nil {
			return nil, err
		}
		if person, err = ActSessionOf(ctx, q, person, input.Actor); err != nil {
			return nil, err
		}
		editor.AsPerson = &person
	}
	facts, err := requestkit.AskFacts(ctx, q, id)
	if err != nil {
		return nil, err
	}
	stored, err := s.judgeAskUnderOwner(ctx, q, id, core.OwnerOf(facts.IssueKey, facts.ArtifactID))
	if err != nil {
		return nil, err
	}
	if err := asking.RefuseRewording(stored, edit, editor); err != nil {
		return nil, err
	}
	if input.WordsRevision != nil {
		if err := refs.RefuseChangedWords(ctx, q, refs.ItemAsk, id, *input.WordsRevision); err != nil {
			return nil, err
		}
	}
	if stored.BlockID != nil {
		return core.RuleAtCallOf(apicode.AskBlockText,
			"a block ask's wording is written into its `:::ask` block by the document service, which only the call itself writes"), nil
	}
	return nil, nil
}

func (s *Server) judgeAskState(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	ask, err := s.AskReads().In(q).AskUnchecked(ctx, step.Path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	switch body := step.Decoded.Body.(type) {
	case askroutes.AnswerAskStateInput:
		return s.judgeAskAnswer(ctx, q, caller, step, ask, body)
	case askroutes.ResolveAskStateInput:
		return s.judgeAskResolve(ctx, q, caller, step, ask, body)
	case askroutes.DeclineAskStateInput:
		return s.judgeAskDecline(ctx, q, caller, step, ask, body)
	}
	return nil, fmt.Errorf("the check of PUT /api/v2/asks/{id}/state decoded a body of state %s, which no state of an ask is", step.Decoded.Members["state"])
}

func (s *Server) judgeAskUnderOwner(ctx context.Context, q core.Queryer, id string, own core.Owner) (asks.Ask, error) {
	if err := core.OpenOwnerRefusal(ctx, q, own, core.RefusedWhenClosed); err != nil {
		return asks.Ask{}, err
	}
	stored, err := asks.StoredUnchecked(ctx, q, id)
	if err != nil {
		return asks.Ask{}, err
	}
	return stored.Ask, conversationkit.Of(s.Server).AskUses().Server.RefuseDeleted(stored.Document)
}

func (s *Server) judgeAskResolve(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep, ask asks.Ask, body askroutes.ResolveAskStateInput) (*core.RuleAtCall, error) {
	writer, err := core.WriterOrPersonOf(ctx, q, caller, body.Actor)
	if err != nil {
		return nil, err
	}
	if askroutes.CloserActsAsPerson(writer.Actor, caller.Credential.IsPerson(), ask.Author) {
		person, err := requestkit.StepActingPerson(ctx, q, caller, step)
		if err != nil {
			return nil, err
		}
		if person, err = ActSessionOf(ctx, q, person, body.Actor); err != nil {
			return nil, err
		}
		writer.Actor = person
	}
	if step.MemberSent("reason") {
		if askroutes.ResolutionChangesNothing(ask, body, writer.Actor) {
			return nil, nil
		}
		if _, _, err := askroutes.ResolutionOf(body.State, body.Reason); err != nil {
			return nil, err
		}
	} else if ask.Resolution != nil {
		repeat := body
		repeat.Reason = ask.Resolution.Reason
		if askroutes.ResolutionChangesNothing(ask, repeat, writer.Actor) {
			return s.judgeAskSetterAtCall(ctx, q, ask, writer.Actor, caller.PersonPod())
		}
	}
	stored, err := s.judgeAskUnderOwner(ctx, q, ask.ID, core.OwnerOf(ask.IssueKey, ask.ArtifactID))
	if err != nil {
		return nil, err
	}
	if err := asking.RefuseResolving(stored, writer.Actor, caller.PersonPod()); err != nil {
		return nil, err
	}
	return blockStateAtCall(stored), nil
}

func blockStateAtCall(ask asks.Ask) *core.RuleAtCall {
	if ask.BlockID == nil {
		return nil
	}
	return core.RuleAtCallOf(apicode.CapExceededTooLarge,
		"a block ask's state is written into its `:::ask` block in the live document, which only the call itself writes")
}

func (s *Server) judgeAskSetterAtCall(ctx context.Context, q core.Queryer, ask asks.Ask, setter model.Actor, personPod bool) (*core.RuleAtCall, error) {
	const detail = "the setter's repeat is a no-op only where it sends the reason the ask holds, which the check leaves out"
	stored, err := s.judgeAskUnderOwner(ctx, q, ask.ID, core.OwnerOf(ask.IssueKey, ask.ArtifactID))
	if err != nil {
		return askOwnerAtCall(err, detail)
	}
	if err := asking.RefuseResolving(stored, setter, personPod); err != nil {
		if stored.State != asks.StateResolved {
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

func (s *Server) judgeAskDecline(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep, ask asks.Ask, body askroutes.DeclineAskStateInput) (*core.RuleAtCall, error) {
	person, err := requestkit.StepActingPerson(ctx, q, caller, step)
	if err != nil {
		return nil, err
	}
	if err := askroutes.RefusePersonPod(caller.Credential, askroutes.ToDecline); err != nil {
		return nil, err
	}
	if askroutes.DeclineChangesNothing(ask, body, person) {
		err := RefuseUnchangedActSession(ctx, q, person, body.Actor)
		return nil, err
	}
	if _, err := ActSessionOf(ctx, q, person, body.Actor); err != nil {
		return nil, err
	}
	decline, err := askroutes.DeclineOf(body.Reason, body.ExpectedEditedAt)
	if err != nil {
		return nil, err
	}
	stored, err := s.judgeAskUnderOwner(ctx, q, ask.ID, core.OwnerOf(ask.IssueKey, ask.ArtifactID))
	if err != nil {
		return nil, err
	}
	if err := asking.RefuseDeclining(stored, decline); err != nil {
		return nil, err
	}
	return blockStateAtCall(stored), nil
}

func (s *Server) judgeAskAnswer(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep, ask asks.Ask, body askroutes.AnswerAskStateInput) (*core.RuleAtCall, error) {
	person, err := requestkit.StepActingPerson(ctx, q, caller, step)
	if err != nil {
		return nil, err
	}
	if err := askroutes.RefusePersonPod(caller.Credential, askroutes.ToAnswer); err != nil {
		return nil, err
	}
	approveOnly := caller.Credential != nil && caller.Credential.ApproveOnly
	repeats, err := askroutes.RepeatsAnswer(ask, body, person, approveOnly)
	if err != nil {
		return nil, err
	}
	if repeats {
		err := RefuseUnchangedActSession(ctx, q, person, body.Actor)
		return nil, err
	}
	if person, err = ActSessionOf(ctx, q, person, body.Actor); err != nil {
		return nil, err
	}
	answer, err := askroutes.AnswerOf(body.AnswerAskInput)
	if err != nil {
		return nil, err
	}
	answer.ApproveOnly = approveOnly
	stored, err := s.judgeAskUnderOwner(ctx, q, ask.ID, core.OwnerOf(ask.IssueKey, ask.ArtifactID))
	if err != nil {
		return nil, err
	}
	if err := asking.RefuseAnswer(stored, answer, person); err != nil {
		return nil, err
	}
	if _, err := core.VisiblePersonMentions(ctx, q, threads.Write{IssueKey: stored.IssueKey, ArtifactID: stored.ArtifactID},
		answer.Named(s.Deps.Origins).People, nil); err != nil {
		return nil, err
	}
	if stored.Kind == "approval" {
		state, _, err := asking.ReviewOf(answer.Selected, answer.Text)
		if err != nil {
			return nil, err
		}
		artifact, lead, err := conversationkit.Of(s.Server).RequestedDocument(ctx, q, stored)
		if err != nil {
			return nil, err
		}
		if _, err := s.Deps.SpecForm.ApprovalDocuments(ctx, q, conversationkit.TermsUnheld(), stored.Approval, lead, state); err != nil {
			return nil, err
		}
		if cited, err := requestkit.JudgeTaskSpecCitations(ctx, q, artifact); err != nil || cited != nil {
			return cited, err
		}
	}
	return blockStateAtCall(stored), nil
}

func (s *Server) judgeAskFollower(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	askID := step.Path.PathValue("id")
	follows := step.Route.Method != http.MethodDelete
	sessionID, err := JudgeFollowerSession(ctx, q, caller, step, follows)
	if err != nil {
		return nil, err
	}
	if _, err := requestkit.AskFacts(ctx, q, askID); err != nil {
		return nil, requestkit.MissingTargetUnreadable(err)
	}
	if follows {
		return nil, nil
	}
	followed, err := asks.FollowsUnchecked(ctx, q, askID, sessionID)
	if err != nil {
		return nil, err
	}
	return nil, asking.RefuseUnfollowing(followed)
}

func JudgeFollowerSession(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep, follows bool) (string, error) {
	sessionID, err := askroutes.FollowerSessionOf(step.Path.PathValue("session_id"), follows)
	if err != nil {
		return "", err
	}
	if !caller.Human {
		input, _ := step.Decoded.Body.(core.ActorInput)
		named := input.Actor
		asTheSession, sessionErr := core.SessionActorOf(ctx, q, caller.Actor, named)
		asPerson, err := askroutes.FollowerActsAsPerson(asTheSession, sessionErr, caller.Credential.Holds(model.ScopePerson), sessionID)
		if err != nil {
			return "", err
		}
		if asPerson {
			acting, err := requestkit.StepActingPerson(ctx, q, caller, step)
			if err != nil {
				return "", err
			}
			if err := core.PathSessionPersonRefusal(ctx, q, acting, sessionID); err != nil {
				return "", err
			}
			if _, err := ActSessionOf(ctx, q, acting, named); err != nil {
				return "", err
			}
		}
	}
	return sessionID, nil
}

func judgeAskHandOn(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep, id, named string) error {
	if _, err := requestkit.StepActingPerson(ctx, q, caller, step); err != nil {
		return err
	}
	if err := askroutes.RefusePersonPod(caller.Credential, askroutes.ToHandOn); err != nil {
		return err
	}
	if err := askroutes.RefuseNobodyAsked(named); err != nil {
		return err
	}
	facts, err := requestkit.AskFacts(ctx, q, id)
	if err != nil {
		return err
	}
	var project string
	if facts.Project != nil {
		project = *facts.Project
	}
	if _, err := issuekit.AllowedProjectLogin(ctx, q, named, func() (string, error) { return project, nil }); err != nil {
		return err
	}
	if err := core.OpenOwnerRefusal(ctx, q, core.OwnerOf(facts.IssueKey, facts.ArtifactID), core.RefusedWhenClosed); err != nil {
		return err
	}
	stored, err := asks.StoredUnchecked(ctx, q, id)
	if err != nil {
		return err
	}
	return asking.RefuseHandingOn(stored.Ask)
}
