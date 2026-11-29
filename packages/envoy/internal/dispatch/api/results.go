package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"golang.org/x/text/unicode/norm"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// results.go records and reads the results of an issue's checks. A check is a `check` block of
// a Verification document, and a result says one run of it passed or failed, at one commit.
// The record route takes a result for a check of the recording issue or of any issue above it
// (refs.IssueAncestors) and appends `result.recorded` on the check's own issue: a role's result,
// or, for a check CI proves, the result of the CI job its `ci_check` names, recorded with that
// job's own results token (refuseResultOfAnotherRecorder). The read route lists the checks of
// one issue's Verification document with every result recorded against each, from any issue,
// newest first, and says what each check compared those results with: a `before_merge` check is
// compared with the pull request heads of the check's own issue and with the head of each branch
// a CI job's result on that issue names, so a child's pull request and a child's branch answer for
// nothing against its parent's check. Who may record which result, and the row each recorder's
// result becomes, is results_recorder.go's; the two tables the rows live in are results_rows.go's;
// the comparison is answered in results_comparison.go, and whether a pass stands in
// results_pass_stands.go.

// checkResultRole bounds the role a request may still name: a word of a-z and -. The role is never
// stored (resultRoleOf), and the answer echoes it (answerRole), so a role outside this bound is
// refused as before.
var checkResultRole = regexp.MustCompile(`^[a-z-]{1,32}$`)

// resultCommitSHA is the commit a result ran at, as the column's own check spells it.
var resultCommitSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// The two values of a check's `when`, beside before_merge (docs.CheckWhenBeforeMerge), that the
// closed enum pmdoc/schema/blocks.json declares under `choices`.
const (
	checkWhenAfterMerge    = "after_merge"
	checkWhenDefaultBranch = "default_branch"
)

// checkResultReadingRunes is how much of the role's reading the pull-request body line carries,
// and how much of the check's own words the line of a derived result carries (ciVerdictLine),
// each counted on what lineWords keeps of the text.
const checkResultReadingRunes = 80

// checkBlockRef is where one `check` block a result names lives: the issue whose Verification
// document holds it, that document, and the block within it, with the block's canonical
// reference, as the results read's ref of the check is written (text.FormatBlockRef): the check a
// CI job's statement names. The resolve settles it and nothing moves it: a result is recorded
// against this block or against none.
type checkBlockRef struct {
	IssueKey   string
	ArtifactID string
	BlockID    string
	Ref        string
}

// indexedCheck is what document_blocks holds for one check block: the document version its
// words last changed in, and their digest. The two are read in one statement and judged
// together, never one without the other (settledCheckUnderLocks).
type indexedCheck struct {
	Version int
	SHA256  string
}

// checkResolution is one reading of a check block: the attributes the write judges (its `when`,
// run, negative control and ci_check) and the surface a CI job's row takes, read out of the text
// the block index recorded at the indexed version, whose digest is the indexed digest
// (results_settled_check.go), carried with that version and digest. They travel as one value
// because the attributes are that text's alone: the write half re-reads the pair and its text
// under its locks, and a pair that moved is read again whole out of its own text, never patched
// one half at a time (settledCheckUnderLocks).
type checkResolution struct {
	indexedCheck
	Attributes docs.CheckAttributes
	Surface    string
}

// resolvedCheck is one `check` block a result names, as a resolve found it: where it lives, and
// the reading of it in hand.
type resolvedCheck struct {
	checkBlockRef
	checkResolution
}

// checkResultInput is the body POST /api/v1/issues/{key}/results and POST
// /api/v2/issues/{key}/results take from a role. A CI job's results token, which only /api/v1
// serves, sends the four members of ciJobResultInput alone (refusalFor). Role is optional and
// never stored: the stored role is the one the recording session holds on {key}, taken only from a
// credential that proves the session while the project records proven sessions (resultRoleOf),
// and a named role only earns the answer's notice, the count and the log line (answerRole). A
// later release refuses a body that names it (dispatch://INFRA-3994).
type checkResultInput struct {
	Actor           *model.Actor `json:"actor"`
	Check           string       `json:"check" required:"true"`
	Role            string       `json:"role"`
	Surface         string       `json:"surface"`
	Run             string       `json:"run"`
	Observed        string       `json:"observed"`
	Commit          string       `json:"commit" required:"true"`
	NegativeControl string       `json:"negative_control"`
	Verdict         string       `json:"verdict" required:"true"`
	Failed          int          `json:"failed"`
	Skipped         int          `json:"skipped"`
	Excluded        int          `json:"excluded"`
	Screenshots     []string     `json:"screenshots"`
}

// checkResultRecorded is the body POST /api/v1/issues/{key}/results and POST
// /api/v2/issues/{key}/results answer. RoleNotice says what became of a role the request named,
// and why a session's result was stored with no role; RoleNotTaken is the named role where it is
// not the role stored (answerRole).
type checkResultRecorded struct {
	Line         string            `json:"line"`
	Result       model.CheckResult `json:"result"`
	RoleNotice   string            `json:"role_notice,omitempty"`
	RoleNotTaken string            `json:"role_not_taken,omitempty"`
}

// checkResultDryRun is the body a result's dry run answers, POST
// /api/v1/issues/{key}/results/dry-run and POST /api/v2/issues/{key}/results/dry-run alike.
type checkResultDryRun struct {
	Line string `json:"line"`
}

// resultRequest is a result's body as the record and its dry run have judged it before anything
// is written (readResultRequest): the input and its actor, the issue it is recorded on, the check
// it names, the one repository the check's issue resolves to, the linked repository the commit is
// taken to be of (refuseUnknownCommit, nil where it is taken to be repo's), and the rule the
// pull-request body line keeps words by.
type resultRequest struct {
	issueKey         string
	input            checkResultInput
	actor            model.Actor
	check            resolvedCheck
	repo             *string
	linkedCommitRepo *string
	words            lineWords
	recorder         resultRecorder
}

