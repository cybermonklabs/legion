package api

// capability_judges_asks.go holds the judges of the ask routes a capability check judges: the ask
// creates, its edit, its state and its followers, each running its route's handler rules in the
// handler's order on the check's read-only transaction, with the predicates the handler calls.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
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

// askStepSent reports whether the step's body names member. A client sends no prose, so a check
// of the body alone passes a member it leaves out, as the call that sends it may pass.
func askStepSent(step ruleStep, member string) bool {
	_, sent := step.decoded.members[member]
	return sent
}

// askStepSession is the step's session parameter as the decoder read it, which actingPersonOf
// holds to the session the credential proved (requestSessionSent).
func askStepSession(step ruleStep) string {
	if values := step.decoded.values["session"]; len(values) > 0 {
		return values[0]
	}
	return ""
}

// askActingPerson is the person actingPerson resolves for caller on step: its refusal of a
// credential without the person scope (personScopeRefusal), then the person it acts for
// (actingPersonOf).
func askActingPerson(caller ruleCaller, step ruleStep) (model.Actor, error) {
	if err := personScopeRefusal(caller.credential); err != nil {
		return model.Actor{}, err
	}
	return actingPersonOf(caller.actor, askStepSession(step))
}

// askLineFed is options with each label and description read with line feeds alone, as the writes
// of an ask read them (pmdoc.LineFeeds).
func askLineFed(options []model.AskOption) []model.AskOption {
	lined := make([]model.AskOption, len(options))
	for index, option := range options {
		lined[index] = model.AskOption{Label: pmdoc.LineFeeds(option.Label), Description: pmdoc.LineFeeds(option.Description)}
	}
	return lined
}

// judgeAskCreate judges a step of POST /api/v2/issues/{key}/asks and POST
// /api/v2/artifacts/{id}/asks as createIssueAskV2 and createArtifactAskV2 answer it: the project
// document the path names (documentOwnerOf), then openAsk's rules in its order. An anchor's mark is
// the live document's work, which only the write does, so an anchor is at-call once the rules
// over its document have run (anchorDocument): a quote's mark (docs.Service.MarkQuote) or the mark
// it names (docs.Service.VerifyMark).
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
	if _, err := issueWriterOf(caller, input.Actor); err != nil {
		return nil, err
	}
	if _, err := normalizeAskKind(input.Kind); err != nil {
		return nil, err
	}
	question, options := pmdoc.LineFeeds(input.Question), askLineFed(input.Options)
	sent := askStepSent(step, "question")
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
		if _, err := allowedLogin(ctx, q, *input.AskedOf); err != nil {
			return nil, err
		}
	}
	if err := openOwnerRefusal(ctx, q, own, refusedWhenClosed); err != nil {
		return nil, err
	}
	if input.Anchor == nil {
		return nil, nil
	}
	if _, err := s.anchorDocument(ctx, q, own, input.Anchor); err != nil {
		return nil, err
	}
	if input.Anchor.Quote != nil {
		return ruleAtCallOf(apicode.TargetNotFound,
			"the anchor's quote is marked in the live document, which only the call itself writes", (*docs.Service).MarkQuote), nil
	}
	return ruleAtCallOf(apicode.AnchorMissing,
		"the anchor's mark is read from the live document, which only the call itself reads", (*docs.Service).VerifyMark), nil
}

// judgeAskEdit judges a step of PATCH /api/v2/asks/{id} as editAskV2 answers it: a body that both
// rewords and hands the ask on is refused (askEditShapeRefusal), a hand-on is handAskOn's
// (judgeAskHandOn), and every other body is rewordAsk's (judgeAskReword).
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

