package issues

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/cistore"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type issueVerificationV2 struct {
	Repo           string `json:"repo"`
	Number         int    `json:"number"`
	SHA            string `json:"sha"`
	VerifiedRev    string `json:"verified_rev,omitempty"`
	VerifiedStream string `json:"verified_stream,omitempty"`
	Overflowed     bool   `json:"overflowed,omitempty"`
}

// IssueSnapshotPartsText says what each part of IssueSnapshotParts answers.
const IssueSnapshotPartsText = " include= also answers the parts below, each to every caller who reads the issue, except that " +
	"pull_requests and verification are left out for a member who is limited to some projects, and for an agent or a daemon that " +
	"acts for one. " +
	"Their rows and the caller's access come from one snapshot, each list is whole, and a part that cannot be read fails the request. " +
	"The verdicts of the checks in close are read just before that snapshot, as the close itself reads them, and again only where an " +
	"input that they compare has changed. The text of the spec in coverage is read before it too, and again where the issue has another " +
	"spec by then. " +
	"pull_requests is every pull request that Dispatch credits to the issue, closed ones too, as {repo, number, state}, by repository and " +
	"number, [] when it credits none; an external link alone credits none. " +
	"verification is a row for each of those pull requests, in the same order, as {repo, number, sha, verified_rev, verified_stream, overflowed}: sha " +
	"is its head, and the other two are the stamps of that head in the listener's CI record as exact base-10 strings, \"0\" each for a " +
	"head that is not verified. Both are left out where the record holds no such head, and where that record is not of the issue's " +
	"effective repository (its own, its nearest ancestor's or its project's default): the record of a pull request that Dispatch learned " +
	"of through a fork is the fork's. They are left out too, and overflowed is true, where the record of the head outgrew what the " +
	"listener keeps. Any other record that cannot be read is 500 INTERNAL, never a row with no stamp. " +
	"coverage is {issue, spec_artifact_id, has_plan, requirements, gaps}: requirements lists each requirement block of the issue's spec in " +
	"the document's order, with its reference, its words, its state, and how many check and plan_task blocks name it in serves, counted in " +
	"the documents of the issue and of the issues under it that the caller sees. gaps says what each requirement lacks, a plan task only " +
	"once the issue has a plan, and is `" + documentkit.NoRequirementsGap + "` alone for an issue whose spec marks none or that has no spec " +
	"(spec_artifact_id \"\"). index_owed stands beside them while the block index is behind a document that they count. " +
	"collaborators is {people, agents, legion_registry}: each person and each agent session that took part in the issue, each once, with " +
	"reasons (assignee, claimed, posted, answered) and last_at. An agent session that the caller sees and that holds or held a role of the " +
	"issue has legion. title is null for an agent that the caller cannot see. " +
	"close says what blocks the issue's verified close now (POST /api/v2/issues/{key}/close) and how it closed, as " + closeMembersText +
	"close_verification=all|<result id> adds verification to close, and is 400 INVALID_INPUT without include=close: for an open issue with " +
	"a delivered merge, verification is {deliveries}, where all lists every delivery and the id of a recorded result lists those whose " +
	"merge that result tested. The id of a result that tested none of them gives deliveries [], and so does an id that no result has. " +
	"close reads the issue's Verification document and can read a selected plan, and coverage reads the issue's spec. Where the text that a " +
	"part reads is no valid document, a block pointer that breaks a rule included, the request is 409 DOC_SCHEMA, with delete_count where " +
	"that text is the issue's own Verification document or spec. For a stored plan the refusal names the plan's issue and version only to " +
	"a caller who sees that issue. A selected plan version that is not there is 404 VERSION_NOT_FOUND."

// IssueSnapshotParts names the parts of the /api/v2 read of one issue that it reads in one snapshot with the
// caller's access.
type IssueSnapshotParts struct {
	Verification      bool   `json:"-" dispatch:"private"`
	Coverage          bool   `json:"-" dispatch:"private"`
	Collaborators     bool   `json:"-" dispatch:"private"`
	PullRequests      bool   `json:"-" dispatch:"private"`
	Close             bool   `json:"-" dispatch:"private"`
	CloseVerification string `json:"-" dispatch:"private"`
}

// SnapshotParts are the parts that the query asks for.
func (query IssueReadV2Query) SnapshotParts() IssueSnapshotParts {
	wants := func(member string) bool { return slices.Contains(query.Include, member) }
	return IssueSnapshotParts{
		Verification: wants("verification"), Coverage: wants("coverage"), Collaborators: wants("collaborators"),
		PullRequests: wants("pull_requests"), Close: wants("close"), CloseVerification: query.CloseVerification,
	}
}

// Any says whether the query asks for a part.
func (parts IssueSnapshotParts) Any() bool {
	return parts.ComparesChecks() || parts.Verification || parts.Coverage || parts.Collaborators || parts.PullRequests
}

