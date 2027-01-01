package documents

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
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
		httpanswer.DeclareReadBound(w, artifactVersionReadBound)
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
	answer := s.liveArtifact
	if query.Version != nil {
		answer = s.artifactAtVersion
	}
	read, err := answer(r, query)
	if err != nil {
		s.writeArtifactReadError(w, r, err)
		return
	}
	if read.Retired {
		w.Header().Set(contracts.DispatchDocumentRetiredHeader, contracts.DispatchDocumentRetiredValue)
	}
	routing.WriteJSON(w, http.StatusOK, read)
}

// writeArtifactReadError refuses a document at a past time in the words of the gate, which has read there what its caller
// sees. Where the gate, or the look-up of a short id, refuses a missing document, the route has not yet named its header
// in Vary, so the handler's refusal does not name it either.
func (s *Server) writeArtifactReadError(w http.ResponseWriter, r *http.Request, err error) {
	if documentkit.IsArtifactNotFound(err) {
		_, past := asof.CutFrom(r.Context())
		early := core.UnknownPrefixOf(r.Context()) != nil
		if past {
			err, early = core.ArtifactNotFound(), core.ViewerHidesRows(r.Context())
			if early {
				code, message := apiaccess.SightNotFound(routing.ProjectPathArtifact, nil)
				err = core.Errorf(code, "%s", message)
			}
		}
		if early {
			w.Header()["Vary"] = slices.DeleteFunc(w.Header()["Vary"], func(name string) bool { return name == contracts.DispatchAsksHeader })
		}
	}
	s.WriteArtifactRowsError(w, r, err)
}

func (s *Server) liveArtifact(r *http.Request, query artifactReadV2Query) (ArtifactReadV2, error) {
	ctx, rows, err := s.readArtifactRows(r, func(context.Context, core.Queryer, model.Artifact) error { return nil })
	if err != nil {
		return ArtifactReadV2{}, err
	}
	live := ArtifactIncludeOf(query.Include)
	row, err := s.ArtifactRowV2(ctx, r, rows.artifact, rows.heads, live)
	if outside, ok := errors.AsType[*core.OutsideSchemaDocument](err); ok {
		outside.DeleteCount = &rows.deletes
	}
	if rows.artifact.Kind == "doc" && (live.Text || live.Blocks) {
		err = cmp.Or(s.artifactStillSeen(r), err)
	}
	return ArtifactReadV2{ArtifactV2: row}, err
}

func (s *Server) artifactAtVersion(r *http.Request, query artifactReadV2Query) (ArtifactReadV2, error) {
	var version model.Version
	var text *ArtifactVersionText
	ctx, rows, err := s.readArtifactRows(r, func(ctx context.Context, q core.Queryer, artifact model.Artifact) (err error) {
		version, text, err = s.readSelected(ctx, q, artifact, query)
		return err
	})
	if err != nil {
		return ArtifactReadV2{}, err
	}
	row, err := s.ArtifactRowV2(ctx, r, rows.artifact, rows.heads, documentkit.ArtifactV2Include{})
	if err != nil {
		return ArtifactReadV2{}, err
	}
	read := ArtifactReadV2{ArtifactV2: row, SelectedVersion: &version}
	if text == nil {
		return read, nil
	}
	read.Blocks = text.Blocks
	if query.includes("text") {
		if err := s.drawVersion(ctx, r, rows.artifact.ID, text); err != nil {
			return ArtifactReadV2{}, err
		}
		settled := false
		read.Markdown, read.MarkdownTree, read.Version, read.Unsettled = &text.Markdown, text.MarkdownTree, query.Version, &settled
	}
	return read, nil
}

type artifactRows struct {
	artifact model.Artifact
	deletes  int64
	heads    map[string]documentkit.ArtifactHead
}

func (s *Server) readArtifactRows(r *http.Request, beside func(ctx context.Context, q core.Queryer, artifact model.Artifact) error) (ctx context.Context, rows artifactRows, err error) {
	rows.heads = make(map[string]documentkit.ArtifactHead, 1)
	var approve func()
	if err := s.readSeenArtifact(r, &ctx, func(b *pgx.Batch, id string) {
		queueArtifactRow(b, artifactRowStatement, id, &rows.artifact, &rows.deletes)
		documentkit.QueueHeads(b, []string{id}, rows.heads)
	}, func(q core.Queryer, last *pgx.Batch) error {
		approve = documentkit.QueueHeadApprovals(ctx, last, []*model.Artifact{&rows.artifact}, rows.heads)
		return beside(ctx, q, rows.artifact)
	}); err != nil {
		return ctx, rows, err
	}
	approve()
	return ctx, rows, nil
}

