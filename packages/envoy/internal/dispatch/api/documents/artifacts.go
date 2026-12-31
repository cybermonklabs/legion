package documents

import (
	"context"

	"errors"

	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/docs"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/store"

	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"io"
	"log/slog"
	"mime"
	"slices"
	"strconv"
	"strings"
)

func (s *Server) listArtifacts(w http.ResponseWriter, r *http.Request) {
	includeDeleted, ok := IncludeDeletedQuery(w, r)
	if !ok {
		return
	}
	latest, err := issuekit.SingleReadForm(r.URL.Query()["versions"], "versions", "latest")
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var shape core.ReadShape
	shape.Flag("include_deleted", includeDeleted)
	if latest {
		shape.Members = append(shape.Members, core.ReadShapeMember{Name: "versions", Value: "latest"})
	}
	core.NoteReadShape(r.Context(), shape)
	if latest {
		s.listLatestIssueArtifacts(w, r, includeDeleted)
		return
	}
	artifacts, err := s.loadArtifacts(r.Context(), s.Deps.Store.Pool, r.PathValue("key"), includeDeleted)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	reads := ArtifactReads(r.Context(), artifacts, reader)
	reader.Resolve()
	ApprovalsAtTheCut(r.Context(), artifacts)
	core.WriteJSON(w, http.StatusOK, reads)
}

