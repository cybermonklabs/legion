package core

import (
	"context"

	"errors"
	"fmt"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var (
	DocumentMissingRefusal   = apicode.Refusal{Condition: apicode.DocumentMissing, Code: apicode.ArtifactNotFound}
	BlockMissingRefusal      = apicode.Refusal{Condition: apicode.BlockMissing, Code: apicode.BlockNotFound}
	VersionMissingRefusal    = apicode.Refusal{Condition: apicode.VersionMissing, Code: apicode.VersionNotFound}
	IssueMissingRefusal      = apicode.Refusal{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound}
	ProjectMissingRefusal    = apicode.Refusal{Condition: apicode.ProjectMissing, Code: apicode.ProjectNotFound}
	ProjectNotCoveredRefusal = apicode.Refusal{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope}
)

var (
	FileStoreDownRefusal        = apicode.Refusal{Condition: apicode.FileStoreDown, Code: apicode.FileStoreUnavailable}
	DocumentPreconditionRefusal = apicode.Refusal{Condition: apicode.DocumentPreconditionUnmet, Code: apicode.PreconditionFailed}
	SpecFormBrokenRefusal       = apicode.Refusal{Condition: apicode.SpecFormBroken, Code: apicode.SpecForm}
)

const ArtifactRowText = "Each artifact is one row: its own fields " +
	"(kind doc, image or file), latest_version, the number of its newest " +
	"version, latest_version_at, when that version was written, and latest_version_size, the bytes it stores (each " +
	"null for an artifact with no version, and the size null for a version that records none), version_count, how " +
	"many versions it holds, and a document's approval; " +
	"its versions are GET /api/v2/artifacts/{id}/versions. " +
	"A retired document's row carries retired: true, and any other row has no such member."

const ArtifactIncludeText = "include=text adds to each document its canonical markdown, its whole-document token, " +
	"its version, the newest version whose stored markdown is that markdown, and unsettled, false there; " +
	UnsettledText + " (unsettled is null on a row read without include=text); and asks, one entry per ask block in " +
	"document order, its state and answer read from its ask; and delete_count, how many times the document was " +
	"deleted, which a write of its content sends back. A reader that sends Dispatch-Asks: 1 is served markdown " +
	"with none of an ask block's eight server-owned attributes, which it can upload back unchanged; a request without " +
	"that header is served the form kept for one release, with selected, answer and invalid taken off every ask block " +
	"and state, answered_by, answered_at, copied_from and copied_from_document as the document holds them; both forms " +
	"answer the same token. include=blocks adds its blocks; " +
	"include=text,blocks " +
	"reads all of them from one tree, so another session's write cannot split the blocks' ranges from the markdown " +
	"they index. A file or an image carries neither. A document outside the document schema has no text and no " +
	"blocks: a read that asks for them is 409 DOC_SCHEMA with the delete_count of the first such document."

var ArtifactIncludeRead = ReadNoHistoryNoted("include=text or blocks reads live document text or blocks. " + DocsCompactionNote)

const ArtifactUploadText = "JSON stores a markdown document, or " +
	"multipart with a file part stores the file: a text/markdown " +
	"file is a document, any other an image only when its bytes are a PNG, JPEG, GIF or WebP, stored under the type its " +
	"bytes are, and otherwise a file under its declared type. An upload under a name or slug the owner already holds is " +
	"that artifact's next version."

const FileReplacementText = "To replace a file or a picture, precondition {document} names the latest version's " +
	"token, which GET /api/v2/artifacts/{id}/versions?sort=-number&limit=1 answers on that version; a replacement " +
	"naming none is taken unchecked."

const UploadPreconditionRefusalText = "A stale token is 409 PRECONDITION_FAILED with the token and version that " +
	"stand; a first upload or a version with no token also refuses a named token. A precondition naming blocks is " +
	"400 INVALID_PRECONDITION."

const ArtifactUploadPreconditionText = "To replace a document, precondition {document} names the token " +
	"GET /api/v2/artifacts/{id}?include=text answers (multipart takes the same JSON in the precondition field), " +
	"which Dispatch checks under the write lock; a replacement naming none is taken for now and counted " +
	"(envoy_dispatch_document_replacements_unguarded_total on /metrics). A repair of a document outside the " +
	"Proof schema has no token to name and is counted apart (envoy_dispatch_document_repairs_total). " +
	FileReplacementText + " " + UploadPreconditionRefusalText

const ArtifactUploadAnswerText = "Answers 201, artifact the artifact's row as it stands once the " +
	"upload is stored and version the version the upload wrote, for a new artifact and for a new version alike."

const DocumentLiveRefusalText = "A rebuild whose owner cannot confirm that no room is live is 409 DOCUMENT_LIVE."

func ArtifactUploadRefusals(moreInput string) string {
	return "A body that is neither JSON nor multipart is 415 JSON_CONTENT_TYPE, and an empty JSON body 400 " +
		"INVALID_JSON; 400 ARTIFACT_INPUT (primary given, content beside a file, blank content under an existing " +
		"document's name" + moreInput + "), ARTIFACT_KIND_MISMATCH, INVALID_ARTIFACT (no name, no " +
		"file, a new name over " + strconv.Itoa(MaxNewArtifactNameBytes) + " bytes or a new key over " +
		strconv.Itoa(MaxNewArtifactKeyBytes) + " bytes), 413 REQUEST_TOO_LARGE past 25 MB or a markdown document past 1 MiB."
}

func UploadBodyRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{
		UndeclaredKeyRefusal,
		{Condition: apicode.UploadInvalid, Code: apicode.InvalidArtifact},
		{Condition: apicode.UploadInputRefused, Code: apicode.ArtifactInput},
		{Condition: apicode.UploadKindMismatch, Code: apicode.ArtifactKindMismatch},
		{Condition: apicode.PreconditionMalformed, Code: apicode.InvalidPrecondition},
		FileStoreDownRefusal,
		{Condition: apicode.UploadTextNotUTF8, Code: apicode.InvalidUTF8},
	}, more...)
}

func DocumentUploadRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return DocumentContentRefusals(UploadBodyRefusals(append(more, DocumentLiveRefusal,
		apicode.Refusal{Condition: apicode.UploadTextHoldsNUL, Code: apicode.NULCharacter})...)...)
}

var V2ArtifactList = ListBoundsForAPI{}

type ArtifactV2 struct {
	ID                string                                 `json:"id"`
	IssueKey          *string                                `json:"issue_key"`
	Project           string                                 `json:"project"`
	SessionID         *string                                `json:"session_id"`
	RefKey            string                                 `json:"ref_key"`
	Slug              string                                 `json:"slug"`
	Name              string                                 `json:"name"`
	Kind              string                                 `json:"kind"`
	Primary           bool                                   `json:"primary"`
	Role              string                                 `json:"role,omitempty"`
	CreatedBy         model.Actor                            `json:"created_by"`
	CreatedAt         time.Time                              `json:"created_at"`
	Retired           bool                                   `json:"retired,omitempty"`
	DeletedAt         *time.Time                             `json:"deleted_at,omitempty"`
	DeletedBy         *model.Actor                           `json:"deleted_by,omitempty"`
	LatestVersion     *int                                   `json:"latest_version"`
	LatestVersionAt   *time.Time                             `json:"latest_version_at"`
	LatestVersionSize *int                                   `json:"latest_version_size"`
	VersionCount      int                                    `json:"version_count"`
	Approval          *displaymodel.ArtifactApprovalWithTree `json:"approval,omitempty"`
	Markdown          *string                                `json:"markdown,omitempty"`
	MarkdownTree      displaymodel.DisplayTree               `json:"markdown_tree,omitempty"`
	Token             *string                                `json:"token,omitempty"`
	DeleteCount       *int64                                 `json:"delete_count,omitempty"`
	Version           *int                                   `json:"version,omitempty"`
	Unsettled         *bool                                  `json:"unsettled"`
	Asks              []displaymodel.TextAskWithTrees        `json:"asks,omitzero"`
	Blocks            *[]model.ArtifactBlock                 `json:"blocks,omitempty"`
}

