package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	projectArtifactBlock  = 50
	projectVersionPage    = 128
	projectArtifactBuffer = 16 << 10
	projectArtifactCursor = "project_artifact_stream"
	projectVersionCursor  = "project_artifact_versions"
)

var projectArtifactVersionsSQL = `declare ` + projectVersionCursor + ` no scroll cursor for
	select v.*, (block.ordinal - 1)::int
	from unnest($1::uuid[]) with ordinality as block(id, ordinal)
	cross join lateral (
		select ` + core.VersionColumns + ` from artifact_versions v
		where v.artifact_id = block.id order by v.number offset 0
	) v
	order by block.ordinal, v.number`

const projectArtifactNewestVersionsSQL = `
	select artifacts.id::text, greatest(0, (
		select v.number from artifact_versions v where v.artifact_id = artifacts.id order by v.number desc limit 1
	)) from artifacts where artifacts.id = any($1::uuid[])`

type projectArtifactStream struct {
	ctx          context.Context
	w            http.ResponseWriter
	controller   *http.ResponseController
	line         accesslog.Stream
	body         *bufio.Writer
	artifactJSON bytes.Buffer
	versionJSON  bytes.Buffer
	versionRows  [projectVersionPage]projectArtifactVersion
	nextObject   byte
	began        bool
	writeFailed  bool
}

func (s *server) streamProjectArtifacts(w http.ResponseWriter, r *http.Request, query, project string) {
	ctx, cancel := context.WithTimeout(poolguard.WithTransactionTracking(r.Context()), DefaultIssueStreamBound)
	defer cancel()
	deadline, _ := ctx.Deadline()
	stream := projectArtifactStream{
		ctx: ctx, w: w, controller: http.NewResponseController(w),
		line: accesslog.StartStream(r.Context()), nextObject: '[',
	}
	stream.line.Deadline(deadline)
	if err := stream.controller.SetWriteDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
		s.Log().Warn("dispatch: set the write deadline for a project artifact listing", "error", err)
	}
	stream.body = bufio.NewWriterSize(&stream, projectArtifactBuffer)
	err := s.readProjectArtifactStream(&stream, query, project, core.WantsDisplayTrees(r))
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

func (s *server) readProjectArtifactStream(stream *projectArtifactStream, query, project string, trees bool) error {
	ctx := stream.ctx
	tx, err := s.Deps.Store.Pool.BeginTx(ctx, core.ReadOneSnapshot)
	if err != nil {
		return fmt.Errorf("open the project artifact snapshot: %w", err)
	}
	stream.line.Hold()
	defer stream.line.Release()
	defer func() {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), issueListRollbackBound)
		defer cancel()
		_ = tx.Rollback(rollback)
	}()

	batch := &pgx.Batch{}
	store.QueueExec(batch, "set the limits of the project artifact snapshot", `
		select set_config('statement_timeout', $1, true),
		       set_config('idle_in_transaction_session_timeout', $2, true),
		       set_config('cursor_tuple_fraction', '1', true)`,
		fmt.Sprintf("%dms", wholeMilliseconds(defaultIssueStreamStatementTimeout)),
		fmt.Sprintf("%dms", wholeMilliseconds(DefaultIssueStreamBound)))
	store.QueueExec(batch, "declare the project artifact cursor",
		"declare "+projectArtifactCursor+" no scroll cursor for "+query, project)
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}

	for {
		fetch := fmt.Sprintf("fetch forward %d from %s", projectArtifactBlock, projectArtifactCursor)
		rows, err := tx.Query(ctx, fetch, pgx.QueryExecModeExec)
		if err != nil {
			return fmt.Errorf("fetch project artifacts: %w", err)
		}
		artifacts, err := core.CollectArtifacts(rows)
		stream.line.Fetched()
		if err != nil {
			return fmt.Errorf("scan project artifacts: %w", err)
		}
		if len(artifacts) > 0 {
			stream.line.RowsAfterFirstByte()
			if err := s.writeProjectArtifactBlock(stream, tx, artifacts, trees); err != nil {
				return err
			}
		}
		if len(artifacts) < projectArtifactBlock {
			break
		}
		if err := stream.flushProgress(); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the project artifact snapshot: %w", err)
	}
	return nil
}

