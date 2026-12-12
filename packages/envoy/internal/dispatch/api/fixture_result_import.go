package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

// fixtureResultInput is a historical row, not an ordinary result recording request. Its check
// names the already imported document; its observed text and optional negative control and
// retraction reason name source bytes, never caller-derived target text.
type fixtureResultInput struct {
	IssueKey                    string                   `json:"issue_key" required:"true"`
	CheckIssueKey               string                   `json:"check_issue_key"`
	CheckArtifactID             string                   `json:"check_artifact_id" required:"true"`
	CheckBlockID                string                   `json:"check_block_id" required:"true"`
	ID                          string                   `json:"id" required:"true"`
	SourceID                    string                   `json:"source_id" required:"true"`
	SourceObserved              *string                  `json:"source_observed" required:"true"`
	SourceSHA256                string                   `json:"source_sha256" required:"true"`
	SourceNegativeControl       *string                  `json:"source_negative_control"`
	SourceNegativeControlSHA256 string                   `json:"source_negative_control_sha256"`
	Surface                     string                   `json:"surface"`
	Run                         string                   `json:"run"`
	Verdict                     string                   `json:"verdict" required:"true"`
	CommitSHA                   string                   `json:"commit_sha" required:"true"`
	Failed                      int                      `json:"failed"`
	Skipped                     int                      `json:"skipped"`
	Excluded                    int                      `json:"excluded"`
	Role                        string                   `json:"role"`
	Screenshots                 []string                 `json:"screenshots"`
	Session                     string                   `json:"session"`
	Actor                       model.Actor              `json:"actor" required:"true"`
	CreatedAt                   time.Time                `json:"created_at" required:"true"`
	CheckVersion                int                      `json:"check_version" required:"true"`
	CheckSHA256                 string                   `json:"check_sha256" required:"true"`
	Retraction                  *fixtureResultRetraction `json:"retraction"`
	IDs                         []fixtureImportIdentity  `json:"ids" required:"true"`
}

type fixtureResultRetraction struct {
	Reason       *string     `json:"reason"`
	SourceReason *string     `json:"source_reason"`
	SourceSHA256 string      `json:"source_sha256" required:"true"`
	Actor        model.Actor `json:"actor" required:"true"`
	Session      string      `json:"session"`
	CreatedAt    time.Time   `json:"created_at" required:"true"`
}

// Give the fixture response its own schema name rather than introducing a model.* component
// that can shadow a hand-written contracts export. The ordinary recorder uses displaymodel too.
type fixtureResultSummary displaymodel.CheckResult

type fixtureResultReceipt struct {
	SourceID            string                   `json:"source_id"`
	ID                  string                   `json:"id"`
	Result              fixtureResultSummary     `json:"result"`
	Allocated           []string                 `json:"allocated"`
	Created             []string                 `json:"created"`
	AllocatedNotCreated []string                 `json:"allocated_not_created"`
	SourceSHA256        string                   `json:"source_sha256"`
	StoredSHA256        string                   `json:"stored_sha256"`
	Unresolved          []docs.ImportedReference `json:"unresolved"`
	Protected           []docs.ImportedReference `json:"protected"`
}

type fixtureResultWrite struct {
	Result       displaymodel.CheckResult
	Retraction   *model.CheckResultRetraction
	SourceID     string
	SourceSHA256 string
	Allocated    []string
	Unresolved   []docs.ImportedReference
}

func (s *server) importResultFixture(w http.ResponseWriter, r *http.Request) {
	if !s.requireFixtureHooks(w, r) {
		return
	}
	var input fixtureResultInput
	if err := decodeFixtureJSON(r, &input, maxJSONRequestBytes, errJSONTooLarge); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	fixture, err := input.request(s.deps.Origins)
	if err == nil {
		err = s.writeFixtureResult(r.Context(), &fixture)
	}
	if err != nil {
		s.writeFixtureImportError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, fixture.receipt())
}

