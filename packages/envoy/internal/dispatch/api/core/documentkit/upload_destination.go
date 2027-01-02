package documentkit

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func UploadNoTokenRefusal(name string) error {
	return core.Errorf(apicode.PreconditionFailed,
		"%q has no token for an upload to name: send it again naming no token", name)
}

// UploadTokenMissingRefusal refuses an upload under name that names no token of artifact, whose newest version is
// standing.
func UploadTokenMissingRefusal(ctx context.Context, name string, artifact model.Artifact, standing model.Version) error {
	stands := versionThatStands(ctx, artifact, standing)
	if artifact.Kind == "doc" {
		return core.Errorf(apicode.PreconditionRequired,
			"this upload replaces the document %q%s, which may hold later edits, and names no version of it; %s", name, stands, core.UploadAdvice("document"))
	}
	return core.Errorf(apicode.PreconditionRequired,
		"this upload replaces %q%s, and names no version of it; name as precondition {document} the token that GET /api/v2/artifacts/%s/versions?sort=-number&limit=1 answers on its version. "+
			"Only a session whose credential proves its id names none, over a version that it made itself", name, stands, artifact.ID)
}

func versionThatStands(ctx context.Context, artifact model.Artifact, standing model.Version) string {
	if standing.Number == 0 {
		return ""
	}
	var authors []string
	for _, author := range core.VisibleVersionAuthors(ctx, artifact.Project, standing.Authors) {
		authors = append(authors, docs.ActorRef(author))
	}
	by := ""
	if len(authors) > 0 {
		by = " by " + strings.Join(authors, " and ")
	}
	return fmt.Sprintf(" at version %d, written%s at %s", standing.Number, by, standing.CreatedAt.UTC().Format(time.RFC3339))
}

// FreeNameRefusal refuses an upload that asks for a free name and names the token of what it replaces.
func FreeNameRefusal(input ArtifactUploadInput) error {
	if !input.FreeName || input.Precondition == nil {
		return nil
	}
	return core.InputErrorf("free_name", apicode.InvalidInput,
		"free_name=true stores the upload as a new artifact, which replaces nothing, and precondition names what an upload replaces: send one of the two")
}

// FreeUploadName is the first name that an upload of kind, sent as name, can take as a new artifact of target: name
// itself, or else name with -2, -3 and so on before its extension. No artifact of target holds it or its slug, as its
// name or as its slug, a deleted artifact included. A name that Dispatch keeps for a document of its own is refused as
// an upload under that name is.
func FreeUploadName(ctx context.Context, q core.Queryer, target core.ArtifactTarget, name, kind string) (string, error) {
	if refusal := core.DecisionsAreNodes(target, name); refusal != nil {
		return "", refusal
	}
	if refusal := FileUnderRoleNameRefusal(target, kind, name, nil, model.ArtifactSlug(name)); refusal != nil {
		return "", refusal
	}
	where, owner := target.Owned()
	rows, err := q.Query(ctx, `select held from artifacts cross join lateral (values (name), (slug)) names(held) where `+where, owner)
	if err != nil {
		return "", fmt.Errorf("read the names that the owner of an upload holds: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", fmt.Errorf("read the names that the owner of an upload holds: %w", err)
	}
	held := make(map[string]bool, len(names))
	for _, taken := range names {
		held[taken] = true
	}
	stem, extension := name, ""
	if dot := strings.LastIndexByte(name, '.'); dot > 0 {
		stem, extension = name[:dot], name[dot:]
	}
	free := name
	for number := 2; held[free] || held[model.ArtifactSlug(free)]; number++ {
		free = fmt.Sprintf("%s-%d%s", stem, number, extension)
	}
	return free, nil
}

type UploadDestination struct {
	Name      string         `json:"-" dispatch:"private"`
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
	if input.FreeName {
		if input.Name, err = FreeUploadName(ctx, tx, target, input.Name, kind); err != nil {
			return UploadDestination{}, err
		}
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
	destination.Name, destination.Project, destination.IssueStatus = input.Name, project, issueStatus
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
