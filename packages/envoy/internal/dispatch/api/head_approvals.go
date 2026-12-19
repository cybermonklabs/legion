package api

// head_approvals.go is POST and GET /api/v2/head-approvals, which their row files serve at
// /api/v1/head-approvals too: a session's approval of a pull request's head, the approval of a
// head that no Legion issue owns which a session gives, and the read of both kinds of approval of
// one pull request, a session's and a GitHub review the merge window holds.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// headApprovalInput is POST /api/v2/head-approvals's body.
type headApprovalInput struct {
	Repo    string `json:"repo" required:"true"`
	Number  int    `json:"number" required:"true"`
	HeadSHA string `json:"head_sha" required:"true"`
}

// headApprovalsQuery is GET /api/v2/head-approvals's query: the pull request whose approvals it
// reads.
type headApprovalsQuery struct {
	Repo   string `query:"repo" required:"true"`
	Number int    `query:"number" required:"true"`
}

// headApproval is one session's approval of a pull request's head, as both routes answer it.
type headApproval struct {
	ID        string      `json:"id" description:"The approval's id: a reader names it head_approvals:<id>."`
	Repo      string      `json:"repo" description:"The pull request's repository, owner/name in lower case."`
	Number    int         `json:"number" description:"The pull request's number."`
	HeadSHA   string      `json:"head_sha" description:"The head the session approved, the pull request's head when it was recorded."`
	Session   string      `json:"session" description:"The session that approved it, the one its broker-issued token proved."`
	Actor     model.Actor `json:"actor" description:"The actor that recorded it."`
	CreatedAt time.Time   `json:"created_at" description:"When it was recorded."`
}

// reviewApproval is one GitHub review of the pull request as the merge window holds it.
type reviewApproval struct {
	ReviewID      int64     `json:"review_id" description:"GitHub's id of the review."`
	Reviewer      string    `json:"reviewer" description:"The review's author, as GraphQL spells the login: an App's name[bot] is name."`
	ReviewerType  string    `json:"reviewer_type" description:"GitHub's account type of the reviewer: User for a person, Bot for an App; empty where no event or read said."`
	State         string    `json:"state" description:"APPROVED, CHANGES_REQUESTED or DISMISSED: the reviewer's latest opinion."`
	CommitSHA     string    `json:"commit_sha" description:"The commit of the review: the one its authenticated review event carried where head_from_event is true, and otherwise the head GitHub's listing moved it to."`
	HeadFromEvent bool      `json:"head_from_event" description:"Whether an authenticated review event wrote the review, so commit_sha is the commit it was given on."`
	WriteAccess   bool      `json:"write_access" description:"Whether GitHub's writers-only read listed the reviewer: an approval counts only where it did."`
	SubmittedAt   time.Time `json:"submitted_at" description:"When the review was submitted."`
}

// headApprovals is GET /api/v2/head-approvals's answer.
type headApprovals struct {
	Repo          string           `json:"repo" description:"The pull request's repository, owner/name in lower case."`
	Number        int              `json:"number" description:"The pull request's number."`
	HeadApprovals []headApproval   `json:"head_approvals" description:"Each session's approval of a head of the pull request, oldest first."`
	Reviews       []reviewApproval `json:"reviews" description:"Each GitHub review of the pull request the merge window holds, by submission time and review id."`
}

// headApprovalRepository is repo as both routes read it: owner/name, in lower case. Any other
// value is 400 HEAD_APPROVAL_INPUT.
func headApprovalRepository(repo string) (string, error) {
	owner, name, err := refs.ParseGitHubRepo(repo)
	if err != nil {
		return "", errorf(apicode.HeadApprovalInput, "repo must be a repository owner/name (got %q)", repo)
	}
	return strings.ToLower(owner + "/" + name), nil
}

// headApprovalOf is the answer form of a stored approval.
func headApprovalOf(stored delivery.HeadApproval) (headApproval, error) {
	var actor model.Actor
	if err := json.Unmarshal(stored.Actor, &actor); err != nil {
		return headApproval{}, fmt.Errorf("decode the actor of head approval %s: %w", stored.ID, err)
	}
	return headApproval{ID: stored.ID, Repo: stored.Repo, Number: stored.Number, HeadSHA: stored.HeadSHA, Session: stored.Session,
		Actor: actor, CreatedAt: stored.CreatedAt}, nil
}

