package documents

import (
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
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
	renamed, ok := s.renameArtifactTo(w, r, actor, input)
	if !ok {
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.VisibleArtifactAttribution(r.Context(), renamed))
}

func (s *Server) renameArtifactTo(w http.ResponseWriter, r *http.Request, actor model.Actor, input renameArtifactInput) (model.Artifact, bool) {
	name := strings.TrimSpace(input.Name)
	tx, artifact, target, ok := s.beginArtifactWrite(w, r)
	if !ok {
		return model.Artifact{}, false
	}
	defer tx.Rollback(r.Context())
	if artifact.Kind != "doc" {
		s.WriteHandlerError(w, r, artifactIsNoDocumentRefusal(artifact))
		return model.Artifact{}, false
	}
	if core.IsSpecDocument(artifact) {
		s.WriteHandlerError(w, r, specNameRefusal())
		return model.Artifact{}, false
	}
	if name == "" {
		core.WriteError(w, r, apicode.InvalidArtifact, "artifact name is required")
		return model.Artifact{}, false
	}
	apiform.WarnLoneCR(r.Context(), "name", input.Name)
	if refusal := documentkit.NewArtifactNameRefusal(name); refusal != nil {
		s.WriteHandlerError(w, r, refusal)
		return model.Artifact{}, false
	}
	held, err := documentkit.LookupArtifactByNameOrSlug(r.Context(), tx, target, name)
	switch {
	case err == nil && held.ID != artifact.ID:
		s.WriteHandlerError(w, r, artifactNameTakenRefusal(name, held))
		return model.Artifact{}, false
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
		s.WriteHandlerError(w, r, err)
		return model.Artifact{}, false
	}
	slug := model.ArtifactSlug(name)
	if role := documentkit.DocumentRole(target, artifact.Kind, slug); role != nil && !core.DocumentPlays(artifact, *role) {
		s.WriteHandlerError(w, r, renameRoleNameRefusal(name, slug, *role))
		return model.Artifact{}, false
	}
	if refusal := core.DecisionsAreNodes(target, name); refusal != nil && artifact.Slug != refs.RetiredDecisionsSlug {
		s.WriteHandlerError(w, r, refusal)
		return model.Artifact{}, false
	}
	renamed, err := docs.ScanArtifact(tx.QueryRow(r.Context(), `
		with renamed as (update artifacts set name = $2 where id = $1 returning *)
		select `+docs.ArtifactColumns+` from renamed artifacts`+docs.ArtifactDeletionJoin, artifact.ID, name))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Artifact{}, false
	}
	if err := core.LoadArtifactDetails(r.Context(), tx, []*model.Artifact{&renamed}); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Artifact{}, false
	}
	event, err := s.AppendEvent(r.Context(), tx, model.ArtifactRenamed.New(
		core.OwnerForArtifact(artifact).Event(actor), actor,
		model.ArtifactRenamedEventPayload{Artifact: renamed, PreviousName: artifact.Name},
	))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Artifact{}, false
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Artifact{}, false
	}
	s.Publish(r.Context(), event)
	return renamed, true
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
