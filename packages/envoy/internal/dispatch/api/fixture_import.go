package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The fixture import hook: POST /api/v1/artifacts/_test/import (and /api/v2/_test/artifacts/import),
// mounted only with Deps.TestHooksEnabled, which copies one artifact of another Dispatch into this
// one for a test runtime that reads truthful copies (docs.Service.ImportFixture says what it
// writes). It answers 404 TEST_HOOKS_OFF where the document service carries no test hooks. It
// writes every imported block ask inside the owner's transaction, then settles the document on
// the request's own goroutine and answers its receipt (docs.Service.SettleImported).

// fixtureImportPattern is the import hook's /api/v1 pattern and fixtureImportRoute that route: with
// the handoff write and the two markdown round trips, a JSON route whose body limit is its own
// rather than maxJSONRequestBytes (routeBody), so the drain, the keyed layer and
// decodeFixtureJSON answer a body too large for it alike. Its /api/v2/_test route takes the same
// limit, copied from the /api/v1 one (testHookRoutes).
const (
	fixtureImportPattern = "/api/v1/artifacts/_test/import"
	fixtureImportRoute   = http.MethodPost + " " + fixtureImportPattern
)

// fixtureImportBodyMax is the most bytes a fixture import's body is read to: the base64 of the
// largest file a version stores (maxArtifactBlobSize, which base64 grows by a third), with room for
// the selected Markdown bodies and the metadata beside it.
const fixtureImportBodyMax = 64 << 20

var errFixtureImportTooLarge = errorf(apicode.RequestTooLarge, "a fixture import's body exceeds %d bytes", fixtureImportBodyMax)

// fixtureImportHooks is the document service's fixture import (docs.Service), reached by assertion
// as the other document test hooks are (documentTestHooks), so no test double of docs.API carries
// it.
type fixtureImportHooks interface {
	RequireTestHooks() error
	ImportFixture(ctx context.Context, request docs.FixtureImport) (docs.FixtureImported, error)
	SettleImported(ctx context.Context, artifactID string) ([]docs.ImportedBlockAskState, error)
}

func (s *server) requireFixtureHooks(w http.ResponseWriter, r *http.Request) bool {
	if _, ok := s.requireDocumentTestHooks(w, r); !ok {
		return false
	}
	hooks, ok := s.deps.Docs.(fixtureImportHooks)
	if !ok {
		writeDocumentTestHookError(w, r, docs.ErrTestHooksOff)
		return false
	}
	if err := hooks.RequireTestHooks(); err != nil {
		writeDocumentTestHookError(w, r, err)
		return false
	}
	return true
}

func (s *server) fixtureItemOwner(r *http.Request, issue, artifact *string, noun string) (owner, error) {
	switch {
	case issue != nil && artifact == nil && strings.TrimSpace(*issue) != "":
		return issueOwner(*issue), nil
	case artifact != nil && issue == nil:
		id, err := importedUUID("artifact", *artifact)
		if err != nil {
			return owner{}, err
		}
		// An issue-linked document's items belong to its issue; an agent conversation holds none.
		_, target, err := s.documentOwner(r.Context(), s.deps.Store.Pool, id, versionPrefix(requestAPIVersion(r)))
		return target, err
	default:
		return owner{}, errorf(apicode.ArtifactInput, "%s import names exactly one owner: issue or artifact", noun)
	}
}

// fixtureImportInput is the body of POST /api/v1/artifacts/_test/import: the owner, an issue's key
// or a project's, and the one artifact the import copies, with every version the copy needs, the
// complete source-to-copy map of what its selected texts cite, and the ask each ask block of its
// latest selected text has.
type fixtureImportInput struct {
	Issue     *string                 `json:"issue"`
	Project   *string                 `json:"project"`
	Artifact  fixtureImportArtifact   `json:"artifact" required:"true"`
	Versions  []fixtureImportVersion  `json:"versions" required:"true"`
	IDs       []fixtureImportIdentity `json:"ids"`
	BlockAsks []fixtureImportBlockAsk `json:"block_asks"`
}