func (input fixtureResultInput) request(origins text.Origins) (fixtureResultWrite, error) {
	var fixture fixtureResultWrite
	if strings.TrimSpace(input.IssueKey) == "" || strings.TrimSpace(input.CheckBlockID) == "" {
		return fixture, errorf(apicode.ArtifactInput, "a result import names issue_key and check_block_id")
	}
	id, err := importedUUID("id", input.ID)
	if err != nil {
		return fixture, err
	}
	source, err := importedUUID("source_id", input.SourceID)
	if err != nil {
		return fixture, err
	}
	artifact, err := importedUUID("check_artifact_id", input.CheckArtifactID)
	if err != nil {
		return fixture, err
	}
	actor, err := validateFixtureActor("actor", input.Actor)
	if err != nil {
		return fixture, err
	}
	if err := validateFixtureTime("created_at", input.CreatedAt); err != nil {
		return fixture, err
	}
	if input.CheckVersion < 1 || !fitsIntegerColumn(input.CheckVersion) || !isSHA256Hex(input.CheckSHA256) {
		return fixture, errorf(apicode.ArtifactInput, "a result names a positive check_version and its 64-hex-digit check_sha256")
	}
	preassigned, err := readPreassignedMap(input.IDs)
	if err != nil {
		return fixture, err
	}
	if preassigned.targets["result/"+source] != id {
		return fixture, errorf(apicode.ArtifactInput, "id must be the preassigned map's target for result source_id")
	}
	// Verify every source field before deriving any mapped reference, including the retraction.
	if err := verifyFixtureResultText("source_observed", input.SourceObserved, input.SourceSHA256); err != nil {
		return fixture, err
	}
	if input.SourceNegativeControl != nil || input.SourceNegativeControlSHA256 != "" {
		if err := verifyFixtureResultText("source_negative_control", input.SourceNegativeControl, input.SourceNegativeControlSHA256); err != nil {
			return fixture, err
		}
	}
	var retractionSource *string
	if row := input.Retraction; row != nil {
		if (row.Reason == nil) == (row.SourceReason == nil) {
			return fixture, errorf(apicode.ArtifactInput, "retraction names exactly one of reason and source_reason")
		}
		retractionSource = row.SourceReason
		if retractionSource == nil {
			retractionSource = row.Reason
		}
		if err := verifyFixtureResultText("retraction.source_reason", retractionSource, row.SourceSHA256); err != nil {
			return fixture, err
		}
		by, err := validateFixtureActor("retraction.actor", row.Actor)
		if err != nil {
			return fixture, err
		}
		if err := validateFixtureTime("retraction.created_at", row.CreatedAt); err != nil {
			return fixture, err
		}
		if row.CreatedAt.Before(input.CreatedAt) || strings.TrimSpace(*retractionSource) == "" {
			return fixture, errorf(apicode.ArtifactInput, "a retraction names a nonempty reason and cannot predate its result")
		}
		fixture.Retraction = &model.CheckResultRetraction{
			ResultID: id, Actor: by, Session: row.Session, CreatedAt: row.CreatedAt.UTC(),
		}
	}
	derive := func(source, digest string) (string, error) {
		body, unresolved, err := docs.DeriveFixtureItemBody(source, strings.ToLower(digest), preassigned.identities, origins)
		fixture.Unresolved = append(fixture.Unresolved, unresolved...)
		return body, err
	}
	observed, err := derive(*input.SourceObserved, input.SourceSHA256)
	if err != nil {
		return fixture, err
	}
	var negativeControl string
	if input.SourceNegativeControl != nil {
		negativeControl, err = derive(*input.SourceNegativeControl, input.SourceNegativeControlSHA256)
		if err != nil {
			return fixture, err
		}
	}
	if fixture.Retraction != nil {
		fixture.Retraction.Reason, err = derive(*retractionSource, input.Retraction.SourceSHA256)
		if err != nil {
			return fixture, err
		}
		fixture.Retraction.Reason = strings.TrimSpace(pmdoc.LineFeeds(fixture.Retraction.Reason))
	}
	fixture.Result = displaymodel.CheckResult{
		ID: id, IssueKey: input.IssueKey, CheckIssueKey: input.CheckIssueKey,
		CheckArtifactID: artifact, CheckBlockID: input.CheckBlockID,
		CheckVersion: input.CheckVersion, CheckSHA256: input.CheckSHA256,
		Role: input.Role, Surface: pmdoc.LineFeeds(input.Surface), Run: pmdoc.LineFeeds(input.Run), Observed: pmdoc.LineFeeds(observed),
		CommitSHA: input.CommitSHA, NegativeControl: pmdoc.LineFeeds(negativeControl), Failed: input.Failed,
		Skipped: input.Skipped, Excluded: input.Excluded, Verdict: input.Verdict,
		Screenshots: nonNilStrings(input.Screenshots), Session: input.Session, Actor: actor,
		CreatedAt: input.CreatedAt.UTC(),
	}
	fixture.SourceID, fixture.SourceSHA256 = source, strings.ToLower(input.SourceSHA256)
	fixture.Allocated = preassigned.allocated
	return fixture, nil
}

