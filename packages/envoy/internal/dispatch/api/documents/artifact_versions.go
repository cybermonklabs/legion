package documents

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/artifacts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func versionHoldsBytes(ctx context.Context, q core.Queryer, artifactID string, number int) (bool, error) {
	var holds bool
	if err := q.QueryRow(ctx, `
		select content is not null or sha256 is not null from artifact_versions
		where artifact_id = $1::uuid and number = $2
	`, artifactID, number).Scan(&holds); err != nil {
		return false, err
	}
	return holds, nil
}

type ArtifactVersionText = artifacts.ArtifactVersionText

func ParseVersionNumber(text string) (int, bool) {
	number, err := strconv.Atoi(text)
	if err != nil || number < 1 || !core.FitsIntegerColumn(number) {
		return 0, false
	}
	return number, true
}

func (s *Server) GetArtifactVersion(w http.ResponseWriter, r *http.Request) {
	number, valid := ParseVersionNumber(r.PathValue("number"))
	if !valid {
		core.WriteError(w, r, apicode.InvalidVersion, fmt.Sprintf("version number must be from 1 to %d", core.MaxIntegerColumn))
		return
	}
	query := r.URL.Query()
	options := ArtifactVersionOptions{
		Download:       query.Get("download") == "true",
		Blocks:         query.Get("blocks") == "true",
		TaskIdentities: query.Get("task-identities") == "true",
	}
	var shape core.ReadShape
	shape.Flag("blocks", options.Blocks)
	shape.Flag("download", options.Download)
	shape.Flag("task-identities", options.TaskIdentities)
	core.NoteReadShape(r.Context(), shape)
	artifact, err := documentkit.Of(s.Server).LoadArtifactRowForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.SuccessorValue(r, "id", artifact.ID)
	write, err := s.versionAnswer(r.Context(), versionRequest{api: core.RequestAPIVersion(r), headers: r.Header, writer: w}, artifact, number, options)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	write(w)
}

type ArtifactVersionOptions struct {
	Download       bool `json:"-" dispatch:"private"`
	Blocks         bool `json:"-" dispatch:"private"`
	TaskIdentities bool `json:"-" dispatch:"private"`
}

// versionRequest is what the answer of a version takes from its request beside the version's name. writer
// is told how long the file store may take to answer, and nothing is written to it before the answer.
type versionRequest struct {
	api     int
	headers http.Header
	writer  http.ResponseWriter
}

// versionAnswer reads a version and returns the function that writes it, with its headers and its
// status. Each refusal is an error that comes before that function.
func (s *Server) versionAnswer(ctx context.Context, request versionRequest, artifact model.Artifact, number int, options ArtifactVersionOptions) (func(http.ResponseWriter), error) {
	pool := s.Deps.Store.Pool
	if artifact.Kind == "doc" && options.Download {
		_, stored, err := documentkit.Of(s.Server).LoadVersion(ctx, pool, artifact.ID, number)
		if err != nil {
			return nil, err
		}
		if stored != nil {
			filename, err := s.versionName(ctx, artifact, number)
			if err != nil {
				return nil, err
			}
			return markdownDownload(request, stored.Text, filename), nil
		}
	} else if artifact.Kind == "doc" {
		var answer ArtifactVersionText
		var held bool
		read := func(q core.Queryer) (err error) {
			answer, held, err = s.readDocumentVersion(ctx, q, artifact, number, options)
			return err
		}
		var err error
		if options.Blocks && options.TaskIdentities && number > 1 {
			err = pool.InSnapshot(ctx, func(tx pgx.Tx) error { return read(tx) })
		} else {
			err = read(pool)
		}
		if err == nil && held {
			err = s.drawVersion(ctx, request.headers, artifact.ID, &answer)
		}
		if err != nil {
			return nil, err
		}
		if held {
			return func(w http.ResponseWriter) { routing.WriteJSON(w, http.StatusOK, answer) }, nil
		}
	}
	var content []byte
	var contentType, sha *string
	var size *int64
	var newer bool
	if err := pool.QueryRow(ctx, `
		select content, mime, sha256, size, `+newerVersionProbe+`
		from artifact_versions where artifact_id = $1 and number = $2
	`, artifact.ID, number).Scan(&content, &contentType, &sha, &size, &newer); err != nil {
		return nil, err
	}
	filename := versionFilename(artifact.Name, false, number, newer)
	return s.serveFileVersion(ctx, request, artifact.ID, filename, number, content, contentType, sha, size)
}

func markdownDownload(request versionRequest, markdown, filename string) func(http.ResponseWriter) {
	const answerType = "text/markdown; charset=utf-8"
	var tag string
	if request.api == core.ApiV2 {
		tag = versionETag(markdown, filename, answerType)
		if core.IfNoneMatchMatches(request.headers.Values("If-None-Match"), tag) {
			return versionNotModified(tag)
		}
	}
	return func(w http.ResponseWriter) {
		if tag != "" {
			w.Header().Set("ETag", tag)
		}
		httpanswer.Declare(w, httpanswer.Download)
		w.Header().Set("Content-Type", answerType)
		w.Header().Set("Content-Disposition", attachmentDisposition(filename))
		w.Header().Set("Cache-Control", documentkit.TaggedAnswerCacheControl)
		w.Header().Set("Content-Length", strconv.Itoa(len(markdown)))
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, markdown)
	}
}

