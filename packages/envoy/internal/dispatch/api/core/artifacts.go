package core

import (
	"context"

	"encoding/json"
	"errors"
	"fmt"

	"math"

	"mime/multipart"

	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	MaxArtifactBlobSize      = files.MaxObjectSize
	MaxDocumentMarkdownBytes = pmdoc.MaxDocumentBytes // A Markdown document, and what a write may grow one to (docs' refuseGrowth); maxJSONRequestBytes bounds an issue's spec and every edit the same way (LEGION-465).

	MaxNewArtifactNameBytes = 2692
)

type ArtifactTarget struct {
	IssueKey *string
	Project  string
	Session  string
}

func (target ArtifactTarget) RefPrefix() string {
	if target.Session != "" {
		return agentOwnerKey(target.Session)
	}
	if target.IssueKey != nil {
		return *target.IssueKey
	}
	return target.Project
}

// Owned is the condition, with owner as its $1, that an artifact is the target's. A project's also
// says that issue_key is null, because an issue's artifacts hold their project's key too, and that
// session_id is null, because the planner reads artifacts_project_documents only for a condition
// that states its whole predicate.
func (target ArtifactTarget) Owned() (where, owner string) {
	switch {
	case target.Session != "":
		return `session_id = $1`, target.Session
	case target.IssueKey != nil:
		return `issue_key = $1`, *target.IssueKey
	}
	return `project_key = $1 and issue_key is null and session_id is null`, target.Project
}

func (target ArtifactTarget) AtSlug(slug string) (where string, args []any) {
	refKey := target.RefPrefix() + "/" + slug
	switch {
	case target.Session != "":
		return `ref_key = $1 and session_id = $2`, []any{refKey, target.Session}
	case target.IssueKey != nil:
		return `ref_key = $1 and issue_key = $2`, []any{refKey, *target.IssueKey}
	}
	return `ref_key = $1 and issue_key is null and project_key = $2`, []any{refKey, target.Project}
}

type UploadRecovery struct {
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
}

func MarksFilePicker(form *multipart.Form) bool {
	return slices.Equal(form.Value[contracts.DispatchUploadSourceField], []string{contracts.DispatchFilePickerUploadSource})
}

func UploadAdvice(what string) string {
	return "read the " + what + " with `dispatch doc-read`, which prints " +
		"`Document token: sha256:…`, and upload again naming that token as " +
		"`--precondition-json '{\"document\":\"sha256:…\"}'` (in a call of the API, the same JSON as `precondition`)"
}

func fileUploadPreconditionBody(kind, name, named string, standing model.Version) EditPreconditionError {
	what := "file"
	if kind == "image" {
		what = "picture"
	}
	token := *standing.Token
	body := preconditionBody(token, []model.EditPreconditionMismatch{{Scope: "document", Expected: named, Current: &token}},
		fmt.Sprintf("%s upload precondition failed: %q stands at version %d, whose token is not the one this upload names; %s",
			what, name, standing.Number, UploadAdvice(what)))
	body.Current.Version = &standing.Number
	return body
}

type FileBaseMismatch struct {
	Kind, Name, Named string        `json:"-" dispatch:"private"`
	Standing          model.Version `json:"-" dispatch:"private"`
}

func (mismatch *FileBaseMismatch) Error() string {
	return fmt.Sprintf("%q stands at version %d, whose token is not the one this upload names", mismatch.Name, mismatch.Standing.Number)
}

func (s *Server) DocumentDeleteCounts(ctx context.Context, artifactIDs []string) ([]int64, error) {
	rows, err := s.Deps.Store.Pool.Query(ctx, `
		select coalesce(d.delete_count, 0) from unnest($1::uuid[]) with ordinality as asked(id, place)
		left join artifact_deletions d on d.artifact_id = asked.id order by asked.place
	`, artifactIDs)
	if err != nil {
		return nil, fmt.Errorf("read the documents' counts of deletes: %w", err)
	}
	counts, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("read the documents' counts of deletes: %w", err)
	}
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
	return counts, nil
