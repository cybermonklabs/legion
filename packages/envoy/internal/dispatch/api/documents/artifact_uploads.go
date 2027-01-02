package documents

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) uploadArtifact(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.UploadRecovery]) {
	issueKey := r.PathValue("key")
	s.UploadArtifactFor(w, r, core.ArtifactTarget{IssueKey: &issueKey}, recovery)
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

type uploadAnswer struct {
	listsVersions bool
	body          func(ctx context.Context, q core.Queryer, artifact model.Artifact, version model.Version) (any, error)
}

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
		routing.WriteJSON(w, http.StatusCreated, body)
	}
}

func (s *Server) ReplayedUploadV1(ctx context.Context, _ *http.Request, point core.UploadRecovery) (any, error) {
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

func (s *Server) UploadArtifactFor(w http.ResponseWriter, r *http.Request, target core.ArtifactTarget, recovery core.RecoveryHandle[core.UploadRecovery]) {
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
	s.storeUpload(w, r, input, target, uploadAnswer{listsVersions: true, body: answerUploadV1}, recovery)
}

func (s *Server) storeUpload(w http.ResponseWriter, r *http.Request, input documentkit.ArtifactUploadInput, target core.ArtifactTarget, answer uploadAnswer, recovery core.RecoveryHandle[core.UploadRecovery]) {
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
	s.storeArtifact(w, r, input, actor, kind, target, answer, recovery)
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

func (s *Server) WriteUploadDocumentError(w http.ResponseWriter, r *http.Request, tx pgx.Tx, err error, name string, artifact model.Artifact, actor model.Actor) {
	var stale *docs.ErrPreconditionFailed
	if errors.As(err, &stale) {
		version, readErr := documentkit.SettledVersionNumber(r.Context(), tx, artifact.ID)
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
	if errors.Is(err, docs.ErrPreconditionRequired) {
		s.noteUnguardedReplacementRefused(artifact, actor)
		s.WriteHandlerError(w, r, core.Errorf(apicode.PreconditionRequired,
			"this upload replaces the document %q and names no version of it; %s", name, core.UploadAdvice("document")))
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

func fileBaseRefusal(kind, name string, base *model.EditPrecondition, standing model.Version) error {
	switch {
	case base == nil:
		return nil
	case standing.Token == nil:
		return documentkit.UploadNoTokenRefusal(name)
	case base.Document == *standing.Token:
		return nil
	}
	return &core.FileBaseMismatch{Kind: kind, Name: name, Named: base.Document, Standing: standing}
}

func standingFileRefusal(ctx context.Context, q core.Queryer, kind, artifactID string, input documentkit.ArtifactUploadInput) error {
	if input.Precondition == nil {
		return nil
	}
	standing, err := newestFileVersion(ctx, q, kind, artifactID)
	if err != nil {
		return err
	}
	return fileBaseRefusal(kind, input.Name, input.Precondition, standing)
}

func DestinationFileRefusal(ctx context.Context, q core.Queryer, destination documentkit.UploadDestination, kind string, input documentkit.ArtifactUploadInput) error {
	if destination.Created {
		return fileBaseRefusal(kind, input.Name, input.Precondition, model.Version{})
	}
	return standingFileRefusal(ctx, q, kind, destination.Artifact.ID, input)
}

func (s *Server) WriteUploadNoTokenError(w http.ResponseWriter, r *http.Request, name string) {
	s.WriteHandlerError(w, r, documentkit.UploadNoTokenRefusal(name))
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
	recovery core.RecoveryHandle[core.UploadRecovery],
) {
	if target.IssueKey != nil {
		if err := s.RefuseOwnerBeforeLocking(r.Context(), core.IssueOwner(*target.IssueKey), core.RefusedWhenClosed); err != nil {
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
	begin := s.BeginInTurn
	if _, edits := s.Deps.Docs.Codec().Editor(); kind == "doc" && edits {
		ctx, beginAfterReading, err := s.readBeforeLock(r.Context(), target, input)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		r, begin = r.WithContext(ctx), beginAfterReading
	}
	newDocument := uuid.NewString()
	var destination documentkit.UploadDestination
	tx, err := begin(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		if destination, err = documentkit.Of(s.Server).LockUploadDestination(ctx, tx, target, input, kind, newDocument); err != nil {
			return err
		}
		if answer.listsVersions && !destination.Created {
			if destination.Artifact.Versions, err = documentkit.LoadVersions(ctx, tx, destination.Artifact); err != nil {
				return err
			}
		}
		if kind != "doc" {
			return nil
		}
		if !destination.Created {
			if err := core.ClaimDocument(tx, destination.Artifact); err != nil {
				return err
			}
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
			ID: artifact.ID, IssueKey: target.IssueKey, Project: destination.Project, Session: session, RefPrefix: target.RefPrefix(),
			Slug: destination.Slug, Name: input.Name, Kind: kind, Role: destination.Role, CreatedBy: actor,
		})
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	case converted:
		if err := core.QueueExec(ledger, `update artifacts set kind = 'doc', role = $2 where id = $1 and kind <> 'doc'`, artifact.ID, *destination.Role); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := core.QueueExec(ledger, `delete from file_text where artifact_id = $1`, artifact.ID); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		artifact.Kind, artifact.Role = kind, *destination.Role
	}
	if !created && artifact.Role == "" {
		if role := documentkit.DocumentRole(target, artifact.Kind, artifact.Slug); role != nil {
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
			s.WriteUploadDocumentError(w, r, tx, err, input.Name, artifact, actor)
			return
		}
		documentMarkdown, version, documentReadBack, documentChanges, indexedBlocks = written.Markdown, written.Version, written.ReadBack, written.Changes, written.Blocks
		repaired = written.Repaired
	} else {
		if err := DestinationFileRefusal(r.Context(), tx, destination, kind, input); err != nil {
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
		return recovery.Queue(r.Context(), b, core.UploadRecovery{ArtifactID: artifact.ID, Version: version.Number})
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
			documentCtx, tx, s.Deps.Events, s.Deps.SpecForm.CarryBreaksForm, artifact.ID, version, documentMarkdown, documentReadBack,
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
		written = model.ArtifactVersion.New(written, actor.After(version.Authors...),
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
	if target.IssueKey != nil && destination.IssueStatus != nil {
		advice = documentkit.Of(s.Server).WriteAdvice(
			r.Context(), tx, core.RouteName(r.Context()), *target.IssueKey, actor, documentkit.AdviceAsks{}, *destination.IssueStatus, "", false,
		)
	}
	s.PublishFirst(r.Context(), ledger, published...)
	var responsePayload any
	if err := ledger.CommitReading(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		responsePayload, err = answer.body(ctx, tx, artifact, version)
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
		}
	}
	if kind == "doc" {
		s.Deps.Docs.ScheduleSettlement(artifact.ID)
	}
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
		routing.WriteJSON(w, http.StatusCreated, displaymodel.WithAdvice(responsePayload, advice))
	} else if blocks != nil || superseded != nil || moved != nil {
		routing.WriteJSON(w, http.StatusCreated, displaymodel.WithRawAdvice(responsePayload, DocumentWriteAdvice{
			DocumentBlocks: blocks, SupersededApproval: superseded, MovedApprovalRequest: moved,
		}))
	} else {
		routing.WriteJSON(w, http.StatusCreated, responsePayload)
	}
}

type beginTurn func(ctx context.Context, opening func(ctx context.Context, tx pgx.Tx) error) (pgx.Tx, error)

func (s *Server) readBeforeLock(ctx context.Context, target core.ArtifactTarget, input documentkit.ArtifactUploadInput) (context.Context, beginTurn, error) {
	destination, err := documentkit.Of(s.Server).UploadDestinationOf(ctx, s.Deps.Store.Pool, target, input.Name, "doc")
	switch _, refused := errors.AsType[*apicode.Refused](err); {
	case refused:
		return ctx, s.BeginInTurn, nil
	case err != nil:
		return ctx, s.BeginInTurn, err
	case destination.Created || destination.Converted:
		ctx, err = s.Deps.Docs.ReadNewTextAhead(ctx, string(input.Content))
		return ctx, s.BeginInTurn, err
	}
	artifact := destination.Artifact
	ctx, load := s.Deps.Docs.LoadUploadBeforeLock(ctx, artifact.ID, string(input.Content), *store.OwnerOf(artifact.IssueKey, &artifact.ID))
	return ctx, func(ctx context.Context, opening func(ctx context.Context, tx pgx.Tx) error) (pgx.Tx, error) {
		return s.BeginInTurnLoading(ctx, load, opening)
	}, nil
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