// POST /api/v1/issues/{key}/results  (any authenticated actor)
//
// Records one result against one check. {key} is the recording issue, which need not be the
// check's: a result against a check of an issue above it is taken, and the event goes on that
// issue. Such a result is no proof of the check, since it stands at a basis only at a head of
// a pull request of the check's own issue (comparisonReader). The answer carries the stored
// row and the pull-request body line it implies, so every writer writes one grammar.
//
// A CI job's results token (model.Credential.ResultsOnly) records here the result of a check CI
// proves whose ci_check names the token's check run, and no other; every other caller records a
// role's result, and none of a check CI proves (refuseResultOfAnotherRecorder).
func (s *server) recordCheckResult(w http.ResponseWriter, r *http.Request) {
	input, body, err := readCheckResultBody(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.recordCheckResultFrom(w, r, input, body)
}

// recordCheckResultFrom is the record both versions of POST results make of the body each has
// read: input, and body, the bytes it was decoded from, which the body of a CI job's result is
// judged by (refusalFor). The versions read the two apart: /api/v1 (recordCheckResult) reads them
// itself and logs each member the body names that the input does not declare
// (readCheckResultBody), and /api/v2 (recordIssueResultV2) takes them from its decoder (v2Body,
// v2BodyBytes) and logs none. From here on the two record alike.
func (s *server) recordCheckResultFrom(w http.ResponseWriter, r *http.Request, input checkResultInput, body []byte) {
	request, ok := s.readResultRequest(w, r, input, body)
	if !ok {
		return
	}
	// The row keeps linkedCommitRepo, so the results read compares the result with the branches
	// of that linked repository (comparisonReader, onNamedBranch), reads its pull requests
	// through it (readThroughHead) and decides a `before_merge` result by it (commitStands):
	// asked of repo, the repository the check's issue resolves to, GitHub answers 404 for such a
	// commit and the result reads unknown. Such a repository is one GitHub said holds the commit.
	// Every other row keeps none and is compared in the repository the check's issue resolves to,
	// as every row recorded before the column existed is, at the cost it always had.
	written, err := s.recordResultUnderOwnerLocks(
		r.Context(), request.issueKey, request.check, request.input, request.linkedCommitRepo, request.actor, request.recorder)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// The read-through runs before the event: the Verification tab refetches on
	// result.recorded, and no later event refreshes it, so a tab that read the results before
	// the pull request row landed would show this result standing at no basis until something
	// else happened. It reads through the repository the commit is taken to be of: the linked
	// one, and else repo.
	readThrough := request.repo
	if request.linkedCommitRepo != nil {
		readThrough = request.linkedCommitRepo
	}
	s.readThroughPullRequests(r.Context(), request.check.IssueKey, written.result.CommitSHA, readThrough)
	s.publish(r.Context(), written.event)
	s.storeDisplayTrees(r.Context(), written.result.ID, written.result.Observed)
	notice, notTaken := s.answerRole(request.issueKey, request.input.Role, written.role, written.result.Session)
	WriteJSON(w, http.StatusCreated, checkResultRecorded{
		// The check as the transaction that wrote the row saw it, which after a settlement that
		// landed between the resolve and the locks is not the one resolveCheck read: the line
		// names the `when` the result was judged by.
		Line:         checkResultLine(written.check, written.result, request.words),
		Result:       written.result,
		RoleNotice:   notice,
		RoleNotTaken: notTaken,
	})
}

// answerRole decides once whether the role the request named was the role stored, counts and logs
// a write that named one (noteResultRoleNamed), and answers role_notice and role_not_taken:
//   - a role named and stored: that Dispatch records the role that the session holds;
//   - a role named and not stored: that Dispatch did not take it, as notTaken, and the role it
//     stored;
//   - a session's result stored with no role, named or not: why, which is the project's
//     proven-sessions setting where the credential does not prove the session, and else a role
//     the Legion daemon has not published yet.
//
// A person's result that names no role, and a result stored under the role the session holds
// that names none, answer nothing.
func (s *server) answerRole(issueKey, named string, stored resultRole, session string) (notice, notTaken string) {
	const later = " A later release refuses a result that names a role."
	taken := named != "" && named == stored.role
	if named != "" {
		s.noteResultRoleNamed(issueKey, session, taken)
	}
	if taken {
		return fmt.Sprintf("This call named the role %s. Dispatch records the role that the session holds, and that is %s.%s",
			named, stored.role, later), ""
	}
	reason := ""
	switch {
	case stored.role != "" || session == "":
	case stored.unproven:
		reason = fmt.Sprintf("Project %s records proven sessions, and the credential of this call does not prove session %s, so Dispatch took no role of %s for this call. A credential that proves the session, such as its broker token, records the role that the session holds.",
			stored.project, session, issueKey)
	default:
		reason = fmt.Sprintf("Session %s is not among the role holders of %s that the Legion daemon last published. If the daemon started this session for a claim that is still live, the publication may not have reached Dispatch yet: record the result again in one minute. A session whose claim ended, and a session the daemon did not start, record with no role.",
			session, issueKey)
	}
	if named == "" {
		return reason, ""
	}
	notice = fmt.Sprintf("Dispatch did not take the role %s that this call named.", named)
	if !stored.unproven {
		held := stored.role
		if held == "" {
			held = "no role"
		}
		notice += fmt.Sprintf(" It recorded the role that the session holds on %s: %s.", issueKey, held)
	}
	if reason != "" {
		notice += " " + reason
	}
	return notice + later, named
}

// resultRole is the role a result stores, and why it stores none where the session holds one.
type resultRole struct {
	// role is the stored role: the one the session holds on the recording issue, or "".
	role string
	// unproven says that the recording issue's project, project, records proven sessions and the
	// credential does not prove the actor's session, so no role of the session was taken.
	unproven bool
	project  string
}

// resultRoleOf is the role a result recorded on issueKey by actor stores: the role actor's session
// holds on issueKey, as the Legion daemon published it (issue_role_holders), and "" for a session
// that holds none and for a person, whose actor names no session. While the issue's project
// records proven sessions, a session's role is taken only from a credential that proves that
// session (model.Actor.Proven), as refuseNewChildP0WithoutScope and judgeSpecWriter take an
// architect's, so a credential that proves no session, such as the shared token, records with no
// role whatever session it names. It is the recording issue's role, not the check's issue's: a
// Legion session holds its role on the issue it works, and a child's run of a parent's check is
// recorded on the child. The request's own role never enters it (dispatch://INFRA-3994).
func resultRoleOf(ctx context.Context, q queryer, issueKey string, actor model.Actor) (resultRole, error) {
	session := sessionOf(actor)
	if session == "" {
		return resultRole{}, nil
	}
	var held resultRole
	var provenSessions bool
	err := q.QueryRow(ctx, `
		select p.key, p.proven_sessions, coalesce(h.role, '')
		from issues i
		join projects p on p.key = i.project_key
		left join issue_role_holders h on h.issue_key = i.key and h.session = $2
		where i.key = $1
	`, issueKey, session).Scan(&held.project, &provenSessions, &held.role)
	if errors.Is(err, pgx.ErrNoRows) {
		return resultRole{}, nil
	}
	if err != nil {
		return resultRole{}, err
	}
	if provenSessions && !actor.Proven {
		return resultRole{unproven: true, project: held.project}, nil
	}
	return held, nil
}

// POST /api/v1/issues/{key}/results/dry-run  (any authenticated actor)
//
// The record's dry run: it takes the record's body, makes every refusal the record makes before
// it opens its transaction (readResultRequest), and answers the pull-request body line the record
// would answer, writing nothing. The refusals the record makes under its locks - a closed issue,
// a screenshot of another issue, a check a settlement rewords between the resolve and the locks
// into one this caller may not record - are the record's alone. It is a path of its own, not a
// flag on the record's, because a release that does not serve it answers a path it does not know
// 404, where it would drop a flag it does not know and record the result.
func (s *server) dryRunCheckResult(w http.ResponseWriter, r *http.Request) {
	input, body, err := readCheckResultBody(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.dryRunCheckResultFrom(w, r, input, body)
}

// dryRunCheckResultFrom is the dry run both versions of POST results/dry-run make of the body
// each has read, read apart as recordCheckResultFrom's is: /api/v1 (dryRunCheckResult) through
// readCheckResultBody, and /api/v2 (dryRunIssueResultV2) from its decoder.
func (s *server) dryRunCheckResultFrom(w http.ResponseWriter, r *http.Request, input checkResultInput, body []byte) {
	request, ok := s.readResultRequest(w, r, input, body)
	if !ok {
		return
	}
	// The role the record would store, read outside the record's transaction by the same rule,
	// proven sessions included: the line is what the record would answer if the role holders and
	// the project's setting did not change before it.
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	role, err := resultRoleOf(r.Context(), pool, request.issueKey, request.actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, checkResultDryRun{Line: checkResultLine(request.check, model.CheckResult{
		Role: role.role, Observed: request.input.Observed, CommitSHA: request.input.Commit, Verdict: request.input.Verdict,
	}, request.words)})
}

// readCheckResultBody is /api/v1's read of a result's body: the input it decodes to and its
// bytes, with each member the body names that the input does not declare logged
// (logUndeclaredMembers).
func readCheckResultBody(r *http.Request) (checkResultInput, []byte, error) {
	var input checkResultInput
	body, err := readJSONBody(r, &input, maxJSONRequestBytes, errJSONTooLarge)
	if err != nil {
		return checkResultInput{}, nil, err
	}
	logUndeclaredMembers(r, &input, body)
	return input, body, nil
}

// readResultRequest judges a result's body, input as the route's version decoded it and body the
// bytes it was decoded from, as far as the record goes before it opens its transaction, for the
// record and its dry run alike. A refusal is written to w and answers false.
func (s *server) readResultRequest(w http.ResponseWriter, r *http.Request, input checkResultInput, body []byte) (resultRequest, bool) {
	refused := func(err error) (resultRequest, bool) {
		s.writeHandlerError(w, r, err)
		return resultRequest{}, false
	}
	// The credential decides which body the route takes, so it is read before the actor: a CI
	// job's body that names an actor is refused for naming it, as each other field of a role's
	// result is, rather than for the session it names. The caller is decided once a request
	// (optionalActor), so requireActor below presents nothing again.
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return resultRequest{}, false
	}
	credential := caller.Credential
	if err := input.refusalFor(credential, body); err != nil {
		return refused(err)
	}
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return resultRequest{}, false
	}
	issueKey := r.PathValue("key")
	pool, err := s.readyPool()
	if err != nil {
		return refused(err)
	}

	// The check is resolved before the transaction opens, from the block index alone
	// (results_settled_check.go), and no issue's owner lock is held across that read: four
	// writers parked on one issue's lock already cost a read of an unrelated issue the whole
	// seventeen seconds the lock was held (store/pool.go). Nothing the lock protects is settled
	// here — the check's words and its `when` are the document's, not the issue's — and what it
	// does protect, the block's indexed version and digest, is read again under it below with
	// the text whose digest that is. A credential scoped to one project does not see a check of
	// a private project that it does not name, which resolveCheck leaves out before it counts the
	// matches: a private check alone is 400 UNKNOWN_CHECK there, the answer of a check that does
	// not exist.
	callerProject, _ := s.callerProject(r)
	check, err := s.resolveCheck(r.Context(), pool, issueKey, callerProject, input.Check)
	if err != nil {
		return refused(err)
	}
	// The check may be on an issue of another project, which a parent of another project puts
	// above the recording issue, and the result is appended to that issue. The pre-handler
	// check read only the path's issue, so a credential scoped to one project is asked about
	// such a check here, before anything is written (refuseUncoveredCheck).
	if err := refuseUncoveredCheck(r.Context(), pool, callerProject, check.IssueKey, input.Check); err != nil {
		return refused(err)
	}
	// A CI job's check run, read once and before the transaction opens for the reason the check
	// is resolved there: it is a GitHub round trip, though the process keeps its answer, since a
	// check run never changes its name or its commit (specCheckRun). Both refusals below read
	// it, and the job's statement takes its name. The run's attempt and its principal are the
	// token's run's own, read whole by the verifier (model.Credential.CI, oauthwire.ParseCIRun).
	// Every other credential reads none.
	recorder := resultRecorder{credential: credential}
	if credential != nil && credential.ResultsOnly {
		read, err := s.ciJobCheckRun(r.Context(), *credential.CI)
		if err != nil {
			return refused(err)
		}
		recorder.run = &read
	}
	// Refused here, before refuseUnknownCommit: a role's result for a check CI proves spends no
	// GitHub read at all.
	if err := s.refuseResultOfAnotherRecorder(r.Context(), pool, check, credential, recorder.run); err != nil {
		return refused(err)
	}
	if credential != nil && credential.ResultsOnly {
		if err := s.refuseBranchOfAnotherIssue(r.Context(), pool, issueKey, credential.CI.Repository, pushedBranch(*credential.CI)); err != nil {
			return refused(err)
		}
	}

	// The one repository the check's issue resolves to, read once for the refusal below of a
	// commit no repository the result may name holds. That refusal answers the other repository
	// the commit is taken to be of, if any, and the read-through of the pull requests GitHub
	// names for that commit reads after the write through it, or through this one. It is
	// nil when there is nothing to ask GitHub about — a deployment with no App key, an issue that
	// resolves to no repository, and a read of Dispatch's own row of the issue's repository that
	// failed, which is logged; with no repository to ask about, none of the refusals below is
	// asked, and the result is stored, as with no App key. A failed read of Dispatch's own rows of
	// the issue's pull requests or of its links is another read, which the refusal below makes
	// where there is a repository to ask about, and where GitHub does not say that repository
	// holds the commit it refuses the record with 500 and stores nothing (refuseUnknownCommit,
	// results_linked.go).
	//
	// It is the check's issue's repository, not the recording issue's, and refuseUnknownCommit
	// reads the links of the check's issue too: the results read resolves check_issue_key, and a
	// refusal keyed on the recording issue would disagree with the read about which repository
	// the commit belongs to. It is resolved through the one helper the results read resolves
	// through (issue_repo.go, server.checkIssueRepository), under the canonical name the
	// repository is called today: a refusal asking under a name the repository was renamed away
	// from reads the 404 GitHub answers for that name's installation, where the read reads the
	// commit — so it would store every result of such an issue.
	//
	// The App key is checked here and not in the helper: every use of the answer below is a
	// GitHub round trip, while the results read needs the repository even with no App key, for
	// the default-branch answers it reads from Dispatch's own stored rows.
	//
	// The helper says whether its resolve answered at all, which the results read needs to tell
	// a check that compares with nothing from one it could not compare (results_comparison.go,
	// nothingReason). This route takes the repository alone, on purpose: the refusal below and
	// the read-through it answers for are already answered by a nil, and the two nothings would
	// earn one answer here anyway. Only GitHub's proof that every repository asked holds no such
	// commit and a failed read of Dispatch's own rows of the issue's pull requests or links refuse
	// a record, and neither is asked of a nil repository, so a resolve that did not answer stores
	// the result, exactly as a deployment with no App key and an issue with no repository do.
	var checkRepo *string
	if s.deps.GitHub != nil {
		checkRepo, _ = s.checkIssueRepository(r.Context(), pool, check.IssueKey)
	}

	// Asked here for the reason resolveCheck is asked here, before the transaction opens: it is
	// one GitHub round trip or more, and the comment over that resolve records what a slow read
	// under the two issues' owner locks costs. Nothing is written before it, so a refusal leaves
	// no row and no event behind. linkedCommitRepo is the repository other than checkRepo the
	// commit is taken to be of, and nil where it is taken to be checkRepo's: a result at the head
	// of a pull request of the issue in another repository names a commit of that repository. A
	// read of a repository that did not answer, where no repository was shown to hold the commit,
	// stores the result as checkRepo's (R17 of the spec of several open pull requests;
	// refuseUnknownCommit, results_linked.go).
	linkedCommitRepo, err := s.refuseUnknownCommit(r.Context(), pool, check.IssueKey, checkRepo, input.Commit)
	if err != nil {
		return refused(err)
	}

	// The project keys the line drops issue keys by are read before the transaction too, so a
	// read that fails refuses the record with nothing written: read after the commit, it would
	// lose the answer to a write that landed.
	words, err := s.readLineWords(r.Context(), pool)
	if err != nil {
		return refused(err)
	}
	return resultRequest{
		issueKey: issueKey, input: input, actor: actor, check: check,
		repo: checkRepo, linkedCommitRepo: linkedCommitRepo, words: words, recorder: recorder,
	}, true
}