=======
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
	if s.Deps.Files != nil {
		keep, err := fleetServesFilesFromRows(ctx, db)
		if err != nil {
			return model.Version{}, err
		}
		if !keep {
			content = nil
		}
	}
	return version, QueueExec(ledger, `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors, named, summary, created_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
	`, artifactID, number, content, input.contentType, size, sha, authors, version.Named, summary, createdAt)
}

func newestFileVersion(ctx context.Context, q Queryer, kind, artifactID string) (model.Version, error) {
	version, err := ScanVersion(q.QueryRow(ctx, `
		select `+VersionColumns+`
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

func (s *Server) WithDocumentWriter(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return r, false
	}
	return r.WithContext(docs.WithPointerCaller(r.Context(), caller)), true
}

func ArtifactNameTakenRefusal(name string, artifact model.Artifact) error {
	return Errorf(apicode.ArtifactNameTaken,
		"%q names artifact %s (%s) of this owner; a document's name is its own here: give it another name",
		name, artifact.Slug, artifact.Name)
}

func (s *Server) storeArtifact(
	w http.ResponseWriter,
	r *http.Request,
	input artifactUploadInput,
	actor model.Actor,
	kind string,
	target ArtifactTarget,
	answer uploadAnswer,
) {
	checksum := sha256.Sum256(input.content)
	sha := hex.EncodeToString(checksum[:])
	if !s.putUploadedFile(w, r, kind, sha, input, target) {
		return
	}
	if kind == "doc" {
		var ok bool
		if r, ok = s.WithDocumentWriter(w, r); !ok {
			return
		}
	}
	personScoped := kind == "doc" && s.personScoped(r, actor)
	if kind == "doc" && s.Deps.TestHooksEnabled {
		if found, err := LookupArtifactByNameOrSlug(r.Context(), s.Deps.Store.Pool, target, input.name); err == nil {
			s.PauseContentWrite(r.Context(), found.ID)
		}
	}
	if target.IssueKey != nil {
		if err := s.RefuseMissingIssueOnPool(r.Context(), *target.IssueKey); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	tx, err := s.Begin(r.Context())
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
	var issueStatus *string
	var project, session *string
	switch {
	case target.Session != "":
		session = &target.Session
		if err := lockAgentArtifacts(r.Context(), tx, target.Session); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	case target.IssueKey != nil:
		issueStatus, err = s.requireOpenOwnerStatus(r.Context(), tx, IssueOwner(*target.IssueKey))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := tx.QueryRow(r.Context(), `select project_key from issues where key = $1`, *target.IssueKey).Scan(&project); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	default:
		loaded, err := s.LoadProject(r.Context(), tx, target.Project)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		project = &loaded.Key
		if err := docs.LockProjectArtifacts(r.Context(), tx, loaded.Key); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	destination, err := s.uploadDestinationOf(r.Context(), tx, target, input.name, kind)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if RequestAPIVersion(r) == ApiV2 && target.Project != "" && kind == "doc" &&
		input.precondition != nil && input.precondition.Document == dispatchbody.AbsentDocument {
		if !destination.created {
			s.WriteHandlerError(w, r, ArtifactNameTakenRefusal(input.name, destination.artifact))
			return
		}
		input.precondition = nil
	}
	if input.blank {
		if refusal := blankUploadRefusal(destination, input.name, kind); refusal != nil {
			s.WriteHandlerError(w, r, refusal)
			return
		}
	}
	artifact, created, converted := destination.artifact, destination.created, destination.converted
	var documentNode graphstore.Uncaused
	switch {
	case created:
		artifact, documentNode, err = docs.QueueNewArtifact(r.Context(), ledger, docs.NewArtifact{
			IssueKey: target.IssueKey, Project: project, Session: session, RefPrefix: target.RefPrefix(),
			Slug: destination.slug, Name: input.name, Kind: kind, Role: destination.role, CreatedBy: actor,
		})
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	case converted:
		if err := QueueExec(ledger, `update artifacts set kind = 'doc', role = $2 where id = $1 and kind <> 'doc'`, artifact.ID, *destination.role); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := QueueExec(ledger, `delete from file_text where artifact_id = $1`, artifact.ID); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		artifact.Kind, artifact.Role = kind, *destination.role
	}
	if !created && artifact.Role == "" {
		if role := DocumentRole(target, artifact.Kind, artifact.Slug); role != nil {
			if err := QueueExec(ledger, `
				update artifacts set role = $2 where id = $1 and role is null
			`, artifact.ID, *role); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			artifact.Role = *role
		}
	}
	if target.IssueKey == nil && target.Session == "" && !created {
		if err := s.RequireOpenOwner(r.Context(), tx, OwnerForArtifact(artifact)); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := refuseRetiredUnderOwnerLock(r.Context(), tx, artifact, input.name); err != nil {
			s.WriteHandlerError(w, r, err)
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
		s.WriteHandlerError(w, r, err)
		return
	}
	if kind == "doc" {
		if err := s.RequirePlanDocumentWrite(r, tx, artifact, actor); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		written, err := docs.WriteDocumentText(documentCtx, s.Deps.Docs, artifact.ID, string(input.content), actor, documentSummary, created || converted, DocumentPrecondition(input.precondition, input.deleteCount))
		if err != nil {
			s.WriteUploadDocumentError(w, r, tx, err, input.name, artifact.ID)
			return
		}
		documentMarkdown, version, documentReadBack, documentChanges, indexedBlocks = written.Markdown, written.Version, written.ReadBack, written.Changes, written.Blocks
		repaired = written.Repaired
	} else {
		if err := fileBaseRefusal(kind, input.name, input.precondition, destination.standing()); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		version, err = s.queueFileVersion(r.Context(), tx, ledger, artifact.ID, input, sha, documentSummary, actor)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if kind == "file" && target.Session == "" {
			state, text := store.FileTextColumns(input.content)
			if err := QueueExec(ledger, store.WriteFileText, artifact.ID, version.Number, state, text); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		return QueueRequestKeyRecovery(r.Context(), b, uploadRecovery{ArtifactID: artifact.ID, Version: version.Number})
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var diff *string
	if !created && kind == "doc" {
		if err := docs.MoveApprovalAsk(
			documentCtx, tx, s.Deps.Events, artifact.ID, version, documentMarkdown, actor, false, s.Deps.Origins,
		); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := docs.CarryUploadedApproval(
			documentCtx, tx, s.Deps.Events, s.Deps.SpecForm.CarryBreaksForm, artifact.ID, version.Number, documentMarkdown, documentReadBack, s.Deps.Origins,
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
		event, err := s.QueueStampedEvent(ledger, OwnerForArtifact(artifact).Event(eventType, actor, payload), stampKind, artifact.ID)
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
	var superseded *supersededApproval
	var moved *movedApprovalRequest
	if kind == "doc" && !created {
		route := RouteName(r.Context())
		superseded = s.supersededApprovalAdvice(
			r.Context(), tx, ledger, route, artifactIssueKey(artifact), artifact.ID, version.Number,
		)
		moved = s.movedApprovalRequestAdvice(
			r.Context(), tx, ledger, route, artifactIssueKey(artifact), artifact.ID,
		)
	}
	var advice *WriteAdvice
	if target.IssueKey != nil && issueStatus != nil {
		advice = s.WriteAdvice(
			r.Context(), tx, RouteName(r.Context()), *target.IssueKey, actor, adviceAsks{}, *issueStatus, "", false,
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
		s.Deps.Docs.ScheduleSettlement(artifact.ID)
	}
	s.Publish(r.Context(), AppendedEvents(published...)...)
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
		WriteJSON(w, http.StatusCreated, WithAdvice(responsePayload, advice))
	} else if blocks != nil || superseded != nil || moved != nil {
		WriteJSON(w, http.StatusCreated, withRawAdvice(responsePayload, DocumentWriteAdvice{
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

func (destination uploadDestination) uploaded(target ArtifactTarget, kind string) model.Artifact {
	artifact := destination.artifact
	if destination.created {
		artifact = model.Artifact{IssueKey: target.IssueKey, Slug: destination.slug, Project: LegionProjectOf(target.RefPrefix())}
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

func (s *Server) uploadDestinationOf(ctx context.Context, q Queryer, target ArtifactTarget, name, kind string) (uploadDestination, error) {
	artifact, err := s.FindArtifactByNameOrSlug(ctx, q, target, name)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if refusal := NewArtifactNameRefusal(name); refusal != nil {
			return uploadDestination{}, refusal
		}
		if refusal := DecisionsAreNodes(target, name); refusal != nil {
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
		return uploadDestination{created: true, slug: slug, role: DocumentRole(target, kind, slug)}, nil
	case err != nil:
		return uploadDestination{}, err
	}
	if refusal := ArtifactDeletedError(artifact); refusal != nil {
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
	role := DocumentRole(target, kind, artifact.Slug)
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

func (s *Server) GetArtifact(w http.ResponseWriter, r *http.Request) {
	artifact, err := s.LoadArtifactForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), WantsDisplayTrees(r))
	read := ArtifactRead{Artifact: VisibleArtifactAttribution(r.Context(), artifact)}
	read.shape(reader)
	reader.Resolve()
	ApprovalAtTheCut(r.Context(), artifact.Approval, "")
	if artifact.Retired {
		w.Header().Set(contracts.DispatchDocumentRetiredHeader, contracts.DispatchDocumentRetiredValue)
	}
	WriteJSON(w, http.StatusOK, read)
}

type ArtifactText struct {
	Asks         []displaymodel.TextAskWithTrees `json:"asks,omitzero"`
	DeleteCount  *int64                          `json:"delete_count,omitempty"`
	Markdown     string                          `json:"markdown"`
	MarkdownTree displaymodel.DisplayTree        `json:"markdown_tree,omitempty"`
	Token        string                          `json:"token"`
	Unsettled    bool                            `json:"unsettled"`
	Version      *int                            `json:"version"`
	Blocks       *[]model.ArtifactBlock          `json:"blocks,omitempty"`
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
	var shape ReadShape
	shape.Flag("blocks", withBlocks)
	NoteReadShape(r.Context(), shape)
	artifact, err := s.loadArtifactRowForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, notFound(err))
		return
	}
	if artifact.Kind != "doc" {
		WriteError(w, r, apicode.NotDocument, "artifact is not a document")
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
	if WantsDisplayTrees(r) {
		reader := s.ReadDisplayTrees(r.Context(), true)
		reader.Text(&answer.MarkdownTree, answer.Markdown)
		shapeTextAsks(reader, answer.Asks)
		reader.Resolve()
	}
	WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) writeOutsideSchemaText(w http.ResponseWriter, r *http.Request, artifactID string, outside *docs.OutsideSchemaError, notFound func(error) error) {
	deletes, err := s.documentDeleteCount(r.Context(), artifactID)
	if err != nil {
		s.WriteHandlerError(w, r, notFound(err))
		return
	}
	code, status := RefusalPair(r, apicode.DocSchema)
	WriteJSON(w, status, OutsideSchemaText{Code: code, DeleteCount: deletes, Error: outside.Error()})
	s.logHandlerError(r, slog.LevelWarn, "dispatch: API document outside Proof schema", outside)
}

func shapeTextAsks(reader *DisplayTreeReader, asks []displaymodel.TextAskWithTrees) {
	if reader == nil {
		return
	}
	for index := range asks {
		entry := &asks[index]
		reader.TextOf(&entry.AnswerTree, entry.Answer)
		if entry.Selected != nil {
			RegisterSelectedLabels(reader, *entry.Selected, &entry.SelectedTrees)
		}
	}
}

func readsAsks(r *http.Request) bool {
	return r.Header.Get(contracts.DispatchAsksHeader) == "1"
}

func (s *Server) artifactTextBody(r *http.Request, artifactID string, withBlocks bool) (ArtifactText, error) {
	return s.documentText(r.Context(), artifactID, withBlocks, !readsAsks(r))
}

func (s *Server) documentText(ctx context.Context, artifactID string, withBlocks, kept bool) (ArtifactText, error) {
	var text docs.AskedText
	var blocks *[]model.ArtifactBlock
	if _, atCut := asof.CutFrom(ctx); atCut {
		var err error
		if text, blocks, err = s.artifactTextAtTheCut(ctx, artifactID, withBlocks, kept); err != nil {
			return ArtifactText{}, err
		}
	} else {
		read := s.Deps.Docs.TextWithAsks
		// kept for one release: stored-ask-state
		if kept {
			read = s.Deps.Docs.KeptText
		}
		var err error
		if text, err = read(ctx, artifactID, withBlocks); err != nil {
			return ArtifactText{}, err
		}
		if text, err = s.visibleLiveDocumentText(ctx, text); err != nil {
			return ArtifactText{}, err
		}
		if withBlocks {
			if err := s.describeBlocks(ctx, artifactID, text.Blocks); err != nil {
				return ArtifactText{}, err
			}
			blocks = textBlocks(text.Blocks)
		}
	}
	// kept for one release: stored-ask-state
	version, unsettled, err := versionOfText(ctx, s.Deps.Store.Pool, artifactID, text.Kept)
	if err != nil {
		return ArtifactText{}, err
	}
	return answeredText(text, blocks, version, unsettled), nil
}

func textBlocks(blocks []model.ArtifactBlock) *[]model.ArtifactBlock {
	if blocks == nil {
		blocks = []model.ArtifactBlock{}
	}
	return &blocks
}

func answeredText(text docs.AskedText, blocks *[]model.ArtifactBlock, version *int, unsettled bool) ArtifactText {
	return ArtifactText{
		Asks: displaymodel.TextAsksWithTrees(text.Asks), Markdown: text.Markdown, Token: text.Token, Unsettled: unsettled, Version: version,
		Blocks: blocks,
	}
}

func (s *Server) documentTexts(ctx context.Context, artifactIDs []string, withBlocks, kept bool) ([]ArtifactText, error) {
	if _, atCut := asof.CutFrom(ctx); atCut || len(artifactIDs) == 1 {
		texts := make([]ArtifactText, len(artifactIDs))
		for index, artifactID := range artifactIDs {
			text, err := s.documentText(ctx, artifactID, withBlocks, kept)
			if err != nil {
				return nil, err
			}
			texts[index] = text
		}
		return texts, nil
	}
	read := s.Deps.Docs.TextsWithAsks
	// kept for one release: stored-ask-state
	if kept {
		read = s.Deps.Docs.KeptTexts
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

func (s *Server) describedTexts(ctx context.Context, artifactIDs []string, texts []docs.AskedText, withBlocks bool) ([]ArtifactText, error) {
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
	tx, err := s.Deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}
	answers := make([]ArtifactText, len(texts))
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
	artifact, err := s.LoadArtifactForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		WriteError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		blocks, err := s.artifactBlocksAtTheCut(r.Context(), artifact.ID)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, blocks)
		return
	}
	blocks, err := s.documentBlocks(r.Context(), artifact.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, blocks)
}

func (s *Server) documentBlocks(ctx context.Context, artifactID string) ([]model.ArtifactBlock, error) {
	markdown, blocks, err := s.Deps.Docs.TextWithBlocks(ctx, artifactID)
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

func (s *Server) describeBlocks(ctx context.Context, artifactID string, blocks []model.ArtifactBlock) error {
	references, err := s.blockReferences(ctx, artifactID)
	if err != nil {
		return err
	}
	embedding, err := refs.BlockEmbeddingStates(ctx, s.Deps.Store.Pool, refs.DocumentWindowKind, artifactID)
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
		blocks[index].Embedding = BlockEmbedding(embedding, blocks[index].ID)
	}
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

func (s *Server) blockReferences(ctx context.Context, artifactID string) (map[string]model.BlockReferences, error) {
	rows, err := s.Deps.Store.Pool.Query(ctx, blockReferencesStatement, artifactID)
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

type ArtifactVersionText struct {
	Markdown     string                   `json:"markdown"`
	MarkdownTree displaymodel.DisplayTree `json:"markdown_tree,omitempty"`
	model.Version
	Blocks *[]model.ArtifactBlock `json:"blocks,omitempty"`
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
}

const MaxIntegerColumn = math.MaxInt32

func FitsIntegerColumn[N int | int64](number N) bool {
	return number <= MaxIntegerColumn
}

func Deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// EditArtifactResponseV2 is the answer to an edit on /api/v2. The document's token lets its reader remove
// any text of the document, so only a sender that proved a read of the document gets it.
type EditArtifactResponseV2 struct {
	Applied         int                           `json:"applied"`
	Changed         bool                          `json:"changed"`
	LostOps         []int                         `json:"lost_ops"`
	Token           string                        `json:"token,omitempty" description:"The document's token after the edit. Absent unless the edit carried the document's token in precondition.document."`
	UnchangedOps    []int                         `json:"unchanged_ops"`
	Version         *model.Version                `json:"version"`
	Written         string                        `json:"written"`
	UnguardedBlocks []model.EditBlockPrecondition `json:"unguarded_blocks,omitempty"`
}

func ArtifactIssueKey(artifact model.Artifact) string {
	if artifact.IssueKey == nil {
		return ""
	}
	return *artifact.IssueKey
}

func participantsOrEmpty(participants []model.Actor) []model.Actor {
	if participants == nil {
		return []model.Actor{}
	}
	return participants
}

func ArtifactIDs(artifacts []*model.Artifact) []string {
	ids := make([]string, 0, len(artifacts))
	for _, artifact := range artifacts {
		ids = append(ids, artifact.ID)
	}
	return ids
}

func QueueArtifactDetails(ctx context.Context, b *pgx.Batch, artifacts []*model.Artifact) func() {
	versions := queueArtifactVersions(b, ArtifactIDs(artifacts))
	approvals := QueueApprovals(ctx, b, artifacts, NewestListedVersion)
	return func() {
		ApplyVersions(artifacts, versions)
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

func LoadArtifactDetails(ctx context.Context, q Queryer, artifacts []*model.Artifact) error {
	batch := &pgx.Batch{}
	apply := QueueArtifactDetails(ctx, batch, artifacts)
	if batch.Len() == 0 {
		return nil
	}
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	apply()
	return nil
}

func ParseArtifactID(id string) (string, error) {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return "", ArtifactNotFound()
	}
	return parsed.String(), nil
}

// of a document hidden from its request's caller (WithinSeenDocument).
func ArtifactNotFound() error {
	return Errorf(apicode.ArtifactNotFound, "artifact not found")
}

func (s *Server) LoadArtifact(ctx context.Context, q Queryer, id string) (model.Artifact, error) {
	artifact, err := LoadArtifactRowByID(ctx, q, id)
	if err != nil {
		return model.Artifact{}, err
	}
	if err := LoadArtifactDetails(ctx, q, []*model.Artifact{&artifact}); err != nil {
		return model.Artifact{}, err
	}
	return artifact, nil
}

func ScanArtifactOrNotFound(row pgx.Row, extra ...any) (model.Artifact, error) {
	artifact, err := docs.ScanArtifact(row, extra...)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Artifact{}, ArtifactNotFound()
	}
	if err != nil {
		return model.Artifact{}, err
	}
	return artifact, nil
}

func LoadArtifactRowByID(ctx context.Context, q Queryer, id string) (model.Artifact, error) {
	return LoadArtifactRowByIDWith(ctx, q, id, "")
}

func LoadArtifactRowByIDWith(ctx context.Context, q Queryer, id, columns string, targets ...any) (model.Artifact, error) {
	parsed, err := SeenArtifactID(ctx, id)
	if err != nil {
		return model.Artifact{}, err
	}
	if columns == "" {
		return ScanArtifactOrNotFound(q.QueryRow(ctx, ArtifactByIDStatement, parsed))
	}
	return ScanArtifactOrNotFound(q.QueryRow(ctx, `
		select `+docs.ArtifactColumns+`, `+columns+`
		from artifacts`+docs.ArtifactDeletionJoin+` where id = $1
	`, parsed), targets...)
}

func SeenArtifactID(ctx context.Context, id string) (string, error) {
	parsed, err := ParseArtifactID(id)
	if err != nil {
		return "", err
	}
	if access.HidesID(ctx, parsed) {
		return "", ArtifactNotFound()
	}
	return parsed, nil
}

const ArtifactByIDStatement = `
		select ` + docs.ArtifactColumns + `
		from artifacts` + docs.ArtifactDeletionJoin + ` where id = $1
	`

var VersionColumns = `v.number, v.named, v.summary, v.authors, v.created_at, ` + versions.SizeOf("v") + `, v.mime, v.sha256`

func SelectListedVersions(columns, artifactID string) string {
	return `select ` + columns + ` from artifact_versions v where v.artifact_id = ` + artifactID
}

var (
	artifactVersionsStatement = SelectListedVersions(VersionColumns+`, v.artifact_id::text`, `any($1::uuid[])`) +
		` order by v.artifact_id, v.number`
)

type VersionAuthors map[string][]model.Actor

func (decoded VersionAuthors) decode(raw []byte) ([]model.Actor, error) {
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

func ScanVersion(row pgx.Row, authors VersionAuthors, extra ...any) (model.Version, error) {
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
	authors := VersionAuthors{}
	for rows.Next() {
		var artifactID string
		version, err := ScanVersion(rows, authors, &artifactID)
		if err != nil {
			return err
		}
		versions[artifactID] = append(versions[artifactID], version)
	}
	return rows.Err()
}

func ApplyVersions(artifacts []*model.Artifact, byArtifact map[string][]model.Version) {
	for _, artifact := range artifacts {
		versions := byArtifact[artifact.ID]
		if versions == nil {
			versions = []model.Version{}
		}
		model.StateFileTokens(artifact.Kind, versions)
		artifact.Versions = versions
	}
}

func DocumentPlays(artifact model.Artifact, role string) bool {
	return artifact.Role == role ||
		(artifact.Role == "" && !artifact.Retired && artifact.IssueKey != nil && artifact.Slug == model.RoleDocumentSlugs[role])
}

func IsSpecDocument(artifact model.Artifact) bool {
	return artifact.Primary && artifact.IssueKey != nil
}

func DecisionsAreNodes(target ArtifactTarget, name string) error {
	if target.IssueKey == nil || model.ArtifactSlug(name) != refs.RetiredDecisionsSlug {
		return nil
	}
	return Errorf(apicode.DecisionsAreNodes,
		"%q names a decisions document, and decisions are nodes now: write each decision as a `decision` block in the `## Decisions` part of the issue's spec (dispatch://%s/spec), with shaped, from_ask and uncertainty as it needs",
		name, *target.IssueKey)
}

func RetiredDocumentRefusal(artifact model.Artifact, name string, latest func() (int, error)) error {
	target := ArtifactTarget{IssueKey: artifact.IssueKey}
	for _, held := range []string{name, artifact.Slug} {
		if refusal := DecisionsAreNodes(target, held); refusal != nil {
			return refusal
		}
	}
	number, err := latest()
	if err != nil {
		return err
	}
	return documentRetiredRefusal(artifact, number)
}

func documentRetiredRefusal(artifact model.Artifact, latest int) error {
	return Errorf(apicode.DocumentRetired,
		"%s (%s, %s) was retired: it takes no new text and is in no list of its documents, though its versions stay readable, the latest at /api/v1/artifacts/%s/versions/%d; write a document of another name",
		artifact.Name, artifact.Slug, artifact.ID, artifact.ID, latest)
}