// fixtureImportArtifact is the artifact's row as the source recorded it: source_id is its id
// there, id the id its copy takes. A primary names its issue's pristine spec scaffold and the
// provenance recorded at that scaffold's first node insertion. The fixture issue-create hook
// supplies the mapped id and source provenance before that insertion.
type fixtureImportArtifact struct {
	SourceID  string      `json:"source_id" required:"true"`
	ID        string      `json:"id" required:"true"`
	Slug      string      `json:"slug" required:"true"`
	Name      string      `json:"name" required:"true"`
	Kind      string      `json:"kind" required:"true"`
	Primary   bool        `json:"primary"`
	CreatedBy model.Actor `json:"created_by" required:"true"`
	CreatedAt time.Time   `json:"created_at" required:"true"`
}

// fixtureImportVersion is one version as the source recorded it. A selected version carries its
// source body - source_markdown, or source_content's bytes - and source_sha256, the fixed digest
// the source answered for it: the numbered version's JSON digest of its Markdown, or the file hash
// its metadata stores. An unselected version carries none of the three.
type fixtureImportVersion struct {
	Number         int           `json:"number" required:"true"`
	Authors        []model.Actor `json:"authors" required:"true"`
	Named          bool          `json:"named"`
	Summary        *string       `json:"summary"`
	MIME           *string       `json:"mime"`
	Size           *int          `json:"size"`
	SHA256         *string       `json:"sha256"`
	CreatedAt      time.Time     `json:"created_at" required:"true"`
	SourceMarkdown *string       `json:"source_markdown"`
	SourceContent  []byte        `json:"source_content"`
	SourceSHA256   *string       `json:"source_sha256"`
}

// fixtureImportIdentity is one entry of the source-to-copy map: comments, asks, messages and results
// by their source ids, and the ids their copies take, which a later step allocates the records under.
type fixtureImportIdentity struct {
	Kind   string `json:"kind" required:"true"`
	Source string `json:"source" required:"true"`
	Target string `json:"target" required:"true"`
}

// fixtureImportBlockAsk is the ask an ask block of the latest selected text has: its chosen id and
// its state as the source holds it, with the answer or resolution that decided it. An answered or
// resolved ask names its author, in whose name it is stored before the text. Every ask supplies its
// source created_at; an open ask may supply its source author or use the writer of the seed that
// introduced its block.
type fixtureImportBlockAsk struct {
	BlockID    string                `json:"block_id" required:"true"`
	ID         string                `json:"id" required:"true"`
	State      string                `json:"state" required:"true"`
	Author     model.Actor           `json:"author"`
	CreatedAt  time.Time             `json:"created_at" required:"true"`
	Answer     *fixtureAskAnswer     `json:"answer"`
	Resolution *fixtureAskResolution `json:"resolution"`
}

// fixtureImportReceipt is what the import answers: the copy's artifact; every id the request
// allocated, every id the import created (the artifact's and its block asks'), and the difference,
// which holds only records a later step creates; each block ask the settlement left; the references
// and pointers the import kept as the source wrote them; and each version's digests, the source's
// that was verified and the stored copy's, kept apart.
type fixtureImportReceipt struct {
	Artifact            fixtureImportedArtifact      `json:"artifact"`
	Allocated           []string                     `json:"allocated"`
	Created             []string                     `json:"created"`
	OpenedBlockAsks     []docs.ImportedBlockAskState `json:"opened_block_asks"`
	AllocatedNotCreated []string                     `json:"allocated_not_created"`
	Unresolved          []docs.ImportedReference     `json:"unresolved"`
	Protected           []docs.ImportedReference     `json:"protected"`
	UnresolvedPointers  []docs.ImportedPointer       `json:"unresolved_pointers"`
	Versions            []docs.ImportedVersionDigest `json:"versions"`
}

// fixtureImportedArtifact names the copy: its source's id, its own, its reference key and slug.
type fixtureImportedArtifact struct {
	SourceID string `json:"source_id"`
	ID       string `json:"id"`
	RefKey   string `json:"ref_key"`
	Slug     string `json:"slug"`
	Primary  bool   `json:"primary"`
}