type ArtifactV2Include struct {
	text, blocks bool
}

func ArtifactIncludeOf(include []string) ArtifactV2Include {
	return ArtifactV2Include{text: slices.Contains(include, "text"), blocks: slices.Contains(include, "blocks")}
}

func NewArtifactV2(ctx context.Context, artifact model.Artifact, head ArtifactHead) ArtifactV2 {
	artifact = VisibleArtifactAttribution(ctx, artifact)
	row := ArtifactV2{
		ID: artifact.ID, IssueKey: artifact.IssueKey, Project: artifact.Project, SessionID: artifact.SessionID,
		RefKey: artifact.RefKey, Slug: artifact.Slug, Name: artifact.Name, Kind: artifact.Kind,
		Primary: artifact.Primary, Role: artifact.Role, CreatedBy: artifact.CreatedBy, CreatedAt: artifact.CreatedAt,
		Retired: artifact.Retired, DeletedAt: artifact.DeletedAt, DeletedBy: artifact.DeletedBy,
		LatestVersion: head.Number, LatestVersionAt: head.WrittenAt, LatestVersionSize: head.Size, VersionCount: head.Count,
	}
	row.Approval = ArtifactApprovalWithTree(artifact.Approval)
	return row
}

// ArtifactRowV2 is ArtifactRowsV2 for the one artifact that is the whole answer.
func (s *Server) ArtifactRowV2(ctx context.Context, r *http.Request, artifact model.Artifact, heads map[string]ArtifactHead, include ArtifactV2Include) (ArtifactV2, error) {
	rows, err := s.ArtifactRowsV2(ctx, r, []model.Artifact{artifact}, heads, include, func(int) string { return "" })
	if err != nil {
		return ArtifactV2{}, err
	}
	return rows[0], nil
}

// ArtifactRowsV2 reads artifacts as /api/v2 shows them. A read at a past time names what it leaves
// out of a row by the row's JSON pointer in the answer, which at gives.
func (s *Server) ArtifactRowsV2(ctx context.Context, r *http.Request, artifacts []model.Artifact, heads map[string]ArtifactHead, include ArtifactV2Include, at func(index int) string) ([]ArtifactV2, error) {
	rows := make([]ArtifactV2, len(artifacts))
	var textRows []int
	var ids, places []string
	if include.text {
		textRows = make([]int, 0, len(artifacts))
		ids = make([]string, 0, len(artifacts))
		places = make([]string, 0, len(artifacts))
	}
	for index := range artifacts {
		row := &rows[index]
		*row = NewArtifactV2(ctx, artifacts[index], heads[artifacts[index].ID])
		ApprovalAtTheCut(ctx, artifacts[index].Approval, at(index))
		if row.Kind != "doc" || row.DeletedAt != nil {
			continue
		}
		switch {
		case include.text:
			textRows = append(textRows, index)
			ids = append(ids, row.ID)
			places = append(places, at(index))
		case include.blocks:
			blocks, err := s.documentBlocks(ctx, row.ID, at(index)+"/blocks")
			if err != nil {
				return nil, unreadDocument(row.ID, err)
			}
			row.Blocks = textBlocks(blocks)
		}
	}
	if len(textRows) > 0 {
		// kept for one release: stored-ask-state
		texts, err := s.documentTexts(ctx, ids, places, include.blocks, !readsAsks(r))
		if err != nil {
			return nil, err
		}
		deletes, err := s.documentDeleteCounts(ctx, ids)
		if err != nil {
			return nil, err
		}
		for position, index := range textRows {
			row, text := &rows[index], &texts[position]
			row.Markdown, row.Token, row.Version, row.Unsettled, row.Blocks = &text.Markdown, &text.Token, text.Version, &text.Unsettled, text.Blocks
			row.Asks, row.DeleteCount = text.Asks, &deletes[position]
		}
	}
	reader := s.ReadDisplayTrees(ctx, texttrees.Wanted(r))
	for index := range rows {
		if approval := rows[index].Approval; approval != nil {
			reader.TextOf(&approval.ReasonTree, approval.Reason)
		}
		if rows[index].Markdown != nil {
			reader.Text(&rows[index].MarkdownTree, *rows[index].Markdown)
		}
		shapeTextAsks(reader, rows[index].Asks)
	}
	reader.Resolve()
	return rows, nil
}