// resultRecorder is who records a result, as the route read it before its transaction opened:
// the request's credential, and for a CI job's results token the check run its token names
// (ciJobCheckRun). The run's attempt and principal are the credential's run's own
// (model.Credential.CI). run is nil for every other credential, a role's.
type resultRecorder struct {
	credential *model.Credential
	run        *githubapp.CheckRun
}

// refuseUncoveredCheck asks, for a result on a check of the issue checkIssue, whether the
// request's credential covers that issue's project, with the visibility of that project read in
// the same statement (checkIssueProject). caller is the one project the credential names, empty
// for a credential that names none, which is refused nothing here. A credential that names one
// project records on the check of every project that access.CredentialCovers covers. A check of a
// private project that the credential does not name answers as a check that does not exist,
// unknownCheck of check, the value the body names, for the record and its dry run. resolveCheck
// has left out such a check already, so this check refuses one only where its project became
// private between the two reads.
func refuseUncoveredCheck(ctx context.Context, q queryer, caller, checkIssue, check string) error {
	if caller == "" {
		return nil
	}
	project, private, err := checkIssueProject(ctx, q, caller, checkIssue)
	if err != nil {
		return err
	}
	if !access.CredentialCovers(access.Credential{Listed: []string{caller}}, project, private) {
		return unknownCheck(check)
	}
	return nil
}

