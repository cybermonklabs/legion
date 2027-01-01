package documentkit

import (
	"bytes"
	"cmp"
	"context"

	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"

	"mime"
	"mime/multipart"
	"net/http"
	"path"
	"slices"

	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/fold"
)

const (
	MaxNewArtifactKeyBytes = 512
)

type ArtifactUploadInput struct {
	Name         string                  `json:"-" dispatch:"private"`
	Content      []byte                  `json:"-" dispatch:"private"`
	Precondition *model.EditPrecondition `json:"-" dispatch:"private"`
	DeleteCount  *int64                  `json:"-" dispatch:"private"`
	ContentType  string                  `json:"-" dispatch:"private"`
	Summary      string                  `json:"-" dispatch:"private"`
	Supplied     *model.Actor            `json:"-" dispatch:"private"`
	Blank        bool                    `json:"-" dispatch:"private"`
	File         bool                    `json:"-" dispatch:"private"`
	FilePicker   bool                    `json:"-" dispatch:"private"`
	NeedsToken   bool                    `json:"-" dispatch:"private"`
	FreeName     bool                    `json:"-" dispatch:"private"`
	Sender       model.Actor             `json:"-" dispatch:"private"`
}

type JsonArtifactUpload struct {
	documents.ArtifactUpload
	Primary      json.RawMessage         `json:"primary"`
	Summary      string                  `json:"summary"`
	Actor        *model.Actor            `json:"actor"`
	Precondition *model.EditPrecondition `json:"precondition"`
	DeleteCount  *int64                  `json:"delete_count" minimum:"0" description:"The document's count of deletes (the delete_count its text read answers) the content was made at; absent is 0. An upload over a document at another count is refused 409 and stores nothing."`
}

var errMarkdownDocumentTooLarge = core.Errorf(apicode.CapExceededTooLarge, "%s", contracts.MarkdownDocumentTooLarge)

func DocumentTextRefusal[T string | []byte](content T, file bool) error {
	if len(content) > core.MaxDocumentMarkdownBytes {
		return errMarkdownDocumentTooLarge
	}
	if file {
		if refusal := unstorableDocumentText("file", content); refusal != nil {
			return refusal
		}
	}
	return nil
}

func unstorableDocumentText[T string | []byte](field string, content T) *apicode.Refused {
	if raw, isBytes := any(content).([]byte); isBytes && text.StorableBytes(raw) {
		return nil
	}
	return core.UnstorableText(field, string(content))
}

func (s *Server) jsonArtifactUpload(r *http.Request) (input ArtifactUploadInput, actorRead bool, err error) {
	body, read, err := ReadJSONArtifactUpload(r.Body)
	if err != nil {
		return ArtifactUploadInput{}, false, err
	}
	core.LogUndeclaredMembers(r, &body, read)
	apiform.WarnLoneCR(r.Context(), "name", body.Name)
	input, err = JsonUploadInput(body)
	input.Supplied = body.Actor
	return input, true, err
}

func ReadJSONArtifactUpload(source io.Reader) (body JsonArtifactUpload, raw []byte, err error) {
	var read bytes.Buffer
	decoder := json.NewDecoder(io.TeeReader(source, &read))
	if err := decoder.Decode(&body); err != nil {
		var maxBytesError *http.MaxBytesError
		if errors.As(err, &maxBytesError) {
			return body, nil, core.ErrUploadTooLarge
		}
		return body, nil, core.Errorf(apicode.InvalidJSON, "invalid JSON body")
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return body, nil, core.Errorf(apicode.InvalidJSON, "request body must contain one JSON value")
	}
	if refusal := core.UnstorableJSON("", read.Bytes()); refusal != nil {
		return body, nil, refusal
	}
	return body, read.Bytes(), nil
}

func JsonUploadInput(body JsonArtifactUpload) (ArtifactUploadInput, error) {
	if body.Primary != nil {
		return ArtifactUploadInput{}, core.Errorf(apicode.ArtifactInput, "primary is fixed at issue creation")
	}
	blank := body.Content == nil || strings.TrimSpace(*body.Content) == ""
	var content []byte
	if body.Content != nil {
		content = []byte(*body.Content)
	}
	return ArtifactUploadInput{
		Name:         strings.TrimSpace(body.Name),
		Content:      content,
		Precondition: body.Precondition,
		DeleteCount:  body.DeleteCount,
		ContentType:  "text/markdown; charset=utf-8",
		Summary:      strings.TrimSpace(body.Summary),
		Supplied:     body.Actor,
		Blank:        blank,
	}, nil
}