// importArtifactFixture is POST /api/v1/artifacts/_test/import. It authenticates the caller and
// answers 404 TEST_HOOKS_OFF where the document service carries no test hooks, or where the server
// holds a file store (Deps.Files), before it reads the body, which the hook reads strictly, every
// member at every depth declared. It then takes the owner's lock, holds the request's shape
// (fixtureImportInput.request), writes the import (docs.Service.ImportFixture) and commits,
// settles the document with its already-imported asks (docs.Service.SettleImported), and answers 201
// with the receipt (fixtureImportReceiptOf). A refusal of the request's content is 400
// ARTIFACT_INPUT naming it, a refusal of the text is the refusal an ordinary write of it answers,
// and a settlement that opened another ask than the one the request chose, after the commit, is
// 500 TEST_HOOK_FAILED.
func (s *server) importArtifactFixture(w http.ResponseWriter, r *http.Request) {
	if !s.requireFixtureHooks(w, r) {
		return
	}
	hooks := s.deps.Docs.(fixtureImportHooks)
	// The import keeps every body it copies in its version's row, and an unselected version's row
	// holds none, which a server with no file store refuses to read; a server with one reads a row
	// without its bytes from the store by its hash, and would serve an unselected version wherever
	// the store holds bytes under that hash.
	if s.deps.Files != nil {
		writeError(w, r, apicode.TestHooksOff, "a fixture import keeps bodies in rows and refuses a server with a file store")
		return
	}
	var input fixtureImportInput
	if err := decodeFixtureJSON(r, &input, fixtureImportBodyMax, errFixtureImportTooLarge); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	target, err := input.target()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx := store.WithHistoricalEvents(r.Context())
	request, imported, err := s.storeFixtureArtifact(ctx, target, input)
	if err != nil {
		s.writeFixtureImportError(w, r, err)
		return
	}
	opened, err := hooks.SettleImported(ctx, imported.Artifact.ID)
	if err != nil {
		writeDocumentTestHookError(w, r, err)
		return
	}
	receipt, err := fixtureImportReceiptOf(request.SourceID, request, imported, opened)
	if err != nil {
		writeError(w, r, apicode.TestHookFailed, err.Error())
		return
	}
	WriteJSON(w, http.StatusCreated, receipt)
}

// storeFixtureArtifact owns the import's transaction: it commits before returning, so the
// settlement that follows it takes its copy lock while no import transaction holds a pending row
// or event-owner lock. Every error rolls the import back before the caller can settle anything.
func (s *server) storeFixtureArtifact(ctx context.Context, target artifactTarget, input fixtureImportInput) (docs.FixtureImport, docs.FixtureImported, error) {
	var request docs.FixtureImport
	var imported docs.FixtureImported
	tx, err := s.begin(ctx)
	if err != nil {
		return request, imported, err
	}
	defer tx.Rollback(ctx)
	documentCtx, ledger := s.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	project, err := s.lockFixtureImportOwner(ctx, tx, target)
	if err != nil {
		return request, imported, err
	}
	request, err = input.request(target, project, s.deps.Origins)
	if err != nil {
		return request, imported, err
	}
	if !request.Primary {
		if err := refuseTakenFixtureArtifact(ctx, tx, target, request.Artifact); err != nil {
			return request, imported, err
		}
	}
	for _, ask := range request.BlockAsks {
		if err := requireFreshFixtureIdentity(ctx, tx, "asks", graphstore.KindAsk, ask.ID, ask.CreatedAt); err != nil {
			return request, imported, err
		}
	}
	imported, err = s.deps.Docs.(fixtureImportHooks).ImportFixture(documentCtx, request)
	if err != nil {
		return request, imported, err
	}
	if err := ledger.Commit(ctx); err != nil {
		return request, imported, err
	}
	return request, imported, nil
}

// decodeFixtureJSON applies the fixture-only strict member rules at the caller's body bound.
// The second decode uses a fresh value, retaining the original decode's handling of every type.
func decodeFixtureJSON[T any](r *http.Request, input *T, limit int64, tooLarge *apiError) error {
	body, err := readJSONBody(r, input, limit, tooLarge)
	if err != nil {
		return err
	}
	if err := refuseUndeclaredMembers(input, body); err != nil {
		return err
	}
	strict := json.NewDecoder(bytes.NewReader(body))
	strict.DisallowUnknownFields()
	var nested T
	if err := strict.Decode(&nested); err != nil {
		return errorf(apicode.InvalidJSON, "the hook does not take: %v", err)
	}
	return nil
}

// target is the owner the import names: exactly one of an issue and a project.
func (input fixtureImportInput) target() (artifactTarget, error) {
	switch {
	case input.Issue != nil && input.Project == nil && *input.Issue != "":
		key := *input.Issue
		return artifactTarget{IssueKey: &key}, nil
	case input.Project != nil && input.Issue == nil && *input.Project != "":
		return artifactTarget{Project: *input.Project}, nil
	}
	return artifactTarget{}, errorf(apicode.ArtifactInput, "an import names exactly one owner: an issue or a project")
}

