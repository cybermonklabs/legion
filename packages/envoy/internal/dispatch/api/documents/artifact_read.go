package documents

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type artifactReadV2Query struct {
	core.AsOfQuery `dispatch:"private"`
	Version        *int     `query:"version" min:"1" max:"2147483647"`
	Include        []string `query:"include,comma" enum:"text,blocks,task_identities"`
}

func (query artifactReadV2Query) includes(part string) bool {
	return slices.Contains(query.Include, part)
}

// ArtifactReadV2 is one artifact as GET /api/v2/artifacts/{id} answers it: its row, and the version
// that the request asks for.
type ArtifactReadV2 struct {
	documentkit.ArtifactV2
	SelectedVersion *model.Version `json:"selected_version,omitempty"`
}

func (query artifactReadV2Query) declareReadBound(w http.ResponseWriter, r *http.Request) {
	switch {
	case query.Version != nil:
		if !core.DeclareReadBoundAtCut(w, r, artifactVersionReadBound) {
			httpanswer.DeclareReadBound(w, artifactVersionReadBound)
		}
	case query.includes("text") || query.includes("blocks"):
		core.DeclareReadBoundAtCut(w, r, artifactTextAtCutReadBound)
	}
}

func (s *Server) getArtifactV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[artifactReadV2Query](r)
	query.declareReadBound(w, r)
	var shape core.ReadShape
	shape.List("include", query.Include)
	shape.Given("version", query.Version != nil)
	core.NoteReadShape(r.Context(), shape)
	if query.includes("task_identities") && (query.Version == nil || !query.includes("blocks")) {
		core.WriteError(w, r, apicode.InvalidInput, "include=task_identities goes with include=blocks and version=<number>")
		return
	}
	ctx, rows, err := s.readArtifactRows(r, query)
	if err != nil {
		s.writeArtifactReadError(w, r, err)
		return
	}
	read, err := s.drawArtifact(ctx, r, rows, query)
	if err != nil {
		s.writeArtifactReadError(w, r, err)
		return
	}
	if rows.artifact.Retired {
		w.Header().Set(contracts.DispatchDocumentRetiredHeader, contracts.DispatchDocumentRetiredValue)
	}
	routing.WriteJSON(w, http.StatusOK, read)
}

var errUnseenArtifact = errors.New("the caller does not see the artifact")

func (s *Server) writeArtifactReadError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errUnseenArtifact) {
		err = core.ArtifactNotFound()
		if core.ViewerHidesRows(r.Context()) {
			row := core.SightRows[routing.ProjectPathArtifact]
			err = core.Errorf(row.Code, "%s not found", row.Noun)
			w.Header()["Vary"] = slices.DeleteFunc(w.Header()["Vary"], func(name string) bool { return name == contracts.DispatchAsksHeader })
		}
	}
	s.WriteArtifactRowsError(w, r, err)
}

type artifactRows struct {
	artifact model.Artifact
	heads    map[string]documentkit.ArtifactHead
	selected *model.Version
	text     *ArtifactVersionText
}

func (s *Server) readArtifactRows(r *http.Request, query artifactReadV2Query) (ctx context.Context, rows artifactRows, err error) {
	read := func(q core.Queryer) (err error) {
		if ctx, rows.artifact, err = seenArtifact(r.Context(), q, r.PathValue("id"), artifactRowStatement); err != nil {
			return err
		}
		if rows.heads, err = LoadArtifactHeads(ctx, q, []*model.Artifact{&rows.artifact}); err != nil || query.Version == nil {
			return err
		}
		return s.readSelected(ctx, q, &rows, query)
	}
	pool := s.Deps.Store.Pool
	if query.Version == nil {
		err = read(pool)
	} else {
		err = pool.InSnapshot(r.Context(), func(tx pgx.Tx) error { return read(tx) })
	}
	return ctx, rows, err
}

var (
	artifactRowStatement      = seenArtifactStatement("")
	artifactVersionsStatement = seenArtifactStatement(`, ` + model.KeptVersionCount)
)