// ComparesChecks says whether a part compares the results of the issue's checks, which takes the read bound
// of the reads that do.
func (parts IssueSnapshotParts) ComparesChecks() bool { return parts.Close }

// Refusal is why the parts cannot be read as asked, or nil. It reads nothing.
func (parts IssueSnapshotParts) Refusal() error {
	if parts.CloseVerification != "" && !parts.Close {
		return core.Errorf(apicode.InvalidInput, "close_verification requires include=close")
	}
	return nil
}

// IssuePartsReader is who reads the parts of one issue, and where the display trees of their texts go.
type IssuePartsReader struct {
	Actor model.Actor       `json:"-" dispatch:"private"`
	Trees *texttrees.Reader `json:"-" dispatch:"private"`
}

// ReadSnapshotParts fills the parts of answer. Their rows and the caller's access come from one snapshot. What
// GitHub, the document service and the CI records give is read outside it, and again where the spec or an
// input of the close's checks is not the snapshot's. It refuses an issue that the caller no longer sees as a
// missing one, whatever else failed.
func (s *Server) ReadSnapshotParts(ctx context.Context, by IssuePartsReader, parts IssueSnapshotParts, answer *IssueReadV2) error {
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	read := issuePartsRead{IssuePartsReader: by, server: s, parts: parts, key: answer.Key, answer: answer}
	if _, atCut := asof.CutFrom(ctx); atCut {
		return finalDocumentError(pool.InSnapshot(ctx, func(tx pgx.Tx) error { return read.atTheCut(ctx, tx) }))
	}
	for range issuekit.CloseCheckAttempts {
		unread := read.outsideTheSnapshot(ctx, pool)
		err := pool.InSnapshot(ctx, func(tx pgx.Tx) error {
			ctx, err := apiaccess.SeenIssueV2(ctx, tx, core.StepPath{"key": read.key})
			if err != nil {
				return err
			}
			if unread != nil && read.parts.Coverage {
				if _, err := read.spec.Coverage(ctx, tx, read.Actor); errors.Is(err, core.ErrStaleCloseChecks) {
					return err
				}
			}
			if unread != nil {
				return unread
			}
			return read.inSnapshot(ctx, tx)
		})
		if errors.Is(err, core.ErrStaleCloseChecks) {
			continue
		}
		if err == nil {
			err = read.pullRequestParts(ctx)
		}
		return finalDocumentError(err)
	}
	if !parts.Close {
		return core.Errorf(apicode.IssueChecksChanged, "The coverage of %s was not read: the issue's spec changed each time that Dispatch "+
			"read the requirements in it. Send the read again.", answer.Key)
	}
	return issuekit.CloseCheckInputsChanged(answer.Key)
}

func finalDocumentError(err error) error {
	if words, told := checkkit.StoredPlanWords(err); told {
		if errors.Is(err, pgx.ErrNoRows) {
			return core.Errorf(apicode.VersionNotFound, "A plan that the checks of this issue rest on has no text at its selected version. %s", words)
		}
		switch code, _ := docs.RefusalCode(storedDocumentError(err)); code {
		case apicode.DocSchema:
			return core.Errorf(apicode.DocSchema, "A document that the checks of this issue rest on is no valid document. %s", words)
		case apicode.DocNewerContent:
			return core.Errorf(apicode.DocNewerContent, "A document that the checks of this issue rest on cannot be read yet. %s", words)
		}
		return err
	}
	if read, ok := errors.AsType[*core.DocumentReadError](err); ok {
		return core.UnreadDocument(read.ArtifactID, storedDocumentError(read.Cause))
	}
	return err
}

func storedDocumentError(err error) error {
	cause := docs.StoredTextError(err)
	if errors.Is(cause, pmdoc.ErrBlockPointer) && !errors.Is(cause, docs.ErrDocSchema) && !errors.Is(cause, docs.ErrDocNewerContent) {
		return &docs.OutsideSchemaError{Cause: cause}
	}
	return cause
}

type issuePartsRead struct {
	IssuePartsReader
	server     *Server
	parts      IssueSnapshotParts
	key        string
	showsPulls bool
	answer     *IssueReadV2
	spec       documentkit.SpecRequirements
	closeIn    closeStateRead
	repository *string
	credited   []creditedPullRequest
}

func (read *issuePartsRead) outsideTheSnapshot(ctx context.Context, pool *store.Pool) error {
	var err error
	if read.parts.Coverage {
		if read.spec, err = documentkit.Of(read.server.Server).ReadSpecRequirements(ctx, pool, read.key, read.Trees); err != nil {
			return err
		}
	}
	if read.parts.Close {
		read.closeIn, err = read.server.readCloseChecks(ctx, read.key, read.parts.CloseVerification)
	}
	return err
}