func (s *server) writeProjectArtifactBlock(stream *projectArtifactStream, tx pgx.Tx, artifacts []model.Artifact, trees bool) error {
	ctx := stream.ctx
	ids := make([]string, len(artifacts))
	docs := make([]string, 0, len(artifacts))
	for i, artifact := range artifacts {
		ids[i] = artifact.ID
		if artifact.Kind == "doc" {
			docs = append(docs, artifact.ID)
		}
	}
	batch := &pgx.Batch{}
	store.QueueExec(batch, "declare the project artifact version cursor", projectArtifactVersionsSQL, ids)
	newest := make(map[string]int, len(docs))
	if len(docs) != 0 {
		batch.Queue(projectArtifactNewestVersionsSQL, docs).Query(func(rows pgx.Rows) error {
			for rows.Next() {
				var id string
				var number int
				if err := rows.Scan(&id, &number); err != nil {
					return err
				}
				newest[id] = number
			}
			return rows.Err()
		})
	}
	applyApprovals := core.QueueApprovals(ctx, batch, core.ArtifactPointers(artifacts), func(artifact *model.Artifact) int {
		return newest[artifact.ID]
	})
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("read project artifact approvals: %w", err)
	}
	applyApprovals()

	reader := s.ReadDisplayTrees(ctx, trees)
	reads := core.ArtifactReads(ctx, artifacts, reader)
	if reader != nil {
		s.primeProjectArtifactTrees(ctx, tx, reader, reads)
	}
	reader.Resolve()

	versions, err := stream.fetchVersions(tx, artifacts)
	if err != nil {
		return err
	}
	lastPage := len(versions) < projectVersionPage
	artifactEncoder := json.NewEncoder(&stream.artifactJSON)
	for i := range reads {
		read := &reads[i]
		read.Versions = []model.Version{}
		stream.artifactJSON.Reset()
		if err := artifactEncoder.Encode(read); err != nil {
			return fmt.Errorf("encode project artifact %s: %w", read.ID, err)
		}
		encoded := stream.artifactJSON.Bytes()
		encoded = encoded[:len(encoded)-1]
		const emptyVersions = `,"versions":[]`
		at := bytes.Index(encoded, []byte(emptyVersions))
		if at < 0 {
			return fmt.Errorf("project artifact %s has no versions array to stream", read.ID)
		}
		split := at + len(emptyVersions) - 1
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
				versions, err = stream.fetchVersions(tx, artifacts)
				if err != nil {
					return err
				}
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
			if _, err := stream.body.Write(stream.versionJSON.Bytes()[version.start:version.end]); err != nil {
				return err
			}
			versions = versions[1:]
		}
		if _, err := stream.body.Write(encoded[split:]); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, "close "+projectVersionCursor); err != nil {
		return fmt.Errorf("close the project artifact version cursor: %w", err)
	}
	return nil
}

func (s *server) primeProjectArtifactTrees(ctx context.Context, tx pgx.Tx, reader *core.DisplayTreeReader, reads []core.ArtifactRead) {
	var keys []texttrees.Key
	seen := make(map[texttrees.Key]bool)
	for _, read := range reads {
		if read.Approval == nil || read.Approval.Reason == nil || *read.Approval.Reason == "" {
			continue
		}
		key := texttrees.Key{Sum: pmdoc.TextSum(*read.Approval.Reason), Mode: pmdoc.DisplayLatest}
		if _, held := pmdoc.HeldDisplayTree(key.Sum, key.Mode); held || seen[key] {
			continue
		}
		seen[key] = true
		keys = append(keys, key)
	}
	if len(keys) == 0 {
		return
	}
	var stored map[texttrees.Key]json.RawMessage
	err := pgx.BeginFunc(ctx, tx, func(cache pgx.Tx) error {
		var err error
		stored, err = texttrees.ReadKeysOn(ctx, cache, keys)
		return err
	})
	if err != nil {
		s.Log().Warn("dispatch: read project artifact approval trees failed", "error", err)
		return
	}
	reader.PrimeDisplayTrees(stored)
}

type projectArtifactVersion struct {
	artifact, start, end int
}

func (stream *projectArtifactStream) fetchVersions(tx pgx.Tx, artifacts []model.Artifact) ([]projectArtifactVersion, error) {
	fetch := fmt.Sprintf("fetch forward %d from %s", projectVersionPage, projectVersionCursor)
	rows, err := tx.Query(stream.ctx, fetch, pgx.QueryExecModeExec)
	if err != nil {
		return nil, fmt.Errorf("fetch project artifact versions: %w", err)
	}
	authors := core.VersionAuthors{}
	stream.versionJSON.Reset()
	encoder := json.NewEncoder(&stream.versionJSON)
	versions, err := pgx.AppendRows(stream.versionRows[:0], rows, func(row pgx.CollectableRow) (projectArtifactVersion, error) {
		var item projectArtifactVersion
		version, err := core.ScanVersion(row, authors, &item.artifact)
		if err != nil {
			return item, err
		}
		artifact := &artifacts[item.artifact]
		version.Authors = core.VisibleVersionAuthors(stream.ctx, artifact.Project, version.Authors)
		kept := []model.Version{version}
		model.StateFileTokens(artifact.Kind, kept)
		item.start = stream.versionJSON.Len()
		if err := encoder.Encode(kept[0]); err != nil {
			return item, err
		}
		item.end = stream.versionJSON.Len() - 1
		return item, nil
	})
	stream.line.Fetched()
	if err != nil {
		return nil, fmt.Errorf("shape project artifact versions: %w", err)
	}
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
		stream.w.Header().Set("Content-Type", "application/json")
		stream.w.WriteHeader(http.StatusOK)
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