func MultipartJSONField[T any](r *http.Request, field string) (*T, error) {
	raw := r.FormValue(field)
	if raw == "" {
		return nil, nil
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	var read T
	if err := decoder.Decode(&read); err != nil {
		return nil, core.Errorf(apicode.InvalidJSON, "invalid multipart %s", field)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return nil, core.Errorf(apicode.InvalidJSON, "multipart %s must contain one JSON value", field)
	}
	if refusal := core.UnstorableJSON(field, []byte(raw)); refusal != nil {
		return nil, refusal
	}
	core.LogUndeclaredMembers(r, &read, []byte(raw))
	return &read, nil
}

func (s *Server) MultipartArtifactUpload(r *http.Request) (input ArtifactUploadInput, file multipart.File, actorRead bool, err error) {
	var queryErr error
	if r.Form == nil {
		queryErr = r.ParseForm()
	}
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		return ArtifactUploadInput{}, nil, false, MultipartArtifactUploadError(err)
	}
	input, header, actorRead, err := multipartArtifactUploadInput(r, queryErr)
	if err != nil {
		return input, nil, actorRead, err
	}
	file, err = header.Open()
	if err != nil {
		return input, nil, actorRead, core.Errorf(apicode.InvalidArtifact, "artifact file is required")
	}
	return input, file, actorRead, nil
}

func MultipartArtifactUploadError(err error) error {
	var tooLarge *http.MaxBytesError
	var spool *fs.PathError
	switch {
	case errors.As(err, &tooLarge):
		return core.ErrUploadTooLarge
	case errors.Is(err, multipart.ErrMessageTooLarge):
		return core.Errorf(apicode.CapExceededTooLarge, "the upload's form fields are too large to read")
	case errors.As(err, &spool):
		return fmt.Errorf("spool multipart upload: %w", err)
	default:
		return core.Errorf(apicode.ArtifactInput, "invalid multipart body: %s", err.Error())
	}
}

func multipartArtifactUploadInput(r *http.Request, queryErr error) (input ArtifactUploadInput, header *multipart.FileHeader, actorRead bool, err error) {
	unstorable := UnstorableForm(r.MultipartForm.Value)
	if unstorable == nil {
		input.Supplied, err = MultipartJSONField[model.Actor](r, "actor")
		actorRead = err == nil
	}
	switch {
	case queryErr != nil:
		return input, nil, actorRead, MultipartArtifactUploadError(queryErr)
	case unstorable != nil:
		return input, nil, false, unstorable
	case err != nil:
		return input, nil, false, err
	}
	if _, exists := r.MultipartForm.Value["primary"]; exists {
		return input, nil, true, core.Errorf(apicode.ArtifactInput, "primary is fixed at issue creation")
	}
	precondition, err := MultipartJSONField[model.EditPrecondition](r, "precondition")
	if err != nil {
		return input, nil, true, err
	}
	deleteCount, err := MultipartJSONField[int64](r, "delete_count")
	if err != nil {
		return input, nil, true, err
	}
	sentName := r.FormValue("name")
	apiform.WarnLoneCR(r.Context(), "name", sentName)
	name := strings.TrimSpace(sentName)
	files := r.MultipartForm.File["file"]
	if len(r.MultipartForm.Value["content"]) > 0 {
		return input, nil, true, core.Errorf(apicode.ArtifactInput, "provide either a file or inline JSON content")
	}
	if len(files) == 0 {
		return input, nil, true, core.Errorf(apicode.InvalidArtifact, "artifact file is required")
	}
	header = files[0]
	contentType := UploadContentType(header.Header.Get("Content-Type"), name)
	sources := r.MultipartForm.Value[contracts.DispatchUploadSourceField]
	return ArtifactUploadInput{
		Name:         name,
		Precondition: precondition,
		DeleteCount:  deleteCount,
		ContentType:  contentType,
		Summary:      strings.TrimSpace(r.FormValue("summary")),
		Supplied:     input.Supplied,
		File:         true,
		FilePicker:   slices.Equal(sources, []string{contracts.DispatchFilePickerUploadSource}),
	}, header, true, nil
}

func UploadContentType(declared, name string) string {
	if declared == "" {
		declared = mime.TypeByExtension(path.Ext(name))
	}
	return cmp.Or(declared, "application/octet-stream")
}