// readSeenArtifact reads the artifact that the path names in one snapshot, which first asks whether the caller sees it.
// queue adds what goes by its id alone, and read what goes by its row. seen is the request's context, by what its caller sees
// in that snapshot. With a nil read, which a read at a past time may not give, all of it is one round trip.
func (s *Server) readSeenArtifact(r *http.Request, seen *context.Context, queue func(b *pgx.Batch, id string), read func(q core.Queryer, last *pgx.Batch) error) error {
	ctx := r.Context()
	id, err := core.ParseArtifactID(r.PathValue("id"))
	if err != nil {
		return err
	}
	first, last := &pgx.Batch{}, &pgx.Batch{}
	var viewer model.Viewer
	if err := queueArtifactSight(r, first, func(now model.Viewer) { viewer = now }); err != nil {
		return err
	}
	cut, past := asof.CutFrom(ctx)
	if !past {
		queue(first, id)
	}
	if read == nil {
		return s.Deps.Store.Pool.ReadSnapshotInOneTrip(ctx, first)
	}
	snapshot, err := s.Deps.Store.Pool.ReadSnapshot(asof.WithoutCut(ctx), first)
	if err != nil {
		return err
	}
	defer snapshot.Rollback(ctx)
	if *seen, _, err = core.WithSnapshotViewer(ctx, viewer); err != nil {
		return err
	}
	tx := snapshot.Tx()
	if past {
		rows := &pgx.Batch{}
		queue(rows, id)
		tx = asof.At(tx, cut)
		if err := tx.SendBatch(ctx, rows).Close(); err != nil {
			return err
		}
	}
	if err := read(tx, last); err != nil {
		return err
	}
	if past {
		if err := tx.SendBatch(ctx, last).Close(); err != nil {
			return err
		}
		last = &pgx.Batch{}
	}
	return snapshot.Commit(ctx, last)
}

// queueArtifactSight asks about the present also for a read at a past time.
func queueArtifactSight(r *http.Request, b *pgx.Batch, seen func(model.Viewer)) error {
	return apiaccess.QueueSeen(asof.WithoutCut(r.Context()), b, core.ProjectPathArtifactForAPI, r, core.ArtifactNotFound(), seen)
}

// artifactStillSeen asks again, for an answer that holds what was read after the snapshot and not from the database.
func (s *Server) artifactStillSeen(r *http.Request) error {
	ctx := r.Context()
	defer core.AuthTimeOf(ctx).Span()()
	question := &pgx.Batch{}
	if err := queueArtifactSight(r, question, func(model.Viewer) {}); err != nil {
		return err
	}
	return s.Deps.Store.Pool.SendBatch(asof.WithoutCut(ctx), question).Close()
}

var (
	artifactRowStatement      = artifactRowWith(`coalesce(artifact_deletions.delete_count, 0)`)
	artifactVersionsStatement = artifactRowWith(model.KeptVersionCount)
)

func artifactRowWith(column string) string {
	return `
		select ` + docs.ArtifactColumns + `, ` + column + `
		from artifacts` + docs.ArtifactDeletionJoin + ` where id = $1`
}

func queueArtifactRow(b *pgx.Batch, statement, id string, artifact *model.Artifact, more ...any) {
	b.Queue(statement, id).QueryRow(func(row pgx.Row) (err error) {
		*artifact, err = core.LiveArtifact(core.ScanArtifactOrNotFound(row, more...))
		return err
	})
}

func missingVersion(err error, artifact model.Artifact, number int) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return core.Errorf(apicode.VersionNotFound, "%s has no version %d", artifact.Name, number)
	}
	return err
}

func (s *Server) readSelected(ctx context.Context, q core.Queryer, artifact model.Artifact, query artifactReadV2Query) (model.Version, *ArtifactVersionText, error) {
	number := *query.Version
	if artifact.Kind == "doc" {
		text, held, err := s.readDocumentVersion(ctx, q, artifact, number, ArtifactVersionOptions{
			Blocks: query.includes("blocks"), TaskIdentities: query.includes("task_identities"),
		})
		if err != nil {
			return model.Version{}, nil, missingVersion(err, artifact, number)
		}
		if held {
			return text.Version, &text, nil
		}
		if query.includes("text") || query.includes("blocks") {
			holdsBytes, err := versionHoldsBytes(ctx, q, artifact.ID, number)
			if err != nil {
				return model.Version{}, nil, err
			}
			if !holdsBytes {
				return model.Version{}, nil, documentkit.Of(s.Server).BytelessVersionRefusal(artifact.ID, number, nil)
			}
		}
	}
	version, err := loadVersionRow(ctx, q, artifact, number)
	if err != nil {
		return model.Version{}, nil, missingVersion(err, artifact, number)
	}
	version.Authors = core.VisibleVersionAuthors(ctx, artifact.Project, version.Authors)
	return version, nil, nil
}
