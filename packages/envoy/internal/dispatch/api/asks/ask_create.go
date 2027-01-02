package asks

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	askops "github.com/sjawhar/envoy/dispatchops/asks"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func (h askHandlers) create(ctx context.Context, in *askops.CreateInput) (*askops.CreateAnswer, error) {
	answer, err := (&Server{Server: h.server()}).createAsk(ctx, in)
	if err != nil {
		return nil, createRefusal(err, in.Body.Anchor != nil)
	}
	return answer, nil
}

func (h askHandlers) keptFor(ctx context.Context, request *routing.Request, stored []byte) ([]byte, error) {
	var kept struct {
		IssueKey   string `json:"issue_key"`
		ArtifactID string `json:"artifact_id"`
	}
	if err := json.Unmarshal(stored, &kept); err != nil {
		return nil, fmt.Errorf("read the place of a kept ask: %w", err)
	}
	place := documentPlace(kept.ArtifactID)
	if kept.IssueKey != "" {
		place = issuePlace(kept.IssueKey)
	}
	_, err := (&Server{Server: h.server()}).askSender(ctx, request.Callers, place, "")
	return stored, err
}

func (s *Server) createAsk(ctx context.Context, in *askops.CreateInput) (*askops.CreateAnswer, error) {
	started := s.Clock().Now()
	request, _ := routing.RequestOf(ctx)
	if request.DryRun {
		accesslog.NoteDryRun(ctx)
	}
	place, err := askPlaceOf(in.Body)
	if err != nil {
		return nil, err
	}
	callers := in.Callers()
	sender, err := s.askSender(ctx, callers, place, in.Trees)
	if err != nil {
		return nil, err
	}
	owner, err := s.askOwnerAt(ctx, place)
	if err != nil {
		return nil, err
	}
	writer, err := callers.From(in.Body.Actor)
	if err != nil {
		return nil, err
	}
	sender.Writer = writer.(model.Actor)
	input, asking := askInputOf(in.Body), s.AskRoutes()
	if !request.DryRun {
		created, err := asking.Open(ctx, sender, owner, input, conversationkit.KeepOpenedAsk(core.RecoveryHandle[core.AskRecovery]{}))
		if err != nil {
			return nil, err
		}
		return &askops.CreateAnswer{Status: http.StatusCreated, Body: created}, nil
	}
	if err := asking.MayOpen(ctx, sender, owner, input); err != nil {
		return nil, err
	}
	verdict, err := asking.Compare(ctx, sender, owner, input, started, func(ctx context.Context) (now model.Viewer, refusal, err error) {
		return apiaccess.Of(s.Server).ViewerNowAt(ctx, sender.Caller, callers.StillResolves, place.of, place.path)
	})
	if err != nil {
		return nil, err
	}
	return &askops.CreateAnswer{Status: http.StatusOK, Body: verdict}, nil
}

type askPlace struct {
	of    routing.ProjectPath
	id    string
	path  core.StepPath
	owner core.Owner
}

func issuePlace(key string) askPlace {
	return askPlace{of: routing.ProjectPathIssue, path: core.StepPath{"key": key}, owner: core.IssueOwner(key)}
}

func documentPlace(id string) askPlace {
	return askPlace{of: routing.ProjectPathArtifact, id: id, path: core.StepPath{"id": id}, owner: core.DocumentOwner(id)}
}

func askPlaceOf(body askops.CreateAskBody) (askPlace, error) {
	switch {
	case (body.Issue == "") == (body.Artifact == ""):
		return askPlace{}, apicode.RefuseInput("issue", apicode.InvalidInput,
			"a question stands on an issue or on a document of a project: send one of issue and artifact")
	case body.Issue != "":
		return issuePlace(body.Issue), nil
	}
	return documentPlace(body.Artifact), nil
}

