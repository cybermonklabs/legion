package issues

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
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
}

// IssueSnapshotPartsText says what each part of IssueSnapshotParts answers.
const IssueSnapshotPartsText = " include= also answers the parts below, each to every caller who reads the issue, except that " +
	"pull_requests and verification are left out for a member who is limited to some projects, and for an agent or a daemon that " +
	"acts for one. " +
	"Their rows and the caller's access come from one snapshot, each list is whole, and a part that cannot be read fails the request. " +
	"pull_requests is every pull request that Dispatch credits to the issue, closed ones too, as {repo, number, state}, by repository and " +
	"number, [] when it credits none; an external link alone credits none. " +
	"verification is a row for each of those pull requests, in the same order, as {repo, number, sha, verified_rev, verified_stream}: sha " +
	"is its head, and the other two are the stamps of that head in the listener's CI record as exact base-10 strings, \"0\" each for a " +
	"head that is not verified. Both are left out where the record holds no such head, and where the pull request is not of the issue's " +
	"effective repository (its own, its nearest ancestor's or its project's default). A record that cannot be read is 500 INTERNAL, never " +
	"a row with no stamp. " +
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

// IssuePartsReader is who reads the parts of one issue, where the display trees of their texts go, and the
// read of the collaborators, which a package beside this one holds.
type IssuePartsReader struct {
	Actor             model.Actor                                                                          `json:"-" dispatch:"private"`
	Trees             *texttrees.Reader                                                                    `json:"-" dispatch:"private"`
	ReadCollaborators func(context.Context, core.Queryer, string) (issuekit.IssueCollaboratorsPart, error) `json:"-" dispatch:"private"`
}