// lockFixtureImportOwner takes the lock of the owner the import writes into, as an upload to it
// takes it (storeArtifact): an open issue's owner lock, or a project's lock over its own
// documents, and answers the project the copy is in.
func (s *server) lockFixtureImportOwner(ctx context.Context, tx pgx.Tx, target artifactTarget) (string, error) {
	if target.IssueKey != nil {
		if _, err := s.requireOpenOwnerStatus(ctx, tx, issueOwner(*target.IssueKey)); err != nil {
			return "", err
		}
		var project string
		if err := tx.QueryRow(ctx, `select project_key from issues where key = $1`, *target.IssueKey).Scan(&project); err != nil {
			return "", err
		}
		return project, nil
	}
	loaded, err := s.loadProject(ctx, tx, target.Project)
	if err != nil {
		return "", err
	}
	if err := docs.LockProjectArtifacts(ctx, tx, loaded.Key); err != nil {
		return "", err
	}
	return loaded.Key, nil
}

// refuseTakenFixtureArtifact refuses, under the owner's lock, a new copy whose id or slug the
// database already holds, or whose reference key is past the bound a new artifact's is held to
// (newArtifactKeyRefusal).
func refuseTakenFixtureArtifact(ctx context.Context, tx pgx.Tx, target artifactTarget, row docs.NewArtifact) error {
	if refusal := newArtifactKeyRefusal(target, row.Slug); refusal != nil {
		return refusal
	}
	query, owner := target.ownerLookup(artifactSlugTakenSQL, agentArtifactSlugTakenSQL)
	var slugTaken, idTaken bool
	if err := tx.QueryRow(ctx, query, owner, row.Slug).Scan(&slugTaken); err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, `select exists(select 1 from artifacts where id = $1)`, row.ID).Scan(&idTaken); err != nil {
		return err
	}
	switch {
	case slugTaken:
		return errorf(apicode.ArtifactInput, "%s already holds an artifact at the slug %s", target.refPrefix(), row.Slug)
	case idTaken:
		return errorf(apicode.ArtifactInput, "an artifact %s already exists", row.ID)
	}
	return nil
}

// request is the import input holds, for the owner target in project, as the document service
// takes it (docs.FixtureImport), each of its fields held to its shape: uuids where an id is named,
// a slug the server would write, one of the three kinds, a primary that is an issue's document, a
// creation time on the artifact and on every version, a selected body naming its fixed digest, a
// map of comments, asks, messages and results, and each block ask's state with what decided it. What the
// fields hold together - the digests, the text, the asks' blocks - is the document service's to
// hold (docs.Service.ImportFixture).
func (input fixtureImportInput) request(target artifactTarget, project string, origins text.Origins) (docs.FixtureImport, error) {
	artifact := input.Artifact
	sourceID, err := importedUUID("artifact.source_id", artifact.SourceID)
	if err != nil {
		return docs.FixtureImport{}, err
	}
	id, err := importedUUID("artifact.id", artifact.ID)
	if err != nil {
		return docs.FixtureImport{}, err
	}
	author, err := validateFixtureActor("artifact.created_by", artifact.CreatedBy)
	if err != nil {
		return docs.FixtureImport{}, err
	}
	if err := validateFixtureTime("artifact.created_at", artifact.CreatedAt); err != nil {
		return docs.FixtureImport{}, err
	}
	switch artifact.Kind {
	case "doc", "image", "file":
	default:
		return docs.FixtureImport{}, errorf(apicode.ArtifactInput, "artifact.kind %q is none of doc, image and file", artifact.Kind)
	}
	if artifact.Slug == "" || model.ArtifactSlug(artifact.Slug) != artifact.Slug {
		return docs.FixtureImport{}, errorf(apicode.ArtifactInput, "artifact.slug %q is no slug the server writes: [a-z0-9]+(-[a-z0-9]+)*", artifact.Slug)
	}
	if artifact.Name == "" {
		return docs.FixtureImport{}, errorf(apicode.ArtifactInput, "artifact.name is required")
	}
	if artifact.Primary && (target.IssueKey == nil || artifact.Kind != "doc") {
		return docs.FixtureImport{}, errorf(apicode.ArtifactInput, "a primary is an issue's document")
	}
	var role *string
	if !artifact.Primary {
		role = documentRole(target, artifact.Kind, artifact.Slug)
	}
	row := docs.NewArtifact{
		IssueKey: target.IssueKey, Project: &project, RefPrefix: target.refPrefix(), Slug: artifact.Slug,
		Name: artifact.Name, Kind: artifact.Kind, Role: role, CreatedBy: author,
		ID: id, CreatedAt: artifact.CreatedAt.UTC(),
	}
	versions := make([]docs.ImportedVersion, 0, len(input.Versions))
	for _, version := range input.Versions {
		imported, err := version.imported()
		if err != nil {
			return docs.FixtureImport{}, err
		}
		versions = append(versions, imported)
	}
	preassigned, err := readPreassignedMap(input.IDs)
	if err != nil {
		return docs.FixtureImport{}, err
	}
	var unresolved []docs.ImportedReference
	blockAsks := make([]docs.ImportedBlockAsk, 0, len(input.BlockAsks))
	for _, ask := range input.BlockAsks {
		imported, kept, err := ask.imported(preassigned.targets, origins)
		if err != nil {
			return docs.FixtureImport{}, err
		}
		blockAsks = append(blockAsks, imported)
		unresolved = append(unresolved, kept...)
	}
	return docs.FixtureImport{SourceID: sourceID, Artifact: row, Primary: artifact.Primary, Versions: versions, IDs: preassigned.targets, BlockAsks: blockAsks, Unresolved: unresolved}, nil
}

