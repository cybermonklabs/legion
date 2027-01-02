package documents

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/artifacts"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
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

func (h artifactHandlers) get(ctx context.Context, in *artifacts.GetInput) (*artifacts.GetOutput, error) {
	s := &Server{Server: h.server()}
	request, _ := routing.RequestOf(ctx)
	if in.Version.Set {
		httpanswer.DeclareReadBound(request.Writer(), artifactVersionReadBound)
	} else if _, atCut := asof.CutFrom(ctx); atCut && (in.Includes("text") || in.Includes("blocks")) {
		httpanswer.DeclareReadBound(request.Writer(), artifactTextAtCutReadBound)
	}
	var shape core.ReadShape
	shape.List("include", in.Include)
	shape.Given("version", in.Version.Set)
	core.NoteReadShape(ctx, shape)
	if in.Includes("task_identities") && (!in.Version.Set || !in.Includes("blocks")) {
		return nil, core.Errorf(apicode.InvalidInput, "include=task_identities goes with include=blocks and version=<number>")
	}
	answer := s.liveArtifact
	if in.Version.Set {
		answer = s.artifactAtVersion
	}
	read, err := answer(ctx, request.Headers, in)
	if errors.Is(err, errUnseenArtifact) && core.ViewerHidesRows(ctx) {
		answered := request.Writer().Header()
		answered["Vary"] = slices.DeleteFunc(answered["Vary"], func(name string) bool { return name == contracts.DispatchAsksHeader })
	}
	if err != nil {
		return nil, artifactReadError(ctx, err)
	}
	output := &artifacts.GetOutput{Body: read}
	if read.Retired {
		output.Retired = contracts.DispatchDocumentRetiredValue
	}
	return output, nil
}

var errUnseenArtifact = errors.New("the caller does not see the artifact")

func artifactReadError(ctx context.Context, err error) error {
	if !errors.Is(err, errUnseenArtifact) {
		return err
	}
	if !core.ViewerHidesRows(ctx) {
		return core.ArtifactNotFound()
	}
	code, message := apiaccess.SightNotFound(routing.ProjectPathArtifact, nil)
	return core.Errorf(code, "%s", message)
}

func (s *Server) liveArtifact(ctx context.Context, header http.Header, in *artifacts.GetInput) (artifacts.ArtifactReadV2, error) {
	ctx, rows, err := s.readArtifactRows(ctx, in.ID, func(context.Context, core.Queryer, model.Artifact) error { return nil })
	if err != nil {
		return artifacts.ArtifactReadV2{}, err
	}
	live := ArtifactIncludeOf(in.Include)
	row, err := s.ArtifactRowV2(ctx, header, rows.artifact, rows.heads, live)
	if outside, ok := errors.AsType[*core.OutsideSchemaDocument](err); ok {
		outside.DeleteCount = &rows.deletes
	}
	if rows.artifact.Kind == "doc" && (live.Text || live.Blocks) {
		err = cmp.Or(s.artifactStillSeen(ctx, rows.artifact.ID), err)
	}
	return artifacts.ArtifactReadV2{ArtifactV2: row}, err
}

func (s *Server) artifactAtVersion(ctx context.Context, header http.Header, in *artifacts.GetInput) (artifacts.ArtifactReadV2, error) {
	var version model.Version
	var text *ArtifactVersionText
	ctx, rows, err := s.readArtifactRows(ctx, in.ID, func(ctx context.Context, q core.Queryer, artifact model.Artifact) (err error) {
		version, text, err = s.readSelected(ctx, q, artifact, in)
		return err
	})
	if err != nil {
		return artifacts.ArtifactReadV2{}, err
	}
	row, err := s.ArtifactRowV2(ctx, header, rows.artifact, rows.heads, documentkit.ArtifactV2Include{})
	if err != nil {
		return artifacts.ArtifactReadV2{}, err
	}
	read := artifacts.ArtifactReadV2{ArtifactV2: row, SelectedVersion: &version}
	if text == nil {
		return read, nil
	}
	read.Blocks = text.Blocks
	if in.Includes("text") {
		if err := s.drawVersion(ctx, header, rows.artifact.ID, text); err != nil {
			return artifacts.ArtifactReadV2{}, err
		}
		settled := false
		read.Markdown, read.MarkdownTree, read.Version, read.Unsettled = &text.Markdown, text.MarkdownTree, &in.Version.Value, &settled
	}
	return read, nil
}