// ReadSnapshotParts fills the parts of answer. Their rows and the caller's access come from one snapshot. What
// GitHub, the document service and the CI records give is read outside it, and again where an input of the
// close's checks is not the snapshot's. It refuses an issue that the caller no longer sees as a missing one,
// whatever else failed.
func (s *Server) ReadSnapshotParts(ctx context.Context, by IssuePartsReader, parts IssueSnapshotParts, answer *IssueReadV2) error {
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	_, atCut := asof.CutFrom(ctx)
	read := issuePartsRead{IssuePartsReader: by, server: s, parts: parts, key: answer.Key, atCut: atCut, answer: answer}
	unreadSpec := read.specText(ctx, pool)
	for range issuekit.CloseCheckAttempts {
		unread := unreadSpec
		if unread == nil {
			unread = read.closeChecks(ctx)
		}
		err := pool.InSnapshot(ctx, func(tx pgx.Tx) error {
			ctx, err := apiaccess.SeenIssueV2(ctx, tx, core.StepPath{"key": read.key})
			if err != nil {
				return err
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
			err = read.afterSnapshot(ctx)
		}
		return finalDocumentError(err)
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
	atCut      bool
	showsPulls bool
	answer     *IssueReadV2
	spec       documentkit.SpecRequirements
	closeIn    closeStateRead
	repository *string
	credited   []creditedPullRequest
}

func (read *issuePartsRead) specText(ctx context.Context, pool *store.Pool) error {
	if !read.parts.Coverage || read.atCut {
		return nil
	}
	var err error
	read.spec, err = documentkit.Of(read.server.Server).ReadSpecRequirements(ctx, pool, read.key, read.Trees)
	return err
}

func (read *issuePartsRead) closeChecks(ctx context.Context) error {
	if !read.parts.Close || read.atCut {
		return nil
	}
	var err error
	read.closeIn, err = read.server.readCloseChecks(ctx, read.key, read.parts.CloseVerification)
	return err
}

func (read *issuePartsRead) inSnapshot(ctx context.Context, tx pgx.Tx) error {
	viewer, _ := core.ViewerFrom(ctx)
	// pull_requests and verification are left out for a member who is limited to some projects.
	read.showsPulls = core.FullMemberRefusal("", viewer) == nil
	for _, part := range []struct {
		asked bool
		read  func(context.Context, pgx.Tx) error
	}{
		{read.showsPulls && (read.parts.PullRequests || read.parts.Verification) && !read.atCut, read.pullRequests},
		{read.parts.Collaborators, read.collaborators},
		{read.parts.Coverage && !read.atCut, read.coverage},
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

func (read *issuePartsRead) afterSnapshot(ctx context.Context) error {
	if !read.atCut {
		return read.pullRequestParts(ctx)
	}
	if read.parts.Coverage {
		coverage, err := documentkit.Of(read.server.Server).CoverageAtTheCut(ctx, read.key, "/coverage", read.Trees)
		if err != nil {
			return err
		}
		read.answer.Coverage = &coverage
	}
	read.leaveOut(ctx)
	return nil
}

func (read *issuePartsRead) coverage(ctx context.Context, tx pgx.Tx) error {
	coverage, err := read.spec.Coverage(ctx, tx, read.Actor)
	read.answer.Coverage = &coverage
	return err
}

func (read *issuePartsRead) collaborators(ctx context.Context, tx pgx.Tx) error {
	part, err := read.ReadCollaborators(ctx, tx, read.key)
	read.answer.Collaborators = &part
	return err
}

func (read *issuePartsRead) closeState(ctx context.Context, tx pgx.Tx) error {
	var state issueCloseState
	var err error
	if read.atCut {
		state, _, err = closeStateOf(ctx, tx, read.key, core.CloseSight(ctx))
	} else {
		state, err = read.closeIn(ctx, tx, core.CloseSight(ctx))
	}
	read.answer.Close = &state
	return err
}

type creditedPullRequest struct {
	issuePullRequestV2
	headSHA string
}

const creditedPullRequestHeads = `
		select h.repo, h.number, h.state, h.head_sha` + creditedPullRequests + `
		order by lower(h.repo), h.number`

func (read *issuePartsRead) pullRequests(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, creditedPullRequestHeads, read.key)
	if err != nil {
		return fmt.Errorf("query the pull requests of %s: %w", read.key, err)
	}
	read.credited, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (creditedPullRequest, error) {
		var pull creditedPullRequest
		err := row.Scan(&pull.Repo, &pull.Number, &pull.State, &pull.headSHA)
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
		if read.repository == nil || !strings.EqualFold(*read.repository, pull.Repo) || !commitid.Valid(pull.headSHA) {
			continue
		}
		owner, repo, err := refs.SplitGitHubRepo(pull.Repo)
		if err != nil {
			return fmt.Errorf("read the CI verification of %s#%d: %w", pull.Repo, pull.Number, err)
		}
		if read.server.Deps.CIStamps == nil {
			return errors.New("the CI record reader is unavailable")
		}
		stamp, found, err := read.server.Deps.CIStamps.Stamp(ctx, owner, repo, strconv.Itoa(pull.Number), pull.headSHA)
		if err != nil {
			return fmt.Errorf("read the CI verification of %s#%d: %w", pull.Repo, pull.Number, err)
		}
		if found {
			rows[index].VerifiedRev = strconv.FormatUint(stamp.VerifiedRev, 10)
			rows[index].VerifiedStream = strconv.FormatInt(stamp.VerifiedStream, 10)
		}
	}
	return nil
}

func (read *issuePartsRead) leaveOut(ctx context.Context) {
	for _, part := range []struct {
		asked  bool
		member string
	}{
		{read.parts.Verification, "/verification"},
		{read.parts.Collaborators, "/collaborators/agents"},
		{read.parts.PullRequests, "/pull_requests"},
		{read.parts.Close && read.answer.Close.State == closeStateOpen, "/close/blockers"},
		{read.parts.Close, "/close/request"},
	} {
		if part.asked {
			asof.LeaveOut(ctx, part.member)
		}
	}
}
