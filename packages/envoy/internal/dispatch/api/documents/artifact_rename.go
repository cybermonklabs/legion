package documents

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (s *Server) renameArtifact(w http.ResponseWriter, r *http.Request) {
	var input documents.RenameArtifactInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actor, ok := conversationkit.Of(s.Server).CorrectionActor(w, r, input.Actor)
	if !ok {
		return
	}
	renamed, err := s.renameArtifactTo(r.Context(), r.PathValue("id"), actor, input.Name)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.VisibleArtifactAttribution(r.Context(), renamed))
}

func (s *Server) renameArtifactTo(ctx context.Context, id string, actor model.Actor, sent string) (model.Artifact, error) {
	name := strings.TrimSpace(sent)
	tx, artifact, target, err := s.beginArtifactWrite(ctx, id)
	if err != nil {
		return model.Artifact{}, err
	}
	defer tx.Rollback(ctx)
	if artifact.Kind != "doc" {
		return model.Artifact{}, artifactIsNoDocumentRefusal(artifact)
	}
	if core.IsSpecDocument(artifact) {
		return model.Artifact{}, specNameRefusal()
	}
	if name == "" {
		return model.Artifact{}, apicode.Refuse(apicode.InvalidArtifact, "artifact name is required")
	}
	apiform.WarnLoneCR(ctx, "name", sent)
	if refusal := documentkit.NewArtifactNameRefusal(name); refusal != nil {
		return model.Artifact{}, refusal
	}
	held, err := documentkit.LookupArtifactByNameOrSlug(ctx, tx, target, name)
	switch {
	case err == nil && held.ID != artifact.ID:
		return model.Artifact{}, artifactNameTakenRefusal(name, held)
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
		return model.Artifact{}, err
	}
	slug := model.ArtifactSlug(name)
	if role := documentkit.DocumentRole(target, artifact.Kind, slug); role != nil && !core.DocumentPlays(artifact, *role) {
		return model.Artifact{}, renameRoleNameRefusal(name, slug, *role)
	}
	if refusal := core.DecisionsAreNodes(target, name); refusal != nil && artifact.Slug != refs.RetiredDecisionsSlug {
		return model.Artifact{}, refusal
	}
	renamed, err := docs.ScanArtifact(tx.QueryRow(ctx, `
		with renamed as (update artifacts set name = $2 where id = $1 returning *)
		select `+docs.ArtifactColumns+` from renamed artifacts`+docs.ArtifactDeletionJoin, artifact.ID, name))
	if err != nil {
		return model.Artifact{}, err
	}
	if err := core.LoadArtifactDetails(ctx, tx, []*model.Artifact{&renamed}); err != nil {
		return model.Artifact{}, err
	}
	event, err := s.AppendEvent(ctx, tx, model.ArtifactRenamed.New(
		core.OwnerForArtifact(artifact).Event(actor), actor,
		model.ArtifactRenamedEventPayload{Artifact: renamed, PreviousName: artifact.Name},
	))
	if err != nil {
		return model.Artifact{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.Artifact{}, err
	}
	s.Publish(ctx, event)
	return renamed, nil
}

func artifactNameTakenRefusal(name string, artifact model.Artifact) error {
	return core.Errorf(apicode.ArtifactNameTaken,
		"%q names artifact %s (%s) of this owner; a document's name is its own here: give it another name",
		name, artifact.Slug, artifact.Name)
}

func renameRoleNameRefusal(name, slug, role string) error {
	return core.Errorf(apicode.ArtifactRoleName,
		"%q gives the slug %s, the slug of the issue's %s document, which this document is not; give it another name",
		name, slug, role)
}

func specNameRefusal() error {
	return core.Errorf(apicode.ArtifactPrimary,
		"this document is the issue's spec, and its name is how the spec is written whole; the spec's name does not change")
}

func artifactIsNoDocumentRefusal(artifact model.Artifact) error {
	return core.Errorf(apicode.ArtifactKindMismatch,
		"artifact %s (%s) is a %s; only a document's name changes",
		artifact.Slug, artifact.Name, artifact.Kind)
}
