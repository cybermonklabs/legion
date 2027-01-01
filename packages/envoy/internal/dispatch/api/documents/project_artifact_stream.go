package documents

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

const (
	projectArtifactFirstBlock = 50
	projectArtifactBlock      = 4000
	projectVersionFirstPage   = 128
	projectVersionPage        = 2048
	projectArtifactBuffer     = 16 << 10
	projectArtifactCursor     = "project_artifact_stream"
)

type projectArtifactStream struct {
	ctx          context.Context
	deadline     time.Time
	w            http.ResponseWriter
	controller   *http.ResponseController
	line         accesslog.Stream
	body         *bufio.Writer
	origins      *core.StreamOrigins
	artifactJSON bytes.Buffer
	artifacts    *json.Encoder
	versionJSON  bytes.Buffer
	versionRows  []projectArtifactVersion
	nextObject   byte
	began        bool
	writeFailed  bool
}

func (s *Server) streamProjectArtifacts(w http.ResponseWriter, r *http.Request, query, project string) {
	httpanswer.DeclareReadBound(w, (&issues.Server{Server: s.Server}).IssueStreamReadBound())
	ctx, cancel := context.WithTimeout(poolguard.WithTransactionTracking(r.Context()), (&issues.Server{Server: s.Server}).IssueStreamBound())
	defer cancel()
	deadline, _ := ctx.Deadline()
	stream := projectArtifactStream{
		ctx: ctx, deadline: deadline, w: w, controller: http.NewResponseController(w),
		line: accesslog.StartStream(r.Context()), nextObject: '[',
		origins: s.StreamOriginsFor(ctx, w),
	}
	stream.artifacts = json.NewEncoder(&stream.artifactJSON)
	stream.body = bufio.NewWriterSize(&stream, projectArtifactBuffer)
	err := s.readProjectArtifactStream(&stream, query, project, texttrees.Wanted(r))
	if err == nil {
		err = stream.finish()
	}
	if err == nil {
		return
	}
	if !stream.began {
		s.WriteHandlerError(w, r, err)
		return
	}
	if r.Context().Err() != nil && accesslog.MarkClosedByClient(w) {
		panic(http.ErrAbortHandler)
	}
	cause := accesslog.StreamEndDatabase
	if ctx.Err() != nil {
		cause = accesslog.StreamEndTimeout
	} else if stream.writeFailed {
		cause = accesslog.StreamEndWrite
	}
	stream.line.End(cause)
	s.Log().Warn("dispatch: a project artifact listing ended before its last byte", "project", project, "cause", cause, "error", err)
	panic(http.ErrAbortHandler)
}

func (s *Server) readProjectArtifactStream(stream *projectArtifactStream, query, project string, trees bool) error {
	ctx := stream.ctx
	tx, err := s.Deps.Store.Pool.Snapshot(ctx)
	if err != nil {
		return fmt.Errorf("open the project artifact snapshot: %w", err)
	}
	stream.line.Hold()
	defer stream.line.Release()
	defer func() {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), issues.IssueListRollbackBound)
		defer cancel()
		_ = tx.Rollback(rollback)
	}()

	batch := &pgx.Batch{}
	store.QueueExec(batch, "set the limits of the project artifact snapshot", `
		select set_config('statement_timeout', $1, true),
		       set_config('idle_in_transaction_session_timeout', $2, true),
		       set_config('cursor_tuple_fraction', '1', true)`,
		fmt.Sprintf("%dms", issues.WholeMilliseconds(issues.DefaultIssueStreamStatementTimeout)),
		fmt.Sprintf("%dms", issues.WholeMilliseconds((&issues.Server{Server: s.Server}).IssueStreamBound())))
	store.QueueExec(batch, "declare the project artifact cursor",
		"declare "+projectArtifactCursor+" no scroll cursor for "+query, project)
	blockSize := projectArtifactFirstBlock
	for first := true; ; first = false {
		var artifacts []model.Artifact
		fetch := fmt.Sprintf("fetch forward %d from %s", blockSize, projectArtifactCursor)
		batch.Queue(fetch).Query(func(rows pgx.Rows) error {
			var err error
			artifacts, err = documentkit.CollectArtifacts(rows)
			return err
		})
		err := tx.SendBatch(ctx, batch).Close()
		stream.line.Fetched()
		if err != nil {
			return fmt.Errorf("fetch project artifacts: %w", err)
		}
		if len(artifacts) > 0 {
			stream.line.RowsAfterFirstByte()
			if err := s.writeProjectArtifactBlock(stream, tx, artifacts, trees, first); err != nil {
				return err
			}
		}
		if len(artifacts) < blockSize {
			break
		}
		if err := stream.flushProgress(); err != nil {
			return err
		}
		blockSize = projectArtifactBlock
		batch = &pgx.Batch{}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the project artifact snapshot: %w", err)
	}
	return nil
}