// judgeAskHandOn judges a hand-on of the ask id to named as editAskV2 and handAskOn make it: the
// person the credential acts for, a person's pod's token (personPodDecisionRefusal), the name and
// the login it names, then the ask read as the write reads it under its owner's lock, here with
// none.
func (s *server) judgeAskHandOn(ctx context.Context, q queryer, caller ruleCaller, step ruleStep, id, named string) error {
	if _, err := askActingPerson(caller, step); err != nil {
		return err
	}
	if err := personPodDecisionRefusal(caller.personPod(), "handing the ask to another person"); err != nil {
		return err
	}
	if err := askedOfRefusal(named); err != nil {
		return err
	}
	if _, err := allowedLogin(ctx, q, named); err != nil {
		return err
	}
	unlocked, err := s.loadAsk(ctx, q, id)
	if err != nil {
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

// judgeAskReword judges a reword of the ask id as rewordAsk makes it, in its order: the body, the
// writer and, for a credential holding the person scope, the person it acts for, then the ask read
// as the write reads it under its owner's lock, here with none, and the rules over it. The reword
// of a block ask writes its `:::ask` block first, which only the write does through the document
// service, so it is at-call once every rule the stored rows decide has run.
func (s *server) judgeAskReword(ctx context.Context, q queryer, caller ruleCaller, step ruleStep, id string, input editAskInput) (*ruleAtCall, error) {
	if err := rewordInputRefusal(input); err != nil {
		return nil, err
	}
	writer, err := issueWriterOf(caller, input.Actor)
	if err != nil {
		return nil, err
	}
	wording := askWording{Multiple: input.Multiple}
	if input.Question != nil {
		question := pmdoc.LineFeeds(*input.Question)
		if err := validateAskQuestion(question); err != nil {
			return nil, err
		}
		wording.Question = &question
	}
	if input.Options != nil {
		options := askLineFed(*input.Options)
		if err := validateAskOptions(options); err != nil {
			return nil, err
		}
		wording.Options = &options
	}
	if input.Urgency != nil {
		urgency, err := normalizeAskUrgency(*input.Urgency)
		if err != nil {
			return nil, err
		}
		wording.Urgency = &urgency
	}
	var asThePerson *model.Actor
	if caller.credential.Holds(model.ScopePerson) {
		person, err := askActingPerson(caller, step)
		if err != nil {
			return nil, err
		}
		if person, err = actSessionOf(person, input.Actor); err != nil {
			return nil, err
		}
		asThePerson = &person
	}
	unlocked, err := s.loadAsk(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if err := openOwnerRefusal(ctx, q, ownerOf(unlocked.IssueKey, unlocked.ArtifactID), refusedWhenClosed); err != nil {
		return nil, err
	}
	ask, document, _, err := s.readAskForTransition(ctx, q, unlocked.ID)
	if err != nil {
		return nil, err
	}
	if err := document.deletedError(); err != nil {
		return nil, err
	}
	if _, err := rewordRefusal(ask, writer.actor, asThePerson); err != nil {
		return nil, err
	}
	edited := wording.applyTo(ask)
	if err := validateAskWording(edited.Question, edited.Options); err != nil {
		return nil, err
	}
	if ask.BlockID != nil {
		return ruleAtCallOf(apicode.AskBlockText,
			"a block ask's wording is written into its `:::ask` block by the document service, which only the call itself writes", (*docs.Service).SetAskBlockText), nil
	}
	return nil, nil
}

// judgeAskState judges a step of PUT /api/v2/asks/{id}/state as putAskStateV2 answers it, by the
// arm its body's state picks. The going catalogue sends only a resolve or a retraction
// (dispatch_resolve_ask); the census is static, so every arm is judged.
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
	return nil, fmt.Errorf("the check of PUT /api/v2/asks/{id}/state decoded its body as %T, which no state of an ask is", step.decoded.body)
}

// judgeAskTransition judges what transitionAskTx holds every transition of the ask to, in its
// order: the ask's owner (openOwnerRefusal), then the ask read as the transition reads it under
// that owner's lock, here with none, its document's delete mark and its state. It answers the ask
// so read, which the transition's Apply decides on.
func (s *server) judgeAskTransition(ctx context.Context, q queryer, ask model.Ask, eventType string, replacesAnswer *time.Time) (model.Ask, error) {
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
	if err := askStateRefusal(locked.State, eventType, replacesAnswer); err != nil {
		return model.Ask{}, err
	}
	return locked, nil
}

// judgeAskResolve judges the resolved and the retracted arm as putAskStateV2 and recordResolution
// make them: the writer, the no-op of the setter's repeat (resolveChangesNothing), which ends the
// step allowed, the reason, then the transition and its Apply's author rule for an approval
// request (approvalCloseRefusal), and last the write of a block ask's state into its block
// (writeClosedBlockState, blockStateAtCall). A step that leaves the reason out, from the setter
// whose reason the no-op compares, is at-call: its call is a no-op where it sends the stored
// reason and meets the refusal that follows where it sends another (judgeAskSetterAtCall).
func (s *server) judgeAskResolve(ctx context.Context, q queryer, caller ruleCaller, step ruleStep, ask model.Ask, body resolveAskStateInput) (*ruleAtCall, error) {
	writer, err := issueWriterOf(caller, body.Actor)
	if err != nil {
		return nil, err
	}
	reasonSent := askStepSent(step, "reason")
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
		if err := resolutionInputRefusal(body.State, strings.TrimSpace(pmdoc.LineFeeds(body.Reason))); err != nil {
			return nil, err
		}
	}
	locked, err := s.judgeAskTransition(ctx, q, ask, "ask.resolved", nil)
	if err != nil {
		return nil, err
	}
	if err := approvalCloseRefusal(locked, writer.actor, caller.credential.Holds(model.ScopePerson), caller.personPod()); err != nil {
		return nil, err
	}
	return blockStateAtCall(locked), nil
}

// blockStateAtCall is a block ask's transition's write of the ask's state into its own `:::ask`
// block (docs.Service.KeepAskBlockInStep), which loads the live document and is refused where the
// state it leaves passes the document's bounds (the decode cap among them), which only the write
// itself weighs. An ask with no block writes none, and is answered nothing here.
func blockStateAtCall(ask model.Ask) *ruleAtCall {
	if ask.BlockID == nil {
		return nil
	}
	return ruleAtCallOf(apicode.CapExceededTooLarge,
		"a block ask's state is written into its `:::ask` block in the live document, which only the call itself writes", (*docs.Service).KeepAskBlockInStep)
}

// judgeAskSetterAtCall is the refusal that follows the no-op of a resolve the setter repeats with
// its reason left out, in transitionAskTx's order, named at call: the closed issue, the deleted
// document, else the ask's state.
func (s *server) judgeAskSetterAtCall(ctx context.Context, q queryer, ask model.Ask) (*ruleAtCall, error) {
	const detail = "the setter's repeat is a no-op only where it sends the reason the ask holds, which the check leaves out"
	if err := openOwnerRefusal(ctx, q, ownerOf(ask.IssueKey, ask.ArtifactID), refusedWhenClosed); err != nil {
		return askOwnerAtCall(err, detail)
	}
	locked, document, _, err := s.readAskForTransition(ctx, q, ask.ID)
	if err != nil {
		return nil, err
	}
	if err := document.deletedError(); err != nil {
		return askOwnerAtCall(err, detail)
	}
	if err := askStateRefusal(locked.State, "ask.resolved", nil); err != nil {
		if locked.State != "resolved" {
			return nil, err
		}
		return ruleAtCallOf(apicode.AskResolved, detail, askStateRefusal), nil
	}
	return nil, nil
}

// askOwnerAtCall names err at call, where it is a closed issue's refusal or a deleted document's,
// with detail; it answers any other err as it stands.
func askOwnerAtCall(err error, detail string) (*ruleAtCall, error) {
	var refusal *apiError
	switch {
	case errors.Is(err, errIssueClosed):
		return ruleAtCallOf(apicode.IssueClosed, detail, refuseClosed), nil
	case errors.As(err, &refusal) && refusal.code == apicode.ArtifactDeleted:
		return ruleAtCallOf(apicode.ArtifactDeleted, detail, artifactDeletedError), nil
	}
	return nil, err
}

// judgeAskDecline judges the declined arm as putAskStateV2 and recordDecline make it: the person,
// a person's pod's token (personPodDecisionRefusal), the no-op of the decliner's repeat
// (declineChangesNothing), the acting session the body names, the note's bound, then the
// transition, its Apply's refusal of an approval request and the write of a block ask's state into
// its block (writeClosedBlockState, blockStateAtCall).
func (s *server) judgeAskDecline(ctx context.Context, q queryer, caller ruleCaller, step ruleStep, ask model.Ask, body declineAskStateInput) (*ruleAtCall, error) {
	person, err := askActingPerson(caller, step)
	if err != nil {
		return nil, err
	}
	if err := personPodDecisionRefusal(caller.personPod(), "a decline"); err != nil {
		return nil, err
	}
	if declineChangesNothing(ask, body, person) {
		return nil, nil
	}
	if _, err := actSessionOf(person, body.Actor); err != nil {
		return nil, err
	}
	if body.Reason != nil {
		if err := askEventBodyRefusal("note", strings.TrimSpace(pmdoc.LineFeeds(*body.Reason))); err != nil {
			return nil, err
		}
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

// judgeAskAnswer judges the answered arm as putAskStateV2 and recordAnswer make it: the person, a
// person's pod's token (personPodDecisionRefusal), the approve-only and approve-scope rules and the
// no-op of the answerer's repeat on an answered ask, the acting session the body names, the text's
// bound and the preconditions, then the transition and its Apply's rules. An approval request's
// answer is a review of the documents it names, judged for the form of The Spec as the write judges
// it (approvalDocuments), with no lock. Last is the write of a block ask's state into its block
// (recordAnswer's WriteBlock, blockStateAtCall).
func (s *server) judgeAskAnswer(ctx context.Context, q queryer, caller ruleCaller, step ruleStep, ask model.Ask, body answerAskStateInput) (*ruleAtCall, error) {
	person, err := askActingPerson(caller, step)
	if err != nil {
		return nil, err
	}
	if err := personPodDecisionRefusal(caller.personPod(), "an answer"); err != nil {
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
	if person, err = actSessionOf(person, body.Actor); err != nil {
		return nil, err
	}
	text := body.Text
	if text != nil {
		lined := pmdoc.LineFeeds(*text)
		if err := askEventBodyRefusal("text", lined); err != nil {
			return nil, err
		}
		text = &lined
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
		if _, err := s.deps.SpecForm.approvalDocuments(ctx, q, locked.Approval, *lead, state, unlockedSpecTerms); err != nil {
			return nil, err
		}
	}
	// The call writes the block before it reviews an approval's documents (WriteBlock, then
	// After): a step the review refuses is answered with that refusal, the call's answer unless
	// its block write is refused first.
	return blockStateAtCall(locked), nil
}

// judgeAskFollower judges a step of PUT and DELETE /api/v2/asks/{id}/followers/{session_id} as
// changeAskFollowerV2 answers it: who the credential acts as for the path's session
// (askFollowerActor's decision), then the ask's owner and scope, read as the write reads them
// first (loadAskOwnerAndScope, with no lock), then, for an unfollow, whether the session follows
// the ask (unfollowRefusal). The follow's own writes are stops of the census.
func (s *server) judgeAskFollower(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	askID, sessionID := step.path.PathValue("id"), strings.TrimSpace(step.path.PathValue("session_id"))
	if !caller.human {
		input, _ := step.decoded.body.(actorInput)
		named := input.Actor
		asTheSession, sessionErr := sessionActorOf(caller.actor, named)
		switch {
		case sessionErr == nil && asTheSession.ID == sessionID:
		case caller.credential.Holds(model.ScopePerson):
			acting, err := askActingPerson(caller, step)
			if err != nil {
				return nil, err
			}
			if _, err := actSessionOf(acting, named); err != nil {
				return nil, err
			}
		default:
			return nil, followerRefusal(asTheSession, sessionErr, sessionID)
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