func UploadNoTokenRefusal(name string) error {
	return core.Errorf(apicode.PreconditionFailed,
		"%q has no token for an upload to name: send it again naming no token", name)
}

// UploadTokenMissingRefusal refuses an upload under name that names no token of artifact, whose newest version
// is standing. It names no author that the reader of ctx may not see.
func UploadTokenMissingRefusal(ctx context.Context, name string, artifact model.Artifact, standing model.Version) error {
	var authors []string
	for _, author := range core.VisibleVersionAuthors(ctx, artifact.Project, standing.Authors) {
		authors = append(authors, docs.ActorRef(author))
	}
	by := ""
	if len(authors) > 0 {
		by = " by " + strings.Join(authors, " and ")
	}
	stands := fmt.Sprintf("version %d, written%s at %s", standing.Number, by, standing.CreatedAt.UTC().Format(time.RFC3339))
	if artifact.Kind == "doc" {
		return core.Errorf(apicode.PreconditionRequired,
			"this upload replaces the document %q, which stands at %s and may hold later edits, and names no version of it; %s", name, stands, core.UploadAdvice("document"))
	}
	return core.Errorf(apicode.PreconditionRequired,
		"%q stands at %s. An upload under this name replaces it, and requires precondition {document}: name the token of what stands, which "+
			"GET /api/v2/artifacts/%s/versions?sort=-number&limit=1 answers on its version. Only a session whose credential proves its id names none, over a version that it made itself",
		name, stands, artifact.ID)
}

// FreeNameRefusal refuses an upload that asks for a free name and names the token of what it replaces.
func FreeNameRefusal(input ArtifactUploadInput) error {
	if !input.FreeName || input.Precondition == nil {
		return nil
	}
	return core.InputErrorf("free_name", apicode.InvalidQuery,
		"free_name=true stores the upload as a new artifact, which replaces nothing, and precondition names what an upload replaces: send one of the two")
}

func (s *Server) WithDocumentWriter(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return r, false
	}
	reader := func(ctx context.Context) (model.Actor, error) { return s.GraphReader(ctx, caller) }
	return r.WithContext(docs.WithPointerCaller(r.Context(), caller, reader)), true
}

type UploadDestination struct {
	Name      string         `json:"-" dispatch:"private"`
	Artifact  model.Artifact `json:"-" dispatch:"private"`
	Created   bool           `json:"-" dispatch:"private"`
	Converted bool           `json:"-" dispatch:"private"`
	Slug      string         `json:"-" dispatch:"private"`
	Role      *string        `json:"-" dispatch:"private"`

	Project, IssueStatus *string `json:"-" dispatch:"private"`
}

func (s *Server) LockUploadDestination(ctx context.Context, tx pgx.Tx, target core.ArtifactTarget, input ArtifactUploadInput, kind, newDocument string) (UploadDestination, error) {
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
	if input.FreeName {
		if input.Name, err = FreeUploadName(ctx, tx, target, input.Name, kind); err != nil {
			return UploadDestination{}, err
		}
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
			err = RefuseRetiredUnderOwnerLock(ctx, tx, destination.Artifact, input.Name)
		}
		if err != nil {
			return UploadDestination{}, err
		}
	}
	if err := FirstUploadTokenRefusal(destination, input.Name, input.Precondition); err != nil {
		return UploadDestination{}, err
	}
	destination.Name, destination.Project, destination.IssueStatus = input.Name, project, issueStatus
	return destination, nil
}