func (s *Server) writeProjectArtifactBlock(stream *projectArtifactStream, tx pgx.Tx, artifacts []model.Artifact, trees, firstBlock bool) error {
	ctx := stream.ctx
	batch := &pgx.Batch{}
	applyApprovals := QueueArtifactVersionStream(ctx, batch, artifacts, firstBlock)
	firstPage := projectVersionPage
	if firstBlock {
		firstPage = projectVersionFirstPage
	}
	var versions []projectArtifactVersion
	batch.Queue(FetchArtifactVersionPage(firstPage)).Query(func(rows pgx.Rows) error {
		var err error
		versions, err = stream.collectVersions(rows, artifacts)
		return err
	})
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("read project artifact approvals and versions: %w", err)
	}
	applyApprovals()

	reader := s.ReadDisplayTrees(ctx, trees)
	reads := ArtifactReads(ctx, artifacts, reader)
	reader.ResolveInSnapshot(tx)

	var shown [][]byte
	if stream.origins != nil {
		var err error
		if shown, err = stream.hideOrigins(tx, reads, versions); err != nil {
			return err
		}
	}

	lastPage := len(versions) < firstPage
	for i := range reads {
		read := &reads[i]
		var encoded []byte
		if stream.origins != nil {
			encoded = shown[i]
		} else {
			var err error
			if encoded, err = stream.encodeRead(read); err != nil {
				return err
			}
		}
		start, end, found := core.TopLevelMember(encoded, "versions")
		if !found || string(encoded[start:end]) != "[]" {
			return fmt.Errorf("project artifact %s has no empty versions array to stream", read.ID)
		}
		split := end - 1
		if err := stream.body.WriteByte(stream.nextObject); err != nil {
			return err
		}
		stream.nextObject = ','
		if _, err := stream.body.Write(encoded[:split]); err != nil {
			return err
		}
		first := true
		for {
			if len(versions) == 0 && !lastPage {
				if err := stream.flushProgress(); err != nil {
					return err
				}
				page, err := stream.fetchVersions(tx, artifacts)
				if err != nil {
					return err
				}
				versions = page
				lastPage = len(versions) < projectVersionPage
			}
			if len(versions) == 0 || versions[0].artifact != i {
				break
			}
			if !first {
				if err := stream.body.WriteByte(','); err != nil {
					return err
				}
			}
			first = false
			version := versions[0]
			if _, err := stream.body.Write(version.text); err != nil {
				return err
			}
			versions = versions[1:]
		}
		if _, err := stream.body.Write(encoded[split:]); err != nil {
			return err
		}
	}
	return nil
}

func (stream *projectArtifactStream) encodeRead(read *documentkit.ArtifactRead) ([]byte, error) {
	read.Versions = []model.Version{}
	stream.artifactJSON.Reset()
	if err := stream.artifacts.Encode(read); err != nil {
		return nil, fmt.Errorf("encode project artifact %s: %w", read.ID, err)
	}
	return stream.artifactJSON.Bytes()[:stream.artifactJSON.Len()-1], nil
}

