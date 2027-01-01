package documentkit

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func UploadNoTokenRefusal(name string) error {
	return core.Errorf(apicode.PreconditionFailed,
		"%q has no token for an upload to name: send it again naming no token", name)
}

type UploadDestination struct {
	Artifact  model.Artifact `json:"-" dispatch:"private"`
	Created   bool           `json:"-" dispatch:"private"`
	Converted bool           `json:"-" dispatch:"private"`
	Slug      string         `json:"-" dispatch:"private"`
	Role      *string        `json:"-" dispatch:"private"`

	Project, IssueStatus *string `json:"-" dispatch:"private"`
}

func (s *Server) LockUploadDestination(ctx context.Context, tx pgx.Tx, target core.ArtifactTarget, input ArtifactUploadInput, kind, newDocument string) (UploadDestination, error) {
	var issueStatus, project *string
	var err error
	switch {
	case target.Session != "":
		err = lockAgentArtifacts(ctx, tx, target.Session)
	case target.IssueKey != nil:
		if issueStatus, err = s.RequireOpenOwnerStatus(ctx, tx, core.IssueOwner(*target.IssueKey)); err == nil {
			project = new(string)
			*project, err = issues.ProjectOf(ctx, tx, *target.IssueKey)
		}
	default:
		var loaded model.Project
		if loaded, err = s.LoadProject(ctx, tx, target.Project); err == nil {
			project = &loaded.Key
			err = docs.LockProjectArtifacts(ctx, tx, loaded.Key)
		}
	}
	if err != nil {
		return UploadDestination{}, err
	}
	destination, err := s.UploadDestinationOf(ctx, tx, target, input.Name, kind)
	if err != nil {
		return UploadDestination{}, err
	}
	if input.Blank {
		if refusal := BlankUploadRefusal(destination, input.Name, kind); refusal != nil {
			return UploadDestination{}, refusal
		}
	}
	if target.IssueKey == nil && target.Session == "" {
		if destination.Created {
			destination.Artifact.ID = newDocument
			err = store.LockOwner(ctx, tx, store.ArtifactOwner(destination.Artifact.ID))
		} else if err = s.RequireOpenOwner(ctx, tx, core.OwnerForArtifact(destination.Artifact)); err == nil {
			err = RefuseRetiredUnderOwnerLock(ctx, tx, destination.Artifact, input.Name)
		}
		if err != nil {
			return UploadDestination{}, err
		}
	}
	if err := FirstUploadTokenRefusal(destination, input.Name, input.Precondition); err != nil {
		return UploadDestination{}, err
	}
	destination.Project, destination.IssueStatus = project, issueStatus
	return destination, nil
}

func (destination UploadDestination) Uploaded(target core.ArtifactTarget, kind string) model.Artifact {
	artifact := destination.Artifact
	if destination.Created {
		artifact = model.Artifact{IssueKey: target.IssueKey, Slug: destination.Slug, Project: core.LegionProjectOf(target.RefPrefix())}
	}
	artifact.Kind = kind
	if destination.Role != nil {
		artifact.Role = *destination.Role
	}
	return artifact
}

func (s *Server) UploadDestinationOf(ctx context.Context, q core.Queryer, target core.ArtifactTarget, name, kind string) (UploadDestination, error) {
	artifact, err := LookupArtifactByNameOrSlug(ctx, q, target, name)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if refusal := NewArtifactNameRefusal(name); refusal != nil {
			return UploadDestination{}, refusal
		}
		if refusal := core.DecisionsAreNodes(target, name); refusal != nil {
			return UploadDestination{}, refusal
		}
		slug, err := s.NextArtifactSlug(ctx, q, target, name)
		if err != nil {
			return UploadDestination{}, err
		}
		if refusal := FileUnderRoleNameRefusal(target, kind, name, nil, slug); refusal != nil {
			return UploadDestination{}, refusal
		}
		if refusal := NewArtifactKeyRefusal(target, slug); refusal != nil {
			return UploadDestination{}, refusal
		}
		return UploadDestination{Created: true, Slug: slug, Role: DocumentRole(target, kind, slug)}, nil
	case err != nil:
		return UploadDestination{}, err
	}
	if refusal := core.ArtifactDeletedError(artifact); refusal != nil {
		return UploadDestination{}, refusal
	}
	if refusal := FileUnderRoleNameRefusal(target, kind, name, &artifact, ""); refusal != nil {
		return UploadDestination{}, refusal
	}
	if artifact.Retired {
		return UploadDestination{}, ReadRetiredDocumentRefusal(ctx, q, artifact, name)
	}
	if artifact.Kind == kind {
		return UploadDestination{Artifact: artifact}, nil
	}
	role := DocumentRole(target, kind, artifact.Slug)
	if role == nil {
		return UploadDestination{}, ArtifactKindMismatch(name, artifact, kind)
	}
	return UploadDestination{Artifact: artifact, Converted: true, Role: role}, nil
}

func BlankUploadRefusal(destination UploadDestination, name, kind string) error {
	switch {
	case destination.Created && destination.Role != nil:
		return createRoleNameRefusal(name, destination.Slug, *destination.Role)
	case destination.Created:
		return nil
	case destination.Converted:
		return ArtifactKindMismatch(name, destination.Artifact, kind)
	}
	return blankWriteToADocumentThatExists(name, destination.Artifact)
}

func FirstUploadTokenRefusal(destination UploadDestination, name string, precondition *model.EditPrecondition) error {
	if (destination.Created || destination.Converted) && precondition != nil {
		return UploadNoTokenRefusal(name)
	}
	return nil
}