// recordedCheckResult is what one results write produces: the row it wrote, the event it
// appended, the check as the transaction that wrote them saw it, and the role it read for the
// row with the reason it took none. That check is not the one the route resolved when a
// settlement moved the block between the resolve and the locks, so the pull-request body line is
// written from this one.
type recordedCheckResult struct {
	result model.CheckResult
	event  model.Event
	check  resolvedCheck
	role   resultRole
}

// recordResultUnderOwnerLocks is the locked half of the write, and the only place this route
// opens a transaction: it takes both issues' owner locks, re-reads under them the check as the
// block index holds it (settledCheckUnderLocks), judges the result by that reading, writes the
// row and its event and commits.
//
// Every judgement the write makes on the check's attributes is made here, on the reading in hand
// under the locks: who may record the result (refuseResultOfAnotherRecorder, whose 409
// CHECK_PROVED_BY_CI and CHECK_NOT_THIS_JOBS turn on ci_check, run, `when` and negative control),
// the `when` a closed issue is judged by, and the surface and negative control a CI job's row
// takes. The route judged the reading resolveCheck made before the transaction opened too, so a
// refusal costs no GitHub read; a settlement landing between that resolve and these locks moves
// the reading, and it is judged again here.
//
// Nothing under these locks reads the live document or GitHub: the check is one statement over
// the block index, and every read is made before the first write, so the transaction holds a
// transaction id only for the event's append, the row's insert and the COMMIT.
//
// linkedCommitRepo is what the row keeps as commit_repo (recordCheckResult): the linked
// repository refuseUnknownCommit answered, or nil. It is the commit's answer, so no rewording of
// the check the locks find moves it.
func (s *server) recordResultUnderOwnerLocks(
	ctx context.Context, issueKey string, check resolvedCheck, input checkResultInput,
	linkedCommitRepo *string, actor model.Actor, recorder resultRecorder,
) (recordedCheckResult, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return recordedCheckResult{}, err
	}
	defer tx.Rollback(ctx)

	// Both issues' owner locks are taken in one key order, whether or not either is open: a
	// result for an after-merge check is taken on a closed issue, and the lock still stops it
	// closing or reopening under the write. The check's issue is usually the recording issue's
	// ancestor, so locking them in call order would let one transaction hold the child while
	// waiting for the parent and another hold the parent while waiting for the child;
	// lockIssueOwners is the one key order every writer of two issues takes. It is the owner
	// lock and not the issue rows, so this read phase holds no transaction id.
	if _, err := lockIssueOwners(ctx, tx, issueKey, check.IssueKey); err != nil {
		return recordedCheckResult{}, err
	}
	recordingOpen, checkOpen, err := issuesOpenForResult(ctx, tx, issueKey, check.IssueKey)
	if err != nil {
		return recordedCheckResult{}, err
	}
	// The version, digest and attributes the row is judged by are the block's as this
	// transaction sees them, read again under the locks: a settlement that landed between the
	// resolve and the locks would otherwise have the result recorded against the words it
	// replaced, and a check reworded from before_merge to after_merge, or given a ci_check, would
	// be judged by the attributes it carried before the locks.
	if check.checkResolution, err = settledCheckUnderLocks(ctx, tx, check.checkBlockRef, check.checkResolution, input.Check); err != nil {
		return recordedCheckResult{}, err
	}
	// Asked again under the locks, of the reading just made: a settlement can have given the
	// block a ci_check, or named another job in it, since the resolve. A result that races a
	// browser's write giving the block a ci_check can commit beside it, since that write's
	// settlement has not indexed it yet; the settlement then holds the block to the fourth rule
	// (docs.CICheckRuleIn) and takes that ci_check off, as the release before does.
	if err := s.refuseResultOfAnotherRecorder(ctx, tx, check, recorder.credential, recorder.run); err != nil {
		return recordedCheckResult{}, err
	}
	// A closed issue takes a result only for a check that runs after the merge or on the default
	// branch: such a check can only be proved once the issue has closed, so refusing it would make
	// the production check unrecordable. A result for a pre-merge check stays refused there, as a
	// document version does; a comment and a message are the other writes a closed issue takes.
	if (!recordingOpen || !checkOpen) && check.Attributes.When != checkWhenAfterMerge && check.Attributes.When != checkWhenDefaultBranch {
		return recordedCheckResult{}, errorf(apicode.IssueClosed,
			"issue is closed: only a result for a check whose when is after_merge or default_branch is recorded there, and %s is %s", check.BlockID, check.Attributes.When)
	}
	if err := s.refuseResultScreenshots(ctx, tx, issueKey, check.IssueKey, input.Screenshots); err != nil {
		return recordedCheckResult{}, err
	}

	var result model.CheckResult
	var role resultRole
	insert := insertCheckResult
	if recorder.run != nil {
		// The job's result and its event name the run alone: the person its results token
		// carries is the broker's result entry, who ran no test (ciJobActor).
		actor = ciJobActor(actor)
		if actor.Project == nil {
			// brokerTokenActor names the project of every token that names one, and a results
			// token names one project, so this is Dispatch's own fault.
			return recordedCheckResult{}, errors.New("a results token's actor names no project")
		}
		result = ciJobCheckResult(input, check, actor, *recorder.run, *recorder.credential.CI, issueKey)
		insert = insertCIJobCheckResult
		// The job's row holds ci, the producer its token proved, and no role a session holds.
		role = resultRole{role: result.Role}
	} else {
		// The stored role is the one the session holds on the recording issue, taken only from a
		// credential that proves the session while the issue's project records proven sessions.
		// It is read under the issue's owner lock in the transaction that writes the row, so a
		// read error stores nothing and no publication of the set lands between the read and the
		// write.
		if role, err = resultRoleOf(ctx, tx, issueKey, actor); err != nil {
			return recordedCheckResult{}, err
		}
		result = roleCheckResult(input, check, actor, issueKey, role.role)
	}
	result.CommitRepo = linkedCommitRepo
	event, err := s.appendEvent(ctx, tx, issueOwner(check.IssueKey).event("result.recorded", actor, model.CheckResultEventPayload{
		ResultID: result.ID, Issue: issueKey, CheckIssue: check.IssueKey,
		CheckArtifactID: check.ArtifactID, CheckBlockID: check.BlockID, CheckVersion: check.Version,
		When: check.Attributes.When, Verdict: result.Verdict, Role: result.Role, CommitSHA: result.CommitSHA,
	}))
	if err != nil {
		return recordedCheckResult{}, err
	}
	seq := int64(event.Seq)
	result.EventSeq = &seq
	if err := insert(ctx, tx, &result); err != nil {
		return recordedCheckResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return recordedCheckResult{}, err
	}
	return recordedCheckResult{result: result, event: event, check: check, role: role}, nil
}

// issueCheckResults is the body GET /api/v1/issues/{key}/results answers, and the read GET
// /api/v2/issues/{key}/checks copies into its page (readIssueChecks, listIssueChecksV2).
type issueCheckResults struct {
	Checks                 []model.CheckBlock `json:"checks"`
	Issue                  string             `json:"issue"`
	VerificationArtifactID string             `json:"verification_artifact_id"`
}