// WriteArtifactRowsError answers err, a failure of ArtifactRowsV2. A document outside the Proof
// schema is answered with its count of deletes, which the upload that repairs it names.
func (s *Server) WriteArtifactRowsError(w http.ResponseWriter, r *http.Request, err error) {
	if unread, ok := errors.AsType[*outsideSchemaDocument](err); ok {
		s.writeOutsideSchemaText(w, r, unread.artifactID, unread.cause, func(err error) error { return err })
		return
	}
	s.WriteHandlerError(w, r, err)
}

type outsideSchemaDocument struct {
	artifactID string
	cause      *docs.OutsideSchemaError
}

func (e *outsideSchemaDocument) Error() string { return e.cause.Error() }

func (e *outsideSchemaDocument) Unwrap() error { return e.cause }

func unreadDocument(artifactID string, err error) error {
	if outside, ok := errors.AsType[*docs.OutsideSchemaError](err); ok {
		return &outsideSchemaDocument{artifactID: artifactID, cause: outside}
	}
	return err
}

type ArtifactList struct {
	conditions []string
	arguments  []any
	sort       QuerySort
}

func (list *ArtifactList) Argument(value any) string {
	list.arguments = append(list.arguments, value)
	return "$" + strconv.Itoa(len(list.arguments))
}

func (list *ArtifactList) Where(condition string) {
	list.conditions = append(list.conditions, condition)
}

func (list *ArtifactList) Sort(sort QuerySort) {
	list.sort = sort
}

const standingArtifact = "not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id)"

func (list *ArtifactList) Standing() {
	list.Where(standingArtifact)
}

func (list *ArtifactList) BySlugOrStanding(slug string) {
	if slug == "" {
		list.Standing()
		return
	}
	placeholder := list.Argument(slug)
	list.Where("(slug = " + placeholder + " or (kind = 'doc' and name = " + placeholder + " and " + standingArtifact + "))")
}

func (list *ArtifactList) Live() {
	list.Where("not exists (select 1 from artifact_deletions d where d.artifact_id = artifacts.id and d.deleted_at is not null)")
}

func (s *Server) AnswerArtifactList(w http.ResponseWriter, r *http.Request, list ArtifactList, query PageQuery, include []string) {
	ctx, pool := r.Context(), s.Deps.Store.Pool
	clause := strings.Join(list.conditions, " and ")
	var total int
	if err := pool.QueryRow(ctx, `select count(*) from artifacts where `+clause, list.arguments...).Scan(&total); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("count the artifacts: %w", err))
		return
	}
	direction := SqlDirection(list.sort)
	limit, offset := list.Argument(query.Limit), list.Argument(query.Offset)
	rows, err := pool.Query(ctx, `
		select `+docs.ArtifactColumns+`
		from artifacts`+docs.ArtifactDeletionJoin+` where `+clause+`
		order by created_at `+direction+`, id `+direction+` limit `+limit+` offset `+offset, list.arguments...)
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the artifacts: %w", err))
		return
	}
	artifacts, err := CollectArtifacts(rows)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	heads, err := LoadArtifactHeads(ctx, pool, ArtifactPointers(artifacts))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	items, err := s.ArtifactRowsV2(ctx, r, artifacts, heads, ArtifactIncludeOf(include), asof.ElementsOf("/items"))
	if err != nil {
		s.WriteArtifactRowsError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, NewPage(items, total, query))
}