func (destination UploadDestination) Uploaded(target core.ArtifactTarget, kind string) model.Artifact {
	artifact := destination.Artifact
	if destination.Created {
		artifact = model.Artifact{IssueKey: target.IssueKey, Slug: destination.Slug, Project: core.LegionProjectOf(target.RefPrefix())}
	}
	artifact.Kind = kind
	if destination.Role != nil {
		artifact.Role = *destination.Role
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
		slug, err := s.NextArtifactSlug(ctx, q, target, name)
		if err != nil {
			return UploadDestination{}, err
		}
		if refusal := FileUnderRoleNameRefusal(target, kind, name, nil, slug); refusal != nil {
			return UploadDestination{}, refusal
		}
		if refusal := NewArtifactKeyRefusal(target, slug); refusal != nil {
			return UploadDestination{}, refusal
		}
		return UploadDestination{Created: true, Slug: slug, Role: DocumentRole(target, kind, slug)}, nil
	case err != nil:
		return UploadDestination{}, err
	}
	if refusal := core.ArtifactDeletedError(artifact); refusal != nil {
		return UploadDestination{}, refusal
	}
	if refusal := FileUnderRoleNameRefusal(target, kind, name, &artifact, ""); refusal != nil {
		return UploadDestination{}, refusal
	}
	if artifact.Retired {
		return UploadDestination{}, ReadRetiredDocumentRefusal(ctx, q, artifact, name)
	}
	if artifact.Kind == kind {
		return UploadDestination{Artifact: artifact}, nil
	}
	role := DocumentRole(target, kind, artifact.Slug)
	if role == nil {
		return UploadDestination{}, ArtifactKindMismatch(name, artifact, kind)
	}
	return UploadDestination{Artifact: artifact, Converted: true, Role: role}, nil
}

func BlankUploadRefusal(destination UploadDestination, name, kind string) error {
	switch {
	case destination.Created && destination.Role != nil:
		return createRoleNameRefusal(name, destination.Slug, *destination.Role)
	case destination.Created:
		return nil
	case destination.Converted:
		return ArtifactKindMismatch(name, destination.Artifact, kind)
	}
	return blankWriteToADocumentThatExists(name, destination.Artifact)
}

func FirstUploadTokenRefusal(destination UploadDestination, name string, precondition *model.EditPrecondition) error {
	if (destination.Created || destination.Converted) && precondition != nil {
		return UploadNoTokenRefusal(name)
	}
	return nil
}

