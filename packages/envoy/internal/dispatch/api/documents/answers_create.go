package documents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/answers"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

func bindCreateAnswer(server func() *core.Server) routing.Binding {
	return routing.Bind(answers.Create, func(ctx context.Context, in *answers.CreateInput) (*answers.CreateOutput, error) {
		given, err := (&Server{Server: server()}).createAnswer(ctx, in)
		return given, answerRefusal(err)
	}, routing.Hooks{
		AuthorizeRequestKey: func(_ context.Context, request *routing.Request) error {
			credential, err := credentialOf(request.Callers)
			if err != nil {
				return err
			}
			var outcome string
			if sent := request.Members["outcome"]; sent != nil {
				if err := json.Unmarshal(sent, &outcome); err != nil {
					return nil
				}
			}
			return refuseApproveOnlyOutcome(credential, outcome)
		},
		AuthorizeStoredSuccess: func(ctx context.Context, request *routing.Request, stored []byte) ([]byte, error) {
			var given answers.GivenAnswer
			if err := json.Unmarshal(stored, &given); err != nil {
				return nil, fmt.Errorf("decode a kept decision: %w", err)
			}
			return stored, (&Server{Server: server()}).seesGiven(ctx, request.Callers, given)
		},
		Recovery: routing.Recover(func(ctx context.Context, request *routing.Request, point core.DecisionRecovery) (*answers.CreateOutput, error) {
			given, err := (&Server{Server: server()}).decisionAgain(ctx, request.Callers, point)
			return given, answerRefusal(err)
		}, routing.ReplaysEach),
	})
}

// credentialOf is the credential that the route's gate admitted. The acting person of routing.Callers has none.
func credentialOf(callers routing.Callers) (*model.Credential, error) {
	admitted, _, err := callers.Admitted()
	if err != nil {
		return nil, err
	}
	return admitted.(model.Actor).Credential, nil
}

func refuseApproveOnlyOutcome(credential *model.Credential, outcome string) error {
	if credential == nil || !credential.ApproveOnly || outcome == asking.Approved || outcome == asking.ChangesRequested {
		return nil
	}
	return apicode.Refuse(apicode.ApproveOnlyToken,
		"this request's credential is an approve-only token, which sends outcome %s or %s alone: nothing was recorded", asking.Approved, asking.ChangesRequested)
}