func (s *Server) readDocumentVersion(ctx context.Context, q core.Queryer, artifact model.Artifact, number int, options ArtifactVersionOptions) (ArtifactVersionText, bool, error) {
	version, stored, err := documentkit.Of(s.Server).LoadVersion(ctx, q, artifact.ID, number)
	if err != nil || stored == nil {
		return ArtifactVersionText{}, false, err
	}
	markdown := stored.Text
	var blocks *[]model.ArtifactBlock
	if options.Blocks {
		rendered, listed, err := docs.VersionBlocks(artifact.ID, *stored)
		if err == nil && options.TaskIdentities {
			err = docs.AddVersionTaskIdentities(ctx, q, artifact.ID, artifact.RefKey, number, listed)
		}
		if err != nil {
			return ArtifactVersionText{}, false, err
		}
		if listed == nil {
			listed = []model.ArtifactBlock{}
		}
		markdown, blocks = rendered, &listed
		size := len(markdown)
		version.Size = &size
	}
	hash := sha256.Sum256([]byte(markdown))
	sha := hex.EncodeToString(hash[:])
	version.SHA256 = &sha
	version.Authors = core.VisibleVersionAuthors(ctx, artifact.Project, version.Authors)
	return ArtifactVersionText{Markdown: markdown, Version: version, Blocks: blocks}, true, nil
}

func (s *Server) drawVersion(ctx context.Context, headers http.Header, artifactID string, answer *ArtifactVersionText) (err error) {
	reader := s.readVersionDisplayTrees(ctx, texttrees.WantedBy(headers))
	reader.Text(&answer.MarkdownTree, answer.Markdown)
	reader.Resolve()
	if answer.MarkdownTree != nil {
		answer.MarkdownTree, err = pmdoc.VersionDisplayTree(artifactID, answer.MarkdownTree)
	}
	return err
}

const newerVersionProbe = `(select newer.number from artifact_versions newer where newer.artifact_id = $1 and newer.number > $2 order by newer.number limit 1) is not null`

const newerVersionStatement = `select ` + newerVersionProbe

func (s *Server) versionName(ctx context.Context, artifact model.Artifact, number int) (string, error) {
	var newer bool
	if err := s.Deps.Store.Pool.QueryRow(ctx, newerVersionStatement, artifact.ID, number).Scan(&newer); err != nil {
		return "", fmt.Errorf("read whether a newer version follows: %w", err)
	}
	return versionFilename(artifact.Name, true, number, newer), nil
}

type CreateVersionInput struct {
	Summary string       `json:"summary" required:"true"`
	Actor   *model.Actor `json:"actor"`
}

func (s *Server) CreateNamedVersion(w http.ResponseWriter, r *http.Request) {
	var input CreateVersionInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.NameVersion(w, r, input)
}

func (s *Server) NameVersion(w http.ResponseWriter, r *http.Request, input CreateVersionInput) {
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	summary := strings.TrimSpace(pmdoc.LineFeeds(input.Summary))
	if summary == "" {
		core.WriteError(w, r, apicode.InvalidVersion, "named versions require a summary")
		return
	}
	if err := validateArtifactRequestRef(r); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	artifact, err := documentkit.Of(s.Server).LoadArtifactRowForRequest(r.Context(), pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.SuccessorValue(r, "id", artifact.ID)
	eventOwner := core.OwnerForArtifact(artifact)
	tx, err := s.BeginInTurn(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := s.RequireOpenOwner(ctx, tx, eventOwner); err != nil {
			return err
		}
		if artifact.Kind != "doc" {
			return core.Errorf(apicode.NotDocument, "artifact is not a document")
		}
		return documentkit.Of(s.Server).RequirePlanDocumentWrite(r, tx, artifact, actor)
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.Deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	named, err := s.Deps.Docs.NamedVersion(documentCtx, artifact.ID, summary, actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	version := named.Version
	diff, err := s.NamedVersionDiff(r.Context(), tx, ledger, artifact.ID, version)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	event, err := documentkit.Of(s.Server).CommitArtifactVersionEvent(ledger, eventOwner, actor, artifact.ID, artifact.Name, named, diff)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := ledger.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.PublishAt(r.Context(), ledger.CommittedAt(), *event)
	routing.WriteJSON(w, http.StatusCreated, core.VisibleArtifactVersion(r.Context(), artifact.Project, version))
}

func loadVersionRow(ctx context.Context, q core.Queryer, artifact model.Artifact, number int) (model.Version, error) {
	version, err := core.ScanVersion(q.QueryRow(ctx, `
		select `+core.VersionColumns+`
		from artifact_versions v where v.artifact_id = $1 and v.number = $2
	`, artifact.ID, number), nil)
	if err != nil {
		return model.Version{}, err
	}
	versions := []model.Version{version}
	model.StateFileTokens(artifact.Kind, versions)
	return versions[0], nil
}