// imported is the version as the document service takes it: its authors never null, its file hash
// and its source digest in the lower-case hex a stored hash is written in.
func (version fixtureImportVersion) imported() (docs.ImportedVersion, error) {
	if err := validateFixtureTime("version.created_at", version.CreatedAt); err != nil {
		return docs.ImportedVersion{}, err
	}
	authors := version.Authors
	if authors == nil {
		authors = []model.Actor{}
	}
	for index, author := range authors {
		validated, err := validateFixtureActor("version.authors", author)
		if err != nil {
			return docs.ImportedVersion{}, err
		}
		authors[index] = validated
	}
	var source string
	if version.SourceSHA256 != nil {
		source = strings.ToLower(*version.SourceSHA256)
	}
	selected := version.SourceMarkdown != nil || version.SourceContent != nil
	if selected && !isSHA256Hex(source) {
		return docs.ImportedVersion{}, errorf(apicode.ArtifactInput, "version %d is selected and names no fixed digest: source_sha256 is 64 hex digits", version.Number)
	}
	var hash *string
	if version.SHA256 != nil {
		lowered := strings.ToLower(*version.SHA256)
		hash = &lowered
	}
	return docs.ImportedVersion{
		Number: version.Number, Authors: authors, Named: version.Named, Summary: version.Summary,
		MIME: version.MIME, Size: version.Size, SHA256: hash, CreatedAt: version.CreatedAt,
		SourceMarkdown: version.SourceMarkdown, SourceContent: version.SourceContent, SourceSHA256: source,
	}, nil
}

// imported is the block ask as the document service takes it: an open ask decided by nothing, an
// answered one by an answer naming who gave it and when and no resolution, a resolved one by its
// resolution. An answered or resolved ask names its author; an open one needs none, since the
// author of the ask settlement opens is whom settlement credits.
func (ask fixtureImportBlockAsk) imported(identities map[string]string, origins text.Origins) (docs.ImportedBlockAsk, []docs.ImportedReference, error) {
	id, err := importedUUID("block_asks.id", ask.ID)
	if err != nil {
		return docs.ImportedBlockAsk{}, nil, err
	}
	if ask.BlockID == "" {
		return docs.ImportedBlockAsk{}, nil, errorf(apicode.ArtifactInput, "the block ask %s names its block_id", id)
	}
	if err := validateFixtureTime("block_asks.created_at", ask.CreatedAt); err != nil {
		return docs.ImportedBlockAsk{}, nil, err
	}
	author := ask.Author
	if ask.State != asks.StateOpen && (author.Kind == "" || author.ID == "") {
		return docs.ImportedBlockAsk{}, nil, errorf(apicode.ArtifactInput, "the %s ask of block %q names its author, in whose name it is stored", ask.State, ask.BlockID)
	}
	if author.ID != "" || author.Kind != "" {
		author, err = validateFixtureActor("block_asks.author", author)
		if err != nil {
			return docs.ImportedBlockAsk{}, nil, err
		}
	}
	// The document parser checks selections against the block's own options. The shared state
	// reader verifies every answer/reason byte, actor and timestamp before deriving text.
	answer, _, resolution, unresolved, err := validateFixtureAskState(
		"question", ask.State, ask.CreatedAt, ask.Answer, nil, ask.Resolution, identities, origins,
	)
	if err != nil {
		return docs.ImportedBlockAsk{}, nil, err
	}
	return docs.ImportedBlockAsk{
		BlockID: ask.BlockID, ID: id, State: ask.State, Author: author, CreatedAt: ask.CreatedAt.UTC(), Answer: answer, Resolution: resolution,
	}, unresolved, nil
}

