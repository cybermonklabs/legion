package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type renameArtifactInput struct {
	Name  string       `json:"name" required:"true"`
	Actor *model.Actor `json:"actor,omitempty"`
}

func (s *server) renameArtifact(w http.ResponseWriter, r *http.Request) {
	var input renameArtifactInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor, ok := s.correctionActor(w, r, input.Actor)
	if !ok {
		return
	}
	renamed, ok := s.renameArtifactTo(w, r, actor, input)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, renamed)
}

func (s *server) renameArtifactTo(w http.ResponseWriter, r *http.Request, actor model.Actor, input renameArtifactInput) (model.Artifact, bool) {
	name := strings.TrimSpace(input.Name)
	tx, artifact, target, ok := s.beginArtifactWrite(w, r)
	if !ok {
		return model.Artifact{}, false
	}
	defer tx.Rollback(r.Context())
	if artifact.Kind != "doc" {
		s.writeHandlerError(w, r, artifactIsNoDocumentRefusal(artifact))
		return model.Artifact{}, false
	}
	if isSpecDocument(artifact) {
		s.writeHandlerError(w, r, specNameRefusal())
		return model.Artifact{}, false
	}
	if name == "" {
		writeError(w, r, apicode.InvalidArtifact, "artifact name is required")
		return model.Artifact{}, false
	}
	warnOfALoneCR(r, "name", input.Name)
	if refusal := newArtifactNameRefusal(name); refusal != nil {
		s.writeHandlerError(w, r, refusal)
		return model.Artifact{}, false
	}
	held, err := lookupArtifactByNameOrSlug(r.Context(), tx, target, name)
	switch {
	case err == nil && held.ID != artifact.ID:
		s.writeHandlerError(w, r, artifactNameTakenRefusal(name, held))
		return model.Artifact{}, false
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
		s.writeHandlerError(w, r, err)
		return model.Artifact{}, false
	}
	slug := model.ArtifactSlug(name)
	if role := documentRole(target, artifact.Kind, slug); role != nil && !documentPlays(artifact, *role) {
		s.writeHandlerError(w, r, renameRoleNameRefusal(name, slug, *role))
		return model.Artifact{}, false
	}
	if refusal := decisionsAreNodes(target, name); refusal != nil && artifact.Slug != refs.RetiredDecisionsSlug {
		s.writeHandlerError(w, r, refusal)
		return model.Artifact{}, false
	}
	renamed, err := docs.ScanArtifact(tx.QueryRow(r.Context(), `
		with renamed as (update artifacts set name = $2 where id = $1 returning *)
		select `+docs.ArtifactColumns+` from renamed artifacts`+docs.ArtifactDeletionJoin, artifact.ID, name))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Artifact{}, false
	}
	if err := loadArtifactDetails(r.Context(), tx, []*model.Artifact{&renamed}); err != nil {
		s.writeHandlerError(w, r, err)
		return model.Artifact{}, false
	}
	event, err := s.appendEvent(r.Context(), tx, ownerForArtifact(artifact).event(
		"artifact.renamed", actor, map[string]any{"artifact": renamed, "previous_name": artifact.Name},
	))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Artifact{}, false
	}
	m := goingMutation(r.Context())
	if err := m.keepRecord(r.Context(), tx, artifact.ID, goingRecordValue("name", artifact.Name),
		goingRecordValue("name", renamed.Name), http.StatusOK); err != nil {
		s.writeHandlerError(w, r, err)
		return model.Artifact{}, false
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return model.Artifact{}, false
	}
	s.publish(r.Context(), event)
	return renamed, true
}

func artifactNameTakenRefusal(name string, artifact model.Artifact) error {
	return errorf(apicode.ArtifactNameTaken,
		"%q names artifact %s (%s) of this owner; a document's name is its own here: give it another name",
		name, artifact.Slug, artifact.Name)
}

func renameRoleNameRefusal(name, slug, role string) error {
	return errorf(apicode.ArtifactRoleName,
		"%q gives the slug %s, the slug of the issue's %s document, which this document is not; give it another name",
		name, slug, role)
}

func specNameRefusal() error {
	return errorf(apicode.ArtifactPrimary,
		"this document is the issue's spec, and its name is how the spec is written whole; the spec's name does not change")
}

func artifactIsNoDocumentRefusal(artifact model.Artifact) error {
	return errorf(apicode.ArtifactKindMismatch,
		"artifact %s (%s) is a %s; only a document's name changes",
		artifact.Slug, artifact.Name, artifact.Kind)
}
