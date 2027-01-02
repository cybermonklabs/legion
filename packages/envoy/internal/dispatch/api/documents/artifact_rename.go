package documents

import (
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type renameArtifactInput struct {
	Name  string       `json:"name" required:"true"`
	Actor *model.Actor `json:"actor,omitempty"`
}

func (s *Server) renameArtifact(w http.ResponseWriter, r *http.Request) {
	var input renameArtifactInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actor, ok := conversationkit.Of(s.Server).CorrectionActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.renameArtifactTo(w, r, actor, input, func(_ pgx.Tx, renamed model.Artifact) (any, error) {
		return core.VisibleArtifactAttribution(r.Context(), renamed), nil
	})
}

func (s *Server) renameArtifactTo(
	w http.ResponseWriter, r *http.Request, actor model.Actor, input renameArtifactInput,
	shape func(tx pgx.Tx, renamed model.Artifact) (any, error),
) {
	name := strings.TrimSpace(input.Name)
	tx, artifact, target, ok := s.beginArtifactWrite(w, r)
	if !ok {
		return
	}
	defer tx.Rollback(r.Context())
	if artifact.Kind != "doc" {
		s.WriteHandlerError(w, r, artifactIsNoDocumentRefusal(artifact))
		return
	}
	if core.IsSpecDocument(artifact) {
		s.WriteHandlerError(w, r, specNameRefusal())
		return
	}
	if name == "" {
		core.WriteError(w, r, apicode.InvalidArtifact, "artifact name is required")
		return
	}
	apiform.WarnLoneCR(r.Context(), "name", input.Name)
	if refusal := documentkit.NewArtifactNameRefusal(name); refusal != nil {
		s.WriteHandlerError(w, r, refusal)
		return
	}
	held, err := documentkit.LookupArtifactByNameOrSlug(r.Context(), tx, target, name)
	switch {
	case err == nil && held.ID != artifact.ID:
		s.WriteHandlerError(w, r, artifactNameTakenRefusal(name, held))
		return
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
		s.WriteHandlerError(w, r, err)
		return
	}
	slug := model.ArtifactSlug(name)
	if role := documentkit.DocumentRole(target, artifact.Kind, slug); role != nil && !core.DocumentPlays(artifact, *role) {
		s.WriteHandlerError(w, r, renameRoleNameRefusal(name, slug, *role))
		return
	}
	if refusal := core.DecisionsAreNodes(target, name); refusal != nil && artifact.Slug != refs.RetiredDecisionsSlug {
		s.WriteHandlerError(w, r, refusal)
		return
	}
	renamed, err := docs.ScanArtifact(tx.QueryRow(r.Context(), `
		with renamed as (update artifacts set name = $2 where id = $1 returning *)
		select `+docs.ArtifactColumns+` from renamed artifacts`+docs.ArtifactDeletionJoin, artifact.ID, name))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := core.LoadArtifactDetails(r.Context(), tx, []*model.Artifact{&renamed}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	event, err := s.AppendEvent(r.Context(), tx, model.ArtifactRenamed.New(
		core.OwnerForArtifact(artifact).Event(actor), actor,
		model.ArtifactRenamedEventPayload{Artifact: renamed, PreviousName: artifact.Name},
	))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer, err := shape(tx, renamed)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.CommitAnswer(w, r, tx, http.StatusOK, answer, event)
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
