package documentkit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fold"
)

type artifactLookup func(ctx context.Context, q core.Queryer, id string) (model.Artifact, error)

type artifactSlugLookup func(ctx context.Context, q core.Queryer, target core.ArtifactTarget, slug string) (model.Artifact, error)

func (s *Server) LoadArtifactForRequest(ctx context.Context, q core.Queryer, r *http.Request) (model.Artifact, error) {
	return core.LiveArtifact(s.artifactForRequest(ctx, q, r, s.LoadArtifactAtSlug, s.LoadArtifact,
		func(matched model.Artifact) (model.Artifact, error) { return s.LoadArtifact(ctx, q, matched.ID) }))
}

// LoadArtifactRowForRequest is LoadArtifactForRequest with no version and no approval read.
func (s *Server) LoadArtifactRowForRequest(ctx context.Context, q core.Queryer, r *http.Request) (model.Artifact, error) {
	return core.LiveArtifact(s.artifactForRequest(ctx, q, r, LoadArtifactRowAtSlug, core.LoadArtifactRowByID, MatchedArtifactRow))
}

func MatchedArtifactRow(matched model.Artifact) (model.Artifact, error) { return matched, nil }

func (s *Server) artifactForRequest(
	ctx context.Context,
	q core.Queryer,
	r *http.Request,
	bySlug artifactSlugLookup,
	byID artifactLookup,
	onMatch func(matched model.Artifact) (model.Artifact, error),
) (model.Artifact, error) {
	if r.PathValue("session_id") != "" {
		return s.loadAgentArtifact(ctx, q, r, bySlug)
	}
	var owner routing.DocumentOwnerKind
	if route, mounted := core.MountedRoute(r.Context()); mounted {
		owner = route.DocumentOwner
	}
	return s.DocumentOfPath(ctx, q, r, owner, r.Pattern, bySlug, byID, onMatch)
}

func (s *Server) DocumentOfPath(
	ctx context.Context,
	q core.Queryer,
	path core.PathValues,
	owner routing.DocumentOwnerKind,
	pattern string,
	bySlug artifactSlugLookup,
	byID artifactLookup,
	onMatch func(matched model.Artifact) (model.Artifact, error),
) (model.Artifact, error) {
	key := path.PathValue("key")
	if key == "" {
		return byID(ctx, q, path.PathValue("id"))
	}
	var target core.ArtifactTarget
	switch owner {
	case routing.DocumentOwnerIssue:
		target = core.ArtifactTarget{IssueKey: &key}
	case routing.DocumentOwnerProject:
		target = core.ArtifactTarget{Project: key}
	default:
		return model.Artifact{}, fmt.Errorf("%s reads a document by its path's {key} and the row names no owner of its documents (routeRow.DocumentOwner)", pattern)
	}
	return ResolveDocumentReferenceMatch(ctx, s.Server, q, target, path.PathValue("slug"),
		func(slug string) (model.Artifact, error) { return bySlug(ctx, q, target, slug) },
		onMatch,
	)
}

const documentHintLimit = 8

func ResolveDocumentReferenceMatch[T any](
	ctx context.Context,
	s *core.Server,
	q core.Queryer,
	target core.ArtifactTarget,
	reference string,
	bySlug func(slug string) (T, error),
	onMatch func(matched model.Artifact) (T, error),
) (T, error) {
	found, err := bySlug(reference)
	if err == nil || !IsArtifactNotFound(err) {
		return found, err
	}
	var none T
	documents, listErr := Of(s).LoadDocumentReferences(ctx, q, target)
	if listErr != nil {
		return none, listErr
	}
	matches := make([]model.Artifact, 0, 1)
	for index := range documents {
		if documents[index].Name == reference {
			matches = append(matches, documents[index])
		}
	}
	switch len(matches) {
	case 0:
		return none, documentReferenceError(core.ContextAPIVersion(ctx), target, reference, documents)
	case 1:
		return onMatch(matches[0])
	default:
		return none, ambiguousDocumentReferenceError(target, reference, matches)
	}
}

func IsArtifactNotFound(err error) bool {
	var apiErr *apicode.Refused
	return errors.As(err, &apiErr) && apiErr.Code == apicode.ArtifactNotFound
}

const (
	issueDocumentReferencesSQL = `
		select ` + docs.ArtifactColumns + `
		from artifacts` + docs.ArtifactDeletionJoin + ` where issue_key = $1 and kind = 'doc' and not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id) order by created_at, id`
	projectDocumentReferencesSQL = `
			select ` + docs.ArtifactColumns + `
			from artifacts` + docs.ArtifactDeletionJoin + ` where project_key = $1 and issue_key is null and session_id is null and kind = 'doc' and not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id) order by created_at, id`
)

func (s *Server) LoadDocumentReferences(ctx context.Context, q core.Queryer, target core.ArtifactTarget) ([]model.Artifact, error) {
	var rows pgx.Rows
	var err error
	if target.IssueKey != nil {
		rows, err = q.Query(ctx, issueDocumentReferencesSQL, *target.IssueKey)
	} else {
		rows, err = q.Query(ctx, projectDocumentReferencesSQL, target.Project)
	}
	if err != nil {
		return nil, err
	}
	documents, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Artifact, error) {
		return docs.ScanArtifact(row)
	})
	if err != nil {
		return nil, err
	}
	return documents, nil
}