func (s *Server) RequireArtifactV2(w http.ResponseWriter, r *http.Request, id string) bool {
	if _, err := LoadLiveArtifactRowByID(r.Context(), s.Deps.Store.Pool, id); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}

func (s *Server) UploadArtifactV2(w http.ResponseWriter, r *http.Request, target ArtifactTarget) {
	var body JsonArtifactUpload
	if agent, ok := V2BodyArm(r).(JsonAgentArtifactUpload); ok {
		body = agent.upload()
	} else {
		body = V2Body[JsonArtifactUpload](r)
	}
	apiform.WarnLoneCR(r.Context(), "name", body.Name)
	var input artifactUploadInput
	var err error
	if mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mediaType == "multipart/form-data" {
		input, err = formUploadInput(body, v2Upload(r))
	} else {
		input, err = jsonUploadInput(body)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.storeUpload(w, r, input, target, s.answerUploadV2(r))
}

func (s *Server) answerUploadV2(r *http.Request) uploadAnswer {
	return func(ctx context.Context, tx Queryer, stored model.Artifact, version model.Version) (any, error) {
		artifact, err := LoadArtifactRowByID(ctx, tx, stored.ID)
		if err != nil {
			return nil, err
		}
		return s.uploadRowV2(ctx, tx, r, artifact, version)
	}
}

func (s *Server) ReplayedUploadV2(ctx context.Context, r *http.Request, point uploadRecovery) (any, error) {
	pool := s.Deps.Store.Pool
	artifact, err := LoadArtifactRowByID(ctx, pool, point.ArtifactID)
	if err != nil {
		return nil, err
	}
	version, err := loadVersionRow(ctx, pool, artifact, point.Version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, Errorf(apicode.VersionNotFound, "%s has no version %d", artifact.Name, point.Version)
	}
	if err != nil {
		return nil, err
	}
	return s.uploadRowV2(ctx, pool, r, artifact, version)
}

func (s *Server) uploadRowV2(ctx context.Context, q Queryer, r *http.Request, artifact model.Artifact, version model.Version) (any, error) {
	heads, err := LoadArtifactHeads(ctx, q, []*model.Artifact{&artifact})
	if err != nil {
		return nil, err
	}
	row, err := s.ArtifactRowV2(ctx, r, artifact, heads, ArtifactV2Include{})
	if err != nil {
		return nil, err
	}
	return ArtifactUploadV2{Artifact: row, Version: version}, nil
}

type ArtifactUploadV2 struct {
	Artifact ArtifactV2    `json:"artifact"`
	Version  model.Version `json:"version"`
}

func formUploadInput(body JsonArtifactUpload, file *UploadFile) (artifactUploadInput, error) {
	switch {
	case body.Primary != nil:
		return artifactUploadInput{}, Errorf(apicode.ArtifactInput, "primary is fixed at issue creation")
	case body.Content != nil:
		return artifactUploadInput{}, Errorf(apicode.ArtifactInput, "provide either a file or inline JSON content")
	case file == nil:
		return artifactUploadInput{}, Errorf(apicode.InvalidArtifact, "artifact file is required")
	}
	name := strings.TrimSpace(body.Name)
	return artifactUploadInput{
		name:         name,
		content:      file.Content,
		precondition: body.Precondition,
		deleteCount:  body.DeleteCount,
		contentType:  uploadContentType(file.ContentType, name),
		summary:      strings.TrimSpace(body.Summary),
		Supplied:     body.Actor,
		file:         true,
		filePicker:   file.FilePicker,
	}, nil
}

func V2DocumentIDs() *IdRoute {
	return &IdRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound}
}