// importedUUID is value, the uuid field names, as the store writes a uuid, or the refusal of a
// value that is none.
func importedUUID(field, value string) (string, error) {
	parsed, err := uuid.Parse(value)
	if err != nil {
		return "", errorf(apicode.ArtifactInput, "%s %q is no uuid", field, value)
	}
	return parsed.String(), nil
}

// isSHA256Hex reports whether value is a SHA-256 in lower-case hex.
func isSHA256Hex(value string) bool {
	if len(value) != 64 {
		return false
	}
	return strings.IndexFunc(value, func(r rune) bool { return !('0' <= r && r <= '9' || 'a' <= r && r <= 'f') }) < 0
}

// writeFixtureImportError answers a failed import: hooks off as every document hook answers it, a
// refusal of the request's content 400 ARTIFACT_INPUT naming it, and every other error - the
// refusals an ordinary write of the text makes among them - as a handler's error.
func (s *server) writeFixtureImportError(w http.ResponseWriter, r *http.Request, err error) {
	var refused *docs.ImportRefusal
	switch {
	case errors.Is(err, docs.ErrTestHooksOff):
		writeDocumentTestHookError(w, r, err)
	case errors.As(err, &refused):
		writeError(w, r, apicode.ArtifactInput, refused.Reason)
	default:
		s.writeHandlerError(w, r, err)
	}
}

// fixtureImportReceiptOf is the receipt of request, which wrote imported and whose settlement left
// opened, the document's block asks. Every block ask request chose is held to have been opened
// under its id on its block, and nothing else opened: an id not opened, or one opened that no
// request chose, fails the import closed. The ids are the store's lower-case uuids, sorted.
func fixtureImportReceiptOf(sourceID string, request docs.FixtureImport, imported docs.FixtureImported, opened []docs.ImportedBlockAskState) (fixtureImportReceipt, error) {
	byBlock := make(map[string]string, len(opened))
	for _, ask := range opened {
		byBlock[ask.BlockID] = ask.ID
	}
	var unopened []string
	for _, ask := range request.BlockAsks {
		if byBlock[ask.BlockID] != ask.ID {
			unopened = append(unopened, fmt.Sprintf("block %q chose %s and holds %q", ask.BlockID, ask.ID, byBlock[ask.BlockID]))
		}
	}
	if len(unopened) > 0 || len(opened) != len(request.BlockAsks) {
		return fixtureImportReceipt{}, fmt.Errorf("the import's settlement left %d block asks against the %d chosen: %s",
			len(opened), len(request.BlockAsks), strings.Join(unopened, "; "))
	}
	allocated := []string{imported.Artifact.ID}
	for _, target := range request.IDs {
		allocated = append(allocated, target)
	}
	for _, ask := range request.BlockAsks {
		allocated = append(allocated, ask.ID)
	}
	created := []string{imported.Artifact.ID}
	for _, ask := range opened {
		created = append(created, ask.ID)
	}
	slices.Sort(allocated)
	allocated = slices.Compact(allocated)
	slices.Sort(created)
	created = slices.Compact(created)
	notCreated := allocatedNotCreated(allocated, created...)
	return fixtureImportReceipt{
		Artifact: fixtureImportedArtifact{
			SourceID: sourceID, ID: imported.Artifact.ID, RefKey: imported.Artifact.RefKey,
			Slug: imported.Artifact.Slug, Primary: imported.Artifact.Primary,
		},
		Allocated: allocated, Created: created, OpenedBlockAsks: fixtureList(opened), AllocatedNotCreated: notCreated,
		Unresolved: fixtureList(imported.Unresolved), Protected: fixtureList(imported.Protected),
		UnresolvedPointers: fixtureList(imported.UnresolvedPointers), Versions: fixtureList(imported.Versions),
	}, nil
}

// fixtureList is items, or an empty list where it holds none, which the receipt answers as [].
func fixtureList[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}