// GET /api/v1/issues/{key}/results  (any authenticated caller)
//
// The checks of the issue's Verification document as the block index holds each, each with what its
// results are compared with and whether a pass of it stands, and every result recorded
// against it from any issue, newest first, each with where its commit stands and whether the
// check's words moved since. Each check names the statements its block serves, as its `serves`
// attribute writes them (docs.CheckBlockOf). An issue with no Verification document has no checks
// and no error.
//
// A check CI proves carries `ci` too, read from GitHub at each open pull request head, or where
// none is open at the final head of the merged one that merged last, and a role's result of it
// counts for nothing (not_counted). Its results are the one derived from the run its `ci_check`
// names at each head (deriveCIResults), each judged as a recorded result is, beside each result a
// run of its CI job recorded (role ci, branch set), newest first. A reader of one result of such
// a check finds the derived one by its id (ci-run:<check run id>), not as the first.
//
// ?at=<commit> replaces what every check is compared with by the one commit the reader names.
// The only read of GitHub it leaves is the check runs of a check CI proves. Where the commit is the
// head of an open or merged pull request of the issue, they are read at that head alone, once in
// each repository whose pull request has it (ciHeadsOf, R8 of dispatch://INFRA-4303/spec). The
// read has no subjects, so the check's `ci` is the one read it answers by: the first of those reads
// that did not answer, where one did not, whose `pass_stands` then reads unknown for read_failed,
// and otherwise the read of the pull request of the highest number (ownCI). Where the commit is no
// such head, they are read at each open pull request head as on every read: the derived result of
// each is that head's, and stands at the named commit only where that commit is the head.
//
// An end-to-end test process whose hide-state file exists answers without the state the server
// computes from the results (stateHidden, withoutComputedState).
//
// At a cut the read reads the checks of the Verification document's version then, makes no read
// of GitHub and writes nothing (results_as_of.go), and refuses ?at=.
//
// GET /api/v2/issues/{key}/checks reads the same checks (readIssueChecks) and makes none of this
// route's own shaping: the compatibility currency, the moves of the facts newer than an older
// dispatch command out of the fields it reads (keepFieldsOlderCommandsRead), and the answer under
// the hide-state file are /api/v1's alone.
func (s *server) listCheckResults(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	if refuseResultsCommitAtCut(w, r) {
		return
	}
	at := r.URL.Query().Get("at")
	if at != noCommitNamed && !resultCommitSHA.MatchString(at) {
		writeError(w, r, apicode.InvalidQuery,
			"at must be a commit of 40 lowercase hex characters")
		return
	}
	issueKey := r.PathValue("key")
	if err := s.requireIssueExists(r.Context(), issueKey); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	trees := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	body, _, err := s.readIssueChecks(r.Context(), issueKey, at, trees)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// An issue with no Verification document names no document, and is answered as the read
	// found it: it has no check to shape, no tree to resolve and no state to hide.
	if body.VerificationArtifactID == "" {
		WriteJSON(w, http.StatusOK, body)
		return
	}
	if _, atCut := asof.CutFrom(r.Context()); !atCut {
		answerCompatibilityCurrency(body.Checks, at)
		keepFieldsOlderCommandsRead(body.Checks)
	}
	// Each result's observed text is registered for its tree only here, once no check's results
	// are copied any more: what is registered is a pointer into the row, and
	// keepFieldsOlderCommandsRead copies each check's results into new slices, results and the
	// recorded_results of a check CI proves, so a tree registered before it would hold a pointer
	// into the old row, which the answer no longer carries.
	registerObservedTrees(trees, body.Checks)
	trees.resolve()
	if s.stateHidden() {
		hidden, err := withoutComputedState(body)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, hidden)
		return
	}
	WriteJSON(w, http.StatusOK, body)
}

// readIssueChecks is the checks of the issue key's Verification document with their results,
// each compared with what its `when` names, or with the one commit at names, as both versions of
// the read answer them, and the reader that compared them, which GET /api/v2/issues/{key}/checks
// asks which kind of nothing a check that compared with nothing met (comparisonReader.repositoryOf).
// An issue with no Verification document answers no check, no artifact id and a nil reader. trees
// is the request's own reader of the checks' trees, nil for a caller that asked for none
// (checkBlocksIn). It registers the tree of no result's observed text: each caller registers
// those once its own shaping is done (registerObservedTrees) and resolves trees. At a cut it reads
// the checks of the Verification document's version then (checkBlocksAtTheCut), reads nothing
// from GitHub, derives nothing and compares nothing, and answers a nil reader (results_as_of.go).
//
// The two versions shape what it answers apart. /api/v1 (listCheckResults) answers each result's
// compatibility currency (answerCompatibilityCurrency), moves the facts newer than an older
// dispatch command out of the fields that command reads (keepFieldsOlderCommandsRead), and leaves
// out the state the server computes while the hide-state file exists (stateHidden). /api/v2
// (listIssueChecksV2) does none of those, and names which kind of nothing a check that compared
// with nothing met (comparedNothingV2).
func (s *server) readIssueChecks(ctx context.Context, issueKey, at string, trees *displayTreeReader) (issueCheckResults, *comparisonReader, error) {
	artifact, held, err := s.verificationDocument(ctx, s.deps.Store.Pool, issueKey, "")
	if err != nil {
		return issueCheckResults{}, nil, err
	}
	body := issueCheckResults{Checks: []model.CheckBlock{}, Issue: issueKey, VerificationArtifactID: artifact.ID}
	if !held {
		return body, nil, nil
	}
	_, atCut := asof.CutFrom(ctx)
	var checks []model.CheckBlock
	if atCut {
		checks, err = s.checkBlocksAtTheCut(ctx, artifact, trees)
	} else {
		checks, err = s.checkBlocksOf(ctx, s.deps.Store.Pool, artifact, trees)
	}
	if err != nil {
		return issueCheckResults{}, nil, err
	}
	recorded, err := loadCheckResults(ctx, s.deps.Store.Pool, artifact.ID)
	if err != nil {
		return issueCheckResults{}, nil, err
	}
	retracted, err := loadCheckResultRetractions(ctx, s.deps.Store.Pool, artifact.ID)
	if err != nil {
		return issueCheckResults{}, nil, err
	}
	for index := range checks {
		results := recorded[checks[index].BlockID]
		if results == nil {
			results = []model.CheckResult{}
		}
		for result := range results {
			if retraction, held := retracted[results[result].ID]; held {
				results[result].Retracted = &retraction
			}
		}
		checks[index].Results = results
	}
	// The reader learns the heads GitHub names before any check CI proves is derived
	// (deriveCIResults). A derived result is read at the heads of the issue's pull requests, and a
	// head this read's read-through learns may be one of them: derived first, a first read would
	// answer that Dispatch holds no head while it names the head it learned as another check's
	// basis. A derived result is at one of those heads, which the learned heads already hold, so it
	// leaves nothing to learn. Every head GitHub has to be asked for is learned before the first
	// check is answered, and where the learn stored or learned any head every check's bases are read
	// again, so each check of the answer is answered on the heads as they stand after this read's
	// read-throughs, and two `before_merge` checks of one issue name one list of bases and not two
	// (comparisonReader.learn). The reader holds the read's memo of merge times too
	// (comparisonReader.fills), so the CI read of each check and the comparison after it learn each
	// merge time once (fillMergeTimes). A read at a cut reads nothing from GitHub, so it learns no
	// head, derives no result and compares nothing (checksAtTheCut).
	var reader *comparisonReader
	if atCut {
		checksAtTheCut(ctx, checks)
	} else {
		reader = newComparisonReader(ctx, s, at)
		reader.learn(ctx, checks)
		headCI, err := s.deriveCIResults(ctx, reader, issueKey, checks)
		if err != nil {
			return issueCheckResults{}, nil, err
		}
		reader.headCI = headCI
		for index := range checks {
			reader.answer(ctx, &checks[index])
		}
	}
	body.Checks = checks
	return body, reader, nil
}

// registerObservedTrees registers with trees the tree of the observed text of each result of
// checks, in its results and in its recorded_results, for the caller to resolve. What it
// registers is a pointer into each result's row (displayTreeReader.text), so a caller calls it
// once the rows stand where its answer carries them: after readIssueChecks, whose deriveCIResults
// replaces a check's results, and after any shaping of its own that copies them into new lists.
func registerObservedTrees(trees *displayTreeReader, checks []model.CheckBlock) {
	for index := range checks {
		for result := range checks[index].Results {
			trees.text(&checks[index].Results[result].ObservedTree, checks[index].Results[result].Observed)
		}
		for result := range checks[index].RecordedResults {
			trees.text(&checks[index].RecordedResults[result].ObservedTree, checks[index].RecordedResults[result].Observed)
		}
	}
}