func (s *Server) createAnswer(ctx context.Context, in *answers.CreateInput) (*answers.CreateOutput, error) {
	person, err := in.Callers().Person()
	if err != nil {
		return nil, err
	}
	credential, err := credentialOf(in.Callers())
	if err != nil {
		return nil, err
	}
	if err := refuseApproveOnlyOutcome(credential, in.Body.Outcome); err != nil {
		return nil, err
	}
	_, saysEditedAt := in.Members()["expected_edited_at"]
	act, err := actOf(in.Body, saysEditedAt)
	if err != nil {
		return nil, err
	}
	act.ApproveOnly = credential != nil && credential.ApproveOnly
	if err := s.seeDecided(ctx, in.Callers(), &act); err != nil {
		return nil, err
	}
	writer, session, err := apiform.ActingSession(ctx, person.(model.Actor), in.Body.Actor, core.MayNameSessionIn(s.Database()))
	if err != nil {
		return nil, err
	}
	if session != "" {
		if err := s.ActThroughSessionIn(ctx, session); err != nil {
			return nil, err
		}
	}
	output := &answers.CreateOutput{Status: http.StatusCreated}
	acted, err := conversationkit.Of(s.Server).AskUses().Act(ctx, act, writer, func(ctx context.Context, tx store.Tx, acted asking.Acted) (err error) {
		if output.Body, err = s.answerByID(ctx, tx, acted.ID); err != nil {
			return err
		}
		point := core.DecisionRecovery{AnswerID: acted.ID, AskID: act.AskID, Stood: acted.Repeated, ArtifactID: acted.Owner.ArtifactID}
		if key := acted.Owner.IssueKey; key != nil {
			point.Issue = &core.PointIssue{Key: *key}
		}
		return core.RecoveryHandle[core.DecisionRecovery]{}.Bind(ctx, tx, point)
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, missingDecided(act.AskID)
	case err != nil:
		return nil, err
	case acted.Repeated:
		output.Status = http.StatusOK
		return output, nil
	}
	s.PublishAt(ctx, acted.CommittedAt, acted.Events...)
	if act.Text != nil {
		target := act.AskID
		for id := range act.Versions {
			if target == "" {
				target = id
			}
		}
		graphkit.Of(s.Server).StoreDisplayTrees(ctx, target, *act.Text)
	}
	return output, nil
}

// decisionAgain is the answer of a request that gave the decision of point, or found it standing. A later decision changes what it
// says of itself, and never which decision it is.
func (s *Server) decisionAgain(ctx context.Context, callers routing.Callers, point core.DecisionRecovery) (*answers.CreateOutput, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	given, err := s.answerByID(ctx, pool, point.AnswerID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, missingDecided(point.AskID)
	case err != nil:
		return nil, err
	}
	if err := s.seesGiven(ctx, callers, given); err != nil {
		return nil, err
	}
	output := &answers.CreateOutput{Status: http.StatusCreated, Body: given}
	if point.Stood {
		output.Status = http.StatusOK
	}
	return output, nil
}

func (s *Server) seesGiven(ctx context.Context, callers routing.Callers, given answers.GivenAnswer) error {
	documents := make([]string, len(given.Artifacts))
	for index, document := range given.Artifacts {
		documents[index] = document.ID
	}
	return s.seesDecided(ctx, callers, core.Deref(given.AskID), documents)
}

func missingDecided(ask string) error {
	if ask != "" {
		return askroutes.NoAsk(ask)
	}
	return core.ArtifactNotFound()
}

// actOf is the decision that a request gives, or why its form is refused. saysEditedAt says that the request names
// expected_edited_at, which can be null.
func actOf(body answers.NewAnswer, saysEditedAt bool) (asking.Act, error) {
	act := asking.Act{
		Outcome: body.Outcome, Selected: body.Selected, EditedAt: body.ExpectedEditedAt, WaitingOn: body.ExpectedWaitingOnPerson,
		Replaces: core.Deref(body.Replaces),
	}
	if err := refuseForeignMember(body); err != nil {
		return asking.Act{}, err
	}
	if body.Ask != nil {
		id, whole := access.CanonicalID(*body.Ask)
		if !whole {
			return asking.Act{}, askroutes.NoAsk(*body.Ask)
		}
		if act.AskID = id; !saysEditedAt {
			return asking.Act{}, apicode.RefuseInput("expected_edited_at", apicode.PreconditionRequired,
				"expected_edited_at is required with ask: send the edited_at of the ask as you read it, or null for one never edited")
		}
	}
	var err error
	if act.Text, err = wordsOf(body); err != nil {
		return asking.Act{}, err
	}
	if act.Versions, err = versionsRead(body); err != nil {
		return asking.Act{}, err
	}
	switch {
	case act.Outcome == asking.Answered && len(act.Selected) == 0 && strings.TrimSpace(core.Deref(act.Text)) == "":
		return asking.Act{}, apicode.RefuseInput("text", apicode.InvalidInput, "an answer needs a selected option or a text")
	case act.Outcome == asking.ChangesRequested && act.Text == nil:
		return asking.Act{}, apicode.RefuseInput("reason", apicode.InvalidInput, "requesting changes requires a reason")
	}
	return act, nil
}

func refuseForeignMember(body answers.NewAnswer) error {
	answered, reviews := body.Outcome == asking.Answered, body.Outcome == asking.Approved || body.Outcome == asking.ChangesRequested
	for _, member := range []struct {
		name         string
		sent, belong bool
	}{
		{"selected", body.Selected != nil, answered},
		{"text", body.Text != nil, answered},
		{"reason", body.Reason != nil, !answered},
		{"artifacts", body.Artifacts != nil, reviews},
	} {
		if member.sent && !member.belong {
			return apicode.RefuseInput(member.name, apicode.InvalidInput, "%s does not go with outcome %s", member.name, body.Outcome)
		}
	}
	if body.Ask != nil {
		return nil
	}
	onAnAct := body.Replaces != nil && strings.Trim(*body.Replaces, "0123456789") == ""
	switch {
	case !reviews || onAnAct:
		return apicode.RefuseInput("ask", apicode.InvalidInput, "ask is required: the decision is on an ask")
	case body.ExpectedEditedAt != nil:
		return apicode.RefuseInput("expected_edited_at", apicode.InvalidInput, "expected_edited_at goes with ask alone")
	case body.ExpectedWaitingOnPerson != nil:
		return apicode.RefuseInput("expected_waiting_on_person", apicode.InvalidInput, "expected_waiting_on_person goes with ask alone")
	}
	return nil
}

func wordsOf(body answers.NewAnswer) (*string, error) {
	member, sent := "text", body.Text
	if body.Outcome != asking.Answered {
		member, sent = "reason", body.Reason
	}
	if sent == nil {
		return nil, nil
	}
	words := pmdoc.LineFeeds(*sent)
	if member == "reason" {
		if words = strings.TrimSpace(words); words == "" {
			return nil, nil
		}
	}
	if length := text.Units16(words); length > contracts.DispatchEventBodyMax {
		return nil, apiform.CapExceeded(member, length, contracts.DispatchEventBodyMax)
	}
	return &words, nil
}

func versionsRead(body answers.NewAnswer) (map[string]int, error) {
	refuse := func(message string, args ...any) (map[string]int, error) {
		return nil, apicode.RefuseInput("artifacts", apicode.InvalidInput, message, args...)
	}
	switch {
	case body.Outcome != asking.Approved && body.Outcome != asking.ChangesRequested:
		return nil, nil
	case body.Replaces != nil && body.Artifacts != nil:
		return refuse("artifacts is left out with replaces: the documents are those of the replaced decision")
	case body.Replaces != nil:
		return nil, nil
	case len(body.Artifacts) == 0:
		return refuse("artifacts is required: name each document that you read, with its version")
	}
	versions := make(map[string]int, len(body.Artifacts))
	for _, read := range body.Artifacts {
		id, whole := access.CanonicalID(read.ID)
		if !whole {
			return nil, core.ArtifactNotFound()
		}
		if _, twice := versions[id]; twice {
			return refuse("artifacts names the document %s twice", id)
		}
		versions[id] = read.Version
	}
	return versions, nil
}

// seeDecided refuses a decision on what its caller may not write or does not see, and gives the correction of a review without
// a request the document and the version of that review.
func (s *Server) seeDecided(ctx context.Context, callers routing.Callers, act *asking.Act) error {
	corrects := act.AskID == "" && act.Replaces != ""
	var replaced *model.ArtifactReview
	if corrects {
		var err error
		if replaced, err = docs.ReviewUnchecked(ctx, s.Database(), act.Replaces); err != nil {
			return err
		}
		if replaced != nil {
			act.Versions = map[string]int{replaced.ArtifactID: replaced.Version}
		}
	}
	err := s.seesDecided(ctx, callers, act.AskID, slices.Sorted(maps.Keys(act.Versions)))
	refusal, refused := errors.AsType[*apicode.Refused](err)
	if corrects && (err == nil && replaced == nil || refused && refusal.Code == apicode.ArtifactNotFound) {
		return asking.NoAct(act.Replaces)
	}
	return err
}

func (s *Server) seesDecided(ctx context.Context, callers routing.Callers, ask string, documents []string) error {
	admitted, _, err := callers.Admitted()
	if err != nil {
		return err
	}
	seen, err := callers.Viewer(ctx)
	if err != nil {
		return err
	}
	caller, viewer := admitted.(model.Actor), seen.(model.Viewer)
	if err := s.refuseOtherProject(ctx, caller, viewer, ask, documents); err != nil {
		return err
	}
	if ask != "" {
		found, sees, err := core.ReadCallerRow(ctx, s.Database(), routing.ProjectPathAsk, core.StepPath{"id": ask}, viewer)
		if err != nil {
			return err
		}
		if !found || !sees {
			return askroutes.NoAsk(ask)
		}
	}
	for _, id := range documents {
		found, sees, err := core.ReadCallerRow(ctx, s.Database(), routing.ProjectPathArtifact, core.StepPath{"id": id}, viewer)
		if err != nil {
			return err
		}
		if !found || !sees {
			return core.ArtifactNotFound()
		}
		document, err := docs.ArtifactMetadata(ctx, s.Database(), id)
		if err != nil {
			return err
		}
		if err := core.ArtifactDeletedError(document); err != nil {
			return err
		}
		if document.Kind != "doc" {
			return apicode.RefuseInput("artifacts", apicode.InvalidInput, "%s is a file or an image, and only a document is reviewed", document.Name)
		}
	}
	return nil
}

func (s *Server) refuseOtherProject(ctx context.Context, caller model.Actor, viewer model.Viewer, ask string, documents []string) error {
	tie := core.TieOf(caller)
	if !tie.Tied() {
		return nil
	}
	covers := func(id string, projectOf core.ProjectResolver) error {
		project, private, err := projectOf(ctx, s.Database(), core.StepPath{"id": id})
		if err != nil {
			return err
		}
		if project == "" || access.HidesID(ctx, id) || !access.CredentialCovers(tie.Credential(viewer, caller.Credential), project, private) {
			return core.OutsideProjectScopeError(tie)
		}
		return nil
	}
	if ask == "" && len(documents) == 0 {
		return core.OutsideProjectScopeError(tie)
	}
	if ask != "" {
		if err := covers(ask, requestkit.Of(s.Server).ProjectOfAsk); err != nil {
			return err
		}
	}
	for _, id := range documents {
		if err := covers(id, requestkit.Of(s.Server).ProjectOfArtifact); err != nil {
			return err
		}
	}
	return nil
}

// answerRefusal is err as POST /answers refuses it. No member of its body is a document's text, so a document that is no valid
// one is a stored one.
func answerRefusal(err error) error {
	if errors.Is(err, docs.ErrInvalidMarkdown) || errors.Is(err, pmdoc.ErrBlockPointer) {
		return apicode.Refuse(apicode.DocSchema, "%s", err.Error())
	}
	refusal, refused := errors.AsType[*apicode.Refused](err)
	if !refused {
		return err
	}
	switch refusal.Code {
	case apicode.InvalidMarkdown:
		return apicode.Refuse(apicode.DocSchema, "%s", refusal.Message)
	case apicode.NotFound:
		return apicode.Refuse(apicode.VersionNotFound, "%s", refusal.Message)
	}
	return err
}
