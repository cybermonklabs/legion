package documentkit

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	MaxNewArtifactKeyBytes = 512
)

// ErrNewArtifactPastBound is the cause of the refusal of a new artifact's name, or of the reference
// key it gives, past its bound: a caller that answers the refusal with the code of its case tells
// it apart from the other INVALID_ARTIFACT refusals.
var ErrNewArtifactPastBound = errors.New("a new artifact's name or reference key past its bound")

func DocumentRole(target core.ArtifactTarget, kind, slug string) *string {
	if target.IssueKey == nil || kind != "doc" {
		return nil
	}
	if role := model.RoleOfDocumentSlug(slug); role != "" {
		return &role
	}
	return nil
}

func DocumentRoleOf(artifact model.Artifact) string {
	for role := range model.RoleDocumentSlugs {
		if core.DocumentPlays(artifact, role) {
			return role
		}
	}
	return ""
}

func ReadRetiredDocumentRefusal(ctx context.Context, q core.Queryer, artifact model.Artifact, name string) error {
	return core.RetiredDocumentRefusal(artifact, name, func() (int, error) {
		return SettledVersionNumber(ctx, q, artifact.ID)
	})
}

func RefuseRetiredUnderOwnerLock(ctx context.Context, tx pgx.Tx, artifact model.Artifact, name string) error {
	var retired bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from artifact_retirements r where r.artifact_id = $1)`, artifact.ID).Scan(&retired); err != nil {
		return fmt.Errorf("read whether the document is retired: %w", err)
	}
	if !retired {
		return nil
	}
	return ReadRetiredDocumentRefusal(ctx, tx, artifact, name)
}

func ArtifactKindMismatch(name string, artifact model.Artifact, kind string) error {
	return core.Errorf(apicode.ArtifactKindMismatch,
		"%q names artifact %s (%s), whose kind is %s; this upload's kind is %s, so it cannot be its next version: give it another name",
		name, artifact.Slug, artifact.Name, artifact.Kind, kind)
}

func blankWriteToADocumentThatExists(name string, artifact model.Artifact) error {
	return core.Errorf(apicode.ArtifactInput,
		"%q names artifact %s (%s), which exists; a write with no content makes no document and writes no version: edit it with dispatch doc-edit, or give the new document another name",
		name, artifact.Slug, artifact.Name)
}

func createRoleNameRefusal(name, slug, role string) error {
	return core.Errorf(apicode.ArtifactRoleName,
		"%q gives the slug %s, the slug of the issue's %s document, which Dispatch makes itself; give this document another name",
		name, slug, role)
}

// A caller asks for this refusal before it compares kinds: only this one says how to send the text as Markdown.
func FileUnderRoleNameRefusal(target core.ArtifactTarget, kind, name string, found *model.Artifact, minted string) error {
	if target.IssueKey == nil || kind == "doc" {
		return nil
	}
	slug, role := minted, ""
	if found != nil {
		slug, role = found.Slug, DocumentRoleOf(*found)
	} else if played := DocumentRole(target, "doc", minted); played != nil {
		role = *played
	}
	if role == "" {
		return nil
	}
	document := role + ".md"
	return core.Errorf(apicode.ArtifactRoleName,
		"%q names the issue's %s document (%s), which holds Markdown: upload it as text/markdown (save it as %s and send it with dispatch artifact --name %s --path %s: its name and its path both end in .md, so every dispatch release sends it as Markdown), or give this file another name",
		name, role, slug, document, document, document)
}

func NewArtifactNameRefusal(name string) error {
	if len(name) <= core.MaxNewArtifactNameBytes {
		return nil
	}
	refusal := core.Errorf(apicode.InvalidArtifact,
		"artifact name is %d bytes, past the %d bytes a new artifact's name may hold; give it a shorter name",
		len(name), core.MaxNewArtifactNameBytes)
	refusal.Cause = ErrNewArtifactPastBound
	return refusal
}

func NewArtifactKeyRefusal(target core.ArtifactTarget, slug string) error {
	key := len(target.RefPrefix()) + 1 + len(slug)
	if key <= MaxNewArtifactKeyBytes {
		return nil
	}
	refusal := core.Errorf(apicode.InvalidArtifact,
		"the reference key `%s/<slug>` this name gives a new artifact is %d bytes, past the %d bytes a new artifact's reference key may hold; give it a shorter name",
		target.RefPrefix(), key, MaxNewArtifactKeyBytes)
	refusal.Cause = ErrNewArtifactPastBound
	return refusal
}

func (s *Server) NextArtifactSlug(ctx context.Context, q core.Queryer, target core.ArtifactTarget, name string) (string, error) {
	return s.nextPlannedArtifactSlug(ctx, q, target, name, nil)
}

// nextPlannedArtifactSlug is the slug a new artifact named name gets once the planned uploads of the
// same request are stored: their slugs are taken as a stored artifact's are.
func (s *Server) nextPlannedArtifactSlug(ctx context.Context, q core.Queryer, target core.ArtifactTarget, name string, planned PlannedArtifacts) (string, error) {
	base := model.ArtifactSlug(name)
	for suffix := 1; ; suffix++ {
		candidate := base
		if suffix > 1 {
			candidate = fmt.Sprintf("%s-%d", base, suffix)
		}
		if _, held := planned[candidate]; held {
			continue
		}
		var taken bool
		if err := q.QueryRow(ctx, `select exists(select 1 from artifacts where ref_key = $1)`, target.RefPrefix()+"/"+candidate).Scan(&taken); err != nil {
			return "", err
		}
		if !taken {
			return candidate, nil
		}
	}
}
