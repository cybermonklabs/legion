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

// ArtifactNameTakenRefusal refuses a name that artifact, another of the same owner, already holds.
func ArtifactNameTakenRefusal(name string, artifact model.Artifact) error {
	return Errorf(apicode.ArtifactNameTaken,
		"%q names artifact %s (%s) of this owner; a document's name is its own here: give it another name",
		name, artifact.Slug, artifact.Name)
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
	return counts, nil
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