func (s *Server) listLatestIssueArtifacts(w http.ResponseWriter, r *http.Request, includeDeleted bool) {
	ctx, pool := r.Context(), s.Deps.Store.Pool
	statement := documentkit.IssueArtifactsStatement
	if includeDeleted {
		statement = issueArtifactsWithDeletedStatement
	}
	rows, err := pool.Query(ctx, statement, r.PathValue("key"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	artifacts, err := documentkit.CollectArtifacts(rows)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	counts := make(map[string]int, len(artifacts))
	batch := &pgx.Batch{}
	apply := documentkit.QueueLatestArtifactDetails(ctx, batch, documentkit.ArtifactPointers(artifacts), counts)
	if batch.Len() > 0 {
		if err := pool.SendBatch(ctx, batch).Close(); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	apply()
	ApprovalsAtTheCut(ctx, artifacts)
	reader := s.ReadDisplayTrees(ctx, texttrees.Wanted(r))
	reads := documentkit.ArtifactReadsWithVersionCounts(ctx, artifacts, counts, reader)
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, reads)
}

func (s *Server) uploadArtifact(w http.ResponseWriter, r *http.Request) {
	issueKey := r.PathValue("key")
	s.UploadArtifactFor(w, r, core.ArtifactTarget{IssueKey: &issueKey})
}

func (s *Server) getArtifactTextByID(w http.ResponseWriter, r *http.Request) {
	s.WriteArtifactText(w, r, textNotFound)
}

func textNotFound(err error) error {
	if !documentkit.IsArtifactNotFound(err) && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	return core.Errorf(apicode.ArtifactTextNotFound, "%s", textNotFoundMessage)
}

const textNotFoundMessage = "This document was removed. Edits saved in this browser are kept: reload, then open the Inbox to copy or discard them."

func (s *Server) getArtifactBlockPath(w http.ResponseWriter, r *http.Request) {
	artifact, err := documentkit.Of(s.Server).LoadArtifactForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		core.WriteError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	path, err := s.Deps.Docs.BlockPath(r.Context(), artifact.ID, r.PathValue("block_id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, path)
}

func (s *Server) versionHoldsBytes(ctx context.Context, artifactID string, number int) (bool, error) {
	var holds bool
	if err := s.Deps.Store.Pool.QueryRow(ctx, `
		select content is not null or sha256 is not null from artifact_versions
		where artifact_id = $1::uuid and number = $2
	`, artifactID, number).Scan(&holds); err != nil {
		return false, err
	}
	return holds, nil
}

const issueArtifactsWithDeletedStatement = `
		select ` + docs.ArtifactColumns + `
		from artifacts` + docs.ArtifactDeletionJoin + ` where issue_key = $1 and not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id) order by created_at, id
	`

func (s *Server) loadArtifacts(ctx context.Context, q core.Queryer, issueKey string, includeDeleted bool) ([]model.Artifact, error) {
	statement := documentkit.IssueArtifactsStatement
	if includeDeleted {
		statement = issueArtifactsWithDeletedStatement
	}
	return ListedArtifacts(ctx, q, statement, issueKey)
}

func resolveDocumentReference[T any](
	ctx context.Context,
	s *core.Server,
	q core.Queryer,
	target core.ArtifactTarget,
	reference string,
	bySlug func(slug string) (T, error),
	byID func(id string) (T, error),
) (T, error) {
	return documentkit.ResolveDocumentReferenceMatch(ctx, s, q, target, reference, bySlug, func(matched model.Artifact) (T, error) {
		return byID(matched.ID)
	})
}

func (s *Server) beginArtifactWrite(w http.ResponseWriter, r *http.Request) (pgx.Tx, model.Artifact, core.ArtifactTarget, bool) {
	tx, artifact, target, _, ok := s.openArtifactWrite(w, r, false)
	return tx, artifact, target, ok
}

func (s *Server) openArtifactWrite(w http.ResponseWriter, r *http.Request, markWrite bool) (pgx.Tx, model.Artifact, core.ArtifactTarget, bool, bool) {
	ctx := r.Context()
	artifact, err := core.LoadArtifactRowByID(ctx, s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, model.Artifact{}, core.ArtifactTarget{}, false, false
	}
	var target core.ArtifactTarget
	switch {
	case artifact.IssueKey != nil:
		target.IssueKey = artifact.IssueKey
	case artifact.Project != "":
		target.Project = artifact.Project
	}
	var locked model.Artifact
	open := true
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		switch {
		case target.IssueKey != nil:
			open, err = IssueArtifactWriteOpen(ctx, *target.IssueKey, core.LockedOwnerRead(tx), markWrite)
		case target.Project != "":
			if err = docs.LockProjectArtifacts(ctx, tx, target.Project); err == nil {
				err = store.LockOwner(ctx, tx, store.ArtifactOwner(artifact.ID))
			}
		}
		if err == nil {
			locked, err = ArtifactWriteRow(ctx, tx, artifact.ID, markWrite)
		}
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, model.Artifact{}, core.ArtifactTarget{}, false, false
	}
	return tx, locked, target, open, true
}

func IssueArtifactWriteOpen(ctx context.Context, issueKey string, read core.OwnerRead, markWrite bool) (bool, error) {
	_, open, err := core.OwnerStatus(ctx, core.IssueOwner(issueKey), read, core.ReadsDeleted)
	if err != nil || markWrite {
		return open, err
	}
	return open, core.RefuseClosed(open, core.RefusedWhenClosed)
}

func ArtifactWriteRow(ctx context.Context, q core.Queryer, id string, markWrite bool) (model.Artifact, error) {
	locked, err := core.LoadArtifactRowByID(ctx, q, id)
	if err != nil || markWrite {
		return locked, err
	}
	return locked, core.ArtifactDeletedError(locked)
}

const (
	MaxNewArtifactKeyBytes = 2692
)

func IncludeDeletedQuery(w http.ResponseWriter, r *http.Request) (includeDeleted, ok bool) {
	includeDeleted, present, valid := apiform.QueryBool(r.URL.Query(), "include_deleted", false, false)
	if present && !valid {
		core.WriteError(w, r, apicode.InvalidQuery, "include_deleted must be true or false")
		return false, false
	}
	return includeDeleted, true
}

type JsonAgentArtifactUpload struct {
	Name         string                  `json:"name" required:"true"`
	Content      *string                 `json:"content"`
	Primary      json.RawMessage         `json:"primary"`
	Summary      string                  `json:"summary"`
	Actor        *model.Actor            `json:"actor"`
	Precondition *model.EditPrecondition `json:"precondition"`
}

func (body JsonAgentArtifactUpload) upload() documentkit.JsonArtifactUpload {
	return documentkit.JsonArtifactUpload{
		Name: body.Name, Content: body.Content, Primary: body.Primary, Summary: body.Summary,
		Actor: body.Actor, Precondition: body.Precondition,
	}
}

type ArtifactUploadResponse struct {
	Artifact model.Artifact `json:"artifact"`
	Version  model.Version  `json:"version"`
}

type uploadAnswer func(ctx context.Context, q core.Queryer, artifact model.Artifact, version model.Version) (any, error)

func answerUploadV1(ctx context.Context, _ core.Queryer, artifact model.Artifact, version model.Version) (any, error) {
	artifact = core.VisibleArtifactAttribution(ctx, artifact)
	version.Authors = core.VisibleVersionAuthors(ctx, artifact.Project, version.Authors)
	return uploadBodyV1(artifact, version), nil
}

func uploadBodyV1(artifact model.Artifact, version model.Version) ArtifactUploadResponse {
	return ArtifactUploadResponse{Artifact: artifact, Version: version}
}

func (s *Server) ReplayUpload(read func(context.Context, *http.Request, core.UploadRecovery) (any, error)) func(w http.ResponseWriter, r *http.Request, point core.UploadRecovery, stored []byte) {
	return func(w http.ResponseWriter, r *http.Request, point core.UploadRecovery, _ []byte) {
		body, err := read(r.Context(), r, point)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		core.WriteJSON(w, http.StatusCreated, body)
	}
}

func (s *Server) replayedUploadV1(ctx context.Context, _ *http.Request, point core.UploadRecovery) (any, error) {
	artifact, err := s.LoadArtifact(ctx, s.Deps.Store.Pool, point.ArtifactID)
	if err != nil {
		return nil, err
	}
	index, found := slices.BinarySearchFunc(artifact.Versions, point.Version, func(v model.Version, number int) int {
		return cmp.Compare(v.Number, number)
	})
	if !found {
		return nil, pgx.ErrNoRows
	}
	return answerUploadV1(ctx, nil, artifact, artifact.Versions[index])
}

func (s *Server) UploadArtifactFor(w http.ResponseWriter, r *http.Request, target core.ArtifactTarget) {
	prepared := preparedArtifactUpload(r)
	if prepared == nil {
		prepared = &documentkit.ArtifactUploadPreparation{}
		defer prepared.Close()
		documentkit.Of(s.Server).PrepareArtifactUpload(w, r, prepared, documentkit.ArtifactUploadMediaType(r))
	}
	if prepared.Err != nil {
		s.WriteHandlerError(w, r, prepared.Err)
		return
	}
	input, ok := s.readPreparedArtifactUpload(w, r, prepared)
	if !ok {
		return
	}
	s.storeUpload(w, r, input, target, answerUploadV1)
}

func (s *Server) storeUpload(w http.ResponseWriter, r *http.Request, input documentkit.ArtifactUploadInput, target core.ArtifactTarget, answer uploadAnswer) {
	actor, ok := s.RequireActor(w, r, input.Supplied)
	if !ok {
		return
	}
	input.Summary = pmdoc.LineFeeds(input.Summary)
	kind, storedType, err := UploadKind(input, target)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	input.ContentType = storedType
	s.storeArtifact(w, r, input, actor, kind, target, answer)
}

func UploadKind(input documentkit.ArtifactUploadInput, target core.ArtifactTarget) (kind, storedType string, err error) {
	if input.Name == "" {
		return "", "", core.InputErrorf("name", apicode.InvalidArtifact, "artifact name is required")
	}
	if len(input.Content) > core.MaxArtifactBlobSize {
		return "", "", core.ErrUploadTooLarge
	}
	mediaType, _, err := mime.ParseMediaType(input.ContentType)
	if err != nil {
		return "", "", core.Errorf(apicode.InvalidArtifact, "invalid artifact content type")
	}
	kind, storedType = artifactKind(mediaType, input.ContentType, input.Content)
	if kind == "doc" && target.Session != "" {
		return "", "", core.Errorf(apicode.ArtifactInput, "%s", agentOwnsFilesOnly)
	}
	if kind == "doc" {
		if refusal := documentkit.DocumentTextRefusal(input.Content, input.File); refusal != nil {
			return "", "", refusal
		}
	}
	if kind != "doc" {
		if refusal := core.UnstorableText("file Content-Type", input.ContentType); refusal != nil {
			return "", "", refusal
		}
	}
	if input.Precondition != nil {
		if refusal := docs.ValidateUploadPrecondition(*input.Precondition); refusal != nil {
			return "", "", refusal
		}
	}
	return kind, storedType, nil
}

func (s *Server) WriteUploadDocumentError(w http.ResponseWriter, r *http.Request, tx pgx.Tx, err error, name, artifactID string) {
	var stale *docs.ErrPreconditionFailed
	if errors.As(err, &stale) {
		version, readErr := documentkit.SettledVersionNumber(r.Context(), tx, artifactID)
		if readErr != nil {
			s.WriteHandlerError(w, r, readErr)
			return
		}
		core.WriteEditPrecondition(w, r, uploadPreconditionBody(stale, version))
		return
	}
	if errors.Is(err, docs.ErrPreconditionUnavailable) {
		s.WriteUploadNoTokenError(w, r, name)
		return
	}
	s.WriteHandlerError(w, r, err)
}

func uploadPreconditionBody(stale *docs.ErrPreconditionFailed, version int) core.EditPreconditionError {
	body := core.EditPreconditionBody(stale)
	body.Current.Version = &version
	body.Error += "; " + core.UploadAdvice("document")
	return body
}

func FileBaseRefusal(kind, name string, base *model.EditPrecondition, standing model.Version) error {
	switch {
	case base == nil:
		return nil
	case standing.Token == nil:
		return uploadNoTokenRefusal(name)
	case base.Document == *standing.Token:
		return nil
	}
	return &core.FileBaseMismatch{Kind: kind, Name: name, Named: base.Document, Standing: standing}
}

func uploadNoTokenRefusal(name string) error {
	return core.Errorf(apicode.PreconditionFailed,
		"%q has no token for an upload to name: send it again naming no token", name)
}

func (s *Server) WriteUploadNoTokenError(w http.ResponseWriter, r *http.Request, name string) {
	s.WriteHandlerError(w, r, uploadNoTokenRefusal(name))
}

func (s *Server) queueFileVersion(
	ctx context.Context,
	db store.Queryer,
	ledger *docs.Ledger,
	artifactID string,
	input documentkit.ArtifactUploadInput,
	sha string,
	summary *string,
	actor model.Actor,
) (model.Version, error) {
	authors, err := core.EncodeJSON([]model.Actor{actor})
	if err != nil {
		return model.Version{}, err
	}
	number, createdAt, err := ledger.NextVersion(ctx, artifactID)
	if err != nil {
		return model.Version{}, err
	}
	size := len(input.Content)
	token := model.FileVersionToken(sha)
	version := model.Version{
		Number: number, Named: summary != nil, Summary: summary, CreatedAt: createdAt,
		Size: &size, MIME: &input.ContentType, SHA256: &sha, Token: &token,
	}
	if err := json.Unmarshal(authors, &version.Authors); err != nil {
		return model.Version{}, err
	}
	content := input.Content
	if s.Deps.Files != nil {
		keep, err := fleetServesFilesFromRows(ctx, db)
		if err != nil {
			return model.Version{}, err
		}
		if !keep {
			content = nil
		}
	}
	return version, core.QueueExec(ledger, `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors, named, summary, created_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
	`, artifactID, number, content, input.ContentType, size, sha, authors, version.Named, summary, createdAt)
}

func newestFileVersion(ctx context.Context, q core.Queryer, kind, artifactID string) (model.Version, error) {
	version, err := core.ScanVersion(q.QueryRow(ctx, `
		select `+core.VersionColumns+`
		from artifact_versions v where v.artifact_id = $1 order by v.number desc limit 1
	`, artifactID), nil)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Version{}, nil
	}
	if err != nil {
		return model.Version{}, fmt.Errorf("read the newest version of a file: %w", err)
	}
	versions := []model.Version{version}
	model.StateFileTokens(kind, versions)
	return versions[0], nil
}

func (s *Server) personScoped(r *http.Request, actor model.Actor) bool {
	return actor.Kind != "user" && s.CallerHoldsScope(r, model.ScopePerson)
}

func (s *Server) storeArtifact(
	w http.ResponseWriter,
	r *http.Request,
	input documentkit.ArtifactUploadInput,
	actor model.Actor,
	kind string,
	target core.ArtifactTarget,
	answer uploadAnswer,
) {
	if target.IssueKey != nil {
		if err := conversationkit.Of(s.Server).RefuseOwnerBeforeResolving(r.Context(), core.IssueOwner(*target.IssueKey), core.RefusedWhenClosed); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	checksum := sha256.Sum256(input.Content)
	sha := hex.EncodeToString(checksum[:])
	if !s.putUploadedFile(w, r, kind, sha, input, target) {
		return
	}
	if kind == "doc" {
		var ok bool
		if r, ok = documentkit.Of(s.Server).WithDocumentWriter(w, r); !ok {
			return
		}
	}
	personScoped := kind == "doc" && s.personScoped(r, actor)
	if kind == "doc" {
		documentkit.Of(s.Server).PauseUploadWrite(r.Context(), target, input.Name)
	}
	newDocument := uuid.NewString()
	var destination UploadDestination
	tx, err := s.BeginInTurn(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		if destination, err = s.lockUploadDestination(ctx, tx, target, input, kind, newDocument); err != nil || kind != "doc" {
			return err
		}
		return documentkit.Of(s.Server).RequirePlanDocumentWrite(r, tx, destination.Uploaded(target, kind), actor)
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.Deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	if personScoped {
		documentCtx = docs.WithPersonScope(documentCtx)
	}
	var session *string
	if target.Session != "" {
		session = &target.Session
	}
	artifact, created, converted := destination.Artifact, destination.Created, destination.Converted
	var documentNode graphstore.Uncaused
	switch {
	case created:
		artifact, documentNode, err = docs.QueueNewArtifact(r.Context(), ledger, docs.NewArtifact{
			ID: artifact.ID, IssueKey: target.IssueKey, Project: destination.project, Session: session, RefPrefix: target.RefPrefix(),
			Slug: destination.slug, Name: input.Name, Kind: kind, Role: destination.role, CreatedBy: actor,
		})
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	case converted:
		if err := core.QueueExec(ledger, `update artifacts set kind = 'doc', role = $2 where id = $1 and kind <> 'doc'`, artifact.ID, *destination.role); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := core.QueueExec(ledger, `delete from file_text where artifact_id = $1`, artifact.ID); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		artifact.Kind, artifact.Role = kind, *destination.role
	}
	if !created && artifact.Role == "" {
		if role := DocumentRole(target, artifact.Kind, artifact.Slug); role != nil {
			if err := core.QueueExec(ledger, `
				update artifacts set role = $2 where id = $1 and role is null
			`, artifact.ID, *role); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			artifact.Role = *role
		}
	}

	var version model.Version
	var documentSummary *string
	if input.Summary != "" {
		documentSummary = &input.Summary
	}
	var documentMarkdown string
	var documentReadBack *pmdoc.Node
	var documentChanges model.ReferenceChanges
	var indexedBlocks graphstore.Uncaused
	var repaired bool
	if kind == "doc" {
		written, err := docs.WriteDocumentText(documentCtx, s.Deps.Docs, artifact.ID, string(input.Content), actor, documentSummary, created || converted, DocumentPrecondition(input.Precondition, input.DeleteCount))
		if err != nil {
			s.WriteUploadDocumentError(w, r, tx, err, input.Name, artifact.ID)
			return
		}
		documentMarkdown, version, documentReadBack, documentChanges, indexedBlocks = written.Markdown, written.Version, written.ReadBack, written.Changes, written.Blocks
		repaired = written.Repaired
	} else {
		if err := FileBaseRefusal(kind, input.Name, input.Precondition, destination.Standing()); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		version, err = s.queueFileVersion(r.Context(), tx, ledger, artifact.ID, input, sha, documentSummary, actor)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if kind == "file" && target.Session == "" {
			state, text := store.FileTextColumns(input.Content)
			if err := core.QueueExec(ledger, store.WriteFileText, artifact.ID, version.Number, state, text); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		return core.QueueRequestKeyRecovery(r.Context(), b, core.UploadRecovery{ArtifactID: artifact.ID, Version: version.Number})
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var diff *string
	if !created && kind == "doc" {
		if err := docs.MoveApprovalAsk(
			documentCtx, tx, s.Deps.Events, artifact.ID, version, documentMarkdown, actor, false,
		); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := docs.CarryUploadedApproval(
			documentCtx, tx, s.Deps.Events, s.Deps.SpecForm.CarryBreaksForm, artifact.ID, version.Number, documentMarkdown, documentReadBack,
		); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		diff, err = s.NamedVersionDiff(r.Context(), tx, ledger, artifact.ID, version)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	written := core.OwnerForArtifact(artifact).Event(actor)
	if created {
		artifact.Versions = []model.Version{version}
		written = model.ArtifactCreated.New(written, actor, docs.ArtifactCreatedEventPayload(artifact, documentChanges))
	} else {
		written = model.ArtifactVersion.New(written, actor,
			docs.ArtifactVersionEventPayload(artifact.ID, artifact.Name, version, diff, documentChanges))
	}
	var published []*model.Event
	blockCause := graphstore.NoEvent
	if target.OwnsEvents() {
		stampKind := ""
		if kind == "doc" {
			stampKind = "artifact"
		}
		event, err := s.QueueStampedEvent(ledger, written, stampKind, artifact.ID)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		blockCause = graphstore.LatestEvent
		published = append(published, event)
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, indexedBlocks, blockCause)
		return nil
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, documentNode, blockCause)
		return nil
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var superseded *displaymodel.SupersededApproval
	var moved *displaymodel.MovedApprovalRequest
	if kind == "doc" && !created {
		route := core.RouteName(r.Context())
		superseded = s.supersededApprovalAdvice(
			r.Context(), tx, ledger, route, core.ArtifactIssueKey(artifact), artifact.ID, version.Number,
		)
		moved = s.movedApprovalRequestAdvice(
			r.Context(), tx, ledger, route, core.ArtifactIssueKey(artifact), artifact.ID,
		)
	}
	var advice *displaymodel.WriteAdvice
	if target.IssueKey != nil && destination.issueStatus != nil {
		advice = documentkit.Of(s.Server).WriteAdvice(
			r.Context(), tx, core.RouteName(r.Context()), *target.IssueKey, actor, documentkit.AdviceAsks{}, *destination.issueStatus, "", false,
		)
	}
	var responsePayload any
	if err := ledger.CommitReading(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		responsePayload, err = answer(ctx, tx, artifact, version)
		return err
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if input.FilePicker && target.Session != "" {
		accesslog.NoteFilePickerUpload(r.Context(), artifact.ID, version.Number)
	}
	if !created && !converted && input.Precondition == nil {
		switch {
		case kind != "doc":
			s.noteUnguardedFileReplacement(artifact)
		case repaired:
			s.noteDocumentRepair(artifact)
		default:
			s.noteUnguardedReplacement(artifact)
		}
	}
	if kind == "doc" {
		s.Deps.Docs.ScheduleSettlement(artifact.ID)
	}
	s.Publish(r.Context(), core.AppendedEvents(published...)...)
	var blocks *displaymodel.DocumentBlocks
	if kind == "doc" {
		blocks = documentkit.DocumentBlocksFor(documentReadBack, documentMarkdown)
	}
	if advice != nil {
		advice.DocumentBlocks = blocks
		advice.SupersededApproval = superseded
		advice.MovedApprovalRequest = moved
	}
	if target.IssueKey != nil && advice != nil {
		core.WriteJSON(w, http.StatusCreated, displaymodel.WithAdvice(responsePayload, advice))
	} else if blocks != nil || superseded != nil || moved != nil {
		core.WriteJSON(w, http.StatusCreated, displaymodel.WithRawAdvice(responsePayload, DocumentWriteAdvice{
			DocumentBlocks: blocks, SupersededApproval: superseded, MovedApprovalRequest: moved,
		}))
	} else {
		core.WriteJSON(w, http.StatusCreated, responsePayload)
	}
}

type UploadDestination struct {
	Artifact  model.Artifact `json:"-" dispatch:"private"`
	Created   bool           `json:"-" dispatch:"private"`
	Converted bool           `json:"-" dispatch:"private"`
	slug      string
	role      *string

	project, issueStatus *string
}

func (s *Server) lockUploadDestination(ctx context.Context, tx pgx.Tx, target core.ArtifactTarget, input documentkit.ArtifactUploadInput, kind, newDocument string) (UploadDestination, error) {
	var issueStatus, project *string
	var err error
	switch {
	case target.Session != "":
		err = lockAgentArtifacts(ctx, tx, target.Session)
	case target.IssueKey != nil:
		if issueStatus, err = s.RequireOpenOwnerStatus(ctx, tx, core.IssueOwner(*target.IssueKey)); err == nil {
			err = tx.QueryRow(ctx, `select project_key from issues where key = $1`, *target.IssueKey).Scan(&project)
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
			err = refuseRetiredUnderOwnerLock(ctx, tx, destination.Artifact, input.Name)
		}
		if err != nil {
			return UploadDestination{}, err
		}
	}
	if err := FirstUploadTokenRefusal(destination, input.Name, input.Precondition); err != nil {
		return UploadDestination{}, err
	}
	destination.project, destination.issueStatus = project, issueStatus
	return destination, nil
}

func (destination UploadDestination) Uploaded(target core.ArtifactTarget, kind string) model.Artifact {
	artifact := destination.Artifact
	if destination.Created {
		artifact = model.Artifact{IssueKey: target.IssueKey, Slug: destination.slug, Project: core.LegionProjectOf(target.RefPrefix())}
	}
	artifact.Kind = kind
	if destination.role != nil {
		artifact.Role = *destination.role
	}
	return artifact
}

func (destination UploadDestination) Standing() model.Version {
	if count := len(destination.Artifact.Versions); count > 0 {
		return destination.Artifact.Versions[count-1]
	}
	return model.Version{}
}

func (s *Server) UploadDestinationOf(ctx context.Context, q core.Queryer, target core.ArtifactTarget, name, kind string) (UploadDestination, error) {
	artifact, err := s.FindArtifactByNameOrSlug(ctx, q, target, name)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if refusal := NewArtifactNameRefusal(name); refusal != nil {
			return UploadDestination{}, refusal
		}
		if refusal := core.DecisionsAreNodes(target, name); refusal != nil {
			return UploadDestination{}, refusal
		}
		slug, err := s.nextArtifactSlug(ctx, q, target, name)
		if err != nil {
			return UploadDestination{}, err
		}
		if refusal := fileUnderRoleNameRefusal(target, kind, name, nil, slug); refusal != nil {
			return UploadDestination{}, refusal
		}
		if refusal := newArtifactKeyRefusal(target, slug); refusal != nil {
			return UploadDestination{}, refusal
		}
		return UploadDestination{Created: true, slug: slug, role: DocumentRole(target, kind, slug)}, nil
	case err != nil:
		return UploadDestination{}, err
	}
	if refusal := core.ArtifactDeletedError(artifact); refusal != nil {
		return UploadDestination{}, refusal
	}
	if refusal := fileUnderRoleNameRefusal(target, kind, name, &artifact, ""); refusal != nil {
		return UploadDestination{}, refusal
	}
	if artifact.Retired {
		return UploadDestination{}, readRetiredDocumentRefusal(ctx, q, artifact, name)
	}
	if artifact.Kind == kind {
		return UploadDestination{Artifact: artifact}, nil
	}
	role := DocumentRole(target, kind, artifact.Slug)
	if role == nil {
		return UploadDestination{}, artifactKindMismatch(name, artifact, kind)
	}
	return UploadDestination{Artifact: artifact, Converted: true, role: role}, nil
}

func BlankUploadRefusal(destination UploadDestination, name, kind string) error {
	switch {
	case destination.Created && destination.role != nil:
		return createRoleNameRefusal(name, destination.slug, *destination.role)
	case destination.Created:
		return nil
	case destination.Converted:
		return artifactKindMismatch(name, destination.Artifact, kind)
	}
	return blankWriteToADocumentThatExists(name, destination.Artifact)
}

func FirstUploadTokenRefusal(destination UploadDestination, name string, precondition *model.EditPrecondition) error {
	if (destination.Created || destination.Converted) && precondition != nil {
		return uploadNoTokenRefusal(name)
	}
	return nil
}

func (s *Server) GetArtifact(w http.ResponseWriter, r *http.Request) {
	artifact, err := documentkit.Of(s.Server).LoadArtifactForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	read := documentkit.ArtifactRead{Artifact: core.VisibleArtifactAttribution(r.Context(), artifact)}
	read.Shape(reader)
	reader.Resolve()
	documentkit.ApprovalAtTheCut(r.Context(), artifact.Approval, "")
	if artifact.Retired {
		w.Header().Set(contracts.DispatchDocumentRetiredHeader, contracts.DispatchDocumentRetiredValue)
	}
	core.WriteJSON(w, http.StatusOK, read)
}

func (s *Server) GetArtifactText(w http.ResponseWriter, r *http.Request) {
	s.WriteArtifactText(w, r, func(err error) error { return err })
}

type OutsideSchemaText struct {
	Code        string `json:"code"`
	DeleteCount *int64 `json:"delete_count"`
	Error       string `json:"error"`
}

func (s *Server) WriteArtifactText(w http.ResponseWriter, r *http.Request, notFound func(error) error) {
	withBlocks := r.URL.Query().Get("blocks") == "true"
	var shape core.ReadShape
	shape.Flag("blocks", withBlocks)
	core.NoteReadShape(r.Context(), shape)
	artifact, err := s.loadArtifactRowForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, notFound(err))
		return
	}
	if artifact.Kind != "doc" {
		core.WriteError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	answer, err := s.artifactTextBody(r, artifact.ID, withBlocks)
	var outside *docs.OutsideSchemaError
	if errors.As(err, &outside) {
		s.writeOutsideSchemaText(w, r, artifact.ID, outside, notFound)
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, notFound(err))
		return
	}
	if answer.DeleteCount, err = s.documentDeleteCount(r.Context(), artifact.ID); err != nil {
		s.WriteHandlerError(w, r, notFound(err))
		return
	}
	if texttrees.Wanted(r) {
		reader := s.ReadDisplayTrees(r.Context(), true)
		reader.Text(&answer.MarkdownTree, answer.Markdown)
		documentkit.ShapeTextAsks(reader, answer.Asks)
		reader.Resolve()
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) writeOutsideSchemaText(w http.ResponseWriter, r *http.Request, artifactID string, outside *docs.OutsideSchemaError, notFound func(error) error) {
	deletes, err := s.documentDeleteCount(r.Context(), artifactID)
	if err != nil {
		s.WriteHandlerError(w, r, notFound(err))
		return
	}
	core.WriteBody(w, r, apicode.DocSchema, 0, func(name string) any {
		return OutsideSchemaText{Code: name, DeleteCount: deletes, Error: outside.Error()}
	})
	s.LogHandlerError(r, slog.LevelWarn, "dispatch: API document outside Proof schema", outside)
}

func (s *Server) artifactTextBody(r *http.Request, artifactID string, withBlocks bool) (documentkit.ArtifactText, error) {
	return documentkit.Of(s.Server).DocumentText(r.Context(), artifactID, withBlocks, !documentkit.ReadsAsks(r))
}

func (s *Server) documentDeleteCount(ctx context.Context, artifactID string) (*int64, error) {
	var deletes int64
	if err := s.Deps.Store.Pool.QueryRow(ctx, `
		select coalesce(d.delete_count, 0) from artifacts a left join artifact_deletions d on d.artifact_id = a.id where a.id = $1
	`, artifactID).Scan(&deletes); err != nil {
		return nil, fmt.Errorf("read the document's count of deletes: %w", err)
	}
	return &deletes, nil
}

func (s *Server) GetArtifactBlocks(w http.ResponseWriter, r *http.Request) {
	artifact, err := documentkit.Of(s.Server).LoadArtifactForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		core.WriteError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		blocks, err := s.artifactBlocksAtTheCut(r.Context(), artifact.ID)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, blocks)
		return
	}
	blocks, err := documentkit.Of(s.Server).DocumentBlocks(r.Context(), artifact.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, blocks)
}

type ArtifactVersionText struct {
	Markdown     string                   `json:"markdown"`
	MarkdownTree displaymodel.DisplayTree `json:"markdown_tree,omitempty"`
	model.Version
	Blocks *[]model.ArtifactBlock `json:"blocks,omitempty"`
}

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
	artifact, err := s.loadArtifactRowForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.SuccessorValue(r, "id", artifact.ID)
	s.ServeArtifactVersion(w, r, artifact, number, options, nil)
}

type ArtifactVersionOptions struct {
	Download       bool `json:"-" dispatch:"private"`
	Blocks         bool `json:"-" dispatch:"private"`
	TaskIdentities bool `json:"-" dispatch:"private"`
}

func (s *Server) ServeArtifactVersion(w http.ResponseWriter, r *http.Request, artifact model.Artifact, number int, options ArtifactVersionOptions, missing error) {
	ctx, pool := r.Context(), s.Deps.Store.Pool
	refuse := func(err error) {
		if missing != nil && errors.Is(err, pgx.ErrNoRows) {
			err = missing
		}
		s.WriteHandlerError(w, r, err)
	}
	var version model.Version
	var stored *versions.Stored
	var snapshot pgx.Tx
	var q core.Queryer = pool
	if artifact.Kind == "doc" && options.Blocks && options.TaskIdentities && !options.Download && number > 1 {
		var err error
		snapshot, err = pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			refuse(err)
			return
		}
		defer snapshot.Rollback(ctx)
		q = snapshot
	}
	if artifact.Kind == "doc" {
		var err error
		if version, stored, err = documentkit.Of(s.Server).LoadVersion(ctx, q, artifact.ID, number); err != nil {
			refuse(err)
			return
		}
	}
	if stored != nil {
		markdown := stored.Text
		if options.Download {
			filename, err := s.versionName(ctx, artifact, number)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			const answerType = "text/markdown; charset=utf-8"
			if core.RequestAPIVersion(r) == core.ApiV2 {
				tag := versionETag(markdown, filename, answerType)
				if versionNotModified(w, r, tag) {
					return
				}
				w.Header().Set("ETag", tag)
			}
			w.Header().Set("Content-Type", answerType)
			w.Header().Set("Content-Disposition", attachmentDisposition(filename))
			w.Header().Set("Cache-Control", documentkit.TaggedAnswerCacheControl)
			w.Header().Set("Content-Length", strconv.Itoa(len(markdown)))
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, markdown)
			return
		}
		var blocks *[]model.ArtifactBlock
		if options.Blocks {
			rendered, listed, err := docs.VersionBlocks(artifact.ID, *stored)
			if err == nil && options.TaskIdentities {
				err = docs.AddVersionTaskIdentities(ctx, q, artifact.ID, artifact.RefKey, number, listed)
			}
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if listed == nil {
				listed = []model.ArtifactBlock{}
			}
			markdown, blocks = rendered, &listed
			size := len(markdown)
			version.Size = &size
		}
		if snapshot != nil {
			if err := snapshot.Commit(ctx); err != nil {
				refuse(err)
				return
			}
		}
		hash := sha256.Sum256([]byte(markdown))
		sha := hex.EncodeToString(hash[:])
		version.SHA256 = &sha
		reader := s.readVersionDisplayTrees(r.Context(), texttrees.Wanted(r))
		version.Authors = core.VisibleVersionAuthors(ctx, artifact.Project, version.Authors)
		answer := ArtifactVersionText{Markdown: markdown, Version: version, Blocks: blocks}
		reader.Text(&answer.MarkdownTree, markdown)
		reader.Resolve()
		if answer.MarkdownTree != nil {
			stamped, err := pmdoc.VersionDisplayTree(artifact.ID, answer.MarkdownTree)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			answer.MarkdownTree = stamped
		}
		core.WriteJSON(w, http.StatusOK, answer)
		return
	}
	var content []byte
	var contentType, sha *string
	var size *int64
	var newer bool
	if err := q.QueryRow(ctx, `
		select content, mime, sha256, size, `+newerVersionProbe+`
		from artifact_versions where artifact_id = $1 and number = $2
	`, artifact.ID, number).Scan(&content, &contentType, &sha, &size, &newer); err != nil {
		refuse(err)
		return
	}
	if snapshot != nil {
		if err := snapshot.Commit(ctx); err != nil {
			refuse(err)
			return
		}
	}
	filename := versionFilename(artifact.Name, false, number, newer)
	s.serveFileVersion(w, r, artifact.ID, filename, number, content, contentType, sha, size)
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
	artifact, err := documentkit.Of(s.Server).LoadArtifactForRequest(r.Context(), pool, r)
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
	s.Publish(r.Context(), *event)
	core.WriteJSON(w, http.StatusCreated, version)
}