func verifyFixtureResultText(field string, source *string, digest string) error {
	digest = strings.ToLower(digest)
	if source == nil || !isSHA256Hex(digest) {
		return errorf(apicode.ArtifactInput, "%s names its source bytes and fixed SHA-256 digest (64 hex digits)", field)
	}
	if got := itemblocks.BodySHA256(*source); got != digest {
		return errorf(apicode.ArtifactInput, "%s source SHA-256 is %s, not %s", field, got, digest)
	}
	return nil
}

// writeFixtureResult writes only events and result rows. Current role holders, GitHub commits,
// issue status and screenshot availability cannot replace facts of a historical source row.
// A CI-proved check is still refused: accepting it would make settlement repair the document.
func (s *server) writeFixtureResult(ctx context.Context, fixture *fixtureResultWrite) error {
	result := &fixture.Result
	// A live document read can wait on a cold room; keep it outside the transaction and
	// owner locks, while preserving the indexed identity checks' error precedence below.
	attributes, attributesErr := s.checkBlockAttributes(ctx, result.CheckArtifactID, result.CheckBlockID)
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var checkIssue string
	if err := tx.QueryRow(ctx, `select issue_key from artifacts where id = $1::uuid and issue_key is not null`, result.CheckArtifactID).Scan(&checkIssue); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return unknownCheck(result.CheckBlockID)
		}
		return err
	}
	if result.CheckIssueKey == "" {
		result.CheckIssueKey = checkIssue
	}
	if _, err := lockIssueOwners(ctx, tx, result.IssueKey, result.CheckIssueKey); err != nil {
		return err
	}
	var taken bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from check_results where id = $1::uuid)`, result.ID).Scan(&taken); err != nil {
		return err
	}
	if taken {
		return errorf(apicode.ArtifactInput, "the result's mapped id already exists")
	}
	if _, _, err := issuesOpenForResult(ctx, tx, result.IssueKey, result.CheckIssueKey); err != nil {
		return err
	}
	// Re-read ownership after the locks, before accepting an explicitly named check issue.
	var owns bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from artifacts where id = $1::uuid and issue_key = $2)`, result.CheckArtifactID, result.CheckIssueKey).Scan(&owns); err != nil {
		return err
	}
	if !owns {
		return unknownCheck(result.CheckBlockID)
	}
	check := checkBlockRef{IssueKey: result.CheckIssueKey, ArtifactID: result.CheckArtifactID, BlockID: result.CheckBlockID}
	indexed, err := indexedCheckBlock(ctx, tx, check, result.CheckBlockID)
	if err != nil {
		return err
	}
	if attributesErr != nil {
		return attributesErr
	}
	if err := refuseCheckProvedByCI(ctx, tx, resolvedCheck{checkBlockRef: check, checkResolution: checkResolution{indexedCheck: indexed, Attributes: attributes}}); err != nil {
		return err
	}
	input := checkResultInput{
		Check: result.CheckBlockID, Verdict: result.Verdict, Commit: result.CommitSHA,
		Failed: result.Failed, Skipped: result.Skipped, Excluded: result.Excluded,
	}
	if err := input.refusal(); err != nil {
		return err
	}
	if result.Role != "" && !legionclaim.IsRole(result.Role) {
		return errorf(apicode.ResultInput, "role %q is not a result role", result.Role)
	}
	result.CheckSubject, result.CheckProgram = attributes.Subject, attributes.Program
	actorJSON, err := encodeJSON(result.Actor)
	if err != nil {
		return err
	}
	event, err := s.appendEvent(ctx, tx, fixtureEvent(issueOwner(check.IssueKey).event("result.recorded", result.Actor, model.CheckResultEventPayload{
		ResultID: result.ID, Issue: result.IssueKey, CheckIssue: check.IssueKey,
		CheckArtifactID: check.ArtifactID, CheckBlockID: check.BlockID, CheckVersion: result.CheckVersion,
		When: attributes.When, Verdict: result.Verdict, Role: result.Role, CommitSHA: result.CommitSHA,
	})))
	if err != nil {
		return err
	}
	seq := int64(event.Seq)
	result.EventSeq = &seq
	_, err = tx.Exec(ctx, `
		insert into check_results (
			id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
			check_sha256, role, surface, run, observed, commit_sha, negative_control,
			failed, skipped, excluded, verdict, screenshots, session, actor, event_seq,
			check_subject, check_program, created_at
		) values ($1::uuid, $2, $3, $4::uuid, $5, $6, $7, $8, $9, $10, $11, $12, $13,
		          $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24)
	`, result.ID, result.IssueKey, result.CheckIssueKey, result.CheckArtifactID, result.CheckBlockID,
		result.CheckVersion, result.CheckSHA256, result.Role, result.Surface, result.Run, result.Observed,
		result.CommitSHA, result.NegativeControl, result.Failed, result.Skipped, result.Excluded,
		result.Verdict, result.Screenshots, result.Session, actorJSON, result.EventSeq,
		result.CheckSubject, result.CheckProgram, result.CreatedAt)
	if err != nil {
		var collision *pgconn.PgError
		if errors.As(err, &collision) && collision.Code == "23505" {
			return errorf(apicode.ArtifactInput, "the result's mapped id already exists")
		}
		return err
	}
	if retraction := fixture.Retraction; retraction != nil {
		event, err := s.appendEvent(ctx, tx, fixtureEvent(issueOwner(check.IssueKey).event("result.retracted", retraction.Actor, model.CheckResultRetractedEventPayload{
			ResultID: result.ID, Issue: result.IssueKey, CheckIssue: check.IssueKey,
			CheckBlockID: check.BlockID, CommitSHA: result.CommitSHA, Reason: retraction.Reason,
		})))
		if err != nil {
			return err
		}
		seq := int64(event.Seq)
		retraction.EventSeq = &seq
		by, err := encodeJSON(retraction.Actor)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into check_result_retractions (result_id, reason, session, actor, created_at, event_seq)
			values ($1::uuid, $2, $3, $4, $5, $6)
		`, result.ID, retraction.Reason, retraction.Session, by, retraction.CreatedAt, retraction.EventSeq); err != nil {
			return err
		}
		result.Retracted = &model.CheckResultRetracted{Reason: retraction.Reason, Actor: retraction.Actor, CreatedAt: retraction.CreatedAt}
	}
	return tx.Commit(ctx)
}

func (fixture *fixtureResultWrite) receipt() fixtureResultReceipt {
	return fixtureResultReceipt{
		SourceID: fixture.SourceID, ID: fixture.Result.ID, Result: fixtureResultSummary(fixture.Result),
		Allocated: fixture.Allocated, Created: []string{fixture.Result.ID}, AllocatedNotCreated: allocatedNotCreated(fixture.Allocated, fixture.Result.ID),
		SourceSHA256: fixture.SourceSHA256, StoredSHA256: itemblocks.BodySHA256(fixture.Result.Observed),
		Unresolved: fixtureList(fixture.Unresolved), Protected: []docs.ImportedReference{},
	}
}
