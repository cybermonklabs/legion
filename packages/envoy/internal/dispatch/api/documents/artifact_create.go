package documents

import (
	"context"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/dispatchops/artifacts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"

	wire "github.com/sjawhar/envoy/dispatchwire/documents"
)

func (h artifactHandlers) create(ctx context.Context, in *artifacts.CreateInput) (*artifacts.CreateOutput, error) {
	s := &Server{Server: h.server()}
	input, err := createdUpload(ctx, in)
	if err != nil {
		return nil, err
	}
	actor, err := in.Callers().From(in.Body.Actor)
	if err != nil {
		return nil, err
	}
	input.Sender = actor.(model.Actor)
	request, _ := routing.RequestOf(ctx)
	r := uploadRequest(ctx, request)
	answer := s.answerUploadV2(r)
	answer.statesToken = true
	stored, err := s.storeUpload(request.Writer(), r, input, uploadTarget(in.Owner()), answer, core.RecoveryHandle[core.UploadRecovery]{})
	if err != nil {
		return nil, err
	}
	return &artifacts.CreateOutput{Body: stored}, nil
}

// createdBefore answers an upload that was stored and whose answer was lost.
func (h artifactHandlers) createdBefore(ctx context.Context, request *routing.Request, stored core.UploadRecovery) (*artifacts.CreateOutput, error) {
	s := &Server{Server: h.server()}
	answer, err := s.ReplayedUploadV2(ctx, uploadRequest(ctx, request), stored)
	if err != nil {
		return nil, err
	}
	return &artifacts.CreateOutput{Body: answer}, nil
}

func uploadRequest(ctx context.Context, request *routing.Request) *http.Request {
	return (&http.Request{Method: http.MethodPost, URL: &url.URL{Path: "/api/v2/artifacts"}, Header: request.Headers}).WithContext(ctx)
}

func uploadTarget(owner routing.DecidedOwner) core.ArtifactTarget {
	switch owner.Of {
	case routing.ProjectPathIssue:
		return core.ArtifactTarget{IssueKey: &owner.ID}
	case routing.ProjectPathProject:
		return core.ArtifactTarget{Project: owner.ID}
	default:
		return core.ArtifactTarget{Session: owner.ID}
	}
}

func createdUpload(ctx context.Context, in *artifacts.CreateInput) (documentkit.ArtifactUploadInput, error) {
	sent := in.Members()
	for _, key := range artifacts.Create.Policy.Owner.Keys {
		if _, named := sent[key.Name]; named {
			return documentkit.ArtifactUploadInput{}, core.InputErrorf(key.Name, apicode.InvalidInput,
				"%s stands in the body: an upload names its one owner in the query", key.Name)
		}
	}
	apiform.WarnLoneCR(ctx, "name", in.Body.Name)
	body := documentkit.JsonArtifactUpload{
		ArtifactUpload: wire.ArtifactUpload{Name: in.Body.Name, Content: in.Body.Content},
		Summary:        in.Body.Summary, Actor: in.Body.Actor, Precondition: in.Body.Precondition, DeleteCount: in.Body.DeleteCount,
	}
	var input documentkit.ArtifactUploadInput
	var err error
	if in.MediaType() == "multipart/form-data" {
		var file *routing.UploadFile
		if in.File.Name != "" {
			file = &in.File
		}
		input, err = FormUploadInput(body, file)
	} else {
		input, err = documentkit.JsonUploadInput(body)
	}
	if err != nil {
		return documentkit.ArtifactUploadInput{}, err
	}
	input.NeedsToken, input.FreeName = true, in.FreeName
	return input, documentkit.FreeNameRefusal(input)
}
