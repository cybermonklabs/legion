package api

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"mime"
	"mime/multipart"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/fold"
)

const (
	maxArtifactBlobSize      = files.MaxObjectSize
	maxDocumentMarkdownBytes = pmdoc.MaxDocumentBytes // A Markdown document, and what a write may grow one to (docs' refuseGrowth); maxJSONRequestBytes bounds an issue's spec and every edit the same way (LEGION-465).
	maxNewArtifactKeyBytes   = 2692
)

func (s *server) listArtifacts(w http.ResponseWriter, r *http.Request) {
	includeDeleted, ok := includeDeletedQuery(w, r)
	if !ok {
		return
	}
	latest, err := singleReadForm(r.URL.Query()["versions"], "versions", "latest")
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var shape readShape
	shape.flag("include_deleted", includeDeleted)
	if latest {
		shape.members = append(shape.members, readShapeMember{"versions", "latest"})
	}
	noteReadShape(r.Context(), shape)
	if latest {
		s.listLatestIssueArtifacts(w, r, includeDeleted)
		return
	}
	artifacts, err := s.loadArtifacts(r.Context(), s.deps.Store.Pool, r.PathValue("key"), includeDeleted)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	reads := artifactReads(r.Context(), artifacts, reader)
	reader.resolve()
	approvalsAtTheCut(r.Context(), artifacts)
	WriteJSON(w, http.StatusOK, reads)
}