func (stream *projectArtifactStream) hideOrigins(tx pgx.Tx, reads []documentkit.ArtifactRead, versions []projectArtifactVersion) ([][]byte, error) {
	shown := make([][]byte, len(reads))
	texts := versionTexts(versions)
	for i := range reads {
		encoded, err := stream.encodeRead(&reads[i])
		if err != nil {
			return nil, err
		}
		shown[i] = bytes.Clone(encoded)
		texts = append(texts, &shown[i])
	}
	if err := stream.origins.Hide(stream.ctx, tx, texts); err != nil {
		return nil, fmt.Errorf("hide the origins of agents in a project's artifacts: %w", err)
	}
	return shown, nil
}

func (stream *projectArtifactStream) hideVersions(tx pgx.Tx, versions []projectArtifactVersion) error {
	if err := stream.origins.Hide(stream.ctx, tx, versionTexts(versions)); err != nil {
		return fmt.Errorf("hide the origins of agents in a page of versions: %w", err)
	}
	return nil
}

func versionTexts(versions []projectArtifactVersion) []*[]byte {
	texts := make([]*[]byte, len(versions))
	for i := range versions {
		texts[i] = &versions[i].text
	}
	return texts
}

type projectArtifactVersion struct {
	artifact, start, end int
	text                 []byte
}

func (stream *projectArtifactStream) fetchVersions(tx pgx.Tx, artifacts []model.Artifact) ([]projectArtifactVersion, error) {
	rows, err := tx.Query(stream.ctx, FetchArtifactVersionPage(projectVersionPage), pgx.QueryExecModeExec)
	if err != nil {
		return nil, fmt.Errorf("fetch project artifact versions: %w", err)
	}
	versions, err := stream.collectVersions(rows, artifacts)
	if err != nil || stream.origins == nil {
		return versions, err
	}
	return versions, stream.hideVersions(tx, versions)
}

func (stream *projectArtifactStream) collectVersions(rows pgx.Rows, artifacts []model.Artifact) ([]projectArtifactVersion, error) {
	authors := core.VersionAuthors{}
	stream.versionJSON.Reset()
	encoder := json.NewEncoder(&stream.versionJSON)
	versions, err := pgx.AppendRows(stream.versionRows[:0], rows, func(row pgx.CollectableRow) (projectArtifactVersion, error) {
		index, version, err := ScanStreamedArtifactVersion(stream.ctx, row, authors, artifacts)
		if err != nil {
			return projectArtifactVersion{}, err
		}
		item := projectArtifactVersion{artifact: index, start: stream.versionJSON.Len()}
		if err := encoder.Encode(version); err != nil {
			return item, err
		}
		item.end = stream.versionJSON.Len() - 1
		return item, nil
	})
	stream.line.Fetched()
	if err != nil {
		return nil, fmt.Errorf("shape project artifact versions: %w", err)
	}
	encoded := stream.versionJSON.Bytes()
	for i := range versions {
		versions[i].text = encoded[versions[i].start:versions[i].end]
	}
	stream.versionRows = versions
	if len(versions) > 0 {
		stream.line.RowsAfterFirstByte()
	}
	return versions, nil
}

func (stream *projectArtifactStream) Write(body []byte) (int, error) {
	if err := stream.ctx.Err(); err != nil {
		return 0, err
	}
	if !stream.began {
		issues.BeginListingStream(stream.w, stream.line, stream.deadline)
		stream.began = true
	}
	written, err := stream.w.Write(body)
	stream.writeFailed = err != nil
	return written, err
}

func (stream *projectArtifactStream) flushProgress() error {
	if !stream.began && stream.body.Buffered() < core.CompressibleMinimum {
		return nil
	}
	if err := stream.body.Flush(); err != nil {
		return err
	}
	if err := stream.controller.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		stream.writeFailed = true
		return err
	}
	return nil
}

func (stream *projectArtifactStream) finish() error {
	end := "]\n"
	if stream.nextObject == '[' {
		end = "[]\n"
	}
	if _, err := stream.body.WriteString(end); err != nil {
		return err
	}
	return stream.body.Flush()
}