// keepFieldsOlderCommandsRead moves each fact the results read gained with the branch heads and
// a CI job's own results out of the fields a dispatch command released before them reads, into
// fields of its own, so each of those keeps the meaning that command reads it with:
//
//   - a branch head a check compares with moves from compared_with to branch_heads, since that
//     command prints a basis of a kind it does not know as a commit it named;
//   - a result of results whose commit is such a head answers commit_stands as against
//     compared_with, other_commit, and names the head in at_branch_head;
//   - every result of a check CI proves but its derived one moves from results to
//     recorded_results, since that command reads results[0] of such a check as the derived one.
//
// It runs last: every answer, pass_stands among them, and the compatibility currency are made from
// the whole lists first. @legion/contracts' checkWithNewerFields puts them back for a reader of
// this build.
func keepFieldsOlderCommandsRead(checks []model.CheckBlock) {
	for index := range checks {
		check := &checks[index]
		compared := make([]model.CheckBasis, 0, len(check.ComparedWith))
		for _, basis := range check.ComparedWith {
			if basis.Kind == model.CheckBasisBranchHead {
				check.BranchHeads = append(check.BranchHeads, basis)
				continue
			}
			compared = append(compared, basis)
		}
		check.ComparedWith = compared
		results := make([]model.CheckResult, 0, len(check.Results))
		for _, result := range check.Results {
			if check.CI != nil && !strings.HasPrefix(result.ID, ciResultIDPrefix) {
				check.RecordedResults = append(check.RecordedResults, result)
				continue
			}
			if stands := result.CommitStands; stands != nil && stands.Basis != nil && stands.Basis.Kind == model.CheckBasisBranchHead {
				head := *stands.Basis
				result.AtBranchHead = &head
				result.CommitStands = &model.ResultCommitStands{Answer: model.CommitOtherCommit}
			}
			results = append(results, result)
		}
		check.Results = results
	}
}

// issuesOpenForResult answers whether the recording issue and the check's issue are open, in
// one query under the owner locks the caller has already taken (lockIssueOwners). It makes no
// refusal of its own for a closed issue, as requireOpenOwnerStatus does: the results route
// decides for itself, since a closed issue takes a result for an after-merge check. An issue
// with no row is the route's 404, which the locks never answer: lockIssueOwners takes an owner's
// lock whether or not a row holds that key.
func issuesOpenForResult(ctx context.Context, tx pgx.Tx, issueKey, checkIssueKey string) (bool, bool, error) {
	open := map[string]bool{}
	rows, err := tx.Query(ctx, `select key, closed_at is null from issues where key = any($1)`,
		[]string{issueKey, checkIssueKey})
	if err != nil {
		return false, false, fmt.Errorf("read whether %s and %s are open: %w", issueKey, checkIssueKey, err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var isOpen bool
		if err := rows.Scan(&key, &isOpen); err != nil {
			return false, false, fmt.Errorf("read whether %s and %s are open: %w", issueKey, checkIssueKey, err)
		}
		open[key] = isOpen
	}
	if err := rows.Err(); err != nil {
		return false, false, fmt.Errorf("read whether %s and %s are open: %w", issueKey, checkIssueKey, err)
	}
	recording, held := open[issueKey]
	if !held {
		return false, false, errorf(apicode.NotFound, "issue not found")
	}
	check, held := open[checkIssueKey]
	if !held {
		return false, false, errorf(apicode.NotFound, "issue not found")
	}
	return recording, check, nil
}

// requireIssueExists is the read route's 404 for an issue nobody has.
func (s *server) requireIssueExists(ctx context.Context, key string) error {
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		return errorf(apicode.DatabaseUnavailable, "database unavailable")
	}
	var exists bool
	if err := s.deps.Store.Pool.QueryRow(ctx, `select true from issues where key = $1`, key).Scan(&exists); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errorf(apicode.NotFound, "issue not found")
		}
		return fmt.Errorf("read issue %s: %w", key, err)
	}
	return nil
}

// verificationDocument is one issue's Verification document and whether it has one. slug, when
// it is not "", holds the answer to the document filed under it, which is how a canonical block
// reference names one. A row whose role is null answers to its slug alone: a document the
// release before this one created during the rolling deploy carries no role until the next
// version written under its row repairs it (documentRole), and the slug is meanwhile the only
// thing that says what the document is. Every reader of an issue's Verification document in
// this package goes through here — the results routes, the check resolver and the approval
// request's second document.
func (s *server) verificationDocument(ctx context.Context, q queryer, issueKey, slug string) (model.Artifact, bool, error) {
	artifact, err := docs.ScanArtifact(q.QueryRow(ctx, `
		select `+docs.ArtifactColumns+` from artifacts
		where issue_key = $1 and `+verificationRolePredicate+` and ($2 = '' or slug = $2)
		limit 1
	`, issueKey, slug))
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Artifact{}, false, nil
	}
	if err != nil {
		return model.Artifact{}, false, fmt.Errorf("read the Verification document of %s: %w", issueKey, err)
	}
	return artifact, true, nil
}

func unknownCheck(value string) error {
	return errorf(apicode.UnknownCheck,
		"%s is no check of this issue's Verification document or of one above it", value)
}

// validCICheck reports whether check is one CI proves: it carries ci_check and keeps the three
// rules of such a block (docs.CICheckRule). The kind of a check is its block's as the block index
// holds it, read again at each read (results_settled_check.go), so a role's result of such a check
// counts for nothing (notCountedOnCICheck). A write is held to a fourth rule too, that no result a
// role recorded stands against the block (docs.CICheckRuleIn), so such a result stands against a
// block carrying ci_check only until the settlement that repairs the block. Any other check is an
// ordinary check, whatever its ci_check says.
func validCICheck(check model.CheckBlock) bool {
	attributes := docs.CheckAttributesOfBlock(check)
	return docs.CarriesCICheck(attributes) && docs.CICheckRule(attributes) == ""
}

// addressChecks fills in each of checks, the check blocks of artifact, its issue and its
// reference.
func addressChecks(checks []model.CheckBlock, artifact model.Artifact) {
	issueKey := ""
	if artifact.IssueKey != nil {
		issueKey = *artifact.IssueKey
	}
	for index := range checks {
		checks[index].IssueKey = issueKey
		checks[index].Ref, _ = text.FormatBlockRef(text.Ref{
			Kind: "block", IssueKey: issueKey, ID: artifact.Slug, Block: checks[index].BlockID,
		})
	}
}

// blockWords is a block's text as a reader sees it: every text node under it, joined by single
// blanks. A markdown link keeps its text and loses only its target, which is a mark's attribute
// and no text at all, so `[the link text](https://example.com)` reads `the link text`; a word
// holding `://` (holdsLink) - a bare URL, an autolink, a dispatch:// reference - is dropped
// wherever it stands, so a check's text and a requirement's carry no link target and no Dispatch
// host (dispatch://INFRA-2946/spec R9.2, R10 of dispatch://INFRA-4071/spec). Dispatch reads the
// markdown as GFM does, so a bare `www.` address is link text and stays, as a host written with
// neither a scheme nor `www.`, such as `example.com/logs`, does
// (TestALineKeepsAPublicHostWithNoSchemeAsTheParseLeavesIt). It is a check's or a requirement's
// `text`, and the line of a check CI proves keeps a check's words by lineWords (ciVerdictLine).
// blockContent is the same block with every link target and reference kept.
func blockWords(node *pmdoc.Node) string {
	var words []string
	pmdoc.Walk(node, func(child *pmdoc.Node) bool {
		if child.Type != "text" || child.Text == "" {
			return true
		}
		for _, word := range strings.Fields(child.Text) {
			if holdsLink(word) {
				continue
			}
			words = append(words, word)
		}
		return true
	})
	return strings.Join(words, " ")
}

// holdsLink reports whether a word holds `://`, which a dispatch:// reference and every URL written
// with a scheme and a host carry; a link written another way, such as GitHub's `www.` autolink,
// holds none. blockWords and lineWords drop such a word by this one rule.
func holdsLink(word string) bool {
	return strings.Contains(word, "://")
}