func (read *issuePartsRead) inSnapshot(ctx context.Context, tx pgx.Tx) error {
	viewer, _ := core.ViewerFrom(ctx)
	read.showsPulls = core.FullMemberRefusal("", viewer) == nil
	for _, part := range []struct {
		asked bool
		read  func(context.Context, pgx.Tx) error
	}{
		{read.showsPulls && (read.parts.PullRequests || read.parts.Verification), read.pullRequests},
		{read.parts.Collaborators, read.collaborators},
		{read.parts.Coverage, read.coverage},
		{read.parts.Close, read.closeState},
	} {
		if !part.asked {
			continue
		}
		if err := part.read(ctx, tx); err != nil {
			return err
		}
	}
	return nil
}

func (read *issuePartsRead) atTheCut(ctx context.Context, tx pgx.Tx) error {
	ctx, err := apiaccess.SeenIssueV2(ctx, tx, core.StepPath{"key": read.key})
	if err != nil {
		return err
	}
	if read.parts.PullRequests {
		asof.LeaveOut(ctx, "/pull_requests")
	}
	if read.parts.Verification {
		asof.LeaveOut(ctx, "/verification")
	}
	if read.parts.Collaborators {
		asof.LeaveOut(ctx, "/collaborators/agents")
		if err := read.collaborators(ctx, tx); err != nil {
			return err
		}
	}
	if read.parts.Coverage {
		coverage, err := documentkit.Of(read.server.Server).CoverageAtTheCut(ctx, tx, read.key, "/coverage", read.Trees)
		if err != nil {
			return err
		}
		read.answer.Coverage = &coverage
	}
	if !read.parts.Close {
		return nil
	}
	state, _, err := closeStateOf(ctx, tx, read.key, core.CloseSight(ctx))
	if err != nil {
		return err
	}
	read.answer.Close = &state
	asof.LeaveOut(ctx, "/close/request")
	if state.State == closeStateOpen {
		asof.LeaveOut(ctx, "/close/blockers")
	}
	return nil
}

func (read *issuePartsRead) coverage(ctx context.Context, tx pgx.Tx) error {
	coverage, err := read.spec.Coverage(ctx, tx, read.Actor)
	read.answer.Coverage = &coverage
	return err
}

func (read *issuePartsRead) collaborators(ctx context.Context, tx pgx.Tx) error {
	part, err := issuekit.Of(read.server.Server).CollaboratorsPart(ctx, tx, read.key)
	read.answer.Collaborators = &part
	return err
}

func (read *issuePartsRead) closeState(ctx context.Context, tx pgx.Tx) error {
	state, err := read.closeIn(ctx, tx, core.CloseSight(ctx))
	read.answer.Close = &state
	return err
}

type creditedPullRequest struct {
	issuePullRequestV2
	headSHA, recordRepo string
}

const creditedPullRequestHeads = `
		select h.repo, h.number, h.state, h.head_sha, ` + delivery.CIRecordRepo + creditedPullRequests + `
		order by lower(h.repo), h.number`

func (read *issuePartsRead) pullRequests(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, creditedPullRequestHeads, read.key)
	if err != nil {
		return fmt.Errorf("query the pull requests of %s: %w", read.key, err)
	}
	read.credited, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (creditedPullRequest, error) {
		var pull creditedPullRequest
		err := row.Scan(&pull.Repo, &pull.Number, &pull.State, &pull.headSHA, &pull.recordRepo)
		return pull, err
	})
	if err != nil {
		return fmt.Errorf("read the pull requests of %s: %w", read.key, err)
	}
	if read.parts.Verification && len(read.credited) != 0 {
		read.repository, err = refs.IssueRepository(ctx, tx, read.key)
	}
	return err
}

func (read *issuePartsRead) pullRequestParts(ctx context.Context) error {
	if !read.showsPulls {
		return nil
	}
	if read.parts.PullRequests {
		pulls := make([]issuePullRequestV2, len(read.credited))
		for index, pull := range read.credited {
			pulls[index] = pull.issuePullRequestV2
		}
		read.answer.PullRequests = &pulls
	}
	if read.parts.Verification {
		return read.stamps(ctx)
	}
	return nil
}

func (read *issuePartsRead) stamps(ctx context.Context) error {
	rows := make([]issueVerificationV2, len(read.credited))
	read.answer.Verification = &rows
	for index, pull := range read.credited {
		rows[index] = issueVerificationV2{Repo: pull.Repo, Number: pull.Number, SHA: pull.headSHA}
		if !commitid.Valid(pull.headSHA) {
			continue
		}
		verification, _, err := checkkit.ReadCIVerification(ctx, read.server.Deps.CIStamps, read.repository, pull.recordRepo, int64(pull.Number), pull.headSHA)
		rows[index].Overflowed = errors.Is(err, cistore.ErrRecordOverflowed)
		if err != nil && !rows[index].Overflowed {
			return fmt.Errorf("read the CI verification of %s#%d: %w", pull.Repo, pull.Number, err)
		}
		rows[index].VerifiedRev, rows[index].VerifiedStream = verification.VerifiedRev, verification.VerifiedStream
	}
	return nil
}