func seenArtifactStatement(columns string) string {
	return `
		with document_visibility as materialized (select ` + access.ResolveArgumentSQL("$2") + ` as arg)
		select ` + docs.ArtifactColumns + `, document_visibility.arg,
			` + access.SeesEveryRowClause("document_visibility.arg") + ` or exists (
				select from public.artifacts present where present.id = $1 and ` + access.DocumentClause("present", "document_visibility.arg") + `)` + columns + `
		from document_visibility, artifacts` + docs.ArtifactDeletionJoin + ` where id = $1`
}

func seenArtifact(ctx context.Context, q core.Queryer, id, statement string, targets ...any) (context.Context, model.Artifact, error) {
	parsed, err := core.SeenArtifactID(ctx, id)
	if err != nil {
		return ctx, model.Artifact{}, err
	}
	credential, err := core.CredentialArgumentIn(ctx)
	if err != nil {
		return ctx, model.Artifact{}, err
	}
	var visibility []byte
	var sees bool
	artifact, err := core.ScanArtifactOrNotFound(q.QueryRow(ctx, statement, parsed, credential), append([]any{&visibility, &sees}, targets...)...)
	if err != nil {
		return ctx, model.Artifact{}, err
	}
	viewer, err := access.ArgumentViewer(visibility)
	if err == nil {
		ctx, _, err = core.WithSnapshotViewer(ctx, viewer)
	}
	if err != nil {
		return ctx, model.Artifact{}, err
	}
	if !sees {
		return ctx, model.Artifact{}, errUnseenArtifact
	}
	artifact, err = core.LiveArtifact(artifact, nil)
	return ctx, artifact, err
}

func (s *Server) documentStillSeen(ctx context.Context, artifactID string) error {
	seen, err := documentkit.DocumentsStillSeen(ctx, s.Deps.Store.Pool, []string{artifactID})
	if err == nil && len(seen) == 0 {
		err = errUnseenArtifact
	}
	return err
}

func (s *Server) drawArtifact(ctx context.Context, r *http.Request, rows artifactRows, query artifactReadV2Query) (ArtifactReadV2, error) {
	var live documentkit.ArtifactV2Include
	if query.Version == nil {
		live = ArtifactIncludeOf(query.Include)
	}
	row, err := s.ArtifactRowV2(ctx, r, rows.artifact, rows.heads, live)
	if rows.artifact.Kind == "doc" && (live.Text || live.Blocks) {
		err = cmp.Or(s.documentStillSeen(ctx, rows.artifact.ID), err)
	}
	if err != nil {
		return ArtifactReadV2{}, err
	}
	read := ArtifactReadV2{ArtifactV2: row, SelectedVersion: rows.selected}
	if rows.text != nil {
		read.Blocks = rows.text.Blocks
		if query.includes("text") {
			if err := s.drawVersion(ctx, r, rows.artifact.ID, rows.text); err != nil {
				return ArtifactReadV2{}, err
			}
			settled := false
			read.Markdown, read.MarkdownTree, read.Version, read.Unsettled = &rows.text.Markdown, rows.text.MarkdownTree, query.Version, &settled
		}
	}
	return read, nil
}

func missingVersion(err error, artifact model.Artifact, number int) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return core.Errorf(apicode.VersionNotFound, "%s has no version %d", artifact.Name, number)
	}
	return err
}

func (s *Server) readSelected(ctx context.Context, q core.Queryer, rows *artifactRows, query artifactReadV2Query) error {
	artifact, number := rows.artifact, *query.Version
	if artifact.Kind == "doc" {
		text, held, err := s.readDocumentVersion(ctx, q, artifact, number, ArtifactVersionOptions{
			Blocks: query.includes("blocks"), TaskIdentities: query.includes("task_identities"),
		})
		if err != nil {
			return missingVersion(err, artifact, number)
		}
		if held {
			rows.selected, rows.text = &text.Version, &text
			return nil
		}
		if query.includes("text") || query.includes("blocks") {
			holdsBytes, err := versionHoldsBytes(ctx, q, artifact.ID, number)
			if err != nil {
				return err
			}
			if !holdsBytes {
				return documentkit.Of(s.Server).BytelessVersionRefusal(artifact.ID, number, nil)
			}
		}
	}
	version, err := loadVersionRow(ctx, q, artifact, number)
	if err != nil {
		return missingVersion(err, artifact, number)
	}
	version.Authors = core.VisibleVersionAuthors(ctx, artifact.Project, version.Authors)
	rows.selected = &version
	return nil
}