type artifactRows struct {
	artifact model.Artifact
	deletes  int64
	heads    map[string]documentkit.ArtifactHead
}

func (s *Server) readArtifactRows(ctx context.Context, named string, beside func(ctx context.Context, q core.Queryer, artifact model.Artifact) error) (seen context.Context, rows artifactRows, err error) {
	rows.heads = make(map[string]documentkit.ArtifactHead, 1)
	var approve func()
	if err := s.readSeenArtifact(ctx, named, &seen, func(b *pgx.Batch, id string) {
		queueArtifactRow(b, artifactRowStatement, id, &rows.artifact, &rows.deletes)
		documentkit.QueueHeads(b, []string{id}, rows.heads)
	}, func(q core.Queryer, last *pgx.Batch) error {
		approve = documentkit.QueueHeadApprovals(seen, last, []*model.Artifact{&rows.artifact}, rows.heads)
		return beside(seen, q, rows.artifact)
	}); err != nil {
		return seen, rows, err
	}
	approve()
	return seen, rows, nil
}

func (s *Server) readSeenArtifact(ctx context.Context, named string, seen *context.Context, queue func(b *pgx.Batch, id string), read func(q core.Queryer, last *pgx.Batch) error) error {
	id, err := core.SeenArtifactID(ctx, named)
	if err != nil {
		return err
	}
	first, last := &pgx.Batch{}, &pgx.Batch{}
	if err := queueArtifactSight(ctx, first, id, seen); err != nil {
		return err
	}
	cut, past := asof.CutFrom(ctx)
	if !past {
		queue(first, id)
	}
	snapshot, err := s.Deps.Store.Pool.ReadSnapshot(asof.WithoutCut(ctx), first)
	if err != nil {
		return err
	}
	defer snapshot.Rollback(ctx)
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

func queueArtifactSight(ctx context.Context, b *pgx.Batch, id string, seen *context.Context) error {
	return core.QueueSightNow(ctx, b, core.ProjectPathArtifactForAPI, core.StepPath{"id": id}, func(viewer model.Viewer, _, sees bool) (err error) {
		access.KeepReader(ctx, viewer)
		if *seen, _, err = core.WithSnapshotViewer(ctx, viewer); err == nil && !sees {
			err = errUnseenArtifact
		}
		return err
	})
}

func (s *Server) artifactStillSeen(ctx context.Context, id string) error {
	defer core.AuthTimeOf(ctx).Span()()
	question := &pgx.Batch{}
	if err := queueArtifactSight(ctx, question, id, &ctx); err != nil {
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

func queueArtifactRow(b *pgx.Batch, statement, id string, artifact *model.Artifact, target any) {
	b.Queue(statement, id).QueryRow(func(row pgx.Row) error {
		read, err := docs.ScanArtifact(row, target)
		if errors.Is(err, pgx.ErrNoRows) {
			return errUnseenArtifact
		}
		*artifact, err = core.LiveArtifact(read, err)
		return err
	})
}

func missingVersion(err error, artifact model.Artifact, number int) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return core.Errorf(apicode.VersionNotFound, "%s has no version %d", artifact.Name, number)
	}
	return err
}

func (s *Server) readSelected(ctx context.Context, q core.Queryer, artifact model.Artifact, in *artifacts.GetInput) (model.Version, *ArtifactVersionText, error) {
	number := in.Version.Value
	if artifact.Kind == "doc" {
		text, held, err := s.readDocumentVersion(ctx, q, artifact, number, ArtifactVersionOptions{
			Blocks: in.Includes("blocks"), TaskIdentities: in.Includes("task_identities"),
		})
		if err != nil {
			return model.Version{}, nil, missingVersion(err, artifact, number)
		}
		if held {
			return text.Version, &text, nil
		}
		if in.Includes("text") || in.Includes("blocks") {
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