// createHeadApproval records the calling session's approval of a pull request's head, POST
// /api/v2/head-approvals and its /api/v1 path, and answers it: 201 for a new approval, 200 for one
// the session recorded before.
//
// The session comes from the credential alone, and only a token the secrets broker issued proves
// one (credentialBrokerToken): the shared agent token, a personal token and a service-account
// token are 403 HEAD_APPROVAL_SESSION_REQUIRED from the request alone, before anything reads the
// store or GitHub (refuseHeadApprovalCredential, the row's RefuseBeforeCaller); a sign-in is the
// same 403 once it resolves, and a request with no credential is answered as every route answers
// it. Then GitHub's answer decides, read now through the App (Attributor.ReadHeadAuthors): a head
// that is not the pull request's current head is 409 HEAD_NOT_CURRENT; a pull request whose
// commits GitHub listed in part, whose commit list ends at another commit than that head, or that
// names no author session, is 409 HEAD_AUTHOR_UNKNOWN, so only a GitHub approval passes its head;
// and a caller that one of its commits' Omp-Session trailers, its body or its Legion footer names
// is 403 HEAD_APPROVAL_BY_AUTHOR. A task subagent records with its parent's session, so it is
// refused as its parent is.
func (s *server) createHeadApproval(w http.ResponseWriter, r *http.Request) {
	switch presented, _ := s.credentialOf(r); presented {
	case credentialBrokerToken:
	case credentialSignIn, credentialNoBearer:
		if _, _, err := s.optionalActor(r); err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		writeHeadApprovalSessionRequired(w, r)
		return
	default:
		// refuseHeadApprovalCredential has answered these already where the route is mounted.
		writeHeadApprovalSessionRequired(w, r)
		return
	}
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if actor.Credential == nil || actor.Credential.Session == "" {
		writeHeadApprovalSessionRequired(w, r)
		return
	}
	if !headApprovalOriginKnown(actor.Credential) {
		writeError(w, r, apicode.HeadApprovalSessionOrigin, "only a session a person or a role pod started approves a head: "+
			"a person's sign-in or machine login, an entry naming a person, or an account entry naming no person and no project; "+
			"a job's token (a workflow's, a job pod's, a Google account's) approves no head")
		return
	}
	session := actor.Credential.Session
	input := v2Body[headApprovalInput](r)
	repo, err := headApprovalRepository(input.Repo)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.Number < 1 || !resultCommitSHA.MatchString(input.HeadSHA) {
		writeError(w, r, apicode.HeadApprovalInput, "number must be 1 or more, and head_sha 40 lowercase hexadecimal characters")
		return
	}
	authors, err := s.deps.Attributor.ReadHeadAuthors(r.Context(), s.deps.GitHub, repo, input.Number)
	switch {
	case errors.Is(err, githubapp.ErrNoAppKey):
		writeError(w, r, apicode.GitHubAppUnconfigured, err.Error())
		return
	case errors.Is(err, delivery.ErrPullRequestNotFound):
		writeError(w, r, apicode.NotFound, fmt.Sprintf("GitHub holds no pull request %s#%d", repo, input.Number))
		return
	case err != nil:
		writeError(w, r, apicode.GitHubUnreadable, fmt.Sprintf("read %s#%d: %s", repo, input.Number, gitHubReason(err)))
		return
	}
	if authors.Head != input.HeadSHA {
		writeError(w, r, apicode.HeadNotCurrent, fmt.Sprintf("%s#%d's head is %s, not %s: an approval of an earlier head does not carry",
			repo, input.Number, authors.Head, input.HeadSHA))
		return
	}
	if !authors.Complete() {
		writeError(w, r, apicode.HeadAuthorUnknown, fmt.Sprintf("GitHub listed %d of the %d commits of %s#%d, so a trailer of another may name another author; only a GitHub approval passes this head",
			authors.Listed, authors.Commits, repo, input.Number))
		return
	}
	if !authors.OfHead() {
		writeError(w, r, apicode.HeadAuthorUnknown, fmt.Sprintf("GitHub's commit list of %s#%d ends at %s, not at its head %s, so its trailers are no word of that head's authors; only a GitHub approval passes this head",
			repo, input.Number, authors.LastListed, authors.Head))
		return
	}
	if len(authors.Sessions) == 0 {
		writeError(w, r, apicode.HeadAuthorUnknown, fmt.Sprintf("no Omp-Session trailer of %s#%d's commits, and nothing in its body or Legion footer, names a session; only a GitHub approval passes this head",
			repo, input.Number))
		return
	}
	if slices.Contains(authors.Sessions, session) {
		writeError(w, r, apicode.HeadApprovalByAuthor, fmt.Sprintf("session %s is an author of %s#%d: an author's approval does not count",
			session, repo, input.Number))
		return
	}
	recorded, err := json.Marshal(actor.Recorded())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	stored, created, err := delivery.RecordHeadApproval(r.Context(), tx, delivery.HeadApproval{
		Repo: repo, Number: input.Number, HeadSHA: input.HeadSHA, Session: session, Actor: recorded,
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer, err := headApprovalOf(stored)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	WriteJSON(w, status, answer)
}

// refuseHeadApprovalCredential is POST /api/v2/head-approvals's RefuseBeforeCaller: from the
// request alone (credentialOf reads its Authorization header and compares the bearer with the
// shared token in memory), it refuses the shared agent token, a service-account token and a
// personal token 403 HEAD_APPROVAL_SESSION_REQUIRED before the limited-token gate looks a personal
// token up and records its use. A broker-issued token, a sign-in and a request with no credential
// go on to the handler.
func (s *server) refuseHeadApprovalCredential(w http.ResponseWriter, r *http.Request) bool {
	switch presented, _ := s.credentialOf(r); presented {
	case credentialSharedToken, credentialServiceToken, credentialPersonalToken:
		writeHeadApprovalSessionRequired(w, r)
		return true
	}
	return false
}

// writeHeadApprovalSessionRequired is the refusal of an approval under a credential that proves no
// session.
func writeHeadApprovalSessionRequired(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, apicode.HeadApprovalSessionRequired, "only a token the secrets broker issued to a session approves a head: "+
		"the shared agent token, a personal token, a service-account token and a sign-in name no session")
}

// headApprovalOriginKnown answers whether a broker-issued credential comes from a session a person
// or a role pod started, whose approval of a head stands, from what the broker's answer proves
// (Credential.Principal, ciphertoken.Caller.Principal's forms, Scopes, ProjectScope and Projects):
// a person's own sign-in or a machine login a person signed in on (person:), a Dispatch sign-in
// (consented:), and an operator's entry naming a person (named:<projects>:<person>), a role pod's
// account entry, unless it holds legion-status, which the broker grants a Legion daemon's own token
// alone; and, of the tokens naming no person, only an account entry's that names no person and no
// project: its service a Kubernetes account (oauthwire.AccountSubjectPrefix), the project scope
// named and no project. Every job token is refused, whatever its identity: a pod account's
// (public, or named with its one project, as a probe's or a monitor's job entry mints), a
// workflow's (its service is <repository>/<workflow path>@<ref>) and a Google account's; so is a
// machine nobody signed in on, which the sign-in check refuses first. The broker refuses to start
// on one account that is both a job account and an entry naming neither a person nor a project, so
// the two shapes of a Kubernetes account's token do not overlap.
//
// The broker's answer names no entry, so every token an account entry naming a person mints reads
// as a role pod's, and this test lets it through: a workflow's under such an entry, and an entry
// with a fixed session that a scheduled job or a run pod holds. A subject token type in the
// broker's answer would close the first; the second closes only when such an entry becomes a job
// entry.
func headApprovalOriginKnown(credential *model.Credential) bool {
	principal := credential.Principal
	switch {
	case strings.HasPrefix(principal, "person:"), strings.HasPrefix(principal, "consented:"):
		return true
	case strings.HasPrefix(principal, "named:"):
		return !slices.Contains(credential.Scopes, model.ScopeLegionStatus)
	case strings.HasPrefix(principal, "service:"):
		return credential.ProjectScope == ciphertoken.ProjectScopeNamed && len(credential.Projects) == 0 &&
			strings.HasPrefix(strings.TrimPrefix(principal, "service:"), oauthwire.AccountSubjectPrefix)
	}
	return false
}

// listHeadApprovals answers GET /api/v2/head-approvals and its /api/v1 path: every approval
// Dispatch holds of the pull request repo= and number= name, of both kinds (delivery.ReadHeadApprovals).
func (s *server) listHeadApprovals(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	query := v2Query[headApprovalsQuery](r)
	repo, err := headApprovalRepository(query.Repo)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if query.Number < 1 {
		writeError(w, r, apicode.HeadApprovalInput, "number must be 1 or more")
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	sessions, reviews, err := delivery.ReadHeadApprovals(r.Context(), pool, repo, query.Number)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer := headApprovals{Repo: repo, Number: query.Number, HeadApprovals: make([]headApproval, 0, len(sessions)), Reviews: make([]reviewApproval, 0, len(reviews))}
	for _, stored := range sessions {
		approval, err := headApprovalOf(stored)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		answer.HeadApprovals = append(answer.HeadApprovals, approval)
	}
	for _, review := range reviews {
		answer.Reviews = append(answer.Reviews, reviewApproval(review))
	}
	WriteJSON(w, http.StatusOK, answer)
}