// lineWords is the rule a pull-request body line keeps the words of a text by: the reading a
// recorded result's line carries (checkResultLine) and the check's words a CI result's line
// carries (ciVerdictLine). The line is written into a pull request unchanged, and a pull request
// can be public, so it keeps only a plain word (plainWord), and drops every word that holds `://`
// (holdsLink), a private host (privateHost, tailnetHost), a host of this Dispatch's own, or an
// issue key of a project this Dispatch holds. No line is stored: each is written when the record,
// its dry run or the results read answers it, by the projects Dispatch holds then.
type lineWords struct {
	// issueKey matches a word holding an issue key of a project this Dispatch holds; nil when it
	// holds no project (lineWordsFor).
	issueKey *regexp.Regexp
	// hosts are the host names of this Dispatch's own origins in lower case (text.Origins.Hosts:
	// DISPATCH_SERVER_URL's and each of DISPATCH_SERVED_ORIGINS' and DISPATCH_FORMER_ORIGINS'), so
	// a link to any of them written without its scheme is dropped too; none when no origin is
	// configured.
	hosts []string
	// punctuation is the punctuation a plain word may hold: plainPunctuation, which lineWordsFor
	// sets, and which a test widens by one rune to show its property can fail.
	punctuation string
}

// plainPunctuation is the punctuation a word of a pull-request body line may hold besides visible
// letters and digits (plainWord).
// Runes: . , ; : ! ? ' " - ( ) /
// The line drops whole every word that holds any other rune: every other ASCII punctuation mark
// and symbol (`*`, `_` and `~` for emphasis and strikethrough, where `_X_` at a word's edge hides
// where a key ends; the backtick; `<` and `>` for HTML tags and comments; `[` and `]` for links;
// `\` for escapes; `&` for character references; `$` for math; `@` and `#` for mentions and
// references; and the rest), every Unicode punctuation mark and symbol (dashes and quotation marks
// among them), every combining mark, every number that is no decimal digit (superscripts,
// fractions, Roman numerals), every default-ignorable code point (the zero-width space, variation
// selectors and the Hangul filler letters among them), every control code point that is no white
// space (white space ends a word), and every private-use and unassigned code point. Many of these
// can split, join, hide or forge a key or a host once GitHub renders the line, which one word read
// alone cannot see; rather than list which, the rule allows these few runes and nothing else, which
// closes that class.
// Three look-alikes pass by design: a letter or digit of another script that looks like a Latin
// letter or digit, such as Cyrillic `А` in `АСМЕ-12`; a letter that looks like the key's `-`, such
// as the prolonged sound mark `ー` in `ACMEー12`; and GitHub's `:name:` emoji shortcodes, such as
// `:one:`, a picture that can look like a digit. None is made of the characters of a key.
// Excluding the letters and digits of other scripts would break international text, and excluding
// `:` would drop from the line every word of ordinary prose that ends in `:`.
// The cost is that a word such as `Vec<u8>`, `$PATH`, `ENVOY_TOKEN`, `a->b` or `it’s` leaves the
// line, while the record keeps the whole reading.
const plainPunctuation = `.,;:!?'"-()/`

// plainWord reports whether every rune of word is a visible letter, a digit or one of
// punctuation. A letter that is a default-ignorable code point, such as the Hangul fillers
// U+115F, U+1160, U+3164 and U+FFA0, which render as nothing, is no plain letter: it could sit
// inside a key unseen.
func plainWord(word, punctuation string) bool {
	for _, r := range word {
		letter := unicode.IsLetter(r) &&
			!unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector, unicode.Cf)
		if !letter && !unicode.IsDigit(r) && !strings.ContainsRune(punctuation, r) {
			return false
		}
	}
	return true
}

// privateHost and tailnetHost are the two host rules of .github/scripts/check-private-names.sh,
// read in any case as that script reads them: a host below `.internal.`, and a Tailscale MagicDNS
// host, a DNS label then `.ts.net` with no ASCII letter or digit after it. privateHost also takes
// a host that ends in `.internal` with no ASCII letter or digit after it (a full stop, a
// parenthesis or a hyphen included). Both read case-insensitively, so the Kelvin sign U+212A and
// the long s U+017F, which fold to `k` and `s`, count as letters after a host too, while `é` does
// not. privateHost's trailing `.internal` is what the script refuses only in a pull request's own
// text (check-pr-text.sh turns it on there), where it still lets metadata.google.internal and
// host.docker.internal pass: over the whole repository it reads no such ending, since those names
// are well known and not private there. The line is pasted into public text with no reader in
// between, so it is stricter than either on purpose. The line drops every word holding one,
// written without a scheme too, the two well-known names and the script's reserved example hosts
// with them, since no line needs such a host.
var (
	privateHost = regexp.MustCompile(`(?i)[[:alnum:]-]+[.]internal([^[:alnum:]]|$)`)
	tailnetHost = regexp.MustCompile(`(?i)[[:alnum:]-]+[.]ts[.]net([^[:alnum:]]|$)`)
)

// readLineWords is lineWords for every project q reads and for this Dispatch's own origins.
func (s *server) readLineWords(ctx context.Context, q queryer) (lineWords, error) {
	rows, err := q.Query(ctx, `select key from projects`)
	if err != nil {
		return lineWords{}, err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return lineWords{}, err
	}
	return lineWordsFor(keys, s.deps.Origins), nil
}

// lineWordsFor is lineWords for the projects keys names and the Dispatch at origins. A word
// holds an issue key where one of those keys stands in it, in any case, at the word's start or
// after a character that is neither a letter nor a digit, followed by `-` and a number that ends
// there: at the word's end, or before a character that is neither a letter, a digit, nor a `.`
// that a digit follows. So `ACME-12's`, `(ACME-12)`, `fix/acme-12-lines` and
// `legion-acme-acme-12-tester` hold ACME-12, and the lower case is caught because branch names and
// role tokens spell a key so. `UTF-8`, `SHA-256`, `x86-64` and `TEST-1` hold no key while no
// project bears that name, and `kernel-6.8` holds none even where a project KERNEL exists, since a
// number running on into a decimal part is a version. A shape alone, such as [A-Z]+-[0-9]+, would
// drop UTF-8 and SHA-256 too, which is why the keys are the projects Dispatch holds.
func lineWordsFor(keys []string, origins text.Origins) lineWords {
	words := lineWords{punctuation: plainPunctuation, hosts: origins.Hosts()}
	if len(keys) == 0 {
		return words
	}
	quoted := make([]string, len(keys))
	for index, key := range keys {
		quoted[index] = regexp.QuoteMeta(key)
	}
	words.issueKey = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])(?:` + strings.Join(quoted, "|") +
		`)-[0-9]+(?:$|[^\p{L}\p{N}.]|\.(?:$|[^0-9]))`)
	return words
}

// drops reports whether the line leaves word out: when it is not a plain word (plainWord), or
// when the word as written, or as NFKC reads it (fullwidth and mathematical letters as their
// plain forms), holds what the line never carries.
func (w lineWords) drops(word string) bool {
	return !plainWord(word, w.punctuation) || w.holds(word) || w.holds(norm.NFKC.String(word))
}

// holds reports whether word holds `://`, a private host, a host of this Dispatch's own or an
// issue key of a project this Dispatch holds.
func (w lineWords) holds(word string) bool {
	return holdsLink(word) || privateHost.MatchString(word) || tailnetHost.MatchString(word) ||
		w.holdsHost(word) || (w.issueKey != nil && w.issueKey.MatchString(word))
}

// holdsHost reports whether word holds a host of this Dispatch's own, in any case: none with no
// hosts, so the word is lowered only where one can match.
func (w lineWords) holdsHost(word string) bool {
	if len(w.hosts) == 0 {
		return false
	}
	lower := strings.ToLower(word)
	return slices.ContainsFunc(w.hosts, func(host string) bool { return host != "" && strings.Contains(lower, host) })
}