func (s *server) listLatestIssueArtifacts(w http.ResponseWriter, r *http.Request, includeDeleted bool) {
	ctx, pool := r.Context(), s.deps.Store.Pool
	statement := issueArtifactsStatement
	if includeDeleted {
		statement = issueArtifactsWithDeletedStatement
	}
	rows, err := pool.Query(ctx, statement, r.PathValue("key"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	artifacts, err := collectArtifacts(rows)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	counts := make(map[string]int, len(artifacts))
	batch := &pgx.Batch{}
	apply := queueLatestArtifactDetails(ctx, batch, artifactPointers(artifacts), counts)
	if batch.Len() > 0 {
		if err := pool.SendBatch(ctx, batch).Close(); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	apply()
	approvalsAtTheCut(ctx, artifacts)
	reader := s.readDisplayTrees(ctx, wantsDisplayTrees(r))
	reads := artifactReadsWithVersionCounts(ctx, artifacts, counts, reader)
	reader.resolve()
	WriteJSON(w, http.StatusOK, reads)
}

func includeDeletedQuery(w http.ResponseWriter, r *http.Request) (includeDeleted, ok bool) {
	includeDeleted, present, valid := parseQueryBool(r.URL.Query(), "include_deleted", false, false)
	if present && !valid {
		writeError(w, r, apicode.InvalidQuery, "include_deleted must be true or false")
		return false, false
	}
	return includeDeleted, true
}

type artifactUploadInput struct {
	name         string
	content      []byte
	precondition *model.EditPrecondition
	deleteCount  *int64
	contentType  string
	summary      string
	supplied     *model.Actor
	blank        bool
	file         bool
	filePicker   bool
}

type artifactTarget struct {
	IssueKey *string
	Project  string
	Session  string
}

func (target artifactTarget) refPrefix() string {
	if target.Session != "" {
		return agentOwnerKey(target.Session)
	}
	if target.IssueKey != nil {
		return *target.IssueKey
	}
	return target.Project
}

func (target artifactTarget) atSlug(slug string) (where string, args []any) {
	refKey := target.refPrefix() + "/" + slug
	switch {
	case target.Session != "":
		return `ref_key = $1 and session_id = $2`, []any{refKey, target.Session}
	case target.IssueKey != nil:
		return `ref_key = $1 and issue_key = $2`, []any{refKey, *target.IssueKey}
	}
	return `ref_key = $1 and issue_key is null and project_key = $2`, []any{refKey, target.Project}
}

type jsonArtifactUpload struct {
	Name         string                  `json:"name" required:"true"`
	Content      *string                 `json:"content"`
	Primary      json.RawMessage         `json:"primary"`
	Summary      string                  `json:"summary"`
	Actor        *model.Actor            `json:"actor"`
	Precondition *model.EditPrecondition `json:"precondition"`
	DeleteCount  *int64                  `json:"delete_count" minimum:"0" description:"The document's count of deletes (the delete_count its text read answers) the content was made at; absent is 0. An upload over a document at another count is refused 409 and stores nothing."`
}

type jsonAgentArtifactUpload struct {
	Name         string                  `json:"name" required:"true"`
	Content      *string                 `json:"content"`
	Primary      json.RawMessage         `json:"primary"`
	Summary      string                  `json:"summary"`
	Actor        *model.Actor            `json:"actor"`
	Precondition *model.EditPrecondition `json:"precondition"`
}

func (body jsonAgentArtifactUpload) upload() jsonArtifactUpload {
	return jsonArtifactUpload{
		Name: body.Name, Content: body.Content, Primary: body.Primary, Summary: body.Summary,
		Actor: body.Actor, Precondition: body.Precondition,
	}
}

func (s *server) uploadArtifact(w http.ResponseWriter, r *http.Request) {
	issueKey := r.PathValue("key")
	s.uploadArtifactFor(w, r, artifactTarget{IssueKey: &issueKey})
}

// refuseUploadToAClosedIssue answers an upload to an issue that is closed, or missing, with the
// answers. A request whose run withinGoingRun refused and left to its key (goingRunRefused) goes on
func (s *server) refuseUploadToAClosedIssue(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	mounted := route
	return func(w http.ResponseWriter, r *http.Request) {
		if _, refused := r.Context().Value(goingRunRefusedKey{}).(goingRunRefused); refused {
			handler(w, r)
			return
		}
		requestKey, keyed, err := requestKeyHeader(r)
		if keyed && err != nil {
			handler(w, r)
			return
		}
		actor, human, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		readable, refusal := s.closedOwnerRefusal(r.Context(), s.deps.Store.Pool, func(ctx context.Context) (model.Viewer, error) { return s.viewerAt(ctx, actor) }, &mounted, r)
		if refusal == nil && !readable {
			refusal = pgx.ErrNoRows
		}
		if refusal == nil {
			handler(w, r)
			return
		}
		if requestAPIVersion(r) == apiV2 && errors.Is(refusal, pgx.ErrNoRows) {
			refusal = errorf(apicode.IssueNotFound, "no issue %s", r.PathValue("key"))
		}
		var ownerRefusal *apiError
		if keyed && errors.As(refusal, &ownerRefusal) && ownerRefusal.statusFor(r) < http.StatusInternalServerError {
			answers, failed := s.lookUpRequestKeyAnswers(r.Context(), w, r, requestKeyLogin(actor, human), requestKey)
			if failed {
				return
			}
			if answers {
				handler(w, r)
				return
			}
		}
		s.writeHandlerError(w, r, refusal)
	}
}

func (s *server) closedOwnerRefusal(ctx context.Context, q queryer, viewer func(context.Context) (model.Viewer, error), route *apiRoute, path pathValues) (readable bool, err error) {
	if !route.RefusesClosedOwner {
		return true, nil
	}
	key := path.PathValue("key")
	project, _, err := issueProject(asof.WithoutCut(ctx), q, key)
	if err != nil {
		return false, err
	}
	if project != "" {
		reads, err := viewer(ctx)
		if err != nil {
			return false, err
		}
		if !viewerReads(reads, project) {
			return false, nil
		}
	}
	_, open, err := ownerStatus(ctx, issueOwner(key), pooledOwnerRead(q), refusesDeleted)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, refuseClosed(open, refusedWhenClosed)
}

type artifactUploadResponse struct {
	Artifact model.Artifact `json:"artifact"`
	Version  model.Version  `json:"version"`
}

type uploadAnswer func(ctx context.Context, q queryer, artifact model.Artifact, version model.Version) (any, error)

func answerUploadV1(ctx context.Context, _ queryer, artifact model.Artifact, version model.Version) (any, error) {
	artifact = visibleArtifactAttribution(ctx, artifact)
	version.Authors = visibleVersionAuthors(ctx, artifact.Project, version.Authors)
	return uploadBodyV1(artifact, version), nil
}

func uploadBodyV1(artifact model.Artifact, version model.Version) artifactUploadResponse {
	return artifactUploadResponse{Artifact: artifact, Version: version}
}

type uploadRecovery struct {
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
}

func (s *server) replayUpload(read func(context.Context, *http.Request, uploadRecovery) (any, error)) func(w http.ResponseWriter, r *http.Request, point uploadRecovery, stored []byte) {
	return func(w http.ResponseWriter, r *http.Request, point uploadRecovery, _ []byte) {
		body, err := read(r.Context(), r, point)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, body)
	}
}

func (s *server) replayedUploadV1(ctx context.Context, _ *http.Request, point uploadRecovery) (any, error) {
	artifact, err := s.loadArtifact(ctx, s.deps.Store.Pool, point.ArtifactID)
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

var errMarkdownDocumentTooLarge = errorf(apicode.CapExceededTooLarge, "%s", contracts.MarkdownDocumentTooLarge)

func documentTextRefusal[T string | []byte](content T, file bool) error {
	if len(content) > maxDocumentMarkdownBytes {
		return errMarkdownDocumentTooLarge
	}
	if file {
		if refusal := unstorableDocumentText("file", content); refusal != nil {
			return refusal
		}
	}
	return nil
}

func unstorableDocumentText[T string | []byte](field string, content T) *apiError {
	if raw, isBytes := any(content).([]byte); isBytes && text.StorableBytes(raw) {
		return nil
	}
	return unstorableText(field, string(content))
}

func (s *server) uploadArtifactFor(w http.ResponseWriter, r *http.Request, target artifactTarget) {
	prepared := preparedArtifactUpload(r)
	if prepared == nil {
		prepared = &artifactUploadPreparation{}
		defer prepared.close()
		s.prepareArtifactUpload(w, r, prepared, artifactUploadMediaType(r))
	}
	if prepared.err != nil {
		s.writeHandlerError(w, r, prepared.err)
		return
	}
	input, ok := s.readPreparedArtifactUpload(w, r, prepared)
	if !ok {
		return
	}
	s.storeUpload(w, r, input, target, answerUploadV1)
}

func (s *server) storeUpload(w http.ResponseWriter, r *http.Request, input artifactUploadInput, target artifactTarget, answer uploadAnswer) {
	actor, ok := s.requireActor(w, r, input.supplied)
	if !ok {
		return
	}
	input.summary = pmdoc.LineFeeds(input.summary)
	kind, storedType, err := uploadKind(input, target)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	input.contentType = storedType
	s.storeArtifact(w, r, input, actor, kind, target, answer)
}

func uploadKind(input artifactUploadInput, target artifactTarget) (kind, storedType string, err error) {
	if input.name == "" {
		return "", "", inputErrorf("name", apicode.InvalidArtifact, "artifact name is required")
	}
	if len(input.content) > maxArtifactBlobSize {
		return "", "", errUploadTooLarge
	}
	mediaType, _, err := mime.ParseMediaType(input.contentType)
	if err != nil {
		return "", "", errorf(apicode.InvalidArtifact, "invalid artifact content type")
	}
	kind, storedType = artifactKind(mediaType, input.contentType, input.content)
	if kind == "doc" && target.Session != "" {
		return "", "", errorf(apicode.ArtifactInput, "%s", agentOwnsFilesOnly)
	}
	if kind == "doc" {
		if refusal := documentTextRefusal(input.content, input.file); refusal != nil {
			return "", "", refusal
		}
	}
	if kind != "doc" {
		if refusal := unstorableText("file Content-Type", input.contentType); refusal != nil {
			return "", "", refusal
		}
	}
	if input.precondition != nil {
		if refusal := docs.ValidateUploadPrecondition(*input.precondition); refusal != nil {
			return "", "", refusal
		}
	}
	return kind, storedType, nil
}

func (s *server) jsonArtifactUpload(r *http.Request) (input artifactUploadInput, actorRead bool, err error) {
	body, read, err := readJSONArtifactUpload(r.Body)
	if err != nil {
		return artifactUploadInput{}, false, err
	}
	logUndeclaredMembers(r, &body, read)
	warnOfALoneCR(r, "name", body.Name)
	input, err = jsonUploadInput(body)
	input.supplied = body.Actor
	return input, true, err
}

func readJSONArtifactUpload(source io.Reader) (body jsonArtifactUpload, raw []byte, err error) {
	var read bytes.Buffer
	decoder := json.NewDecoder(io.TeeReader(source, &read))
	if err := decoder.Decode(&body); err != nil {
		var maxBytesError *http.MaxBytesError
		if errors.As(err, &maxBytesError) {
			return body, nil, errUploadTooLarge
		}
		return body, nil, errorf(apicode.InvalidJSON, "invalid JSON body")
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return body, nil, errorf(apicode.InvalidJSON, "request body must contain one JSON value")
	}
	if refusal := unstorableJSON("", read.Bytes()); refusal != nil {
		return body, nil, refusal
	}
	return body, read.Bytes(), nil
}

func jsonUploadInput(body jsonArtifactUpload) (artifactUploadInput, error) {
	if body.Primary != nil {
		return artifactUploadInput{}, errorf(apicode.ArtifactInput, "primary is fixed at issue creation")
	}
	blank := body.Content == nil || strings.TrimSpace(*body.Content) == ""
	var content []byte
	if body.Content != nil {
		content = []byte(*body.Content)
	}
	return artifactUploadInput{
		name:         strings.TrimSpace(body.Name),
		content:      content,
		precondition: body.Precondition,
		deleteCount:  body.DeleteCount,
		contentType:  "text/markdown; charset=utf-8",
		summary:      strings.TrimSpace(body.Summary),
		supplied:     body.Actor,
		blank:        blank,
	}, nil
}

func multipartJSONField[T any](r *http.Request, field string) (*T, error) {
	raw := r.FormValue(field)
	if raw == "" {
		return nil, nil
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	var read T
	if err := decoder.Decode(&read); err != nil {
		return nil, errorf(apicode.InvalidJSON, "invalid multipart %s", field)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return nil, errorf(apicode.InvalidJSON, "multipart %s must contain one JSON value", field)
	}
	if refusal := unstorableJSON(field, []byte(raw)); refusal != nil {
		return nil, refusal
	}
	logUndeclaredMembers(r, &read, []byte(raw))
	return &read, nil
}

func (s *server) multipartArtifactUpload(r *http.Request) (input artifactUploadInput, file multipart.File, actorRead bool, err error) {
	var queryErr error
	if r.Form == nil {
		queryErr = r.ParseForm()
	}
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		return artifactUploadInput{}, nil, false, multipartArtifactUploadError(err)
	}
	input, header, actorRead, err := multipartArtifactUploadInput(r, queryErr)
	if err != nil {
		return input, nil, actorRead, err
	}
	file, err = header.Open()
	if err != nil {
		return input, nil, actorRead, errorf(apicode.InvalidArtifact, "artifact file is required")
	}
	return input, file, actorRead, nil
}

func multipartArtifactUploadError(err error) error {
	var tooLarge *http.MaxBytesError
	var spool *fs.PathError
	switch {
	case errors.As(err, &tooLarge):
		return errUploadTooLarge
	case errors.Is(err, multipart.ErrMessageTooLarge):
		return errorf(apicode.CapExceededTooLarge, "the upload's form fields are too large to read")
	case errors.As(err, &spool):
		return fmt.Errorf("spool multipart upload: %w", err)
	default:
		return errorf(apicode.ArtifactInput, "invalid multipart body: %s", err.Error())
	}
}

func multipartArtifactUploadInput(r *http.Request, queryErr error) (input artifactUploadInput, header *multipart.FileHeader, actorRead bool, err error) {
	unstorable := unstorableForm(r.MultipartForm.Value)
	if unstorable == nil {
		input.supplied, err = multipartJSONField[model.Actor](r, "actor")
		actorRead = err == nil
	}
	switch {
	case queryErr != nil:
		return input, nil, actorRead, multipartArtifactUploadError(queryErr)
	case unstorable != nil:
		return input, nil, false, unstorable
	case err != nil:
		return input, nil, false, err
	}
	if _, exists := r.MultipartForm.Value["primary"]; exists {
		return input, nil, true, errorf(apicode.ArtifactInput, "primary is fixed at issue creation")
	}
	precondition, err := multipartJSONField[model.EditPrecondition](r, "precondition")
	if err != nil {
		return input, nil, true, err
	}
	deleteCount, err := multipartJSONField[int64](r, "delete_count")
	if err != nil {
		return input, nil, true, err
	}
	sentName := r.FormValue("name")
	warnOfALoneCR(r, "name", sentName)
	name := strings.TrimSpace(sentName)
	files := r.MultipartForm.File["file"]
	if len(r.MultipartForm.Value["content"]) > 0 {
		return input, nil, true, errorf(apicode.ArtifactInput, "provide either a file or inline JSON content")
	}
	if len(files) == 0 {
		return input, nil, true, errorf(apicode.InvalidArtifact, "artifact file is required")
	}
	header = files[0]
	contentType := uploadContentType(header.Header.Get("Content-Type"), name)
	sources := r.MultipartForm.Value[contracts.DispatchUploadSourceField]
	return artifactUploadInput{
		name:         name,
		precondition: precondition,
		deleteCount:  deleteCount,
		contentType:  contentType,
		summary:      strings.TrimSpace(r.FormValue("summary")),
		supplied:     input.supplied,
		file:         true,
		filePicker:   slices.Equal(sources, []string{contracts.DispatchFilePickerUploadSource}),
	}, header, true, nil
}

func uploadContentType(declared, name string) string {
	if declared == "" {
		declared = mime.TypeByExtension(path.Ext(name))
	}
	return cmp.Or(declared, "application/octet-stream")
}

func uploadAdvice(what string) string {
	return "read the " + what + " with `dispatch doc-read`, which prints " +
		"`Document token: sha256:…`, and upload again naming that token as the upload's " +
		"precondition, `{\"document\":\"sha256:…\"}`"
}

func (s *server) writeUploadDocumentError(w http.ResponseWriter, r *http.Request, tx pgx.Tx, err error, name, artifactID string) {
	var stale *docs.ErrPreconditionFailed
	if errors.As(err, &stale) {
		version, readErr := settledVersionNumber(r.Context(), tx, artifactID)
		if readErr != nil {
			s.writeHandlerError(w, r, readErr)
			return
		}
		body, status := uploadPreconditionBody(r, stale, version)
		WriteJSON(w, status, body)
		return
	}
	if errors.Is(err, docs.ErrPreconditionUnavailable) {
		s.writeUploadNoTokenError(w, r, name)
		return
	}
	s.writeHandlerError(w, r, err)
}

func uploadPreconditionBody(r *http.Request, stale *docs.ErrPreconditionFailed, version int) (editPreconditionError, int) {
	body, status := editPreconditionBody(r, stale)
	body.Current.Version = &version
	body.Error += "; " + uploadAdvice("document")
	return body, status
}

func fileUploadPreconditionBody(r *http.Request, kind, name, named string, standing model.Version) (editPreconditionError, int) {
	what := "file"
	if kind == "image" {
		what = "picture"
	}
	token := *standing.Token
	body, status := preconditionBody(r, token, []model.EditPreconditionMismatch{{Scope: "document", Expected: named, Current: &token}},
		fmt.Sprintf("%s upload precondition failed: %q stands at version %d, whose token is not the one this upload names; %s",
			what, name, standing.Number, uploadAdvice(what)))
	body.Current.Version = &standing.Number
	return body, status
}

func fileBaseRefusal(kind, name string, base *model.EditPrecondition, standing model.Version) error {
	switch {
	case base == nil:
		return nil
	case standing.Token == nil:
		return uploadNoTokenRefusal(name)
	case base.Document == *standing.Token:
		return nil
	}
	return &fileBaseMismatch{kind: kind, name: name, named: base.Document, standing: standing}
}

type fileBaseMismatch struct {
	kind, name, named string
	standing          model.Version
}

func (mismatch *fileBaseMismatch) Error() string {
	return fmt.Sprintf("%q stands at version %d, whose token is not the one this upload names", mismatch.name, mismatch.standing.Number)
}

func uploadNoTokenRefusal(name string) error {
	return errorf(apicode.PreconditionFailed,
		"%q has no token for an upload to name: send it again naming no token", name)
}

func (s *server) writeUploadNoTokenError(w http.ResponseWriter, r *http.Request, name string) {
	s.writeHandlerError(w, r, uploadNoTokenRefusal(name))
}

func (s *server) queueFileVersion(
	ctx context.Context,
	db store.Queryer,
	ledger *docs.Ledger,
	artifactID string,
	input artifactUploadInput,
	sha string,
	summary *string,
	actor model.Actor,
) (model.Version, error) {
	authors, err := encodeJSON([]model.Actor{actor})
	if err != nil {
		return model.Version{}, err
	}
	number, createdAt, err := ledger.NextVersion(ctx, artifactID)
	if err != nil {
		return model.Version{}, err
	}
	size := len(input.content)
	token := model.FileVersionToken(sha)
	version := model.Version{
		Number: number, Named: summary != nil, Summary: summary, CreatedAt: createdAt,
		Size: &size, MIME: &input.contentType, SHA256: &sha, Token: &token,
	}
	if err := json.Unmarshal(authors, &version.Authors); err != nil {
		return model.Version{}, err
	}
	content := input.content
	if s.deps.Files != nil {
		keep, err := fleetServesFilesFromRows(ctx, db)
		if err != nil {
			return model.Version{}, err
		}
		if !keep {
			content = nil
		}
	}
	return version, queueExec(ledger, `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors, named, summary, created_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
	`, artifactID, number, content, input.contentType, size, sha, authors, version.Named, summary, createdAt)
}

func newestFileVersion(ctx context.Context, q queryer, kind, artifactID string) (model.Version, error) {
	version, err := scanVersion(q.QueryRow(ctx, `
		select `+versionColumns+`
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

func (s *server) personScoped(r *http.Request, actor model.Actor) bool {
	return actor.Kind != "user" && s.callerHoldsScope(r, model.ScopePerson)
}

func (s *server) withDocumentWriter(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	caller, _, ok := s.admittedCaller(w, r)
	if !ok {
		return r, false
	}
	return r.WithContext(docs.WithPointerCaller(r.Context(), caller)), true
}

func (s *server) storeArtifact(
	w http.ResponseWriter,
	r *http.Request,
	input artifactUploadInput,
	actor model.Actor,
	kind string,
	target artifactTarget,
	answer uploadAnswer,
) {
	checksum := sha256.Sum256(input.content)
	sha := hex.EncodeToString(checksum[:])
	if !s.putUploadedFile(w, r, kind, sha, input, target) {
		return
	}
	if kind == "doc" {
		var ok bool
		if r, ok = s.withDocumentWriter(w, r); !ok {
			return
		}
	}
	personScoped := kind == "doc" && s.personScoped(r, actor)
	if kind == "doc" && s.deps.TestHooksEnabled {
		if found, err := lookupArtifactByNameOrSlug(r.Context(), s.deps.Store.Pool, target, input.name); err == nil {
			s.pauseContentWrite(r.Context(), found.ID)
		}
	}
	if target.IssueKey != nil {
		if err := s.refuseMissingIssueOnPool(r.Context(), *target.IssueKey); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	if personScoped {
		documentCtx = docs.WithPersonScope(documentCtx)
	}
	var issueStatus *string
	var project, session *string
	switch {
	case target.Session != "":
		session = &target.Session
		if err := lockAgentArtifacts(r.Context(), tx, target.Session); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	case target.IssueKey != nil:
		issueStatus, err = s.requireOpenOwnerStatus(r.Context(), tx, issueOwner(*target.IssueKey))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := tx.QueryRow(r.Context(), `select project_key from issues where key = $1`, *target.IssueKey).Scan(&project); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	default:
		loaded, err := s.loadProject(r.Context(), tx, target.Project)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		project = &loaded.Key
		if err := docs.LockProjectArtifacts(r.Context(), tx, loaded.Key); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	destination, err := s.uploadDestinationOf(r.Context(), tx, target, input.name, kind)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.blank {
		if refusal := blankUploadRefusal(destination, input.name, kind); refusal != nil {
			s.writeHandlerError(w, r, refusal)
			return
		}
	}
	artifact, created, converted := destination.artifact, destination.created, destination.converted
	var documentNode graphstore.Uncaused
	switch {
	case created:
		artifact, documentNode, err = docs.QueueNewArtifact(r.Context(), ledger, docs.NewArtifact{
			IssueKey: target.IssueKey, Project: project, Session: session, RefPrefix: target.refPrefix(),
			Slug: destination.slug, Name: input.name, Kind: kind, Role: destination.role, CreatedBy: actor,
		})
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	case converted:
		if err := queueExec(ledger, `update artifacts set kind = 'doc', role = $2 where id = $1 and kind <> 'doc'`, artifact.ID, *destination.role); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := queueExec(ledger, `delete from file_text where artifact_id = $1`, artifact.ID); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		artifact.Kind, artifact.Role = kind, *destination.role
	}
	if !created && artifact.Role == "" {
		if role := documentRole(target, artifact.Kind, artifact.Slug); role != nil {
			if err := queueExec(ledger, `
				update artifacts set role = $2 where id = $1 and role is null
			`, artifact.ID, *role); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			artifact.Role = *role
		}
	}
	if target.IssueKey == nil && target.Session == "" && !created {
		if err := s.requireOpenOwner(r.Context(), tx, ownerForArtifact(artifact)); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := refuseRetiredUnderOwnerLock(r.Context(), tx, artifact, input.name); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}

	var version model.Version
	var documentSummary *string
	if input.summary != "" {
		documentSummary = &input.summary
	}
	var documentMarkdown string
	var documentReadBack *pmdoc.Node
	var documentChanges model.ReferenceChanges
	var indexedBlocks graphstore.Uncaused
	var repaired bool
	if err := firstUploadTokenRefusal(destination, input.name, input.precondition); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if kind == "doc" {
		if err := s.requirePlanDocumentWrite(r, tx, artifact, actor); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		written, err := docs.WriteDocumentText(documentCtx, s.deps.Docs, artifact.ID, string(input.content), actor, documentSummary, created || converted, documentPrecondition(input.precondition, input.deleteCount))
		if err != nil {
			s.writeUploadDocumentError(w, r, tx, err, input.name, artifact.ID)
			return
		}
		documentMarkdown, version, documentReadBack, documentChanges, indexedBlocks = written.Markdown, written.Version, written.ReadBack, written.Changes, written.Blocks
		repaired = written.Repaired
	} else {
		if err := fileBaseRefusal(kind, input.name, input.precondition, destination.standing()); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		version, err = s.queueFileVersion(r.Context(), tx, ledger, artifact.ID, input, sha, documentSummary, actor)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if kind == "file" && target.Session == "" {
			state, text := store.FileTextColumns(input.content)
			if err := queueExec(ledger, store.WriteFileText, artifact.ID, version.Number, state, text); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		return queueRequestKeyRecovery(r.Context(), b, uploadRecovery{ArtifactID: artifact.ID, Version: version.Number})
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var diff *string
	if !created && kind == "doc" {
		if err := docs.MoveApprovalAsk(
			documentCtx, tx, s.deps.Events, artifact.ID, version, documentMarkdown, actor, false, s.deps.Origins,
		); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := docs.CarryUploadedApproval(
			documentCtx, tx, s.deps.Events, s.deps.SpecForm.carryBreaksForm, artifact.ID, version.Number, documentMarkdown, documentReadBack, s.deps.Origins,
		); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		diff, err = s.namedVersionDiff(r.Context(), tx, ledger, artifact.ID, version)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	eventType := "artifact.version"
	payload := docs.ArtifactVersionEventPayload(artifact.ID, artifact.Name, version, diff, documentChanges)
	if created {
		eventType = "artifact.created"
		artifact.Versions = []model.Version{version}
		payload = docs.ArtifactCreatedEventPayload(artifact, documentChanges)
	}
	var published []*model.Event
	blockCause := graphstore.NoEvent
	if target.ownsEvents() {
		stampKind := ""
		if kind == "doc" {
			stampKind = "artifact"
		}
		event, err := s.queueStampedEvent(ledger, ownerForArtifact(artifact).event(eventType, actor, payload), stampKind, artifact.ID)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		blockCause = graphstore.LatestEvent
		published = append(published, event)
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, indexedBlocks, blockCause)
		return nil
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, documentNode, blockCause)
		return nil
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var superseded *supersededApproval
	var moved *movedApprovalRequest
	if kind == "doc" && !created {
		route := routeName(r.Context())
		superseded = s.supersededApprovalAdvice(
			r.Context(), tx, ledger, route, artifactIssueKey(artifact), artifact.ID, version.Number,
		)
		moved = s.movedApprovalRequestAdvice(
			r.Context(), tx, ledger, route, artifactIssueKey(artifact), artifact.ID,
		)
	}
	var advice *writeAdvice
	if target.IssueKey != nil && issueStatus != nil {
		advice = s.writeAdvice(
			r.Context(), tx, routeName(r.Context()), *target.IssueKey, actor, adviceAsks{}, *issueStatus, "", false,
		)
	}
	var responsePayload any
	if err := ledger.CommitReading(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		responsePayload, err = answer(ctx, tx, artifact, version)
		return err
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.filePicker && target.Session != "" {
		accesslog.NoteFilePickerUpload(r.Context(), artifact.ID, version.Number)
	}
	if !created && !converted && input.precondition == nil {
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
		s.deps.Docs.ScheduleSettlement(artifact.ID)
	}
	s.publish(r.Context(), appendedEvents(published...)...)
	var blocks *documentBlocks
	if kind == "doc" {
		blocks = documentBlocksFor(documentReadBack, documentMarkdown)
	}
	if advice != nil {
		advice.documentBlocks = blocks
		advice.SupersededApproval = superseded
		advice.MovedApprovalRequest = moved
	}
	if target.IssueKey != nil && advice != nil {
		WriteJSON(w, http.StatusCreated, withAdvice(responsePayload, advice))
	} else if blocks != nil || superseded != nil || moved != nil {
		WriteJSON(w, http.StatusCreated, withRawAdvice(responsePayload, documentWriteAdvice{
			documentBlocks: blocks, SupersededApproval: superseded, MovedApprovalRequest: moved,
		}))
	} else {
		WriteJSON(w, http.StatusCreated, responsePayload)
	}
}

type uploadDestination struct {
	artifact  model.Artifact
	created   bool
	converted bool
	slug      string
	role      *string
}

func (destination uploadDestination) uploaded(target artifactTarget, kind string) model.Artifact {
	artifact := destination.artifact
	if destination.created {
		artifact = model.Artifact{IssueKey: target.IssueKey, Slug: destination.slug, Project: legionProjectOf(target.refPrefix())}
	}
	artifact.Kind = kind
	if destination.role != nil {
		artifact.Role = *destination.role
	}
	return artifact
}

func (destination uploadDestination) standing() model.Version {
	if count := len(destination.artifact.Versions); count > 0 {
		return destination.artifact.Versions[count-1]
	}
	return model.Version{}
}

func (s *server) uploadDestinationOf(ctx context.Context, q queryer, target artifactTarget, name, kind string) (uploadDestination, error) {
	artifact, err := s.findArtifactByNameOrSlug(ctx, q, target, name)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if refusal := newArtifactNameRefusal(name); refusal != nil {
			return uploadDestination{}, refusal
		}
		if refusal := decisionsAreNodes(target, name); refusal != nil {
			return uploadDestination{}, refusal
		}
		slug, err := s.nextArtifactSlug(ctx, q, target, name)
		if err != nil {
			return uploadDestination{}, err
		}
		if refusal := fileUnderRoleNameRefusal(target, kind, name, nil, slug); refusal != nil {
			return uploadDestination{}, refusal
		}
		if refusal := newArtifactKeyRefusal(target, slug); refusal != nil {
			return uploadDestination{}, refusal
		}
		return uploadDestination{created: true, slug: slug, role: documentRole(target, kind, slug)}, nil
	case err != nil:
		return uploadDestination{}, err
	}
	if refusal := artifactDeletedError(artifact); refusal != nil {
		return uploadDestination{}, refusal
	}
	if refusal := fileUnderRoleNameRefusal(target, kind, name, &artifact, ""); refusal != nil {
		return uploadDestination{}, refusal
	}
	if artifact.Retired {
		return uploadDestination{}, readRetiredDocumentRefusal(ctx, q, artifact, name)
	}
	if artifact.Kind == kind {
		return uploadDestination{artifact: artifact}, nil
	}
	role := documentRole(target, kind, artifact.Slug)
	if role == nil {
		return uploadDestination{}, artifactKindMismatch(name, artifact, kind)
	}
	return uploadDestination{artifact: artifact, converted: true, role: role}, nil
}

func blankUploadRefusal(destination uploadDestination, name, kind string) error {
	switch {
	case destination.created && destination.role != nil:
		return createRoleNameRefusal(name, destination.slug, *destination.role)
	case destination.created:
		return nil
	case destination.converted:
		return artifactKindMismatch(name, destination.artifact, kind)
	}
	return blankWriteToADocumentThatExists(name, destination.artifact)
}

func firstUploadTokenRefusal(destination uploadDestination, name string, precondition *model.EditPrecondition) error {
	if (destination.created || destination.converted) && precondition != nil {
		return uploadNoTokenRefusal(name)
	}
	return nil
}

func (s *server) getArtifact(w http.ResponseWriter, r *http.Request) {
	artifact, err := s.loadArtifactForRequest(r.Context(), s.deps.Store.Pool, r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	read := artifactRead{Artifact: visibleArtifactAttribution(r.Context(), artifact)}
	read.shape(reader)
	reader.resolve()
	approvalAtTheCut(r.Context(), artifact.Approval, "")
	if artifact.Retired {
		w.Header().Set(contracts.DispatchDocumentRetiredHeader, contracts.DispatchDocumentRetiredValue)
	}
	WriteJSON(w, http.StatusOK, read)
}

type artifactText struct {
	Asks         []displaymodel.TextAskWithTrees `json:"asks,omitzero"`
	DeleteCount  *int64                          `json:"delete_count,omitempty"`
	Markdown     string                          `json:"markdown"`
	MarkdownTree displaymodel.DisplayTree        `json:"markdown_tree,omitempty"`
	Token        string                          `json:"token"`
	Unsettled    bool                            `json:"unsettled"`
	Version      *int                            `json:"version"`
	Blocks       *[]model.ArtifactBlock          `json:"blocks,omitempty"`
}

func (s *server) getArtifactText(w http.ResponseWriter, r *http.Request) {
	s.writeArtifactText(w, r, func(err error) error { return err })
}

func (s *server) getArtifactTextByID(w http.ResponseWriter, r *http.Request) {
	s.writeArtifactText(w, r, textNotFound)
}

type outsideSchemaText struct {
	Code        string `json:"code"`
	DeleteCount *int64 `json:"delete_count"`
	Error       string `json:"error"`
}

func (s *server) writeArtifactText(w http.ResponseWriter, r *http.Request, notFound func(error) error) {
	withBlocks := r.URL.Query().Get("blocks") == "true"
	var shape readShape
	shape.flag("blocks", withBlocks)
	noteReadShape(r.Context(), shape)
	artifact, err := s.loadArtifactRowForRequest(r.Context(), s.deps.Store.Pool, r)
	if err != nil {
		s.writeHandlerError(w, r, notFound(err))
		return
	}
	if artifact.Kind != "doc" {
		writeError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	answer, err := s.artifactTextBody(r, artifact.ID, withBlocks)
	var outside *docs.OutsideSchemaError
	if errors.As(err, &outside) {
		s.writeOutsideSchemaText(w, r, artifact.ID, outside, notFound)
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, notFound(err))
		return
	}
	if answer.DeleteCount, err = s.documentDeleteCount(r.Context(), artifact.ID); err != nil {
		s.writeHandlerError(w, r, notFound(err))
		return
	}
	if wantsDisplayTrees(r) {
		reader := s.readDisplayTrees(r.Context(), true)
		reader.text(&answer.MarkdownTree, answer.Markdown)
		shapeTextAsks(reader, answer.Asks)
		reader.resolve()
	}
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) writeOutsideSchemaText(w http.ResponseWriter, r *http.Request, artifactID string, outside *docs.OutsideSchemaError, notFound func(error) error) {
	deletes, err := s.documentDeleteCount(r.Context(), artifactID)
	if err != nil {
		s.writeHandlerError(w, r, notFound(err))
		return
	}
	code, status := refusalPair(r, apicode.DocSchema)
	WriteJSON(w, status, outsideSchemaText{Code: code, DeleteCount: deletes, Error: outside.Error()})
	s.logHandlerError(r, slog.LevelWarn, "dispatch: API document outside Proof schema", outside)
}

func textNotFound(err error) error {
	if !isArtifactNotFound(err) && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	return errorf(apicode.ArtifactTextNotFound, "%s", textNotFoundMessage)
}

const textNotFoundMessage = "This document was removed. Edits saved in this browser are kept: reload, then open the Inbox to copy or discard them."

func shapeTextAsks(reader *displayTreeReader, asks []displaymodel.TextAskWithTrees) {
	if reader == nil {
		return
	}
	for index := range asks {
		entry := &asks[index]
		reader.textOf(&entry.AnswerTree, entry.Answer)
		if entry.Selected != nil {
			registerSelectedLabels(reader, *entry.Selected, &entry.SelectedTrees)
		}
	}
}

func readsAsks(r *http.Request) bool {
	return r.Header.Get(contracts.DispatchAsksHeader) == "1"
}

func varyOnAsks(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", contracts.DispatchAsksHeader)
		handler(w, r)
	}
}

func (s *server) artifactTextBody(r *http.Request, artifactID string, withBlocks bool) (artifactText, error) {
	return s.documentText(r.Context(), artifactID, withBlocks, !readsAsks(r))
}

func (s *server) documentText(ctx context.Context, artifactID string, withBlocks, kept bool) (artifactText, error) {
	var text docs.AskedText
	var blocks *[]model.ArtifactBlock
	if _, atCut := asof.CutFrom(ctx); atCut {
		var err error
		if text, blocks, err = s.artifactTextAtTheCut(ctx, artifactID, withBlocks, kept); err != nil {
			return artifactText{}, err
		}
	} else {
		read := s.deps.Docs.TextWithAsks
		// kept for one release: stored-ask-state
		if kept {
			read = s.deps.Docs.KeptText
		}
		var err error
		if text, err = read(ctx, artifactID, withBlocks); err != nil {
			return artifactText{}, err
		}
		if text, err = s.visibleLiveDocumentText(ctx, text); err != nil {
			return artifactText{}, err
		}
		if withBlocks {
			if err := s.describeBlocks(ctx, artifactID, text.Blocks); err != nil {
				return artifactText{}, err
			}
			blocks = textBlocks(text.Blocks)
		}
	}
	// kept for one release: stored-ask-state
	version, unsettled, err := versionOfText(ctx, s.deps.Store.Pool, artifactID, text.Kept)
	if err != nil {
		return artifactText{}, err
	}
	return answeredText(text, blocks, version, unsettled), nil
}

func textBlocks(blocks []model.ArtifactBlock) *[]model.ArtifactBlock {
	if blocks == nil {
		blocks = []model.ArtifactBlock{}
	}
	return &blocks
}

func answeredText(text docs.AskedText, blocks *[]model.ArtifactBlock, version *int, unsettled bool) artifactText {
	return artifactText{
		Asks: displaymodel.TextAsksWithTrees(text.Asks), Markdown: text.Markdown, Token: text.Token, Unsettled: unsettled, Version: version,
		Blocks: blocks,
	}
}

func (s *server) documentTexts(ctx context.Context, artifactIDs []string, withBlocks, kept bool) ([]artifactText, error) {
	if _, atCut := asof.CutFrom(ctx); atCut || len(artifactIDs) == 1 {
		texts := make([]artifactText, len(artifactIDs))
		for index, artifactID := range artifactIDs {
			text, err := s.documentText(ctx, artifactID, withBlocks, kept)
			if err != nil {
				return nil, err
			}
			texts[index] = text
		}
		return texts, nil
	}
	read := s.deps.Docs.TextsWithAsks
	// kept for one release: stored-ask-state
	if kept {
		read = s.deps.Docs.KeptTexts
	}
	asked, askErr := read(ctx, artifactIDs, withBlocks)
	asked, err := s.visibleLiveDocumentTexts(ctx, asked)
	if err != nil {
		return nil, err
	}
	texts, err := s.describedTexts(ctx, artifactIDs[:len(asked)], asked, withBlocks)
	if err != nil {
		return nil, err
	}
	if askErr != nil {
		return nil, askErr
	}
	return texts, nil
}

func (s *server) describedTexts(ctx context.Context, artifactIDs []string, texts []docs.AskedText, withBlocks bool) ([]artifactText, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	type textRead struct {
		references map[string]model.BlockReferences
		embedding  map[string]string
		version    *int
		unsettled  bool
	}
	reads := make([]textRead, len(texts))
	batch := &pgx.Batch{}
	for index, artifactID := range artifactIDs {
		if withBlocks {
			batch.Queue(blockReferencesStatement, artifactID).Query(func(rows pgx.Rows) error {
				var err error
				reads[index].references, err = scanBlockReferences(rows)
				return err
			})
			refs.QueueBlockEmbeddingStates(batch, refs.DocumentWindowKind, artifactID, &reads[index].embedding)
		}
		// kept for one release: stored-ask-state
		batch.Queue(versionOfTextStatement, artifactID, texts[index].Kept).QueryRow(func(row pgx.Row) error {
			var err error
			reads[index].version, reads[index].unsettled, err = scanVersionOfText(row)
			return err
		})
	}
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}
	answers := make([]artifactText, len(texts))
	for index, text := range texts {
		read := &reads[index]
		var blocks *[]model.ArtifactBlock
		if withBlocks {
			describeBlocksFrom(text.Blocks, read.references, read.embedding)
			blocks = textBlocks(text.Blocks)
		}
		answers[index] = answeredText(text, blocks, read.version, read.unsettled)
	}
	return answers, nil
}

func (s *server) documentDeleteCount(ctx context.Context, artifactID string) (*int64, error) {
	var deletes int64
	if err := s.deps.Store.Pool.QueryRow(ctx, `
		select coalesce(d.delete_count, 0) from artifacts a left join artifact_deletions d on d.artifact_id = a.id where a.id = $1
	`, artifactID).Scan(&deletes); err != nil {
		return nil, fmt.Errorf("read the document's count of deletes: %w", err)
	}
	return &deletes, nil
}

func (s *server) getArtifactBlocks(w http.ResponseWriter, r *http.Request) {
	artifact, err := s.loadArtifactForRequest(r.Context(), s.deps.Store.Pool, r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		writeError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		blocks, err := s.artifactBlocksAtTheCut(r.Context(), artifact.ID)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, blocks)
		return
	}
	blocks, err := s.documentBlocks(r.Context(), artifact.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, blocks)
}

func (s *server) documentBlocks(ctx context.Context, artifactID string) ([]model.ArtifactBlock, error) {
	markdown, blocks, err := s.deps.Docs.TextWithBlocks(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	text, err := s.visibleLiveDocumentText(ctx, docs.AskedText{Markdown: markdown, Blocks: blocks})
	if err != nil {
		return nil, err
	}
	blocks = text.Blocks
	if err := s.describeBlocks(ctx, artifactID, blocks); err != nil {
		return nil, err
	}
	return blocks, nil
}

func (s *server) describeBlocks(ctx context.Context, artifactID string, blocks []model.ArtifactBlock) error {
	references, err := s.blockReferences(ctx, artifactID)
	if err != nil {
		return err
	}
	embedding, err := refs.BlockEmbeddingStates(ctx, s.deps.Store.Pool, refs.DocumentWindowKind, artifactID)
	if err != nil {
		return err
	}
	describeBlocksFrom(blocks, references, embedding)
	return nil
}

func describeBlocksFrom(blocks []model.ArtifactBlock, references map[string]model.BlockReferences, embedding map[string]string) {
	for index := range blocks {
		counts := references[blocks[index].ID]
		for _, descendantID := range blocks[index].DescendantIDs {
			descendant := references[descendantID]
			counts.Comments += descendant.Comments
			counts.Asks += descendant.Asks
		}
		blocks[index].References = counts
		blocks[index].Embedding = blockEmbedding(embedding, blocks[index].ID)
	}
}

func (s *server) getArtifactBlockPath(w http.ResponseWriter, r *http.Request) {
	artifact, err := s.loadArtifactForRequest(r.Context(), s.deps.Store.Pool, r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		writeError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	path, err := s.deps.Docs.BlockPath(r.Context(), artifact.ID, r.PathValue("block_id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, path)
}

const blockReferencesStatement = `
		select anchor_block_id,
		       count(*) filter (where kind = 'comment'),
		       count(*) filter (where kind = 'ask')
		from (
			select anchor->>'block_id' as anchor_block_id, 'comment' as kind
			from comments
			where anchor->>'artifact_id' = $1 and anchor->>'block_id' is not null and anchor->>'block_id' <> ''
			union all
			select anchor->>'block_id' as anchor_block_id, 'ask' as kind
			from asks
			where anchor->>'artifact_id' = $1 and anchor->>'block_id' is not null and anchor->>'block_id' <> ''
		) anchored
		group by anchor_block_id
	`

func (s *server) blockReferences(ctx context.Context, artifactID string) (map[string]model.BlockReferences, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, blockReferencesStatement, artifactID)
	if err != nil {
		return nil, fmt.Errorf("list block references: %w", err)
	}
	return scanBlockReferences(rows)
}

func scanBlockReferences(rows pgx.Rows) (map[string]model.BlockReferences, error) {
	defer rows.Close()

	references := make(map[string]model.BlockReferences)
	for rows.Next() {
		var blockID string
		var comments, asks int
		if err := rows.Scan(&blockID, &comments, &asks); err != nil {
			return nil, fmt.Errorf("scan block references: %w", err)
		}
		references[blockID] = model.BlockReferences{Comments: comments, Asks: asks}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate block references: %w", err)
	}
	return references, nil
}

type artifactVersionText struct {
	Markdown     string                   `json:"markdown"`
	MarkdownTree displaymodel.DisplayTree `json:"markdown_tree,omitempty"`
	model.Version
	Blocks *[]model.ArtifactBlock `json:"blocks,omitempty"`
}

const maxIntegerColumn = math.MaxInt32

func fitsIntegerColumn[N int | int64](number N) bool {
	return number <= maxIntegerColumn
}

func parseVersionNumber(text string) (int, bool) {
	number, err := strconv.Atoi(text)
	if err != nil || number < 1 || !fitsIntegerColumn(number) {
		return 0, false
	}
	return number, true
}

func (s *server) getArtifactVersion(w http.ResponseWriter, r *http.Request) {
	number, valid := parseVersionNumber(r.PathValue("number"))
	if !valid {
		writeError(w, r, apicode.InvalidVersion, fmt.Sprintf("version number must be from 1 to %d", maxIntegerColumn))
		return
	}
	query := r.URL.Query()
	options := artifactVersionOptions{
		download:       query.Get("download") == "true",
		blocks:         query.Get("blocks") == "true",
		taskIdentities: query.Get("task-identities") == "true",
	}
	var shape readShape
	shape.flag("blocks", options.blocks)
	shape.flag("download", options.download)
	shape.flag("task-identities", options.taskIdentities)
	noteReadShape(r.Context(), shape)
	artifact, err := s.loadArtifactRowForRequest(r.Context(), s.deps.Store.Pool, r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	successorValue(r, "id", artifact.ID)
	s.serveArtifactVersion(w, r, artifact, number, options, nil)
}

type artifactVersionOptions struct {
	download       bool
	blocks         bool
	taskIdentities bool
}

type savedPlanOpening struct {
	from, to int
	blockID  string
	prefix   string
	attrs    pmdoc.BlockValues
}

type planMarkdownEdit struct {
	opening   savedPlanOpening
	byteShift int
}

type planMarkdownProjection struct {
	markdown string
	edits    []planMarkdownEdit
}

const savedPlanTaskOpener = ":::plan_task{"

func (s *server) visiblePlanMarkdown(ctx context.Context, q store.Queryer, markdown string) (string, error) {
	if !strings.Contains(markdown, savedPlanTaskOpener) {
		return markdown, nil
	}
	texts, err := s.visiblePlanMarkdowns(ctx, q, []string{markdown})
	if err != nil {
		return "", err
	}
	return texts[0], nil
}

func (s *server) visiblePlanMarkdowns(ctx context.Context, q store.Queryer, texts []string) ([]string, error) {
	projections, err := s.visiblePlanProjections(ctx, q, texts)
	if err != nil {
		return nil, err
	}
	if projections == nil {
		return texts, nil
	}
	projected := make([]string, len(projections))
	for i := range projections {
		projected[i] = projections[i].markdown
	}
	return projected, nil
}

func (s *server) visiblePlanProjections(ctx context.Context, q store.Queryer, texts []string) ([]planMarkdownProjection, error) {
	if !slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(text, savedPlanTaskOpener) }) {
		return nil, nil
	}
	ctx = asof.WithoutCut(ctx)
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return nil, err
	}
	if access.SeesEveryRow(viewer) {
		return nil, nil
	}
	openings := make([][]savedPlanOpening, len(texts))
	var issues []string
	for i, markdown := range texts {
		openings[i], issues, err = savedPlanOpenings(markdown, issues)
		if err != nil {
			return nil, err
		}
	}
	seen, err := seenIssueKeys(withHeldViewer(ctx, viewer), q, issues)
	if err != nil {
		return nil, err
	}
	if len(seen) == len(issues) {
		return nil, nil
	}
	visible := make(map[string]bool, len(seen))
	for _, issue := range seen {
		visible[issue] = true
	}
	projected := make([]planMarkdownProjection, len(texts))
	for i, markdown := range texts {
		projected[i] = renderVisiblePlanMarkdown(markdown, openings[i], visible)
	}
	return projected, nil
}

func savedPlanOpenings(markdown string, issues []string) ([]savedPlanOpening, []string, error) {
	if !strings.Contains(markdown, savedPlanTaskOpener) {
		return nil, issues, nil
	}
	blocks, err := pmdoc.VersionSource(markdown)
	if err != nil {
		return nil, nil, fmt.Errorf("read saved plan bindings: %w", err)
	}
	var openings []savedPlanOpening
	for _, block := range blocks {
		if block.Type != "plan_task" || block.Typed == nil {
			continue
		}
		from, to := block.Typed.From, block.Typed.To
		if from < 0 || from >= to || to > len(markdown) {
			return nil, nil, errors.New("saved plan binding has a source range outside its text")
		}
		if newline := strings.IndexAny(markdown[from:to], "\r\n"); newline >= 0 {
			to = from + newline
		}
		to = from + len(strings.TrimRight(markdown[from:to], " \t"))
		opening := markdown[from:to]
		if !strings.Contains(opening, "{") {
			continue
		}
		_, attrs, ok := pmdoc.ParseTypedDirectiveOpen(opening)
		if !ok {
			return nil, nil, errors.New("cannot read the opening line of a saved plan task")
		}
		start := len(issues)
		for _, name := range []string{"needs", "issue"} {
			value, _ := attrs[name].(string)
			for _, ref := range strings.Fields(value) {
				if issue := savedPlanBindingIssue(ref); issue != "" {
					issues = append(issues, issue)
				}
			}
		}
		if start != len(issues) {
			prefix, _, _ := strings.Cut(opening, "{")
			openings = append(openings, savedPlanOpening{from: from, to: to, blockID: block.SavedID, prefix: prefix, attrs: attrs})
		}
	}
	return openings, issues, nil
}

func renderVisiblePlanMarkdown(markdown string, openings []savedPlanOpening, visible map[string]bool) planMarkdownProjection {
	slices.SortFunc(openings, func(a, b savedPlanOpening) int { return cmp.Compare(a.from, b.from) })
	var rendered strings.Builder
	var edits []planMarkdownEdit
	last := 0
	for _, opening := range openings {
		if !opening.filter(visible) {
			continue
		}
		rendered.WriteString(markdown[last:opening.from])
		rendered.WriteString(opening.prefix)
		rendered.WriteByte('{')
		rendered.WriteString(pmdoc.RenderTypedDirectiveAttributes("plan_task", opening.attrs))
		rendered.WriteByte('}')
		last = opening.to
		edits = append(edits, planMarkdownEdit{opening: opening, byteShift: rendered.Len() - last})
	}
	if last == 0 {
		return planMarkdownProjection{markdown: markdown}
	}
	rendered.WriteString(markdown[last:])
	return planMarkdownProjection{markdown: rendered.String(), edits: edits}
}

func (s *server) visibleLiveDocumentText(ctx context.Context, text docs.AskedText) (docs.AskedText, error) {
	projected, err := s.visibleLiveDocumentTexts(ctx, []docs.AskedText{text})
	if err != nil {
		return docs.AskedText{}, err
	}
	return projected[0], nil
}

func (s *server) visibleLiveDocumentTexts(ctx context.Context, texts []docs.AskedText) ([]docs.AskedText, error) {
	markdown := make([]string, len(texts))
	for i := range texts {
		markdown[i] = texts[i].Markdown
	}
	projections, err := s.visiblePlanProjections(ctx, s.deps.Store.Pool, markdown)
	if err != nil {
		return nil, err
	}
	if projections == nil {
		return texts, nil
	}
	projected := slices.Clone(texts)
	for i, projection := range projections {
		if len(projection.edits) == 0 {
			continue
		}
		projected[i].Markdown = projection.markdown
		projected[i].Blocks, err = projection.projectBlocks(texts[i].Blocks)
		if err != nil {
			return nil, err
		}
	}
	return projected, nil
}

func (projection planMarkdownProjection) projectBlocks(blocks []model.ArtifactBlock) ([]model.ArtifactBlock, error) {
	if len(blocks) == 0 {
		return blocks, nil
	}
	changed := make(map[string]savedPlanOpening, len(projection.edits))
	for _, edit := range projection.edits {
		changed[edit.opening.blockID] = edit.opening
	}
	projected := slices.Clone(blocks)
	matched := 0
	for i := range projected {
		block := &projected[i]
		if opening, ok := changed[block.ID]; ok && block.Type == "plan_task" {
			if opening.from < block.From || opening.to > block.To {
				return nil, errors.New("plan task opening does not match the live block range")
			}
			matched++
			attributes := slices.Clone(block.Attributes)
			block.Attributes = attributes[:0]
			for _, attribute := range attributes {
				if attribute.Name == "needs" || attribute.Name == "issue" {
					value, kept := opening.attrs[attribute.Name].(string)
					if !kept {
						continue
					}
					attribute.Value = value
				}
				block.Attributes = append(block.Attributes, attribute)
			}
		}
		block.From = projection.projectOffset(block.From)
		block.To = projection.projectOffset(block.To)
	}
	if matched != len(projection.edits) {
		return nil, errors.New("projected plan openings do not match the live blocks")
	}
	return projected, nil
}

func (projection planMarkdownProjection) projectOffset(offset int) int {
	index, atEnd := slices.BinarySearchFunc(projection.edits, offset, func(edit planMarkdownEdit, offset int) int {
		return cmp.Compare(edit.opening.to, offset)
	})
	if atEnd {
		index++
	}
	if index != 0 {
		offset += projection.edits[index-1].byteShift
	}
	return offset
}

func savedPlanBindingIssue(ref string) string {
	address, qualified := strings.CutPrefix(ref, "dispatch://")
	if !qualified {
		return ""
	}
	issue, _, _ := strings.Cut(address, "/")
	if text.IsIssueKey(issue) {
		return issue
	}
	return ""
}

func (opening savedPlanOpening) filter(visible map[string]bool) bool {
	changed := false
	for _, name := range []string{"needs", "issue"} {
		value, _ := opening.attrs[name].(string)
		refs := strings.Fields(value)
		kept := slices.DeleteFunc(refs, func(ref string) bool {
			issue := savedPlanBindingIssue(ref)
			return issue != "" && !visible[issue]
		})
		if len(kept) == len(refs) {
			continue
		}
		if len(kept) == 0 {
			delete(opening.attrs, name)
		} else {
			opening.attrs[name] = strings.Join(kept, " ")
		}
		changed = true
	}
	return changed
}

func (s *server) serveArtifactVersion(w http.ResponseWriter, r *http.Request, artifact model.Artifact, number int, options artifactVersionOptions, missing error) {
	ctx, pool := r.Context(), s.deps.Store.Pool
	refuse := func(err error) {
		if missing != nil && errors.Is(err, pgx.ErrNoRows) {
			err = missing
		}
		s.writeHandlerError(w, r, err)
	}
	var version model.Version
	var stored *versions.Stored
	var snapshot pgx.Tx
	var q queryer = pool
	if artifact.Kind == "doc" && options.blocks && options.taskIdentities && !options.download && number > 1 {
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
		if version, stored, err = s.loadVersion(ctx, q, artifact.ID, number); err != nil {
			refuse(err)
			return
		}
	}
	if stored != nil {
		markdown, err := s.visiblePlanMarkdown(ctx, pool, stored.Text)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if options.download {
			filename, err := s.versionName(ctx, artifact, number)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			const answerType = "text/markdown; charset=utf-8"
			if requestAPIVersion(r) == apiV2 {
				tag := versionETag(markdown, filename, answerType)
				if versionNotModified(w, r, tag, downloadCacheControl) {
					return
				}
				w.Header().Set("ETag", tag)
			}
			w.Header().Set("Content-Type", answerType)
			w.Header().Set("Content-Disposition", attachmentDisposition(filename))
			w.Header().Set("Cache-Control", downloadCacheControl)
			w.Header().Set("Content-Length", strconv.Itoa(len(markdown)))
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, markdown)
			return
		}
		var blocks *[]model.ArtifactBlock
		if options.blocks {
			projected := *stored
			projected.Text = markdown
			rendered, listed, err := docs.VersionBlocks(projected)
			if err == nil && options.taskIdentities {
				err = docs.AddVersionTaskIdentities(ctx, q, artifact.ID, artifact.RefKey, number, listed)
			}
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if listed == nil {
				listed = []model.ArtifactBlock{}
			}
			markdown, blocks = rendered, &listed
		}
		if options.blocks || markdown != stored.Text {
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
		reader := s.readVersionDisplayTrees(r.Context(), wantsDisplayTrees(r))
		version.Authors = visibleVersionAuthors(ctx, artifact.Project, version.Authors)
		answer := artifactVersionText{Markdown: markdown, Version: version, Blocks: blocks}
		reader.text(&answer.MarkdownTree, markdown)
		reader.resolve()
		WriteJSON(w, http.StatusOK, answer)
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
	s.serveFileVersion(w, r, artifact.ID, filename, number, options.download, content, contentType, sha, size)
}

const newerVersionProbe = `(select newer.number from artifact_versions newer where newer.artifact_id = $1 and newer.number > $2 order by newer.number limit 1) is not null`

const newerVersionStatement = `select ` + newerVersionProbe

func (s *server) versionName(ctx context.Context, artifact model.Artifact, number int) (string, error) {
	var newer bool
	if err := s.deps.Store.Pool.QueryRow(ctx, newerVersionStatement, artifact.ID, number).Scan(&newer); err != nil {
		return "", fmt.Errorf("read whether a newer version follows: %w", err)
	}
	return versionFilename(artifact.Name, true, number, newer), nil
}

func (s *server) versionHoldsBytes(ctx context.Context, artifactID string, number int) (bool, error) {
	var holds bool
	if err := s.deps.Store.Pool.QueryRow(ctx, `
		select content is not null or sha256 is not null from artifact_versions
		where artifact_id = $1::uuid and number = $2
	`, artifactID, number).Scan(&holds); err != nil {
		return false, err
	}
	return holds, nil
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func (s *server) commitArtifactVersionEvent(
	ledger *docs.Ledger,
	eventOwner owner,
	actor model.Actor,
	artifactID, name string,
	written docs.VersionResult,
	diff *string,
) (*model.Event, error) {
	event, err := s.queueStampedEvent(ledger, eventOwner.event(
		"artifact.version",
		actor,
		docs.ArtifactVersionEventPayload(artifactID, name, written.Version, diff, written.Changes),
	), "artifact", artifactID)
	if err != nil {
		return nil, err
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, written.Blocks, graphstore.LatestEvent)
		return nil
	}); err != nil {
		return nil, err
	}
	return event, nil
}

type createVersionInput struct {
	Summary string       `json:"summary" required:"true"`
	Actor   *model.Actor `json:"actor"`
}

func (s *server) createNamedVersion(w http.ResponseWriter, r *http.Request) {
	var input createVersionInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.nameVersion(w, r, input)
}

func (s *server) nameVersion(w http.ResponseWriter, r *http.Request, input createVersionInput) {
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	summary := strings.TrimSpace(pmdoc.LineFeeds(input.Summary))
	if summary == "" {
		writeError(w, r, apicode.InvalidVersion, "named versions require a summary")
		return
	}
	if err := validateArtifactRequestRef(r); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	artifact, err := s.loadArtifactForRequest(r.Context(), tx, r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	successorValue(r, "id", artifact.ID)
	eventOwner := ownerForArtifact(artifact)
	if err := s.requireOpenOwner(r.Context(), tx, eventOwner); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		writeError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	if err := s.requirePlanDocumentWrite(r, tx, artifact, actor); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	documentCtx, ledger := s.deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	named, err := s.deps.Docs.NamedVersion(documentCtx, artifact.ID, summary, actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	version := named.Version
	diff, err := s.namedVersionDiff(r.Context(), tx, ledger, artifact.ID, version)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	event, err := s.commitArtifactVersionEvent(ledger, eventOwner, actor, artifact.ID, artifact.Name, named, diff)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := ledger.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), *event)
	WriteJSON(w, http.StatusCreated, version)
}

type editArtifactInput struct {
	Ops          []model.EditOp          `json:"ops"`
	Summary      string                  `json:"summary"`
	Precondition *model.EditPrecondition `json:"precondition"`
	Actor        *model.Actor            `json:"actor"`
	DeleteCount  *int64                  `json:"delete_count" minimum:"0" description:"The document's count of deletes (the delete_count its text read answers) the batch was made at; absent is 0. A batch made at another count is refused 409 and stores nothing."`
}

type jsonMember struct{ null bool }

func (m *jsonMember) UnmarshalJSON(data []byte) error {
	m.null = string(data) == "null"
	return nil
}

func replaceTakes(member string) bool {
	switch member {
	case "op", "find", "with", "occurrence":
		return true
	}
	return false
}

func replaceFieldsRefusal(ops []model.EditOp, body []byte) error {
	if !slices.ContainsFunc(ops, func(op model.EditOp) bool { return op.Op == "replace" }) {
		return nil
	}
	var named struct {
		Ops []map[string]jsonMember `json:"ops"`
	}
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&named); err != nil {
		return fmt.Errorf("read the edit's members: %w", err)
	}
	if len(named.Ops) != len(ops) {
		return fmt.Errorf("read the edit's members: the second read found %d operations, the first %d", len(named.Ops), len(ops))
	}
	for index, op := range ops {
		if op.Op != "replace" {
			continue
		}
		with, withNamed := named.Ops[index]["with"]
		omitted := !withNamed || with.null
		var foreign []string
		for member := range named.Ops[index] {
			if !replaceTakes(member) {
				foreign = append(foreign, member)
			}
		}
		if !omitted && len(foreign) == 0 {
			continue
		}
		var problems []string
		if omitted {
			problems = append(problems, "names no with, which would delete the text find matches")
		}
		if len(foreign) > 0 {
			slices.Sort(foreign)
			problems = append(problems, fmt.Sprintf("carries %s, which replace does not take", strings.Join(foreign, " and ")))
		}
		refusal := errorf(apicode.ReplaceFields,
			`operation %d: replace %s; a replace takes find, with and occurrence alone: write the new text in with, or with "" to delete the match on purpose`,
			index, strings.Join(problems, ", and "))
		if !withNamed && len(foreign) == 0 {
			refusal.input = "ops.with"
		}
		return refusal
	}
	return nil
}

type editArtifactResponse struct {
	Applied         int                           `json:"applied"`
	Changed         bool                          `json:"changed"`
	LostOps         []int                         `json:"lost_ops"`
	Token           string                        `json:"token"`
	UnchangedOps    []int                         `json:"unchanged_ops"`
	Version         *model.Version                `json:"version"`
	Written         string                        `json:"written"`
	UnguardedBlocks []model.EditBlockPrecondition `json:"unguarded_blocks,omitempty"`
}

func (s *server) editArtifact(w http.ResponseWriter, r *http.Request) {
	var input editArtifactInput
	body, err := decodeJSONBody(r, &input)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.applyEdits(w, r, input, body)
}

func (s *server) applyEdits(w http.ResponseWriter, r *http.Request, input editArtifactInput, body []byte) {
	if err := replaceFieldsRefusal(input.Ops, body); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	r, ok := s.withDocumentWriter(w, r)
	if !ok {
		return
	}
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	personScoped := s.personScoped(r, actor)
	artifact, err := s.loadArtifactForRequest(r.Context(), s.deps.Store.Pool, r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	successorValue(r, "id", artifact.ID)
	if err := editedDocumentRefusal(r.Context(), s.deps.Store.Pool, artifact); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.pauseContentWrite(r.Context(), artifact.ID)
	release := func() {}
	if input.Precondition != nil {
		acquired, err := s.deps.Docs.AcquireConditionalEdit(r.Context(), artifact.ID)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		release = sync.OnceFunc(acquired)
		defer release()
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	eventOwner := ownerForArtifact(artifact)
	status, err := s.requireOpenOwnerStatus(r.Context(), tx, eventOwner)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := refuseRetiredUnderOwnerLock(r.Context(), tx, artifact, artifact.Name); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := refuseDeletedUnderOwnerLock(r.Context(), tx, artifact.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.requirePlanDocumentWrite(r, tx, artifact, actor); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	documentCtx, ledger := s.deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	mutation := goingMutation(r.Context())
	documentCtx, err = mutation.guardDocument(documentCtx, artifact)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if personScoped {
		documentCtx = docs.WithPersonScope(documentCtx)
	}
	if err := tokenlessPreconditionRefusal(input.Precondition); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	edit, err := s.deps.Docs.ApplyOps(documentCtx, artifact.ID, input.Ops, actor, documentPrecondition(input.Precondition, input.DeleteCount))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var written *docs.VersionResult
	var published []*model.Event
	if edit.Changed {
		summary := strings.TrimSpace(pmdoc.LineFeeds(input.Summary))
		if summary != "" {
			namedVersion, err := s.deps.Docs.NamedVersion(documentCtx, artifact.ID, summary, actor)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			written = &namedVersion
		} else {
			snapshot, err := s.deps.Docs.SnapshotVersion(documentCtx, artifact.ID, actor)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if snapshot.Wrote {
				written = &snapshot
			}
		}
		if written != nil {
			var diff *string
			if written.Version.Named {
				diff, err = s.namedVersionDiff(r.Context(), tx, ledger, artifact.ID, written.Version)
				if err != nil {
					s.writeHandlerError(w, r, err)
					return
				}
			}
			event, err := s.commitArtifactVersionEvent(ledger, eventOwner, actor, artifact.ID, artifact.Name, *written, diff)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			published = append(published, event)
		}
	}
	var superseded *supersededApproval
	var moved *movedApprovalRequest
	if written != nil {
		superseded = s.supersededApprovalAdvice(
			r.Context(), tx, ledger, routeName(r.Context()), artifactIssueKey(artifact), artifact.ID, written.Version.Number,
		)
		moved = s.movedApprovalRequestAdvice(
			r.Context(), tx, ledger, routeName(r.Context()), artifactIssueKey(artifact), artifact.ID,
		)
	}
	var advice *writeAdvice
	if artifact.IssueKey != nil && status != nil {
		advice = s.writeAdvice(
			r.Context(), tx, routeName(r.Context()), *artifact.IssueKey, actor, adviceAsks{}, *status, "", len(edit.AddedAskBlocks) > 0,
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
	responsePayload := editArtifactResponse{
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
			s.writeHandlerError(w, r, errGoingMutation)
			return
		}
		keep = func(ctx context.Context, tx pgx.Tx) error {
			mutation.answerBody = goingValue(responsePayload)
			return mutation.keep(ctx, tx, nil, http.StatusOK)
		}
	}
	if err := ledger.CommitReading(r.Context(), keep); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	committed := s.clock().Now()
	release()
	if edit.Applied > 0 {
		s.deps.Docs.ScheduleSettlement(artifact.ID)
	}
	s.publish(r.Context(), appendedEvents(published...)...)
	responsePayload.LostOps = lostOps(ledger, artifact.ID)
	blocks := &editBlocks{
		DecisionBlocksAdded: len(edit.AddedAskBlocks),
		DecisionBlockChecks: s.decisionBlockChecks(r.Context(), artifact, edit.AddedAskBlocks, actor, committed,
			func(ctx context.Context) (model.Viewer, error) { return s.callerViewer(r.WithContext(ctx)) }),
	}
	if artifact.IssueKey == nil || advice == nil {
		WriteJSON(w, http.StatusOK, withRawAdvice(responsePayload, documentWriteAdvice{
			editBlocks: blocks, SupersededApproval: superseded, MovedApprovalRequest: moved,
		}))
		return
	}
	advice.editBlocks = blocks
	advice.SupersededApproval = superseded
	advice.MovedApprovalRequest = moved
	WriteJSON(w, http.StatusOK, withAdvice(responsePayload, advice))
}

func tokenlessPreconditionRefusal(precondition *model.EditPrecondition) error {
	if precondition == nil || precondition.Document != "" || len(precondition.Blocks) != 0 {
		return nil
	}
	refusal := &docs.ErrInvalidPrecondition{Reason: "provide exactly one of document or blocks"}
	if precondition.Blocks == nil {
		return inputErrorf("precondition.document", apicode.InvalidPrecondition, "%s", refusal)
	}
	return refusal
}

func artifactIssueKey(artifact model.Artifact) string {
	if artifact.IssueKey == nil {
		return ""
	}
	return *artifact.IssueKey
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

func participantsOrEmpty(participants []model.Actor) []model.Actor {
	if participants == nil {
		return []model.Actor{}
	}
	return participants
}

const liveIssueArtifactsWhere = `
		from artifacts` + docs.ArtifactDeletionJoin + `
		where issue_key = $1 and artifact_deletions.deleted_at is null
		and not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id)
	`

const issueArtifactsStatement = `select ` + docs.ArtifactColumns + liveIssueArtifactsWhere + ` order by created_at, id`
const issueDocumentsStatement = `select ` + docs.ArtifactColumns + liveIssueArtifactsWhere + ` and artifacts.kind = 'doc' order by created_at, id`
const issueArtifactCountStatement = `select count(*) ` + liveIssueArtifactsWhere

const issueArtifactsWithDeletedStatement = `
		select ` + docs.ArtifactColumns + `
		from artifacts` + docs.ArtifactDeletionJoin + ` where issue_key = $1 and not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id) order by created_at, id
	`

func (s *server) loadArtifacts(ctx context.Context, q queryer, issueKey string, includeDeleted bool) ([]model.Artifact, error) {
	statement := issueArtifactsStatement
	if includeDeleted {
		statement = issueArtifactsWithDeletedStatement
	}
	return listedArtifacts(ctx, q, statement, issueKey)
}

func listedArtifacts(ctx context.Context, q queryer, query string, args ...any) ([]model.Artifact, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	artifacts, err := collectArtifacts(rows)
	if err != nil {
		return nil, err
	}
	if err := loadArtifactDetails(ctx, q, artifactPointers(artifacts)); err != nil {
		return nil, err
	}
	return artifacts, nil
}

func (s *server) writeArtifactList(w http.ResponseWriter, r *http.Request, query string, args ...any) {
	artifacts, err := listedArtifacts(r.Context(), s.deps.Store.Pool, query, args...)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	reads := artifactReads(r.Context(), artifacts, reader)
	reader.resolve()
	approvalsAtTheCut(r.Context(), artifacts)
	WriteJSON(w, http.StatusOK, reads)
}

func collectArtifacts(rows pgx.Rows) ([]model.Artifact, error) {
	artifacts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Artifact, error) {
		return docs.ScanArtifact(row)
	})
	if err != nil {
		return nil, err
	}
	if artifacts == nil {
		artifacts = []model.Artifact{}
	}
	return artifacts, nil
}

func artifactPointers(artifacts []model.Artifact) []*model.Artifact {
	pointers := make([]*model.Artifact, len(artifacts))
	for index := range artifacts {
		pointers[index] = &artifacts[index]
	}
	return pointers
}

func artifactIDs(artifacts []*model.Artifact) []string {
	ids := make([]string, 0, len(artifacts))
	for _, artifact := range artifacts {
		ids = append(ids, artifact.ID)
	}
	return ids
}

func queueArtifactDetails(ctx context.Context, b *pgx.Batch, artifacts []*model.Artifact) func() {
	versions := queueArtifactVersions(b, artifactIDs(artifacts))
	approvals := queueApprovals(ctx, b, artifacts, newestListedVersion)
	return func() {
		applyVersions(artifacts, versions)
		approvals()
	}
}

func queueArtifactVersions(b *pgx.Batch, ids []string) map[string][]model.Version {
	versions := map[string][]model.Version{}
	if len(ids) != 0 {
		b.Queue(artifactVersionsStatement, ids).Query(func(rows pgx.Rows) error {
			return scanVersionsByArtifact(rows, versions)
		})
	}
	return versions
}

var latestArtifactVersionsStatement = `
	select ` + versionColumns + `, artifacts.id::text, ` + model.KeptVersionCount + `
	from artifacts
	join lateral (
		select number from artifact_versions where artifact_id = artifacts.id order by number desc limit 1
	) newest on true
	left join lateral (
		select version from artifact_reviews where artifact_id = artifacts.id order by ` + docs.ReviewOrder + ` limit 1
	) reviewed on artifacts.kind = 'doc'
	join lateral (
		select distinct number from (values (newest.number), (reviewed.version)) candidates(number)
		where number is not null
	) wanted on true
	join lateral (
		select * from artifact_versions where artifact_id = artifacts.id and number = wanted.number limit 1
	) v on true
	where artifacts.id = any($1::uuid[])
	order by artifacts.id, v.number
`

func queueLatestArtifactDetails(ctx context.Context, b *pgx.Batch, artifacts []*model.Artifact, counts map[string]int) func() {
	versions := make(map[string][]model.Version, len(artifacts))
	if ids := artifactIDs(artifacts); len(ids) > 0 {
		b.Queue(latestArtifactVersionsStatement, ids).Query(func(rows pgx.Rows) error {
			authors := versionAuthors{}
			for rows.Next() {
				var id string
				var count int
				version, err := scanVersion(rows, authors, &id, &count)
				if err != nil {
					return err
				}
				counts[id] = count
				versions[id] = append(versions[id], version)
			}
			return rows.Err()
		})
	}
	approvals := queueApprovals(ctx, b, artifacts, newestListedVersion)
	return func() {
		applyVersions(artifacts, versions)
		approvals()
	}
}

func loadArtifactDetails(ctx context.Context, q queryer, artifacts []*model.Artifact) error {
	batch := &pgx.Batch{}
	apply := queueArtifactDetails(ctx, batch, artifacts)
	if batch.Len() == 0 {
		return nil
	}
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	apply()
	return nil
}

type artifactHead struct {
	number    *int
	writtenAt *time.Time
	size      *int
	count     int
}

func (head artifactHead) newest() int {
	if head.number == nil {
		return 0
	}
	return *head.number
}

var artifactHeadsStatement = `
		select artifacts.id::text, newest.number, newest.created_at, newest.size, ` + model.KeptVersionCount + `
		from artifacts
		left join lateral (
			select v.number, v.created_at, ` + versions.SizeOf("v") + ` as size
			from artifact_versions v where v.artifact_id = artifacts.id order by v.number desc limit 1
		) newest on true
		where artifacts.id = any($1::uuid[])
	`

func scanArtifactHeads(rows pgx.Rows, heads map[string]artifactHead) error {
	for rows.Next() {
		var id string
		var head artifactHead
		if err := rows.Scan(&id, &head.number, &head.writtenAt, &head.size, &head.count); err != nil {
			return err
		}
		heads[id] = head
	}
	return rows.Err()
}

func queueArtifactHeads(ctx context.Context, b *pgx.Batch, artifacts []*model.Artifact, heads map[string]artifactHead) func() {
	if ids := artifactIDs(artifacts); len(ids) > 0 {
		b.Queue(artifactHeadsStatement, ids).Query(func(rows pgx.Rows) error {
			return scanArtifactHeads(rows, heads)
		})
	}
	return queueApprovals(ctx, b, artifacts, func(artifact *model.Artifact) int { return heads[artifact.ID].newest() })
}

func loadArtifactHeads(ctx context.Context, q queryer, artifacts []*model.Artifact) (map[string]artifactHead, error) {
	heads := make(map[string]artifactHead, len(artifacts))
	batch := &pgx.Batch{}
	apply := queueArtifactHeads(ctx, batch, artifacts, heads)
	if batch.Len() == 0 {
		return heads, nil
	}
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}
	apply()
	return heads, nil
}

func readArtifactHeads(ctx context.Context, q queryer, ids []string) (map[string]artifactHead, error) {
	heads := make(map[string]artifactHead, len(ids))
	if len(ids) == 0 {
		return heads, nil
	}
	rows, err := q.Query(ctx, artifactHeadsStatement, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if err := scanArtifactHeads(rows, heads); err != nil {
		return nil, err
	}
	return heads, nil
}

func validateArtifactRequestRef(r *http.Request) error {
	if r.PathValue("key") != "" {
		return nil
	}
	_, err := parseArtifactID(r.PathValue("id"))
	return err
}

func parseArtifactID(id string) (string, error) {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return "", artifactNotFound()
	}
	return parsed.String(), nil
}

// of a document hidden from its request's caller (withinSeenDocument).
func artifactNotFound() error {
	return errorf(apicode.ArtifactNotFound, "artifact not found")
}

type artifactLookup func(ctx context.Context, q queryer, id string) (model.Artifact, error)

type artifactSlugLookup func(ctx context.Context, q queryer, target artifactTarget, slug string) (model.Artifact, error)

func (s *server) loadArtifactForRequest(ctx context.Context, q queryer, r *http.Request) (model.Artifact, error) {
	return liveArtifact(s.loadArtifactOfPath(ctx, q, r))
}

func (s *server) loadArtifactOfPath(ctx context.Context, q queryer, r *http.Request) (model.Artifact, error) {
	return s.artifactForRequest(ctx, q, r, s.loadArtifactAtSlug, s.loadArtifact,
		func(matched model.Artifact) (model.Artifact, error) { return s.loadArtifact(ctx, q, matched.ID) })
}

func (s *server) loadArtifactRowForRequest(ctx context.Context, q queryer, r *http.Request) (model.Artifact, error) {
	return liveArtifact(s.artifactForRequest(ctx, q, r, loadArtifactRowAtSlug, loadArtifactRowByID,
		func(matched model.Artifact) (model.Artifact, error) { return matched, nil }))
}

func (s *server) artifactForRequest(
	ctx context.Context,
	q queryer,
	r *http.Request,
	bySlug artifactSlugLookup,
	byID artifactLookup,
	onMatch func(matched model.Artifact) (model.Artifact, error),
) (model.Artifact, error) {
	if r.PathValue("session_id") != "" {
		return s.loadAgentArtifact(ctx, q, r, bySlug)
	}
	var owner documentOwnerKind
	if route, mounted := mountedRoute(r.Context()); mounted {
		owner = route.DocumentOwner
	}
	return s.documentOfPath(ctx, q, r, owner, r.Pattern, bySlug, byID, onMatch)
}

func (s *server) loadDocumentOfPath(ctx context.Context, q queryer, path pathValues, owner documentOwnerKind, pattern string) (model.Artifact, error) {
	return s.documentOfPath(ctx, q, path, owner, pattern, s.loadArtifactAtSlug, s.loadArtifact,
		func(matched model.Artifact) (model.Artifact, error) { return s.loadArtifact(ctx, q, matched.ID) })
}

func (s *server) documentOfPath(
	ctx context.Context,
	q queryer,
	path pathValues,
	owner documentOwnerKind,
	pattern string,
	bySlug artifactSlugLookup,
	byID artifactLookup,
	onMatch func(matched model.Artifact) (model.Artifact, error),
) (model.Artifact, error) {
	key := path.PathValue("key")
	if key == "" {
		return byID(ctx, q, path.PathValue("id"))
	}
	var target artifactTarget
	switch owner {
	case documentOwnerIssue:
		target = artifactTarget{IssueKey: &key}
	case documentOwnerProject:
		target = artifactTarget{Project: key}
	default:
		return model.Artifact{}, fmt.Errorf("%s reads a document by its path's {key} and the row names no owner of its documents (routeRow.DocumentOwner)", pattern)
	}
	return resolveDocumentReferenceMatch(ctx, s, q, target, path.PathValue("slug"),
		func(slug string) (model.Artifact, error) { return bySlug(ctx, q, target, slug) },
		onMatch,
	)
}

const documentHintLimit = 8

func resolveDocumentReference[T any](
	ctx context.Context,
	s *server,
	q queryer,
	target artifactTarget,
	reference string,
	bySlug func(slug string) (T, error),
	byID func(id string) (T, error),
) (T, error) {
	return resolveDocumentReferenceMatch(ctx, s, q, target, reference, bySlug, func(matched model.Artifact) (T, error) {
		return byID(matched.ID)
	})
}

func resolveDocumentReferenceMatch[T any](
	ctx context.Context,
	s *server,
	q queryer,
	target artifactTarget,
	reference string,
	bySlug func(slug string) (T, error),
	onMatch func(matched model.Artifact) (T, error),
) (T, error) {
	found, err := bySlug(reference)
	if err == nil || !isArtifactNotFound(err) {
		return found, err
	}
	var none T
	documents, listErr := s.loadDocumentReferences(ctx, q, target)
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
		return none, documentReferenceError(contextAPIVersion(ctx), target, reference, documents)
	case 1:
		return onMatch(matches[0])
	default:
		return none, ambiguousDocumentReferenceError(target, reference, matches)
	}
}

func isArtifactNotFound(err error) bool {
	var apiErr *apiError
	return errors.As(err, &apiErr) && apiErr.code == apicode.ArtifactNotFound
}

const (
	issueDocumentReferencesSQL = `
		select ` + docs.ArtifactColumns + `
		from artifacts` + docs.ArtifactDeletionJoin + ` where issue_key = $1 and kind = 'doc' and not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id) order by created_at, id`
	projectDocumentReferencesSQL = `
			select ` + docs.ArtifactColumns + `
			from artifacts` + docs.ArtifactDeletionJoin + ` where project_key = $1 and issue_key is null and session_id is null and kind = 'doc' and not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id) order by created_at, id`
)

func (s *server) loadDocumentReferences(ctx context.Context, q queryer, target artifactTarget) ([]model.Artifact, error) {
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

func documentReferenceError(version apiVersion, target artifactTarget, reference string, documents []model.Artifact) error {
	scope := "this project's"
	everyDocument := "/api/v1/projects/" + target.Project + "/artifacts?unlinked=true"
	if version == apiV2 {
		everyDocument = "/api/v2/projects/" + target.Project + "/artifacts?issue=none"
	}
	if target.IssueKey != nil {
		scope = "this issue's"
		everyDocument = versionPrefix(version) + "/issues/" + *target.IssueKey + "/artifacts"
	}
	if len(documents) <= documentHintLimit {
		return errorf(
			apicode.ArtifactNotFound,
			`document %q not found by slug; %s documents: %s`,
			reference,
			scope,
			documentReferenceLabels(documents),
		)
	}
	return errorf(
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

func ambiguousDocumentReferenceError(target artifactTarget, reference string, documents []model.Artifact) error {
	scope := "project"
	if target.IssueKey != nil {
		scope = "issue"
	}
	return errorf(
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

func (s *server) loadArtifact(ctx context.Context, q queryer, id string) (model.Artifact, error) {
	artifact, err := loadArtifactRowByID(ctx, q, id)
	if err != nil {
		return model.Artifact{}, err
	}
	if err := loadArtifactDetails(ctx, q, []*model.Artifact{&artifact}); err != nil {
		return model.Artifact{}, err
	}
	return artifact, nil
}

const artifactAtSlugSelect = `
		select ` + docs.ArtifactColumns + `
		from artifacts` + docs.ArtifactDeletionJoin + ` where `

func (s *server) loadArtifactAtSlug(ctx context.Context, q queryer, target artifactTarget, slug string) (model.Artifact, error) {
	where, args := target.atSlug(slug)
	return s.loadArtifactRow(ctx, q, q.QueryRow(ctx, artifactAtSlugSelect+where, args...))
}

func loadArtifactRowAtSlug(ctx context.Context, q queryer, target artifactTarget, slug string) (model.Artifact, error) {
	where, args := target.atSlug(slug)
	return scanArtifactOrNotFound(q.QueryRow(ctx, artifactAtSlugSelect+where, args...))
}

func (s *server) loadArtifactRow(ctx context.Context, q queryer, row pgx.Row) (model.Artifact, error) {
	artifact, err := scanArtifactOrNotFound(row)
	if err != nil {
		return model.Artifact{}, err
	}
	if err := loadArtifactDetails(ctx, q, []*model.Artifact{&artifact}); err != nil {
		return model.Artifact{}, err
	}
	return artifact, nil
}

func scanArtifactOrNotFound(row pgx.Row, extra ...any) (model.Artifact, error) {
	artifact, err := docs.ScanArtifact(row, extra...)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Artifact{}, artifactNotFound()
	}
	if err != nil {
		return model.Artifact{}, err
	}
	return artifact, nil
}

func loadArtifactRowByID(ctx context.Context, q queryer, id string) (model.Artifact, error) {
	return loadArtifactRowByIDWith(ctx, q, id, "")
}

func loadArtifactRowByIDWith(ctx context.Context, q queryer, id, columns string, targets ...any) (model.Artifact, error) {
	parsed, err := seenArtifactID(ctx, id)
	if err != nil {
		return model.Artifact{}, err
	}
	if columns == "" {
		return scanArtifactOrNotFound(q.QueryRow(ctx, artifactByIDStatement, parsed))
	}
	return scanArtifactOrNotFound(q.QueryRow(ctx, `
		select `+docs.ArtifactColumns+`, `+columns+`
		from artifacts`+docs.ArtifactDeletionJoin+` where id = $1
	`, parsed), targets...)
}

func seenArtifactID(ctx context.Context, id string) (string, error) {
	parsed, err := parseArtifactID(id)
	if err != nil {
		return "", err
	}
	if hidesID(ctx, parsed) {
		return "", artifactNotFound()
	}
	return parsed, nil
}

const artifactByIDStatement = `
		select ` + docs.ArtifactColumns + `
		from artifacts` + docs.ArtifactDeletionJoin + ` where id = $1
	`

func loadLiveArtifactRowByID(ctx context.Context, q queryer, id string) (model.Artifact, error) {
	return liveArtifact(loadArtifactRowByID(ctx, q, id))
}

const artifactOwnerKey = `coalesce(issue_key, project_key, 'agent/' || session_id)`

const (
	artifactByNameOrSlugSQL = `select ` + docs.ArtifactColumns + ` from artifacts` + docs.ArtifactDeletionJoin + ` where ` + artifactOwnerKey +
		` = $1 and $2 in (name, slug) order by slug = $2 desc limit 1`
	artifactSlugTakenSQL = `select exists(select 1 from artifacts where ` + artifactOwnerKey + ` = $1 and slug = $2)`
)

func (s *server) findArtifactByNameOrSlug(ctx context.Context, q queryer, target artifactTarget, name string) (model.Artifact, error) {
	artifact, err := lookupArtifactByNameOrSlug(ctx, q, target, name)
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

func lookupArtifactByNameOrSlug(ctx context.Context, q queryer, target artifactTarget, name string) (model.Artifact, error) {
	if target.Session != "" {
		return docs.ScanArtifact(q.QueryRow(ctx, agentArtifactByNameOrSlugSQL, target.Session, name))
	}
	return docs.ScanArtifact(q.QueryRow(ctx, artifactByNameOrSlugSQL, target.refPrefix(), name))
}

var versionColumns = `v.number, v.named, v.summary, v.authors, v.created_at, ` + versions.SizeOf("v") + `, v.mime, v.sha256`

var artifactVersionsStatement = `
		select ` + versionColumns + `, v.artifact_id::text
		from artifact_versions v where v.artifact_id = any($1::uuid[]) order by v.artifact_id, v.number
	`

type versionAuthors map[string][]model.Actor

func (decoded versionAuthors) decode(raw []byte) ([]model.Actor, error) {
	if authors, held := decoded[string(raw)]; held {
		return authors, nil
	}
	var authors []model.Actor
	if err := json.Unmarshal(raw, &authors); err != nil {
		return nil, fmt.Errorf("decode version authors: %w", err)
	}
	authors = slices.Clip(authors)
	if decoded != nil {
		decoded[string(raw)] = authors
	}
	return authors, nil
}

func scanVersion(row pgx.Row, authors versionAuthors, extra ...any) (model.Version, error) {
	var version model.Version
	var stored []byte
	targets := make([]any, 0, 8+len(extra))
	targets = append(targets,
		&version.Number, &version.Named, &version.Summary, &stored,
		&version.CreatedAt, &version.Size, &version.MIME, &version.SHA256,
	)
	targets = append(targets, extra...)
	if err := row.Scan(targets...); err != nil {
		return model.Version{}, err
	}
	decoded, err := authors.decode(stored)
	if err != nil {
		return model.Version{}, err
	}
	version.Authors = decoded
	return version, nil
}

func scanVersionsByArtifact(rows pgx.Rows, versions map[string][]model.Version) error {
	authors := versionAuthors{}
	for rows.Next() {
		var artifactID string
		version, err := scanVersion(rows, authors, &artifactID)
		if err != nil {
			return err
		}
		versions[artifactID] = append(versions[artifactID], version)
	}
	return rows.Err()
}

func applyVersions(artifacts []*model.Artifact, byArtifact map[string][]model.Version) {
	for _, artifact := range artifacts {
		versions := byArtifact[artifact.ID]
		if versions == nil {
			versions = []model.Version{}
		}
		model.StateFileTokens(artifact.Kind, versions)
		artifact.Versions = versions
	}
}

func (s *server) loadVersions(ctx context.Context, q queryer, artifactID string) ([]model.Version, error) {
	rows, err := q.Query(ctx, `
		select `+versionColumns+`
		from artifact_versions v where v.artifact_id = $1 order by v.number
	`, artifactID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	versions := []model.Version{}
	authors := versionAuthors{}
	for rows.Next() {
		version, err := scanVersion(rows, authors)
		if err != nil {
			return nil, err
		}
		versions = append(versions, version)
	}
	return versions, rows.Err()
}

func loadVersionRow(ctx context.Context, q queryer, artifact model.Artifact, number int) (model.Version, error) {
	version, err := scanVersion(q.QueryRow(ctx, `
		select `+versionColumns+`
		from artifact_versions v where v.artifact_id = $1 and v.number = $2
	`, artifact.ID, number), nil)
	if err != nil {
		return model.Version{}, err
	}
	versions := []model.Version{version}
	model.StateFileTokens(artifact.Kind, versions)
	return versions[0], nil
}

func (s *server) loadVersion(ctx context.Context, q queryer, artifactID string, number int) (model.Version, *versions.Stored, error) {
	metadata, stored, err := versions.Version(ctx, q, artifactID, number)
	if err != nil {
		return model.Version{}, nil, err
	}
	version, err := docs.VersionOf(metadata)
	if err != nil {
		return model.Version{}, nil, err
	}
	if stored.File {
		return model.Version{}, nil, nil
	}
	return version, &stored, nil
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

func documentRole(target artifactTarget, kind, slug string) *string {
	if target.IssueKey == nil || kind != "doc" {
		return nil
	}
	if role := model.RoleOfDocumentSlug(slug); role != "" {
		return &role
	}
	return nil
}

func documentPlays(artifact model.Artifact, role string) bool {
	return artifact.Role == role ||
		(artifact.Role == "" && !artifact.Retired && artifact.IssueKey != nil && artifact.Slug == model.RoleDocumentSlugs[role])
}

func documentRoleOf(artifact model.Artifact) string {
	for role := range model.RoleDocumentSlugs {
		if documentPlays(artifact, role) {
			return role
		}
	}
	return ""
}

func isSpecDocument(artifact model.Artifact) bool {
	return artifact.Primary && artifact.IssueKey != nil
}

func decisionsAreNodes(target artifactTarget, name string) error {
	if target.IssueKey == nil || model.ArtifactSlug(name) != refs.RetiredDecisionsSlug {
		return nil
	}
	return errorf(apicode.DecisionsAreNodes,
		"%q names a decisions document, and decisions are nodes now: write each decision as a `decision` block in the `## Decisions` part of the issue's spec (dispatch://%s/spec), with shaped, from_ask and uncertainty as it needs",
		name, *target.IssueKey)
}