// FreeUploadName is the first name that an upload of kind, sent as name, can take as a new artifact of
// target: name itself, or else name with -2, -3 and so on before its extension. No artifact of target holds
// it or its slug, as its name or as its slug, a removed artifact included. A name that Dispatch keeps for a
// document of its own is refused as an upload under that name is.
func FreeUploadName(ctx context.Context, q core.Queryer, target core.ArtifactTarget, name, kind string) (string, error) {
	if refusal := core.DecisionsAreNodes(target, name); refusal != nil {
		return "", refusal
	}
	if refusal := FileUnderRoleNameRefusal(target, kind, name, nil, model.ArtifactSlug(name)); refusal != nil {
		return "", refusal
	}
	where, owner := target.Owned()
	rows, err := q.Query(ctx, `select held from artifacts cross join lateral (values (name), (slug)) names(held) where `+where, owner)
	if err != nil {
		return "", fmt.Errorf("read the names that the owner of an upload holds: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", fmt.Errorf("read the names that the owner of an upload holds: %w", err)
	}
	held := make(map[string]bool, len(names))
	for _, taken := range names {
		held[taken] = true
	}
	stem, extension := name, ""
	if dot := strings.LastIndexByte(name, '.'); dot > 0 {
		stem, extension = name[:dot], name[dot:]
	}
	free := name
	for number := 2; held[free] || held[model.ArtifactSlug(free)]; number++ {
		free = fmt.Sprintf("%s-%d%s", stem, number, extension)
	}
	return free, nil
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

func ShapeTextAsks(reader *texttrees.Reader, asks []displaymodel.TextAskWithTrees) {
	if reader == nil {
		return
	}
	for index := range asks {
		entry := &asks[index]
		reader.TextOf(&entry.AnswerTree, entry.Answer)
		if entry.Selected != nil {
			texttrees.RegisterSelectedLabels(reader, *entry.Selected, &entry.SelectedTrees)
		}
	}
}

func ReadsAsks(r *http.Request) bool {
	return r.Header.Get(contracts.DispatchAsksHeader) == "1"
}

func (s *Server) DocumentText(ctx context.Context, artifactID, place string, withBlocks, kept bool) (ArtifactText, error) {
	var text docs.AskedText
	var blocks *[]model.ArtifactBlock
	if _, atCut := asof.CutFrom(ctx); atCut {
		var err error
		if text, blocks, err = s.artifactTextAtTheCut(ctx, artifactID, place, withBlocks, kept); err != nil {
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

func (s *Server) documentTexts(ctx context.Context, artifactIDs, places []string, withBlocks, kept bool) ([]ArtifactText, error) {
	if _, atCut := asof.CutFrom(ctx); atCut || len(artifactIDs) == 1 {
		texts := make([]ArtifactText, len(artifactIDs))
		for index, artifactID := range artifactIDs {
			text, err := s.DocumentText(ctx, artifactID, places[index], withBlocks, kept)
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
	tx, err := s.Deps.Store.Pool.Snapshot(ctx)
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

func (s *Server) DocumentBlocks(ctx context.Context, artifactID, place string) ([]model.ArtifactBlock, error) {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return s.artifactBlocksAtTheCut(ctx, artifactID, place)
	}
	blocks, err := s.Deps.Docs.Blocks(ctx, artifactID)
	if err != nil {
		return nil, err
	}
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
		blocks[index].Embedding = core.BlockEmbedding(embedding, blocks[index].ID)
	}
}

var blockReferencesStatement = `
		select anchor_block_id,
		       count(*) filter (where kind = 'comment'),
		       count(*) filter (where kind = 'ask')
		from (
			select anchor->>'block_id' as anchor_block_id, 'comment' as kind
			from comments
			where anchor->>'artifact_id' = $1 and anchor->>'block_id' is not null and anchor->>'block_id' <> ''
			union all
			select anchor->>'block_id' as anchor_block_id, 'ask' as kind
			from ` + askrows.Judged(askrows.Anchor) + ` a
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

func (s *Server) CommitArtifactVersionEvent(
	ledger *docs.Ledger,
	eventOwner core.Owner,
	actor model.Actor,
	artifactID, name string,
	written docs.VersionResult,
	diff *string,
) (*model.Event, error) {
	event, err := s.QueueStampedEvent(ledger, model.ArtifactVersion.New(
		eventOwner.Event(actor), actor,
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

type EditArtifactInput struct {
	Ops          []model.EditOp          `json:"ops"`
	Summary      string                  `json:"summary"`
	Precondition *model.EditPrecondition `json:"precondition"`
	Actor        *model.Actor            `json:"actor"`
	DeleteCount  *int64                  `json:"delete_count" minimum:"0" description:"The document's count of deletes (the delete_count its text read answers) the batch was made at; absent is 0. A batch made at another count is refused 409 and stores nothing."`
}

type JsonMember struct {
	Null bool `json:"-" dispatch:"private"`
}

func (m *JsonMember) UnmarshalJSON(data []byte) error {
	m.Null = string(data) == "null"
	return nil
}

func replaceTakes(member string) bool {
	switch member {
	case "op", "find", "with", "occurrence":
		return true
	}
	return false
}

func ReplaceFieldsRefusal(ops []model.EditOp, body []byte) error {
	if !slices.ContainsFunc(ops, func(op model.EditOp) bool { return op.Op == "replace" }) {
		return nil
	}
	var named struct {
		Ops []map[string]JsonMember `json:"ops"`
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
		omitted := !withNamed || with.Null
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
		refusal := core.Errorf(apicode.ReplaceFields,
			`operation %d: replace %s; a replace takes find, with and occurrence alone: write the new text in with, or with "" to delete the match on purpose`,
			index, strings.Join(problems, ", and "))
		if !withNamed && len(foreign) == 0 {
			refusal.Input = "ops.with"
		}
		return refusal
	}
	return nil
}

func (s *Server) NoteStoredHistory(ctx context.Context, onLine accesslog.Edit, artifactID string) {
	bytes, err := s.Deps.Docs.StoredHistoryBytes(ctx, s.Deps.Store.Pool, artifactID)
	if err != nil {
		if ctx.Err() == nil {
			s.Log().Warn("dispatch: read the size of an edited document's stored history for its request line", "artifact", artifactID, "error", docs.LoggedError(err))
		}
		return
	}
	onLine.ReadHistory(bytes)
}

const LiveIssueArtifactsWhere = `
		from artifacts` + docs.ArtifactDeletionJoin + `
		where issue_key = $1 and artifact_deletions.deleted_at is null
		and not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id)
	`

const IssueArtifactsStatement = `select ` + docs.ArtifactColumns + LiveIssueArtifactsWhere + ` order by created_at, id`

func CollectArtifacts(rows pgx.Rows) ([]model.Artifact, error) {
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

func ArtifactPointers(artifacts []model.Artifact) []*model.Artifact {
	pointers := make([]*model.Artifact, len(artifacts))
	for index := range artifacts {
		pointers[index] = &artifacts[index]
	}
	return pointers
}

var latestArtifactVersionsStatement = `
	select ` + core.VersionColumns + `, artifacts.id::text, ` + model.KeptVersionCount + `
	from artifacts
	join lateral (
		` + NewestListedVersionNumber + `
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

func QueueLatestArtifactDetails(ctx context.Context, b *pgx.Batch, artifacts []*model.Artifact, counts map[string]int) func() {
	versions := make(map[string][]model.Version, len(artifacts))
	if ids := core.ArtifactIDs(artifacts); len(ids) > 0 {
		b.Queue(latestArtifactVersionsStatement, ids).Query(func(rows pgx.Rows) error {
			authors := core.VersionAuthors{}
			for rows.Next() {
				var id string
				var count int
				version, err := core.ScanVersion(rows, authors, &id, &count)
				if err != nil {
					return err
				}
				counts[id] = count
				versions[id] = append(versions[id], version)
			}
			return rows.Err()
		})
	}
	approvals := core.QueueApprovals(ctx, b, artifacts, core.NewestListedVersion)
	return func() {
		core.ApplyVersions(artifacts, versions)
		approvals()
	}
}

type ArtifactHead struct {
	Number    *int       `json:"-" dispatch:"private"`
	WrittenAt *time.Time `json:"-" dispatch:"private"`
	Size      *int       `json:"-" dispatch:"private"`
	Count     int        `json:"-" dispatch:"private"`
}

func (head ArtifactHead) Newest() int {
	if head.Number == nil {
		return 0
	}
	return *head.Number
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

func scanArtifactHeads(rows pgx.Rows, heads map[string]ArtifactHead) error {
	for rows.Next() {
		var id string
		var head ArtifactHead
		if err := rows.Scan(&id, &head.Number, &head.WrittenAt, &head.Size, &head.Count); err != nil {
			return err
		}
		heads[id] = head
	}
	return rows.Err()
}

func QueueArtifactHeads(ctx context.Context, b *pgx.Batch, artifacts []*model.Artifact, heads map[string]ArtifactHead) func() {
	if ids := core.ArtifactIDs(artifacts); len(ids) > 0 {
		b.Queue(artifactHeadsStatement, ids).Query(func(rows pgx.Rows) error {
			return scanArtifactHeads(rows, heads)
		})
	}
	return core.QueueApprovals(ctx, b, artifacts, func(artifact *model.Artifact) int { return heads[artifact.ID].Newest() })
}

func ReadArtifactHeads(ctx context.Context, q core.Queryer, ids []string) (map[string]ArtifactHead, error) {
	heads := make(map[string]ArtifactHead, len(ids))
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

type artifactLookup func(ctx context.Context, q core.Queryer, id string) (model.Artifact, error)

type artifactSlugLookup func(ctx context.Context, q core.Queryer, target core.ArtifactTarget, slug string) (model.Artifact, error)

func (s *Server) LoadArtifactForRequest(ctx context.Context, q core.Queryer, r *http.Request) (model.Artifact, error) {
	return core.LiveArtifact(s.loadArtifactOfPath(ctx, q, r))
}

func (s *Server) loadArtifactOfPath(ctx context.Context, q core.Queryer, r *http.Request) (model.Artifact, error) {
	return s.ArtifactForRequest(ctx, q, r, s.LoadArtifactAtSlug, s.LoadArtifact,
		func(matched model.Artifact) (model.Artifact, error) { return s.LoadArtifact(ctx, q, matched.ID) })
}

func (s *Server) ArtifactForRequest(
	ctx context.Context,
	q core.Queryer,
	r *http.Request,
	bySlug artifactSlugLookup,
	byID artifactLookup,
	onMatch func(matched model.Artifact) (model.Artifact, error),
) (model.Artifact, error) {
	if r.PathValue("session_id") != "" {
		return s.loadAgentArtifact(ctx, q, r, bySlug)
	}
	var owner core.DocumentOwnerKindForAPI
	if route, mounted := core.MountedRoute(r.Context()); mounted {
		owner = route.DocumentOwner
	}
	return s.DocumentOfPath(ctx, q, r, owner, r.Pattern, bySlug, byID, onMatch)
}

func (s *Server) DocumentOfPath(
	ctx context.Context,
	q core.Queryer,
	path core.PathValues,
	owner core.DocumentOwnerKindForAPI,
	pattern string,
	bySlug artifactSlugLookup,
	byID artifactLookup,
	onMatch func(matched model.Artifact) (model.Artifact, error),
) (model.Artifact, error) {
	key := path.PathValue("key")
	if key == "" {
		return byID(ctx, q, path.PathValue("id"))
	}
	var target core.ArtifactTarget
	switch owner {
	case core.DocumentOwnerIssueForAPI:
		target = core.ArtifactTarget{IssueKey: &key}
	case core.DocumentOwnerProjectForAPI:
		target = core.ArtifactTarget{Project: key}
	default:
		return model.Artifact{}, fmt.Errorf("%s reads a document by its path's {key} and the row names no owner of its documents (routeRow.DocumentOwner)", pattern)
	}
	return ResolveDocumentReferenceMatch(ctx, s.Server, q, target, path.PathValue("slug"),
		func(slug string) (model.Artifact, error) { return bySlug(ctx, q, target, slug) },
		onMatch,
	)
}

const documentHintLimit = 8

func ResolveDocumentReferenceMatch[T any](
	ctx context.Context,
	s *core.Server,
	q core.Queryer,
	target core.ArtifactTarget,
	reference string,
	bySlug func(slug string) (T, error),
	onMatch func(matched model.Artifact) (T, error),
) (T, error) {
	found, err := bySlug(reference)
	if err == nil || !IsArtifactNotFound(err) {
		return found, err
	}
	var none T
	documents, listErr := Of(s).LoadDocumentReferences(ctx, q, target)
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
		return none, documentReferenceError(core.ContextAPIVersion(ctx), target, reference, documents)
	case 1:
		return onMatch(matches[0])
	default:
		return none, ambiguousDocumentReferenceError(target, reference, matches)
	}
}

func IsArtifactNotFound(err error) bool {
	var apiErr *apicode.Refused
	return errors.As(err, &apiErr) && apiErr.Code == apicode.ArtifactNotFound
}

const (
	issueDocumentReferencesSQL = `
		select ` + docs.ArtifactColumns + `
		from artifacts` + docs.ArtifactDeletionJoin + ` where issue_key = $1 and kind = 'doc' and not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id) order by created_at, id`
	projectDocumentReferencesSQL = `
			select ` + docs.ArtifactColumns + `
			from artifacts` + docs.ArtifactDeletionJoin + ` where project_key = $1 and issue_key is null and session_id is null and kind = 'doc' and not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id) order by created_at, id`
)

func (s *Server) LoadDocumentReferences(ctx context.Context, q core.Queryer, target core.ArtifactTarget) ([]model.Artifact, error) {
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

func documentReferenceError(version core.ApiVersion, target core.ArtifactTarget, reference string, documents []model.Artifact) error {
	scope := "this project's"
	everyDocument := "/api/v1/projects/" + target.Project + "/artifacts?unlinked=true"
	if version == core.ApiV2 {
		everyDocument = "/api/v2/projects/" + target.Project + "/artifacts?issue=none"
	}
	if target.IssueKey != nil {
		scope = "this issue's"
		everyDocument = core.VersionPrefix(version) + "/issues/" + *target.IssueKey + "/artifacts"
	}
	if len(documents) <= documentHintLimit {
		return core.Errorf(
			apicode.ArtifactNotFound,
			`document %q not found by slug; %s documents: %s`,
			reference,
			scope,
			documentReferenceLabels(documents),
		)
	}
	return core.Errorf(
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

func ambiguousDocumentReferenceError(target core.ArtifactTarget, reference string, documents []model.Artifact) error {
	scope := "project"
	if target.IssueKey != nil {
		scope = "issue"
	}
	return core.Errorf(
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

const artifactAtSlugSelect = `
		select ` + docs.ArtifactColumns + `
		from artifacts` + docs.ArtifactDeletionJoin + ` where `

func (s *Server) LoadArtifactAtSlug(ctx context.Context, q core.Queryer, target core.ArtifactTarget, slug string) (model.Artifact, error) {
	where, args := target.AtSlug(slug)
	return s.LoadArtifactRow(ctx, q, q.QueryRow(ctx, artifactAtSlugSelect+where, args...))
}

func LoadArtifactRowAtSlug(ctx context.Context, q core.Queryer, target core.ArtifactTarget, slug string) (model.Artifact, error) {
	where, args := target.AtSlug(slug)
	return core.ScanArtifactOrNotFound(q.QueryRow(ctx, artifactAtSlugSelect+where, args...))
}

func (s *Server) LoadArtifactRow(ctx context.Context, q core.Queryer, row pgx.Row) (model.Artifact, error) {
	artifact, err := core.ScanArtifactOrNotFound(row)
	if err != nil {
		return model.Artifact{}, err
	}
	if err := core.LoadArtifactDetails(ctx, q, []*model.Artifact{&artifact}); err != nil {
		return model.Artifact{}, err
	}
	return artifact, nil
}

func LoadLiveArtifactRowByID(ctx context.Context, q core.Queryer, id string) (model.Artifact, error) {
	return core.LiveArtifact(core.LoadArtifactRowByID(ctx, q, id))
}

func (s *Server) FindArtifactByNameOrSlug(ctx context.Context, q core.Queryer, target core.ArtifactTarget, name string) (model.Artifact, error) {
	artifact, err := LookupArtifactByNameOrSlug(ctx, q, target, name)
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

func LookupArtifactByNameOrSlug(ctx context.Context, q core.Queryer, target core.ArtifactTarget, name string) (model.Artifact, error) {
	where, owner := target.Owned()
	return docs.ScanArtifact(q.QueryRow(ctx, `select `+docs.ArtifactColumns+` from artifacts`+docs.ArtifactDeletionJoin+` where `+where+` and $2 in (name, slug)
		order by slug = $2 desc, created_at, id limit 1`, owner, name))
}

var (
	NewestListedVersionNumber = core.SelectListedVersions(`v.number`, `artifacts.id`) + ` order by v.number desc limit 1`
)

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

func (s *Server) LoadVersion(ctx context.Context, q core.Queryer, artifactID string, number int) (model.Version, *versions.Stored, error) {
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

func DocumentRole(target core.ArtifactTarget, kind, slug string) *string {
	if target.IssueKey == nil || kind != "doc" {
		return nil
	}
	if role := model.RoleOfDocumentSlug(slug); role != "" {
		return &role
	}
	return nil
}

func DocumentRoleOf(artifact model.Artifact) string {
	for role := range model.RoleDocumentSlugs {
		if core.DocumentPlays(artifact, role) {
			return role
		}
	}
	return ""
}

func ReadRetiredDocumentRefusal(ctx context.Context, q core.Queryer, artifact model.Artifact, name string) error {
	return core.RetiredDocumentRefusal(artifact, name, func() (int, error) {
		return SettledVersionNumber(ctx, q, artifact.ID)
	})
}

// RefuseRetiredUnderOwnerLock is RetiredDocumentRefusal's answer for artifact, named name by a
func RefuseRetiredUnderOwnerLock(ctx context.Context, tx pgx.Tx, artifact model.Artifact, name string) error {
	var retired bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from artifact_retirements r where r.artifact_id = $1)`, artifact.ID).Scan(&retired); err != nil {
		return fmt.Errorf("read whether the document is retired: %w", err)
	}
	if !retired {
		return nil
	}
	return ReadRetiredDocumentRefusal(ctx, tx, artifact, name)
}

func ArtifactKindMismatch(name string, artifact model.Artifact, kind string) error {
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

// The places that refuse an upload ask it before they compare kinds (RefuseUploadBeforeItsObject,
func FileUnderRoleNameRefusal(target core.ArtifactTarget, kind, name string, found *model.Artifact, minted string) error {
	if target.IssueKey == nil || kind == "doc" {
		return nil
	}
	slug, role := minted, ""
	if found != nil {
		slug, role = found.Slug, DocumentRoleOf(*found)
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
	if len(name) <= core.MaxNewArtifactNameBytes {
		return nil
	}
	return core.Errorf(apicode.InvalidArtifact,
		"artifact name is %d bytes, past the %d bytes a new artifact's name may hold; give it a shorter name",
		len(name), core.MaxNewArtifactNameBytes)
}

func NewArtifactKeyRefusal(target core.ArtifactTarget, slug string) error {
	key := len(target.RefPrefix()) + 1 + len(slug)
	if key <= MaxNewArtifactKeyBytes {
		return nil
	}
	return core.Errorf(apicode.InvalidArtifact,
		"the reference key `%s/<slug>` this name gives a new artifact is %d bytes, past the %d bytes a new artifact's reference key may hold; give it a shorter name",
		target.RefPrefix(), key, MaxNewArtifactKeyBytes)
}

func (s *Server) NextArtifactSlug(ctx context.Context, q core.Queryer, target core.ArtifactTarget, name string) (string, error) {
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