// keep is text's words joined by single blanks, less every word the line drops.
func (w lineWords) keep(text string) string {
	return w.keepThrough(text, math.MaxInt)
}

// keepThrough is keep stopped once what it has kept is longer than budget runes. cut reads no more
// of a text than that (text.HeadWords reads its first budget runes and whether there are more), so
// a word past that point can change no line, and judging it would cost work that grows with the
// text and changes nothing.
func (w lineWords) keepThrough(text string, budget int) string {
	var kept strings.Builder
	runes := 0
	for word := range strings.FieldsSeq(text) {
		if runes > budget {
			break
		}
		if w.drops(word) {
			continue
		}
		if kept.Len() > 0 {
			kept.WriteByte(' ')
			runes++
		}
		kept.WriteString(word)
		runes += utf8.RuneCountInString(word)
	}
	return kept.String()
}

// blockContent is a typed block's own content as markdown: what stands between its opening line
// and its closing one, rendered from node as a document of its own, so neither the directive's
// line nor its attributes are in it and every link and every dispatch:// reference is. Its one
// use is the content typedBlocksIn hands visit for a block the document's read gives no byte
// range for. That is every block of a document whose read with blocks failed, which
// typedBlockMarkdown then reads with Text alone and gives no text for any block. Every other
// typed block's content is cut from its stored text (blockTextContent). node comes from the
// parse of the document's live rendering, which writes every typed block's id, so this
// rendering writes no id that the document does not hold. A block holding nothing has no
// content and so no tree; one whose content cannot be rendered apart from its document is logged
// and has none either, since the read's other fields do not depend on it.
func blockContent(node *pmdoc.Node) string {
	if len(node.Children) == 0 {
		return ""
	}
	markdown, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: node.Children})
	if err != nil {
		id, _ := node.Attrs[pmdoc.BlockIDAttr].(string)
		slog.Warn("dispatch: render a typed block's content for its tree", "type", node.Type, "block", id, "error", err)
		return ""
	}
	return markdown
}

// checkResultLine is the pull-request body line one recorded result implies. Dispatch writes it
// rather than each caller, so every writer writes one grammar. Its reading carries no word
// holding `://` (holdsLink), no private or Dispatch host, no word that is not plain but for the
// ellipsis that marks a cut, and no word holding an issue key of a project Dispatch holds as
// lineWordsFor reads one (lineWords). A public host written as `www.` and a domain, which GitHub
// renders as a link, is kept, and the check's block id and the role are printed as written.
//
// The tail is the reading the role recorded (Observed) and not the check's own words, which
// every reader of the pull request can read on the issue and which a pass and a fail would
// carry alike: the line's whole purpose is to say what was seen. What words keeps of a reading
// is cut, when it is longer than the budget, and marked with an ellipsis, so a reader can tell a
// cut line from a short one; the cut falls at a word boundary where the budget's first runes hold
// one (cut). A result with no reading says so, since a line that simply stopped after the role
// would read as a reading nobody recorded, and a reading of which nothing is left after the cut
// says that, whether words kept nothing of it or the cut's second judging dropped what it kept.
//
// A result stored with no role (Role "") reads "recorded with no role of the issue" in place of
// "recorded by <role>", which is true for a session that holds no role, for a session whose
// credential does not prove it on a proven-sessions project, and for a person. The line names
// neither the session nor the issue: the issue's key is a word the reading leaves out, for the
// reason the reading does.
func checkResultLine(check resolvedCheck, result model.CheckResult, words lineWords) string {
	recorder := "by " + result.Role
	if result.Role == "" {
		recorder = "with no role of the issue"
	}
	line := fmt.Sprintf("- Check %s (%s): %s at %s, recorded %s.",
		check.BlockID, check.Attributes.When, result.Verdict, result.CommitSHA, recorder)
	if strings.TrimSpace(result.Observed) == "" {
		return line + " The role recorded no reading."
	}
	tail := words.cut(words.keepThrough(result.Observed, checkResultReadingRunes))
	if tail == "" {
		return line + " The reading holds only words this line leaves out."
	}
	return line + " " + tail
}

// cut is kept, the words w kept of a text, cut at a word boundary to checkResultReadingRunes with
// an ellipsis where it was cut, so a reader can tell a cut line from a short one
// (text.HeadWords). HeadWords cuts inside a word when the budget's first runes hold no blank, and
// what it keeps of that word can hold a key the whole word did not (`ACME-12xyz` cut to
// `ACME-12`), so a cut text is kept by w once more. cut is empty when nothing is left: when kept
// is, or when w keeps nothing of the cut text, so a caller decides that nothing is left from what
// cut answers and never prints a bare ellipsis.
func (w lineWords) cut(kept string) string {
	head, cut := text.HeadWords(kept, checkResultReadingRunes)
	if !cut {
		return head
	}
	if head = w.keep(head); head == "" {
		return ""
	}
	return head + "…"
}

// sessionOf is the session a result was recorded by, empty for a person's.
func sessionOf(actor model.Actor) string {
	if actor.Kind == "session" {
		return actor.ID
	}
	return ""
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// refuseResultScreenshots holds a result's screenshots to image documents of the recording
// issue or of the check's issue, named by their dispatch:// reference.
func (s *server) refuseResultScreenshots(ctx context.Context, q queryer, issueKey, checkIssueKey string, screenshots []string) error {
	for _, screenshot := range screenshots {
		ref, ok := text.ParseRef(screenshot, text.Origins{})
		if !ok || ref.Kind != "artifact" || ref.IssueKey == "" ||
			(ref.IssueKey != issueKey && ref.IssueKey != checkIssueKey) {
			return errorf(apicode.ResultInput,
				"screenshot %q names no image document of %s or %s", screenshot, issueKey, checkIssueKey)
		}
		var found bool
		err := q.QueryRow(ctx, `
			select true from artifacts where issue_key = $1 and slug = $2 and kind = 'image'
		`, ref.IssueKey, ref.ID).Scan(&found)
		if errors.Is(err, pgx.ErrNoRows) {
			return errorf(apicode.ResultInput,
				"screenshot %q names no image document of %s or %s", screenshot, issueKey, checkIssueKey)
		}
		if err != nil {
			return fmt.Errorf("read screenshot %q: %w", screenshot, err)
		}
	}
	return nil
}

// readThroughPullRequests teaches Dispatch the pull requests GitHub names for a result's
// commit when that commit is the head of none it already knows for the check's issue, so a
// result recorded at the head of a pull request no event has reached Dispatch for stands at
// that head at once. It asks about the check's own issue and reads through repo, the one the
// commit is taken to be of: the linked repository refuseUnknownCommit answered before the write
// (results_linked.go), and else the repository the check's issue resolves to. So the pull
// request of a linked repository is learned from that repository, not from the one the issue
// resolves to, which does not hold the commit. A nil repo — a deployment with no App key, an
// issue resolving to no repository, or a resolve that failed — leaves nothing to read through,
// and it is answered before the database is read, since no head this read found could be used.
//
// It never fails the record: the row is written, and a head Dispatch could not learn leaves
// the result read exactly as it would have been without the call.
func (s *server) readThroughPullRequests(ctx context.Context, checkIssueKey, sha string, repo *string) {
	if repo == nil || s.deps.Store == nil || s.deps.Store.Pool == nil {
		return
	}
	known, err := s.deps.Attributor.HeadAttributedTo(ctx, s.deps.Store.Pool, checkIssueKey, sha)
	if err != nil {
		slog.Warn("dispatch: read the pull request heads of a recorded result", "issue", checkIssueKey, "error", err)
		return
	}
	if known {
		return
	}
	if _, _, err := s.deps.Attributor.ReadThroughCommitPulls(
		ctx, s.deps.Store.Pool, s.deps.GitHub, s.deps.Events, *repo, sha, time.Now()); err != nil {
		slog.Info("dispatch: GitHub named no pull request for a recorded result's commit",
			"repo", *repo, "commit", sha, "error", err)
	}
}