func retiredDocumentRefusal(artifact model.Artifact, name string, latest func() (int, error)) error {
	target := artifactTarget{IssueKey: artifact.IssueKey}
	for _, held := range []string{name, artifact.Slug} {
		if refusal := decisionsAreNodes(target, held); refusal != nil {
			return refusal
		}
	}
	number, err := latest()
	if err != nil {
		return err
	}
	return documentRetiredRefusal(artifact, number)
}

func readRetiredDocumentRefusal(ctx context.Context, q queryer, artifact model.Artifact, name string) error {
	return retiredDocumentRefusal(artifact, name, func() (int, error) {
		return settledVersionNumber(ctx, q, artifact.ID)
	})
}

func editedDocumentRefusal(ctx context.Context, q queryer, artifact model.Artifact) error {
	if artifact.Kind != "doc" {
		return errorf(apicode.NotDocument, "artifact is not a document")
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
func refuseDeletedUnderOwnerLock(ctx context.Context, tx pgx.Tx, artifactID string) error {
	_, err := liveArtifact(loadArtifactRowByID(ctx, tx, artifactID))
	return err
}

func documentRetiredRefusal(artifact model.Artifact, latest int) error {
	return errorf(apicode.DocumentRetired,
		"%s (%s, %s) was retired: it takes no new text and is in no list of its documents, though its versions stay readable, the latest at /api/v1/artifacts/%s/versions/%d; write a document of another name",
		artifact.Name, artifact.Slug, artifact.ID, artifact.ID, latest)
}

func artifactKindMismatch(name string, artifact model.Artifact, kind string) error {
	return errorf(apicode.ArtifactKindMismatch,
		"%q names artifact %s (%s), whose kind is %s; this upload's kind is %s, so it cannot be its next version: give it another name",
		name, artifact.Slug, artifact.Name, artifact.Kind, kind)
}

func blankWriteToADocumentThatExists(name string, artifact model.Artifact) error {
	return errorf(apicode.ArtifactInput,
		"%q names artifact %s (%s), which exists; a write with no content makes no document and writes no version: edit it with dispatch doc-edit, or give the new document another name",
		name, artifact.Slug, artifact.Name)
}

func createRoleNameRefusal(name, slug, role string) error {
	return errorf(apicode.ArtifactRoleName,
		"%q gives the slug %s, the slug of the issue's %s document, which Dispatch makes itself; give this document another name",
		name, slug, role)
}

// The places that refuse an upload ask it before they compare kinds (refuseUploadBeforeItsObject,
func fileUnderRoleNameRefusal(target artifactTarget, kind, name string, found *model.Artifact, minted string) error {
	if target.IssueKey == nil || kind == "doc" {
		return nil
	}
	slug, role := minted, ""
	if found != nil {
		slug, role = found.Slug, documentRoleOf(*found)
	} else if played := documentRole(target, "doc", minted); played != nil {
		role = *played
	}
	if role == "" {
		return nil
	}
	document := role + ".md"
	return errorf(apicode.ArtifactRoleName,
		"%q names the issue's %s document (%s), which holds Markdown: upload it as text/markdown (save it as %s and send it with dispatch artifact --name %s --path %s: its name and its path both end in .md, so every dispatch release sends it as Markdown), or give this file another name",
		name, role, slug, document, document, document)
}

func newArtifactNameRefusal(name string) error {
	if len(name) <= maxNewArtifactKeyBytes {
		return nil
	}
	return errorf(apicode.InvalidArtifact,
		"artifact name is %d bytes, past the %d bytes a new artifact's name may hold; give it a shorter name",
		len(name), maxNewArtifactKeyBytes)
}

func newArtifactKeyRefusal(target artifactTarget, slug string) error {
	key := len(target.refPrefix()) + 1 + len(slug)
	if key <= maxNewArtifactKeyBytes {
		return nil
	}
	return errorf(apicode.InvalidArtifact,
		"the reference key `%s/<slug>` this name gives a new artifact is %d bytes, past the %d bytes a new artifact's reference key may hold; give it a shorter name",
		target.refPrefix(), key, maxNewArtifactKeyBytes)
}

func (s *server) beginArtifactWrite(w http.ResponseWriter, r *http.Request) (pgx.Tx, model.Artifact, artifactTarget, bool) {
	tx, artifact, target, _, ok := s.openArtifactWrite(w, r, false)
	return tx, artifact, target, ok
}

func (s *server) openArtifactWrite(w http.ResponseWriter, r *http.Request, markWrite bool) (pgx.Tx, model.Artifact, artifactTarget, bool, bool) {
	ctx := r.Context()
	artifact, err := loadArtifactRowByID(ctx, s.deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, model.Artifact{}, artifactTarget{}, false, false
	}
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, model.Artifact{}, artifactTarget{}, false, false
	}
	refused := func(err error) (pgx.Tx, model.Artifact, artifactTarget, bool, bool) {
		_ = tx.Rollback(ctx)
		s.writeHandlerError(w, r, err)
		return nil, model.Artifact{}, artifactTarget{}, false, false
	}
	var target artifactTarget
	open := true
	switch {
	case artifact.IssueKey != nil:
		target = artifactTarget{IssueKey: artifact.IssueKey}
		if open, err = issueArtifactWriteOpen(ctx, *artifact.IssueKey, lockedOwnerRead(tx), markWrite); err != nil {
			return refused(err)
		}
	case artifact.Project != "":
		target = artifactTarget{Project: artifact.Project}
		if err := docs.LockProjectArtifacts(ctx, tx, artifact.Project); err != nil {
			return refused(err)
		}
		if err := store.LockOwner(ctx, tx, store.ArtifactOwner(artifact.ID)); err != nil {
			return refused(err)
		}
	}
	locked, err := artifactWriteRow(ctx, tx, artifact.ID, markWrite)
	if err != nil {
		return refused(err)
	}
	return tx, locked, target, open, true
}

func issueArtifactWriteOpen(ctx context.Context, issueKey string, read ownerRead, markWrite bool) (bool, error) {
	_, open, err := ownerStatus(ctx, issueOwner(issueKey), read, readsDeleted)
	if err != nil || markWrite {
		return open, err
	}
	return open, refuseClosed(open, refusedWhenClosed)
}

func artifactWriteRow(ctx context.Context, q queryer, id string, markWrite bool) (model.Artifact, error) {
	locked, err := loadArtifactRowByID(ctx, q, id)
	if err != nil || markWrite {
		return locked, err
	}
	return locked, artifactDeletedError(locked)
}

func (s *server) nextArtifactSlug(ctx context.Context, q queryer, target artifactTarget, name string) (string, error) {
	base := model.ArtifactSlug(name)
	for suffix := 1; ; suffix++ {
		candidate := base
		if suffix > 1 {
			candidate = fmt.Sprintf("%s-%d", base, suffix)
		}
		var taken pgx.Row
		if target.Session != "" {
			taken = q.QueryRow(ctx, agentArtifactSlugTakenSQL, target.Session, candidate)
		} else {
			taken = q.QueryRow(ctx, artifactSlugTakenSQL, target.refPrefix(), candidate)
		}
		var inUse bool
		if err := taken.Scan(&inUse); err != nil {
			return "", err
		}
		if !inUse {
			return candidate, nil
		}
	}
}

func (s *server) quiesceDocuments(w http.ResponseWriter, r *http.Request) {
	s.runTestHookEverywhere(w, r, testHookCall{Hook: hookQuiesceDocuments})
}