func (s *Server) askSender(ctx context.Context, callers routing.Callers, place askPlace, trees string) (askroutes.Sender, error) {
	admitted, _, err := callers.Admitted()
	if err != nil {
		return askroutes.Sender{}, err
	}
	seen, err := callers.Viewer(ctx)
	if err != nil {
		return askroutes.Sender{}, err
	}
	caller, viewer := admitted.(model.Actor), seen.(model.Viewer)
	if err := s.refuseOtherProject(ctx, place, caller, viewer); err != nil {
		return askroutes.Sender{}, err
	}
	refusal, err := apiaccess.Of(s.Server).UnseenRowRefusal(ctx, place.of, place.path, viewer)
	if err == nil {
		err = refusal
	}
	return askroutes.Sender{Caller: caller, Trees: trees == "1"}, err
}

func (s *Server) refuseOtherProject(ctx context.Context, place askPlace, caller model.Actor, viewer model.Viewer) error {
	tie := core.TieOf(caller)
	if !tie.Tied() {
		return nil
	}
	var project string
	var private bool
	var err error
	if place.of == routing.ProjectPathIssue {
		project, private, err = core.IssueProject(ctx, s.Deps.Store.Pool, *place.owner.IssueKey)
	} else {
		project, private, err = requestkit.Of(s.Server).ProjectOfArtifact(ctx, s.Deps.Store.Pool, place.path)
	}
	if err != nil {
		return err
	}
	if project == "" || access.HidesTarget(ctx, place.id, core.Deref(place.owner.IssueKey)) ||
		!access.CredentialCovers(tie.Credential(viewer, caller.Credential), project, private) {
		return core.OutsideScopeRefusal(tie, false)
	}
	return nil
}

func (s *Server) askOwnerAt(ctx context.Context, place askPlace) (askroutes.Owner, error) {
	owner := place.owner
	if owner.ArtifactID != nil {
		var err error
		if _, owner, err = s.DocumentOwnerOf(ctx, s.Deps.Store.Pool, place.id, core.ApiV2, core.RefusesDeleted); err != nil {
			return askroutes.Owner{}, err
		}
	}
	return conversationkit.Of(s.Server).AskOwner(owner), nil
}

func askInputOf(body askops.CreateAskBody) askroutes.CreateAskInput {
	return askroutes.CreateAskInput{
		Question: body.Question, Options: body.Options, Multiple: &body.Multiple, Urgency: body.Urgency, Anchor: body.Anchor,
		AskedOf: body.AskedOf, Under: body.Under, After: body.After, RespondsTo: body.RespondsTo, Actor: body.Actor,
		Comparison: body.Comparison, Force: body.Force, Unread: body.Unread,
	}
}

func createRefusal(err error, anchored bool) error {
	if takesNoMark, refused := errors.AsType[*docs.ErrQuoteTakesNoMark](err); refused {
		return refuseMember("anchor", takesNoMark.Error())
	}
	if errors.Is(err, docs.ErrInvalidMarkdown) || errors.Is(err, pmdoc.ErrBlockPointer) {
		return apicode.Refuse(apicode.DocSchema, "%s", err.Error())
	}
	refused, coded := errors.AsType[*apicode.Refused](err)
	if !coded {
		if anchored && errors.Is(err, pgx.ErrNoRows) {
			return apicode.Refuse(apicode.ArtifactNotFound, "the anchor's document was not found")
		}
		return err
	}
	switch refused.Code {
	case apicode.InvalidAsk:
		return refuseMember(refused.Input, refused.Message)
	case apicode.InvalidAnchor:
		return refuseMember(cmp.Or(refused.Input, "anchor"), refused.Message)
	case apicode.NotDocument:
		return refuseMember("anchor", "a quote stands in a text document, and this one is a file or an image")
	case apicode.ArtifactLinked:
		return refuseMember("artifact", "the document belongs to an issue: send the issue's key in issue, and an anchor for a place in the document")
	case apicode.ArtifactAgentOwned:
		return refuseMember("artifact", "the document belongs to an agent's conversation, which holds no questions")
	case apicode.AssigneeNotAllowed:
		return refuseMember("asked_of", refused.Message)
	case apicode.UnderInput:
		return apicode.Refuse(apicode.NotFound, "%s", refused.Message)
	case apicode.NotFound:
		if anchored {
			return apicode.Refuse(apicode.ArtifactNotFound, "the anchor's document was not found")
		}
	}
	return err
}

func refuseMember(member, message string) error {
	return apicode.RefuseInput(member, apicode.InvalidInput, "body.%s: %s", member, message)
}