func documentReferenceError(version core.ApiVersion, target core.ArtifactTarget, reference string, documents []model.Artifact) error {
	scope := "this project's"
	everyDocument := "/api/v1/projects/" + target.Project + "/artifacts?unlinked=true"
	if version == core.ApiV2 {
		everyDocument = "/api/v2/projects/" + target.Project + "/artifacts?issue=none"
	}
	if target.IssueKey != nil {
		scope = "this issue's"
		everyDocument = core.VersionPrefix(version) + "/issues/" + *target.IssueKey + "/artifacts"
	}
	if len(documents) <= documentHintLimit {
		return core.Errorf(
			apicode.ArtifactNotFound,
			`document %q not found by slug; %s documents: %s`,
			reference,
			scope,
			documentReferenceLabels(documents),
		)
	}
	return core.Errorf(
		apicode.ArtifactNotFound,
		`document %q not found by slug; %s %d documents include: %s; GET %s lists them all`,
		reference,
		scope,
		len(documents),
		documentReferenceLabels(documentsNearest(reference, documents)),
		everyDocument,
	)
}

func documentsNearest(reference string, documents []model.Artifact) []model.Artifact {
	type ranked struct {
		document model.Artifact
		index    int
		distance int
		near     bool
	}
	rankedDocuments := make([]ranked, len(documents))
	for index, document := range documents {
		distance, near := documentCloseness(reference, document.Slug, document.Name)
		rankedDocuments[index] = ranked{document: document, index: index, distance: distance, near: near}
	}
	slices.SortStableFunc(rankedDocuments, func(a, b ranked) int {
		if a.near != b.near {
			if a.near {
				return -1
			}
			return 1
		}
		if a.near && a.distance != b.distance {
			return a.distance - b.distance
		}
		return b.index - a.index
	})
	ordered := make([]model.Artifact, len(rankedDocuments))
	for index, document := range rankedDocuments {
		ordered[index] = document.document
	}
	return ordered
}

func documentCloseness(reference, slug, name string) (int, bool) {
	wanted := []rune(fold.ASCII(reference))
	limit := max(2, len(wanted)/3)
	distance := -1
	for _, candidate := range []string{slug, name} {
		label := []rune(fold.ASCII(candidate))
		edits := boundedEditDistance(wanted, label, limit)
		if (len(wanted) >= 4 && strings.Contains(string(label), string(wanted))) ||
			(len(label) >= 4 && strings.Contains(string(wanted), string(label))) {
			edits = max(len(label)-len(wanted), len(wanted)-len(label))
		} else if edits > limit {
			continue
		}
		if distance < 0 || edits < distance {
			distance = edits
		}
	}
	if distance < 0 {
		return limit + 1, false
	}
	return distance, true
}

func boundedEditDistance(a, b []rune, limit int) int {
	if len(a)-len(b) > limit || len(b)-len(a) > limit {
		return limit + 1
	}
	previous := make([]int, len(b)+1)
	current := make([]int, len(b)+1)
	for j := range previous {
		previous[j] = j
	}
	for i := 1; i <= len(a); i++ {
		current[0] = i
		smallest := current[0]
		for j := 1; j <= len(b); j++ {
			substitution := previous[j-1]
			if a[i-1] != b[j-1] {
				substitution++
			}
			current[j] = min(previous[j]+1, current[j-1]+1, substitution)
			smallest = min(smallest, current[j])
		}
		if smallest > limit {
			return limit + 1
		}
		previous, current = current, previous
	}
	return min(previous[len(b)], limit+1)
}

func ambiguousDocumentReferenceError(target core.ArtifactTarget, reference string, documents []model.Artifact) error {
	scope := "project"
	if target.IssueKey != nil {
		scope = "issue"
	}
	return core.Errorf(
		apicode.ArtifactReferenceAmbiguous,
		`%q names %d documents on this %s; use a slug: %s`,
		reference,
		len(documents),
		scope,
		documentReferenceLabels(documents),
	)
}

func documentReferenceLabels(documents []model.Artifact) string {
	labels := make([]string, 0, min(len(documents), documentHintLimit))
	for index, artifact := range documents {
		if index == documentHintLimit {
			break
		}
		labels = append(labels, fmt.Sprintf("%s (%s)", artifact.Slug, artifact.Name))
	}
	if len(labels) == 0 {
		return "none"
	}
	return strings.Join(labels, ", ")
}

const artifactAtSlugSelect = `
		select ` + docs.ArtifactColumns + `
		from artifacts` + docs.ArtifactDeletionJoin + ` where `

func (s *Server) LoadArtifactAtSlug(ctx context.Context, q core.Queryer, target core.ArtifactTarget, slug string) (model.Artifact, error) {
	artifact, err := LoadArtifactRowAtSlug(ctx, q, target, slug)
	if err != nil {
		return model.Artifact{}, err
	}
	if err := core.LoadArtifactDetails(ctx, q, []*model.Artifact{&artifact}); err != nil {
		return model.Artifact{}, err
	}
	return artifact, nil
}

func LoadArtifactRowAtSlug(ctx context.Context, q core.Queryer, target core.ArtifactTarget, slug string) (model.Artifact, error) {
	where, args := target.AtSlug(slug)
	return core.ScanArtifactOrNotFound(q.QueryRow(ctx, artifactAtSlugSelect+where, args...))
}

func LoadLiveArtifactRowByID(ctx context.Context, q core.Queryer, id string) (model.Artifact, error) {
	return core.LiveArtifact(core.LoadArtifactRowByID(ctx, q, id))
}

func LookupArtifactByNameOrSlug(ctx context.Context, q core.Queryer, target core.ArtifactTarget, name string) (model.Artifact, error) {
	where, owner := target.Owned()
	return docs.ScanArtifact(q.QueryRow(ctx, `select `+docs.ArtifactColumns+` from artifacts`+docs.ArtifactDeletionJoin+` where `+where+` and $2 in (name, slug)
		order by slug = $2 desc, created_at, id limit 1`, owner, name))
}