type EditArtifactResponse struct {
	Applied         int                           `json:"applied"`
	Changed         bool                          `json:"changed"`
	LostOps         []int                         `json:"lost_ops"`
	Token           string                        `json:"token"`
	UnchangedOps    []int                         `json:"unchanged_ops"`
	Version         *model.Version                `json:"version"`
	Written         string                        `json:"written"`
	UnguardedBlocks []model.EditBlockPrecondition `json:"unguarded_blocks,omitempty"`
}

func (s *Server) EditArtifact(w http.ResponseWriter, r *http.Request) {
	var input documentkit.EditArtifactInput
	body, err := core.DecodeJSONBody(r, &input)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.ApplyEdits(w, r, input, body)
}

func (s *Server) ApplyEdits(w http.ResponseWriter, r *http.Request, input documentkit.EditArtifactInput, body []byte) {
	if err := documentkit.ReplaceFieldsRefusal(input.Ops, body); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	r, ok := documentkit.Of(s.Server).WithDocumentWriter(w, r)
	if !ok {
		return
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	personScoped := s.personScoped(r, actor)
	artifact, err := documentkit.Of(s.Server).LoadArtifactForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.SuccessorValue(r, "id", artifact.ID)
	if err := editedDocumentRefusal(r.Context(), s.Deps.Store.Pool, artifact); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	documentkit.Of(s.Server).PauseContentWrite(r.Context(), artifact.ID)
	eventOwner := core.OwnerForArtifact(artifact)
	begin := s.BeginInTurn
	if len(input.Ops) != 0 || input.Precondition != nil {
		ctx, load := s.Deps.Docs.LoadBeforeLock(r.Context(), artifact.ID, *store.OwnerOf(artifact.IssueKey, &artifact.ID))
		r = r.WithContext(ctx)
		begin = func(ctx context.Context, opening func(context.Context, pgx.Tx) error) (pgx.Tx, error) {
			return s.BeginInTurnLoading(ctx, load, opening)
		}
	}
	var status *string
	tx, err := begin(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		if status, err = s.RequireOpenOwnerStatus(ctx, tx, eventOwner); err != nil {
			return err
		}
		if err := refuseRetiredUnderOwnerLock(ctx, tx, artifact, artifact.Name); err != nil {
			return err
		}
		if err := RefuseDeletedUnderOwnerLock(ctx, tx, artifact.ID); err != nil {
			return err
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
	mutation := core.GoingMutation(r.Context())
	documentCtx, err = mutation.GuardDocument(documentCtx, artifact)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if personScoped {
		documentCtx = docs.WithPersonScope(documentCtx)
	}
	if err := tokenlessPreconditionRefusal(input.Precondition); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	edit, err := s.Deps.Docs.ApplyOps(documentCtx, artifact.ID, input.Ops, actor, DocumentPrecondition(input.Precondition, input.DeleteCount))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var written *docs.VersionResult
	var published []*model.Event
	if edit.Changed {
		summary := strings.TrimSpace(pmdoc.LineFeeds(input.Summary))
		if summary != "" {
			namedVersion, err := s.Deps.Docs.NamedVersion(documentCtx, artifact.ID, summary, actor)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			written = &namedVersion
		} else {
			snapshot, err := s.Deps.Docs.SnapshotVersion(documentCtx, artifact.ID, actor)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if snapshot.Wrote {
				written = &snapshot
			}
		}
		if written != nil {
			var diff *string
			if written.Version.Named {
				diff, err = s.NamedVersionDiff(r.Context(), tx, ledger, artifact.ID, written.Version)
				if err != nil {
					s.WriteHandlerError(w, r, err)
					return
				}
			}
			event, err := documentkit.Of(s.Server).CommitArtifactVersionEvent(ledger, eventOwner, actor, artifact.ID, artifact.Name, *written, diff)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			published = append(published, event)
		}
	}
	var superseded *displaymodel.SupersededApproval
	var moved *displaymodel.MovedApprovalRequest
	if written != nil {
		superseded = s.supersededApprovalAdvice(
			r.Context(), tx, ledger, core.RouteName(r.Context()), core.ArtifactIssueKey(artifact), artifact.ID, written.Version.Number,
		)
		moved = s.movedApprovalRequestAdvice(
			r.Context(), tx, ledger, core.RouteName(r.Context()), core.ArtifactIssueKey(artifact), artifact.ID,
		)
	}
	var advice *displaymodel.WriteAdvice
	if artifact.IssueKey != nil && status != nil {
		advice = documentkit.Of(s.Server).WriteAdvice(
			r.Context(), tx, core.RouteName(r.Context()), *artifact.IssueKey, actor, documentkit.AdviceAsks{}, *status, "", len(edit.AddedAskBlocks) > 0,
		)
	}
	var version *model.Version
	if written != nil {
		version = &written.Version
	}
	unchanged := edit.Unchanged
	if unchanged == nil {
		unchanged = []int{}
	}
	responsePayload := EditArtifactResponse{
		Applied:         edit.Applied,
		Changed:         edit.Changed,
		Token:           edit.Token,
		UnchangedOps:    unchanged,
		Version:         version,
		Written:         edit.Written,
		UnguardedBlocks: edit.UnguardedBlocks,
	}
	var keep func(context.Context, pgx.Tx) error
	if mutation != nil {
		if version == nil {
			s.WriteHandlerError(w, r, core.ErrGoingMutation)
			return
		}
		keep = func(ctx context.Context, tx pgx.Tx) error {
			mutation.AnswerBody = core.GoingValue(responsePayload)
			return mutation.Keep(ctx, tx, nil, http.StatusOK)
		}
	}
	if err := ledger.CommitReading(r.Context(), keep); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	committed := s.Clock().Now()
	if edit.Applied > 0 {
		s.Deps.Docs.ScheduleSettlement(artifact.ID)
	}
	s.Publish(r.Context(), core.AppendedEvents(published...)...)
	responsePayload.LostOps = lostOps(ledger, artifact.ID)
	blocks := &displaymodel.EditBlocks{
		DecisionBlocksAdded: len(edit.AddedAskBlocks),
		DecisionBlockChecks: s.DecisionBlockChecks(r.Context(), artifact, edit.AddedAskBlocks, actor, committed,
			func(ctx context.Context) (model.Viewer, error) { return s.CallerViewer(r.WithContext(ctx)) }),
	}
	if artifact.IssueKey == nil || advice == nil {
		core.WriteJSON(w, http.StatusOK, displaymodel.WithRawAdvice(responsePayload, DocumentWriteAdvice{
			EditBlocks: blocks, SupersededApproval: superseded, MovedApprovalRequest: moved,
		}))
		return
	}
	advice.EditBlocks = blocks
	advice.SupersededApproval = superseded
	advice.MovedApprovalRequest = moved
	core.WriteJSON(w, http.StatusOK, displaymodel.WithAdvice(responsePayload, advice))
}

func tokenlessPreconditionRefusal(precondition *model.EditPrecondition) error {
	if precondition == nil || precondition.Document != "" || len(precondition.Blocks) != 0 {
		return nil
	}
	refusal := &docs.ErrInvalidPrecondition{Reason: "provide exactly one of document or blocks"}
	if precondition.Blocks == nil {
		return core.InputErrorf("precondition.document", apicode.InvalidPrecondition, "%s", refusal)
	}
	return refusal
}

func lostOps(ledger *docs.Ledger, artifactID string) []int {
	lost, known := ledger.LostOps(artifactID)
	if !known {
		return nil
	}
	if lost == nil {
		return []int{}
	}
	return lost
}

func ListedArtifacts(ctx context.Context, q core.Queryer, query string, args ...any) ([]model.Artifact, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	artifacts, err := documentkit.CollectArtifacts(rows)
	if err != nil {
		return nil, err
	}
	if err := core.LoadArtifactDetails(ctx, q, documentkit.ArtifactPointers(artifacts)); err != nil {
		return nil, err
	}
	return artifacts, nil
}

func (s *Server) WriteArtifactList(w http.ResponseWriter, r *http.Request, query string, args ...any) {
	artifacts, err := ListedArtifacts(r.Context(), s.Deps.Store.Pool, query, args...)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	reads := ArtifactReads(r.Context(), artifacts, reader)
	reader.Resolve()
	ApprovalsAtTheCut(r.Context(), artifacts)
	core.WriteJSON(w, http.StatusOK, reads)
}

func LoadArtifactHeads(ctx context.Context, q core.Queryer, artifacts []*model.Artifact) (map[string]documentkit.ArtifactHead, error) {
	heads := make(map[string]documentkit.ArtifactHead, len(artifacts))
	batch := &pgx.Batch{}
	apply := documentkit.QueueArtifactHeads(ctx, batch, artifacts, heads)
	if batch.Len() == 0 {
		return heads, nil
	}
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}
	apply()
	return heads, nil
}

func validateArtifactRequestRef(r *http.Request) error {
	if r.PathValue("key") != "" {
		return nil
	}
	_, err := core.ParseArtifactID(r.PathValue("id"))
	return err
}

func (s *Server) loadArtifactRowForRequest(ctx context.Context, q core.Queryer, r *http.Request) (model.Artifact, error) {
	return core.LiveArtifact(documentkit.Of(s.Server).ArtifactForRequest(ctx, q, r, documentkit.LoadArtifactRowAtSlug, core.LoadArtifactRowByID,
		func(matched model.Artifact) (model.Artifact, error) { return matched, nil }))
}

func (s *Server) loadDocumentOfPath(ctx context.Context, q core.Queryer, path core.PathValues, owner core.DocumentOwnerKindForAPI, pattern string) (model.Artifact, error) {
	return documentkit.Of(s.Server).DocumentOfPath(ctx, q, path, owner, pattern, documentkit.Of(s.Server).LoadArtifactAtSlug, s.LoadArtifact,
		func(matched model.Artifact) (model.Artifact, error) { return s.LoadArtifact(ctx, q, matched.ID) })
}

func (s *Server) FindArtifactByNameOrSlug(ctx context.Context, q core.Queryer, target core.ArtifactTarget, name string) (model.Artifact, error) {
	artifact, err := documentkit.LookupArtifactByNameOrSlug(ctx, q, target, name)
	if err != nil {
		return model.Artifact{}, err
	}
	versions, err := s.loadVersions(ctx, q, artifact.ID)
	if err != nil {
		return model.Artifact{}, err
	}
	artifact.Versions = versions
	model.StateFileTokens(artifact.Kind, artifact.Versions)
	return artifact, nil
}

func (s *Server) loadVersions(ctx context.Context, q core.Queryer, artifactID string) ([]model.Version, error) {
	rows, err := q.Query(ctx, `
		select `+core.VersionColumns+`
		from artifact_versions v where v.artifact_id = $1 order by v.number
	`, artifactID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	versions := []model.Version{}
	authors := core.VersionAuthors{}
	for rows.Next() {
		version, err := core.ScanVersion(rows, authors)
		if err != nil {
			return nil, err
		}
		versions = append(versions, version)
	}
	return versions, rows.Err()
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

func artifactKind(mediaType, declared string, content []byte) (kind, storedType string) {
	if mediaType == "text/markdown" {
		return "doc", declared
	}
	switch sniffed := http.DetectContentType(content); sniffed {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return "image", sniffed
	}
	return "file", declared
}

func DocumentRole(target core.ArtifactTarget, kind, slug string) *string {
	if target.IssueKey == nil || kind != "doc" {
		return nil
	}
	if role := model.RoleOfDocumentSlug(slug); role != "" {
		return &role
	}
	return nil
}

func documentRoleOf(artifact model.Artifact) string {
	for role := range model.RoleDocumentSlugs {
		if core.DocumentPlays(artifact, role) {
			return role
		}
	}
	return ""
}

func readRetiredDocumentRefusal(ctx context.Context, q core.Queryer, artifact model.Artifact, name string) error {
	return core.RetiredDocumentRefusal(artifact, name, func() (int, error) {
		return documentkit.SettledVersionNumber(ctx, q, artifact.ID)
	})
}

func editedDocumentRefusal(ctx context.Context, q core.Queryer, artifact model.Artifact) error {
	if artifact.Kind != "doc" {
		return core.Errorf(apicode.NotDocument, "artifact is not a document")
	}
	if artifact.Retired {
		return readRetiredDocumentRefusal(ctx, q, artifact, artifact.Name)
	}
	return nil
}

// refuseRetiredUnderOwnerLock is retiredDocumentRefusal's answer for artifact, named name by a
func refuseRetiredUnderOwnerLock(ctx context.Context, tx pgx.Tx, artifact model.Artifact, name string) error {
	var retired bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from artifact_retirements r where r.artifact_id = $1)`, artifact.ID).Scan(&retired); err != nil {
		return fmt.Errorf("read whether the document is retired: %w", err)
	}
	if !retired {
		return nil
	}
	return readRetiredDocumentRefusal(ctx, tx, artifact, name)
}

// refuseDeletedUnderOwnerLock is the refusal of a write of new text to the document artifactID
func RefuseDeletedUnderOwnerLock(ctx context.Context, tx pgx.Tx, artifactID string) error {
	_, err := core.LiveArtifact(core.LoadArtifactRowByID(ctx, tx, artifactID))
	return err
}

func artifactKindMismatch(name string, artifact model.Artifact, kind string) error {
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

// The places that refuse an upload ask it before they compare kinds (refuseUploadBeforeItsObject,
func fileUnderRoleNameRefusal(target core.ArtifactTarget, kind, name string, found *model.Artifact, minted string) error {
	if target.IssueKey == nil || kind == "doc" {
		return nil
	}
	slug, role := minted, ""
	if found != nil {
		slug, role = found.Slug, documentRoleOf(*found)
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
	if len(name) <= MaxNewArtifactKeyBytes {
		return nil
	}
	return core.Errorf(apicode.InvalidArtifact,
		"artifact name is %d bytes, past the %d bytes a new artifact's name may hold; give it a shorter name",
		len(name), MaxNewArtifactKeyBytes)
}

func newArtifactKeyRefusal(target core.ArtifactTarget, slug string) error {
	key := len(target.RefPrefix()) + 1 + len(slug)
	if key <= MaxNewArtifactKeyBytes {
		return nil
	}
	return core.Errorf(apicode.InvalidArtifact,
		"the reference key `%s/<slug>` this name gives a new artifact is %d bytes, past the %d bytes a new artifact's reference key may hold; give it a shorter name",
		target.RefPrefix(), key, MaxNewArtifactKeyBytes)
}

func (s *Server) nextArtifactSlug(ctx context.Context, q core.Queryer, target core.ArtifactTarget, name string) (string, error) {
	base := model.ArtifactSlug(name)
	for suffix := 1; ; suffix++ {
		candidate := base
		if suffix > 1 {
			candidate = fmt.Sprintf("%s-%d", base, suffix)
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
