package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

// writeGitHubAppRefusal answers a github_app field the broker does not answer
// (requests.ErrGitHubAppFieldRefused) 400 GITHUB_APP_FIELD_REMOVED, and reports true: every one
// with BROKER_GITHUB_APP_FIELD=off, with the message a broker before the answer gave, and one the
// broker cannot serve, naming why. The field is declared on each body that takes it, rather than
// left to readJSON's refusal of a field the body does not take, because that refusal is 400
// INVALID_REQUEST on POST /v1/requests: agent-secrets of an earlier release reads that code as a
// broker from before github_app and sends the same request again without it, which would run its
// command with a token wider than the one it asked for. A body that carries github_app beside a
// field the route does not take is refused at that field first, since the body is read once; no
// released command line sends such a body.
func writeGitHubAppRefusal(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, requests.ErrGitHubAppFieldRefused) {
		return false
	}
	writeError(w, http.StatusBadRequest, "GITHUB_APP_FIELD_REMOVED", err.Error())
	return true
}

// readNarrowing reads field, a body's github_app (requests.Machine.GitHubAppNarrowing), for op, and
// reports false once it has answered the refusal: 400 GITHUB_APP_FIELD_REMOVED, or 503 POLICY_STALE
// where this process cannot reach the committed policy, whose setting says whether the broker takes
// the field at all.
func (s *server) readNarrowing(w http.ResponseWriter, r *http.Request, op string, field json.RawMessage) (requests.GitHubAppNarrowing, bool) {
	narrowing, err := s.deps.Machine.GitHubAppNarrowing(r.Context(), field)
	switch {
	case err == nil:
		return narrowing, true
	case writeGitHubAppRefusal(w, err), writePolicyStale(w, op, err):
	default:
		writeInternal(w, op, err)
	}
	return requests.GitHubAppNarrowing{}, false
}

// gitHubAppAnswer is the github_app object a release answers for a body that carried one: the
// narrowing it applied, as the body named it, which a released client compares with what it
// asked for before it runs anything.
type gitHubAppAnswer struct {
	// The one GitHub account whose installation the token was minted for, lowercased, as the
	// body's github_app named it.
	Owner string `json:"owner"`
	// The repositories of that account the token reaches, without the account, sorted and each
	// once; absent when the body named none, which is every repository of that account the
	// profile the request was served as reaches.
	Repositories []string `json:"repositories,omitempty"`
	// True when the body's read_only asked for a token that reads alone: the broker then mints
	// each of actions, checks, contents, metadata, pull_requests and statuses at read where the
	// profile holds it, and none it does not. Absent otherwise, when the token holds the
	// profile's own permissions.
	ReadOnly bool `json:"read_only,omitempty"`
}

// writeProfileRefusal answers the refusals of a GitHub profile that POST /v1/requests and the
// release route share, and reports true, so neither route can answer the same refusal
// differently. Each route asks it before its own arms: neither class is ever wrapped in an
// error another arm answers.
//
// 400 TARGET_REFUSED is a target the profile cannot serve (requests.ErrTargetRefused): outside
// the profile, on a name with no github block, or missing on a value-token profile of several
// accounts. Its message names the profile's accounts and repositories, so the caller names a
// target inside them. 400 TARGET_REPOSITORIES_REFUSED (requests.ErrTargetRepositoriesRefused)
// reports a repository target for a profile served from a github-installations secret when
// the profile lists no repositories or the target names only a subset for the account.
// The message names the account and any repositories the profile lists for that account.
//
// 422 PROFILE_MINT_REFUSED is a scope the minter refused (secrets.ErrMintNarrowingRefused): its
// permissions cut to what an installation holds leave none but metadata, a bare token of more
// than one installation, or GitHub refused a repository it names; the message says which, and the
// profiles file or the caller's target fixes it. So is an App with no installation on an account
// the scope names (secrets.ErrMintNoInstallation) that Create's check mint found before anybody
// was asked; a release wraps that same refusal in requests.ErrMintFailed and answers it 502
// MINT_FAILED, as it answers every failed mint, so it is not answered here.
//
// Either way Create wrote nothing and asked nobody, and a release released nothing.
func writeProfileRefusal(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, requests.ErrTargetRepositoriesRefused):
		writeError(w, http.StatusBadRequest, "TARGET_REPOSITORIES_REFUSED", err.Error())
	case errors.Is(err, requests.ErrTargetRefused):
		writeError(w, http.StatusBadRequest, "TARGET_REFUSED", err.Error())
	case errors.Is(err, secrets.ErrMintNarrowingRefused),
		errors.Is(err, secrets.ErrMintNoInstallation) && !errors.Is(err, requests.ErrMintFailed):
		writeError(w, http.StatusUnprocessableEntity, "PROFILE_MINT_REFUSED", err.Error())
	default:
		return false
	}
	return true
}

// projectAccessUnavailable is the one sentence a session reads for a 503
// PROJECT_ACCESS_UNAVAILABLE. It names no project: what the K3 client answered names the tag's
// project key ("dispatch answered /api/v2/projects/PRIV/membership 503"), and the broker names no
// project to a session, so that text goes to the broker's log alone
// (writeProjectAccessUnavailable).
const projectAccessUnavailable = "the broker could not ask Dispatch about the project of a requested secret, so nothing was decided or released; ask again once Dispatch answers"

// writeProjectAccessUnavailable logs err, which names the project Dispatch was asked about, and
// answers the session 503 PROJECT_ACCESS_UNAVAILABLE with projectAccessUnavailable alone.
func writeProjectAccessUnavailable(w http.ResponseWriter, op string, err error) {
	slog.Warn("broker: "+op+": Dispatch could not be asked about a project", "error", err)
	writeError(w, http.StatusServiceUnavailable, "PROJECT_ACCESS_UNAVAILABLE", projectAccessUnavailable)
}

// policyStale is the one sentence a caller reads for a 503 POLICY_STALE: the broker process it
// reached could not use the committed policy revision, after the one catch-up load it may take,
// so it decided, released and reread nothing. The error itself, which names revisions and digests,
// goes to the broker's log alone (writePolicyStale). Another try reaches the same or another
// process, which has the revision or loads it.
const policyStale = "the broker's policy is behind the committed policy revision, so nothing was decided, released or reread; send it again shortly"

// writePolicyStale answers err, a policy.ErrPolicyStale, 503 POLICY_STALE with policyStale, and
// logs it at WARN under op, and reports whether it did: any other error is the caller's.
func writePolicyStale(w http.ResponseWriter, op string, err error) bool {
	if !errors.Is(err, policy.ErrPolicyStale) {
		return false
	}
	logPolicyStale(op, err)
	writeError(w, http.StatusServiceUnavailable, "POLICY_STALE", policyStale)
	return true
}

// writePolicyUnusable is writePolicyStale for a route that does not declare POLICY_STALE: this process
// cannot use the committed policy, which an activation alone never causes, so the route answers as it
// does whenever it cannot do its work. The answer's completion line names the cause all the same.
func writePolicyUnusable(w http.ResponseWriter, op string, err error) bool {
	if !errors.Is(err, policy.ErrPolicyStale) {
		return false
	}
	if errors.Is(err, context.Canceled) {
		// The caller left while the head was read, which says nothing of the policy.
		answer.FromWriter(w).NoteCallerEnded()
	} else {
		logPolicyStale(op, err)
		answer.PolicyAnswerOf(w).NoteUndecided()
	}
	writeError(w, http.StatusInternalServerError, "INTERNAL", op+" failed")
	return true
}

func logPolicyStale(op string, err error) {
	slog.Warn("broker: "+op+": the policy is behind the committed revision", "error", err)
}

// createRequestBody is POST /v1/requests's exact shape: a signed request object plus optional,
// unsigned fields: session_id, github_app, replaces and fresh_grant. The v8 "secrets"/"reason"/"issue"
// top-level fields are gone — they now live inside the signed request object itself.
type createRequestBody struct {
	// The session's signed request: a compact ES256 JWS, signed with the session's key and
	// addressed to the broker's public URL, naming the secrets (authorization_details) and the
	// reason.
	Request string `json:"request"`
	// Optional: the agent session to notify if the request expires, and the requester's session,
	// both only where the enrollment does not record a session id, as a person's sign-in on a
	// machine does not. Where the enrollment records one, that session is notified and identifies
	// the requester, whatever this names.
	SessionID *string `json:"session_id"`
	// Optional: the narrowing of a stored github-app secret an agent-secrets of a release before
	// --target sends. The request is served as a profile of that secret the profiles file grants
	// the caller at once, narrowed to its account and repositories (requests.Machine.CreateNarrowed).
	// With BROKER_GITHUB_APP_FIELD=off, and where the broker cannot serve it, it is refused 400
	// GITHUB_APP_FIELD_REMOVED, and nothing is requested.
	GitHubApp json.RawMessage `json:"github_app"`
	// Optional: the id of a live grant of the session's own that this request replaces before it
	// ends: a successor request, which asks for that grant's names, target and lifetime and is
	// decided under the policy in force now, as a new request of them is, but is handed back no
	// grant that does not end later than this one (requests.Machine.CreateReplacing).
	// A different lifetime is refused 400 REQUEST_INVALID before a judge-bound or max-grant
	// lifetime refusal is returned. An id that is no UUID is refused 400 GRANT_ID_INPUT,
	// and one that is no live grant of the session's own
	// (an id no grant has, another session's grant, a revoked or an expired one) 404 NOT_FOUND,
	// each alike. One of the session's own that lasts until its session ends is refused
	// 400 GRANT_NEVER_ENDS, before any grant is reused or written. A successor whose end would
	// not be later is refused 409 SUCCESSOR_NOT_LATER, naming the replaced grant's end in
	// replaced_expires_at, with no request, grant or audit row written.
	// A broker from before this field refuses it 400 INVALID_REQUEST and requests nothing.
	Replaces *string `json:"replaces"`
	// True to create a new request without reusing a live grant or joining a pending request.
	// The broker refuses this option with replaces or github_app.
	FreshGrant bool `json:"fresh_grant"`
}

// lifetimeRefusal is the body of POST /v1/requests's 400 GRANT_REQUIRES_LIFETIME, beside the code
// and error every refusal carries.
type lifetimeRefusal struct {
	// The refusal's code, GRANT_REQUIRES_LIFETIME.
	Code string `json:"code"`
	// The secret and the bound that refused the request, and the --ttl that would do, as before
	// max_lifetime_seconds was answered.
	Error string `json:"error"`
	// The longest lifetime, in whole seconds, the request may sign: the bound that refused it, a
	// secret's max-grant tag or the judge seconds of a key the model judge decides, or the
	// smallest such bound where it names several bounded secrets. A client that asks again within
	// it reads its grant's end from the expires_at its release answers, which can come sooner. A
	// broker from before this field leaves it out.
	MaxLifetimeSeconds int `json:"max_lifetime_seconds"`
}

// writeLifetimeRefusal is writeError for a refusal of a create that names maxSeconds, the longest
// lifetime the request may sign, which its body carries as max_lifetime_seconds (lifetimeRefusal).
func writeLifetimeRefusal(w http.ResponseWriter, status int, code, msg string, maxSeconds int) {
	writeJSON(w, status, lifetimeRefusal{Code: code, Error: msg, MaxLifetimeSeconds: maxSeconds})
}

type successorRefusal struct {
	// The refusal's code, SUCCESSOR_NOT_LATER.
	Code string `json:"code"`
	// Why no successor was written, including the replaced grant's end.
	Error string `json:"error"`
	// The replaced grant remains usable until this end. Retry before it.
	ReplacedExpiresAt time.Time `json:"replaced_expires_at"`
}

func writeSuccessorRefusal(w http.ResponseWriter, status int, code, msg string, end time.Time) {
	writeJSON(w, status, successorRefusal{Code: code, Error: msg, ReplacedExpiresAt: end})
}

// sessionRefusal adds pending request details to the usual 409 REQUEST_PENDING response.
type sessionRefusal struct {
	// The refusal's code, REQUEST_PENDING.
	Code string `json:"code"`
	// The refusal's sentence names the pending request, its session id and reason.
	Error string `json:"error"`
	// RequestID is the pending request's id.
	RequestID string `json:"request_id"`
	// SessionID names the enrollment's session or, if unset, the session the request body named,
	// Go-quoted in ASCII where exchange.ValidStoredSession refuses it (requests.DisplaySessionID).
	SessionID *string `json:"session_id"`
	// The pending request's reported title, absent when it supplied no usable title for that ID.
	SessionTitle string `json:"session_title,omitempty"`
	// The reason the request's signed request object gave.
	Reason string `json:"reason"`
	// Whether the request belongs to the asking session, including an unnamed match.
	ThisSession bool `json:"this_session"`
}

// writeSessionRefusal includes the pending request's diagnostics in a refusal, its session name as
// requests.DisplaySessionID shows it.
func writeSessionRefusal(w http.ResponseWriter, status int, code, msg string, refusal *requests.SessionRefusal) {
	writeJSON(w, status, sessionRefusal{
		Code: code, Error: msg, RequestID: refusal.RequestID, SessionID: strPtr(requests.DisplaySessionID(refusal.SessionID)),
		SessionTitle: refusal.SessionTitle, Reason: refusal.Reason, ThisSession: refusal.ThisSession,
	})
}

// reportedSession is the session_id a request body reported, for a refusal line: none when it
// reported none, or reported one the broker would not store (requests.ValidSessionID).
func reportedSession(sessionID *string) string {
	if sessionID == nil || !requests.ValidSessionID(*sessionID) {
		return ""
	}
	return *sessionID
}

// createRequestResponse is POST /v1/requests's exact wire shape: request_id, state, secrets,
// grant_id, record_id, approver, lifetime_seconds, coalesced, fresh_grant, detail, approve_url,
// judge_deciding.
// requests.Request itself carries additional fields (decided_at, decided_by) this route's contract
// does not define, so the handler below builds this dedicated response rather than marshaling the
// Request it gets back from Machine.Create directly.
type createRequestResponse struct {
	// The request's id, which GET /v1/requests/{id} and its cancel route take.
	RequestID string `json:"request_id"`
	// "granted", "pending" (a person must decide it) or "denied".
	State string `json:"state"`
	// How the policy decided each name asked for.
	Secrets []requests.SecretDecision `json:"secrets"`
	// Once granted, the grant to read the values from; null otherwise.
	GrantID *string `json:"grant_id"`
	// The credential-request record the approver decides; null when nobody needs to.
	RecordID *string `json:"record_id"`
	// Who decides it, as its record names them: a person's login (their lowercase email), or
	// "anyone" for a shared secret, which anyone signed in to the broker's approval page may
	// decide. While it is pending it is listed in that person's Dispatch Inbox, linking
	// approve_url; for "anyone", in the Inbox of the person responsible for the agent that asked
	// (the session's operator, a fleet machine's person, or a Legion pod's issue assignee), or in
	// everyone's when no such person is found. Null when the policy decided it at once, so no
	// record names one.
	Approver *string `json:"approver"`
	// How many seconds its grant lasts, as the signed request asked; or, when it asked for none, 12
	// hours; null when every name is tagged default-grant=session and the grant lasts until the
	// session ends. A reused or coalesced request answers
	// its own, which equals the one asked for. A client that asked for a lifetime and reads null,
	// or no such field from a broker before it, was not given that lifetime.
	LifetimeSeconds *int `json:"lifetime_seconds"`
	// True when the request joined an identical pending request of the same session.
	Coalesced bool `json:"coalesced,omitempty"`
	// True when the broker committed a new request in response to fresh_grant.
	FreshGrant bool `json:"fresh_grant,omitempty"`
	// The broker's one sentence about why it denied the request: the secret that refused it and
	// the rule that did, as "GCLOUD_DEMO: requester-not-listed", several joined with "; ". Null
	// when the broker recorded none — every request it did not deny, and a denial whose rule it
	// cannot name. A session reads it to learn that asking for that secret again will not help.
	Detail *string `json:"detail"`
	// While it is pending, its record's page on the broker, <BROKER_PUBLIC_URL>/approve/<record>,
	// where a person signed in to the broker decides it; absent when the policy decided it at once,
	// on a broker with BROKER_SIGNIN=off, which serves no page, and while the model judge holds
	// it, which judge_deciding says instead.
	ApproveURL string `json:"approve_url,omitempty"`
	// True while the model judge holds the request: its keys are ones the judge decides, and no
	// person is asked unless the judge cannot decide it, when the request comes back with its
	// approve_url. Absent for every other request.
	JudgeDeciding bool `json:"judge_deciding,omitempty"`
}

// createRequest requests secrets for the proof-verified caller, never for an enrollment named in
// the body: a session may only ever request secrets for itself. The request object itself (not
// this handler) names the secrets, the reason, and — implicitly, via the policy — the approver.
//
// A google-session secret is checked before any row is written. One this deployment cannot sign for
// is 502 MINT_FAILED, as at a release: its one line is requests.MintFailedMessage, which the check
// wrote, and the answer names the secret and never its stored value or a key version. A request
// whose caller went away first (context.Canceled) is 503 REQUEST_ENDED, writes no line and is
// counted cancelled, as a release is.
func (s *server) createRequest(w http.ResponseWriter, r *http.Request, principal requests.SessionPrincipal) {
	var body createRequestBody
	if !readJSON(w, r, &body, "INVALID_REQUEST") {
		return
	}
	if body.FreshGrant && (body.Replaces != nil || body.GitHubApp != nil) {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "fresh_grant cannot be combined with replaces or github_app")
		return
	}
	var req requests.Request
	var err error
	replaces := derefOr(body.Replaces, "")
	if body.Replaces != nil {
		if _, err := uuid.Parse(replaces); err != nil {
			writeError(w, http.StatusBadRequest, "GRANT_ID_INPUT", "grant ids are UUIDs")
			return
		}
	}
	switch {
	case body.GitHubApp != nil:
		narrowing, ok := s.readNarrowing(w, r, "create request", body.GitHubApp)
		if !ok {
			return
		}
		req, err = s.deps.Machine.CreateNarrowed(r.Context(), principal, body.Request, derefOr(body.SessionID, ""), narrowing, replaces)
	case body.Replaces != nil:
		req, err = s.deps.Machine.CreateReplacing(r.Context(), principal, body.Request, derefOr(body.SessionID, ""), replaces)
	case body.FreshGrant:
		req, err = s.deps.Machine.CreateFresh(r.Context(), principal, body.Request, derefOr(body.SessionID, ""))
	default:
		req, err = s.deps.Machine.Create(r.Context(), principal, body.Request, derefOr(body.SessionID, ""))
	}
	if writeGitHubAppRefusal(w, err) || writeProfileRefusal(w, err) || writePolicyStale(w, "create request", err) {
		return
	}
	var bounded *requests.LifetimeBoundError
	var noProgress *requests.SuccessorNotLaterError
	var pending *requests.SessionRefusal
	switch {
	case rosterUnavailable(w, "create request", err):
		return
	case errors.Is(err, record.ErrRequestInvalid):
		writeError(w, http.StatusBadRequest, "REQUEST_INVALID", err.Error())
		return
	case errors.Is(err, requests.ErrMixedApprovers):
		writeError(w, http.StatusBadRequest, "MIXED_APPROVERS", err.Error())
		return
	case errors.Is(err, requests.ErrDuplicateGoogleAccount):
		writeError(w, http.StatusBadRequest, "DUPLICATE_GOOGLE_ACCOUNT", err.Error())
		return
	case errors.As(err, &bounded):
		writeLifetimeRefusal(w, http.StatusBadRequest, "GRANT_REQUIRES_LIFETIME", err.Error(), bounded.MaxSeconds)
		return
	case errors.Is(err, requests.ErrGrantRequiresLifetime):
		writeError(w, http.StatusBadRequest, "GRANT_REQUIRES_LIFETIME", err.Error())
		return
	case errors.Is(err, requests.ErrReplacedGrantUnknown):
		writeError(w, http.StatusNotFound, "NOT_FOUND", "no such grant")
		return
	case errors.Is(err, requests.ErrReplacedGrantNeverEnds):
		writeError(w, http.StatusBadRequest, "GRANT_NEVER_ENDS", err.Error())
		return
	case errors.As(err, &noProgress):
		writeSuccessorRefusal(w, http.StatusConflict, "SUCCESSOR_NOT_LATER", err.Error(), noProgress.ReplacedExpiresAt)
		return
	case errors.As(err, &pending):
		answer.FromWriter(w).NoteRefusal(answer.RefusalNote{Session: reportedSession(body.SessionID)})
		answer.PolicyAnswerOf(w).NoteRequest(pending.RequestID)
		writeSessionRefusal(w, http.StatusConflict, "REQUEST_PENDING", pending.Error(), pending)
		return
	case errors.Is(err, requests.ErrPendingRequestLimit):
		writeError(w, http.StatusConflict, "PENDING_REQUEST_LIMIT", err.Error())
		return
	case errors.Is(err, requests.ErrSessionIDInvalid):
		writeError(w, http.StatusBadRequest, "SESSION_ID_INPUT", err.Error())
		return
	case errors.Is(err, policy.ErrServedOnlyAsProfiles):
		writeError(w, http.StatusForbidden, "SERVED_ONLY_AS_PROFILES", err.Error())
		return
	case errors.Is(err, policy.ErrProfileRefused):
		writeError(w, http.StatusForbidden, "PROFILE_REFUSED", err.Error())
		return
	case errors.Is(err, policy.ErrUnknownSecret):
		writeError(w, http.StatusBadRequest, "UNKNOWN_SECRET", err.Error())
		return
	case errors.Is(err, requests.ErrProjectAccessUnavailable):
		writeProjectAccessUnavailable(w, "create request", err)
		return
	case errors.Is(err, policy.ErrPendingValue):
		writeError(w, http.StatusBadRequest, "PENDING_VALUE", err.Error())
		return
	case errors.Is(err, pgx.ErrNoRows):
		writeError(w, http.StatusUnauthorized, "PROOF_INVALID", "enrollment is not live")
		return
	case writeMemberKindUncheckable(w, "the secret request", err):
		return
	// The next two take only what would otherwise be the broker's own failure below, so every
	// refusal above keeps its answer.
	case err != nil && errors.Is(r.Context().Err(), context.Canceled):
		answer.FromWriter(w).NoteCallerEnded()
		writeError(w, http.StatusServiceUnavailable, "REQUEST_ENDED", "the request ended before it was decided; send it again")
		return
	case errors.Is(err, requests.ErrMintFailed):
		writeError(w, http.StatusBadGateway, "MINT_FAILED", err.Error())
		return
	case err != nil:
		writeInternal(w, "create request", err)
		return
	}
	answer.PolicyAnswerOf(w).NoteRequest(req.ID)
	writeJSON(w, http.StatusOK, createRequestResponse{
		RequestID:       req.ID,
		State:           req.State,
		Secrets:         req.Secrets,
		GrantID:         req.GrantID,
		RecordID:        req.RecordID,
		Approver:        req.Approver,
		LifetimeSeconds: req.LifetimeSeconds,
		Coalesced:       req.Coalesced,
		FreshGrant:      req.FreshGrant,
		Detail:          req.Detail,
		ApproveURL:      s.pendingApproveURL(req),
		JudgeDeciding:   req.JudgeDeciding,
	})
}

// requestDecision is GET /v1/requests/{id}'s nested "decision" object: who decided the request
// and when.
type requestDecision struct {
	// Who decided it: the approver's login, "session:<enrollment id>" (the session cancelled it),
	// "launcher:<credential id>" (its launcher ended the session, or its operator ended its machine
	// login from one of their machines), "operator:<account>" (the operator of the NATS auth service
	// ended the sign-in or the machine login that the session came from) or "broker" (the session's
	// lease lapsed).
	By string `json:"by"`
	// When it was decided.
	At time.Time `json:"at"`
}

// requestStatusResponse is GET /v1/requests/{id}'s answer: state, grant_id, record_id, approver,
// lifetime_seconds, decided_at, decision, detail, while it is pending approve_url, and who made the
// request, for what and when: session_id, session_id_escaped, reason, secrets and created_at. The read
// answers only a caller of the request's own owner that the request's private project does not
// hide it from (readRequest), so who made it goes to nobody else.
type requestStatusResponse struct {
	// "pending", "granted", "denied", "expired" or "cancelled".
	State string `json:"state"`
	// Once granted, the grant to read the values from; null otherwise.
	GrantID *string `json:"grant_id"`
	// The credential-request record the approver decides; null when nobody needs to.
	RecordID *string `json:"record_id"`
	// Who decides it, as its record names them: a person's login (their lowercase email), or
	// "anyone" for a shared secret, which anyone signed in to the broker's approval page may
	// decide. The record fixes it when the request is made, so a later change to the secret's
	// owner does not move it, and it stays once the request is decided. Null when the policy
	// decided it at once, so no record names one.
	Approver *string `json:"approver"`
	// How many seconds its grant lasts: as the signed request asked, else 15 minutes when any name
	// is human tier and 12 hours otherwise; null for a
	// grant that lasts until the session ends (every name tagged default-grant=session).
	LifetimeSeconds *int `json:"lifetime_seconds"`
	// When it left "pending"; null while pending.
	DecidedAt *time.Time `json:"decided_at"`
	// Who decided it and when; null while pending, when the policy decided it at once, and when it
	// expired.
	Decision *requestDecision `json:"decision"`
	// The broker's one sentence about why it denied the request, as POST /v1/requests answers it:
	// the secret that refused it and the rule that did, as "GCLOUD_DEMO: requester-not-listed".
	// Null when the broker recorded none, a request it did not deny among them.
	Detail *string `json:"detail"`
	// While it is pending, its record's page on the broker, <BROKER_PUBLIC_URL>/approve/<record>,
	// where a person signed in to the broker decides it; absent once it is no longer pending, when
	// the policy decided it at once, on a broker with BROKER_SIGNIN=off, which serves no page, and
	// while the model judge holds it.
	ApproveURL string `json:"approve_url,omitempty"`
	// True while the model judge holds the request, as POST /v1/requests answers it; absent for
	// every other request.
	JudgeDeciding bool `json:"judge_deciding,omitempty"`
	// The enrollment's session id, or the request body's id if the enrollment names none.
	SessionID *string `json:"session_id"`
	// True when session_id is a Go-quoted ASCII representation, not the stored ID itself.
	SessionIDEscaped bool `json:"session_id_escaped,omitempty"`
	// The reason the request's signed request object gave.
	Reason string `json:"reason"`
	// Each name the request asked for, with how the policy decided it ("automatic", "approval"
	// or "deny"), as POST /v1/requests answers them.
	Secrets []requests.SecretDecision `json:"secrets"`
	// When the broker wrote the request.
	CreatedAt time.Time `json:"created_at"`
}

// grantValuesBody is POST /v1/grants/{id}/values's optional body: no body at all releases every
// value as the grant holds it, and so does one naming only what the session says of the release.
// One the route cannot read is refused 400 INVALID_RELEASE.
type grantValuesBody struct {
	// Optional: the command this release starts, as its argument vector. The broker logs it with
	// the grant's reason: its first 32 arguments, each cut to 256 bytes, with `[redacted]` in place
	// of each value of 8 bytes or more that the release hands out, each string of 8 bytes or more
	// in a stored JSON value, each credential of a known form (credentialform) or that the detector
	// finds (credentials.Spans), the argument a curl reads as a cookie, a password, a proxy, a client
	// certificate, a passphrase or a bearer token, and the last word of an argument the cut may have
	// run through. Any other secret in it is logged as sent. It decides nothing about the release.
	// A broker from before this field refuses a body that holds it, as INVALID_NARROWING naming the
	// unknown field, and releases nothing.
	Command []string `json:"command"`
	// Optional: the reason this call of the session gave, which can differ from the reason of the
	// request the grant came of when the call got a live grant back. The broker logs it beside the
	// grant's reason where the two differ, held to a request's rules: the runes a request's
	// reason may not carry dropped and the rest cut to 400 runes. It decides nothing about the
	// release. A broker from before this field refuses a body that holds it, as
	// INVALID_NARROWING naming the unknown field, and releases nothing.
	Reason string `json:"reason"`
	// Optional: the narrowing of a stored github-app secret an agent-secrets of a release before
	// --target sends. The grant's one GitHub profile, whose target must be this narrowing's, is
	// released in the installations form under the stored secret's name, outside the airlock, and
	// the answer echoes it in github_app (requests.Machine.ValuesNarrowed). With
	// BROKER_GITHUB_APP_FIELD=off, and for a grant of another shape, it is refused 400
	// GITHUB_APP_FIELD_REMOVED, and nothing is released.
	GitHubApp json.RawMessage `json:"github_app"`
}

// grantValuesResponse is POST /v1/grants/{id}/values's answer.
type grantValuesResponse struct {
	// When the grant expires; the session can read the values again until then. Null for a grant
	// that lasts until the session ends.
	ExpiresAt *time.Time `json:"expires_at"`
	// Each granted name's value, read fresh from the secret store.
	Values map[string]string `json:"values"`
	// For each name in "values" whose value the broker minted, when that value stops working,
	// where the broker knows it. For a github-installations secret it is when the broker stops
	// serving the stored token, 20 minutes before that token ends. It is not the grant's
	// "expires_at": a value read before the grant ends works until its own time here. Absent when
	// no value has one.
	ValueExpiresAt map[string]time.Time `json:"value_expires_at,omitempty"`
	// For each GitHub profile whose permissions this release cut to what an installation holds,
	// by profile name and then account, every entry the cut left out: "<permission>" for a
	// permission the installation holds none of, "<permission>:<level>" for one it holds at a
	// lower level, which the token holds at that level instead. Absent when no cut left anything
	// out.
	GitHubLeftOut map[string]map[string][]string `json:"github_left_out,omitempty"`
	// The grant's target as its request signed it: one https://github.com/<account> for the
	// account form, or one https://github.com/<account>/<repository> for each repository, sorted.
	// Absent when the grant has no target. A client that signed a target compares it with this,
	// since a broker from before targets reads the signed object without refusing the field and
	// releases the whole profile.
	Locations []string `json:"locations,omitempty"`
	// How to reach the values this release did not hand over: the names the airlock holds back
	// are not in "values" at all, and this says where the proxy that holds them is. Absent when
	// no granted name is behind the airlock, which is every release of a broker with no rules
	// file.
	Airlock *oauthwire.AirlockRelease `json:"airlock,omitempty"`
	// The narrowing this release applied, as a body's github_app field named it; absent for a
	// body with no github_app. A released client that asked for one compares it before it runs.
	GitHubApp *gitHubAppAnswer `json:"github_app,omitempty"`
}

// requestWaitStep is how often a held read reads its request again.
const requestWaitStep = 500 * time.Millisecond

// readRequest answers one request to any enrollment of the principal that made it: the same
// person, the same Legion claim, the same machine (requests.Machine.OwnerAndState), and a request
// of an enrollment that records no owner to that enrollment alone. Everyone else is 403 NOT_YOURS,
// but before that owner check a session other than the one that holds the request is answered 404
// exactly as for an id no request has when the request touches a private project the session
// cannot see, whoever owns it, and 503 PROJECT_ACCESS_UNAVAILABLE when Dispatch could not say
// (requests.Machine.HideRequestFromSession), so NOT_YOURS says only that a request exists in a
// project the caller sees. A read that waited is checked so again when its wait ends.
// With ?wait=N, N a whole number of seconds from 1 to record.MaxRequestWaitSeconds, it holds the
// read while the request is pending (readHeld) and answers the first state that is not pending, or
// pending once N seconds have passed since the request reached the broker
// (answer.Recorder.Arrived), so a slow proof check shortens the hold rather than lengthening it.
// Both are read on the server's clock (Deps.Clock), the one the answer recorder reads the arrival
// on. The state it reads is the database's, so a decision made on either broker process — the
// approval page's, the model judge's, the sweeper's expiry, the session's own cancel — is seen
// within one step of its commit. Any other wait is refused REQUEST_WAIT_INPUT before any read; an
// absent or empty one answers at once, as before the parameter.
//
// A store that fails is 503 DATABASE_UNAVAILABLE, logged at ERROR and counted failed, which
// agent-secrets reads as a failed read and waits through (retryable), where a 500 would end its
// wait with nothing run while the request stays pending. A held read whose caller went away before
// the broker owed its answer, before its wait ran out or in the one step (half a second) after it,
// is 503 REQUEST_ENDED, logs nothing, as the reread's does, and is counted cancelled
// (answer.Recorder.NoteCallerEnded). Any other read that ends early is a store failure: a read
// with no wait owes its answer at once, and the pool sets no statement timeout, so a store that
// stalls holds a read until its caller gives up or the request deadline ends it. That stall is
// logged and counted failed, as it is when it holds the proof check. The wait counts from the
// request's arrival, so a caller that goes away while its proof is still being checked leaves
// inside its wait. One that leaves while the broker looks its enrollment up or records the
// proof's jti does not reach this handler: the proof check ends instead, as `broker: verify proof
// failed`, a failed 503 (sessionCaller). One that leaves during Replay's prune of expired jtis,
// whose error the check ignores, reaches it, and its first read fails inside the window, so it is
// REQUEST_ENDED and counted cancelled, by the rule above.
func (s *server) readRequest(w http.ResponseWriter, r *http.Request, principal requests.SessionPrincipal) {
	enrollmentID := principal.Enrollment
	ctx := r.Context()
	id, ok := pathUUID(w, r, "id", "REQUEST_ID_INPUT", "request")
	if !ok {
		return
	}
	wait, ok := requestWait(w, r.URL.Query().Get("wait"))
	if !ok {
		return
	}
	recorder := answer.FromContext(ctx)
	deadline := recorder.Arrived(s.clock).Add(wait)
	req, err := s.readHeld(ctx, id, enrollmentID, deadline)
	switch {
	case rosterUnavailable(w, "read request", err):
		return
	case errors.Is(err, pgx.ErrNoRows):
		writeError(w, http.StatusNotFound, "NOT_FOUND", "no such request")
		return
	case errors.Is(err, requests.ErrNotYours):
		writeError(w, http.StatusForbidden, "NOT_YOURS", err.Error())
		return
	case err != nil && wait > 0 && errors.Is(ctx.Err(), context.Canceled) && s.clock.Now().Before(deadline.Add(requestWaitStep)):
		recorder.NoteCallerEnded()
		writeError(w, http.StatusServiceUnavailable, "REQUEST_ENDED", "the request ended before the read finished; send it again")
		return
	case errors.Is(err, requests.ErrProjectAccessUnavailable):
		writeProjectAccessUnavailable(w, "read request", err)
		return
	case err != nil:
		writeUnavailable(w, "DATABASE_UNAVAILABLE", "read request", err)
		return
	}
	sessionID, sessionIDEscaped := displayedSession(req.SessionID)
	resp := requestStatusResponse{
		State: req.State, GrantID: req.GrantID, RecordID: req.RecordID, Approver: req.Approver, LifetimeSeconds: req.LifetimeSeconds,
		DecidedAt: req.DecidedAt, Detail: req.Detail, ApproveURL: s.pendingApproveURL(req), JudgeDeciding: req.JudgeDeciding,
		SessionID: sessionID, SessionIDEscaped: sessionIDEscaped, Reason: req.Reason, Secrets: req.Secrets, CreatedAt: req.CreatedAt,
	}
	if req.DecidedBy != nil && req.DecidedAt != nil {
		resp.Decision = &requestDecision{By: *req.DecidedBy, At: *req.DecidedAt}
	}
	answer.PolicyAnswerOf(w).NoteRequest(req.ID)
	writeJSON(w, http.StatusOK, resp)
}

func displayedSession(sessionID *string) (*string, bool) {
	if sessionID == nil {
		return nil, false
	}
	if shown := requests.DisplaySessionID(*sessionID); shown != *sessionID {
		return &shown, true
	}
	return sessionID, false
}

// requestWait reads GET /v1/requests/{id}'s ?wait: 0 for none, else the wait it names, refusing
// anything but a whole number of seconds from 1 to record.MaxRequestWaitSeconds.
func requestWait(w http.ResponseWriter, raw string) (time.Duration, bool) {
	if raw == "" {
		return 0, true
	}
	seconds, err := strconv.Atoi(raw)
	if err != nil || seconds < 1 || seconds > record.MaxRequestWaitSeconds {
		writeError(w, http.StatusBadRequest, "REQUEST_WAIT_INPUT", fmt.Sprintf("wait is a whole number of seconds from 1 to %d", record.MaxRequestWaitSeconds))
		return 0, false
	}
	return time.Duration(seconds) * time.Second, true
}

// readHeld reads request id for enrollmentID. It first reads the session rule
// (Machine.HideRequestFromSession), whose pgx.ErrNoRows it answers as for an id no request has;
// then the caller's owner once (Machine.EnrollmentOwner), then the request's owner, state and
// whether the model judge holds it (Machine.OwnerAndState, one statement), refusing
// requests.ErrNotOwner when the request's owner is not the caller's; while the state is pending
// and deadline has not passed, it reads them again every requestWaitStep, on the server's clock,
// the last step cut to end at deadline; then it reads the whole request (Machine.Get) once. A
// request the judge held at the first read and holds no more has been handed to its person, still
// pending: that ends the hold too, so the caller learns at once who decides it now and where. A
// deadline already passed is the one read. The owner is checked at every step, so a request that
// moves to an enrollment of another owner while the read is held is refused at the next step, as a
// new read of it is. A read that waited reads the session rule once more before it answers or
// refuses, since its session can have lost the request's project while it waited. Any other error is
// the store's, or ctx's when ctx ended first, which stops the step it waited on.
func (s *server) readHeld(ctx context.Context, id, enrollmentID string, deadline time.Time) (requests.Request, error) {
	if err := s.deps.Machine.HideRequestFromSession(ctx, id, enrollmentID); err != nil {
		return requests.Request{}, err
	}
	caller, err := s.deps.Machine.EnrollmentOwner(ctx, enrollmentID)
	if err != nil {
		return requests.Request{}, fmt.Errorf("read the caller's owner: %v", err)
	}
	waited, heldByJudge := false, false
	for {
		owner, state, judging, err := s.deps.Machine.OwnerAndState(ctx, id)
		if err != nil {
			return requests.Request{}, err
		}
		if !waited {
			heldByJudge = judging
		}
		left := deadline.Sub(s.clock.Now())
		if owner != caller || state != "pending" || left <= 0 || (heldByJudge && !judging) {
			if waited {
				if err := s.deps.Machine.HideRequestFromSession(ctx, id, enrollmentID); err != nil {
					return requests.Request{}, err
				}
			}
			if owner != caller {
				return requests.Request{}, requests.ErrNotOwner
			}
			return s.deps.Machine.Get(ctx, id)
		}
		step := s.clock.NewTimer(min(requestWaitStep, left))
		select {
		case <-ctx.Done():
			step.Stop()
			return requests.Request{}, ctx.Err()
		case <-step.C():
			waited = true
		}
	}
}

// sessionActionBody is the optional body of a request cancel or grant revoke.
type sessionActionBody struct {
	// The calling session's id, used when the enrollment names none. With no body, or if
	// neither names a session, only the owner check applies.
	SessionID string `json:"session_id"`
}

func readSessionAction(w http.ResponseWriter, r *http.Request) (*string, bool) {
	if r.ContentLength == 0 {
		return nil, true
	}
	var body sessionActionBody
	if !readJSON(w, r, &body, "INVALID_REQUEST") {
		return nil, false
	}
	return &body.SessionID, true
}

// cancelRequest ends a pending request for an enrollment of the principal that made it.
// With a body, a known caller session must also match the request's session (403 NOT_YOURS).
// Before that check, a session other than the one that holds the request is answered 404 exactly as
// for an id no request has when the request touches a private project the session cannot see, and
// 503 PROJECT_ACCESS_UNAVAILABLE, cancelling nothing, when Dispatch could not say.
func (s *server) cancelRequest(w http.ResponseWriter, r *http.Request, enrollmentID string) {
	id, ok := pathUUID(w, r, "id", "REQUEST_ID_INPUT", "request")
	if !ok {
		return
	}
	sessionID, ok := readSessionAction(w, r)
	if !ok {
		return
	}
	err := s.deps.Machine.Cancel(r.Context(), id, enrollmentID, sessionID)
	switch {
	case rosterUnavailable(w, "cancel request", err):
		return
	case writePolicyUnusable(w, "cancel request", err):
		return
	case errors.Is(err, requests.ErrNotYours):
		writeError(w, http.StatusForbidden, "NOT_YOURS", err.Error())
		return
	case errors.Is(err, requests.ErrActionSessionIDInvalid):
		writeError(w, http.StatusBadRequest, "SESSION_ID_INPUT", err.Error())
		return
	case errors.Is(err, requests.ErrTerminal):
		writeError(w, http.StatusConflict, "REQUEST_TERMINAL", err.Error())
		return
	case errors.Is(err, pgx.ErrNoRows):
		writeError(w, http.StatusNotFound, "NOT_FOUND", "no such request")
		return
	case errors.Is(err, requests.ErrProjectAccessUnavailable):
		writeProjectAccessUnavailable(w, "cancel request", err)
		return
	case err != nil:
		writeInternal(w, "cancel request", err)
		return
	}
	answer.PolicyAnswerOf(w).NoteRequest(id)
	writeJSON(w, http.StatusOK, stateResponse{State: "cancelled"})
}

// grantValues releases a live grant's values to the session that holds it
// (requests.Machine.Values): every other session is 403 NOT_YOURS, but before that owner check a
// session other than the holder is answered 403 GRANT_NOT_LIVE exactly as for an id no grant has
// when the grant touches a private project the session cannot see, and 503
// PROJECT_ACCESS_UNAVAILABLE, releasing nothing, when Dispatch could not say. A stored secret under
// a proxy block of kind dpop is answered 403 MINTED_ONLY, releasing nothing: the refusal is the
// policy's, never a fault of the broker's. Each attempt checks the hold under its captured policy,
// and a release that took longer than requests.CheckLife checks it again. The hold refuses with
// 403 MEMBERSHIP_HELD or 503 HOLD_UNCHECKABLE. A release whose caller went away before it
// finished (context.Canceled), so that a mint or a read of the store failed on that end, is 503
// REQUEST_ENDED, writes no line and is counted cancelled, as a reread and a held read are: it says
// nothing of the broker, the store or the upstream. One that passed the request bound
// (context.DeadlineExceeded) waited on a store or an upstream too slow to answer, which is a
// failure: it keeps its line and is counted failed.
func (s *server) grantValues(w http.ResponseWriter, r *http.Request, principal requests.SessionPrincipal) {
	enrollmentID := principal.Enrollment
	id, ok := pathUUID(w, r, "id", "GRANT_ID_INPUT", "grant")
	if !ok {
		return
	}
	var body grantValuesBody
	if r.ContentLength != 0 && !readJSON(w, r, &body, "INVALID_RELEASE") {
		return
	}
	call := requests.ReleaseCall{
		Command: body.Command,
		Reason:  body.Reason,
		Checked: &requests.CallerCheck{Began: answer.FromContext(r.Context()).Arrived(s.clock)},
	}
	if s.deps.Hold != nil {
		call.Checked.Again = s.checkReleaseHold
	}
	var release requests.Release
	var err error
	var held heldAgain
	var narrowing *requests.GitHubAppNarrowing
	if body.GitHubApp != nil {
		asked, ok := s.readNarrowing(w, r, "read grant values", body.GitHubApp)
		if !ok {
			return
		}
		narrowing = &asked
		release, err = s.deps.Machine.ValuesNarrowed(r.Context(), id, enrollmentID, call, asked)
	} else {
		release, err = s.deps.Machine.Values(r.Context(), id, enrollmentID, call)
	}
	if writeGitHubAppRefusal(w, err) || writeProfileRefusal(w, err) || writePolicyStale(w, "read grant values", err) {
		return
	}
	switch {
	case rosterUnavailable(w, "read grant values", err):
		return
	case errors.Is(err, requests.ErrNotYours):
		writeError(w, http.StatusForbidden, "NOT_YOURS", err.Error())
		return
	case errors.Is(err, requests.ErrGrantNotLive):
		writeError(w, http.StatusForbidden, "GRANT_NOT_LIVE", err.Error())
		return
	case errors.Is(err, requests.ErrGrantChainInvalid):
		writeError(w, http.StatusForbidden, "GRANT_CHAIN_INVALID", err.Error())
		return
	case errors.Is(err, requests.ErrSecretNotInStore):
		writeError(w, http.StatusNotFound, "SECRET_NOT_IN_STORE", err.Error())
		return
	case errors.Is(err, requests.ErrMintedOnly):
		writeError(w, http.StatusForbidden, "MINTED_ONLY", err.Error())
		return
	case err != nil && errors.Is(r.Context().Err(), context.Canceled):
		answer.FromWriter(w).NoteCallerEnded()
		writeError(w, http.StatusServiceUnavailable, "REQUEST_ENDED", "the request ended before the release finished; send it again")
		return
	case errors.As(err, &held):
		writeVerdictRefusal(w, held.Verdict)
		return
	case errors.Is(err, requests.ErrAccountTokenLive):
		writeError(w, http.StatusConflict, "ACCOUNT_TOKEN_LIVE", err.Error())
		return
	case errors.Is(err, requests.ErrAccountTokenPending):
		writeError(w, http.StatusConflict, "ACCOUNT_TOKEN_PENDING", err.Error())
		return
	case errors.Is(err, requests.ErrMintFailed):
		writeError(w, http.StatusBadGateway, "MINT_FAILED", err.Error())
		return
	case errors.Is(err, requests.ErrProjectAccessUnavailable):
		writeProjectAccessUnavailable(w, "read grant values", err)
		return
	case writeMemberKindUncheckable(w, "the release", err):
		return
	case err != nil:
		writeInternal(w, "read grant values", err)
		return
	}
	values := release.Values
	if values == nil {
		values = map[string]string{}
	}
	response := grantValuesResponse{ExpiresAt: release.Expires, Values: values, ValueExpiresAt: release.ValueExpires}
	if narrowing != nil {
		response.GitHubApp = &gitHubAppAnswer{Owner: narrowing.Owner, Repositories: narrowing.Repositories, ReadOnly: narrowing.ReadOnly}
	} else {
		response.GitHubLeftOut = release.GitHubLeftOut
		response.Locations = release.Locations
		response.Airlock = airlockReleaseOf(release.Airlock)
	}
	if err := writeJSON(w, http.StatusOK, response); err != nil {
		for account, expiry := range release.GoogleAccountHolds {
			slog.Warn("broker: grant values response write failed, and the Google account is held until the token expires",
				"grant", id, "account", account, "expires_at", expiry.UTC().Format(time.RFC3339Nano))
		}
	}
}

// revokeGrant ends a grant for the session that holds it — session proof only, per the shared
// broker contract (human revocation is the UI's revoke-by-approver route, which Dispatch's server
// calls with the human's login). Every other session is 403 NOT_YOURS, but before that owner check
// a session other than the holder is answered 404 exactly as for an id no grant has when the grant
// touches a private project the session cannot see, and 503 PROJECT_ACCESS_UNAVAILABLE, revoking
// nothing, when Dispatch could not say (requests.Machine.RevokeGrant).
func (s *server) revokeGrant(w http.ResponseWriter, r *http.Request, enrollmentID string) {
	id, ok := pathUUID(w, r, "id", "GRANT_ID_INPUT", "grant")
	if !ok {
		return
	}
	sessionID, ok := readSessionAction(w, r)
	if !ok {
		return
	}
	err := s.deps.Machine.RevokeGrant(r.Context(), id, enrollmentID, sessionID)
	switch {
	case rosterUnavailable(w, "revoke grant", err):
		return
	case errors.Is(err, requests.ErrNotYours):
		writeError(w, http.StatusForbidden, "NOT_YOURS", err.Error())
		return
	case errors.Is(err, requests.ErrActionSessionIDInvalid):
		writeError(w, http.StatusBadRequest, "SESSION_ID_INPUT", err.Error())
		return
	case errors.Is(err, pgx.ErrNoRows):
		writeError(w, http.StatusNotFound, "NOT_FOUND", "no such grant")
		return
	case errors.Is(err, requests.ErrProjectAccessUnavailable):
		writeProjectAccessUnavailable(w, "revoke grant", err)
		return
	case err != nil:
		writeInternal(w, "revoke grant", err)
		return
	}
	writeJSON(w, http.StatusOK, stateResponse{State: "revoked"})
}

// airlockReleaseOf is a release's airlock in its wire shape, nil for a release that holds no name
// back.
func airlockReleaseOf(release *requests.AirlockRelease) *oauthwire.AirlockRelease {
	if release == nil {
		return nil
	}
	names := make(map[string]oauthwire.AirlockName, len(release.Names))
	for name, held := range release.Names {
		names[name] = oauthwire.AirlockName(held)
	}
	return &oauthwire.AirlockRelease{ProxyURL: release.ProxyURL, CACertificate: release.CACertificate, ProxyPassword: release.ProxyPassword, Names: names}
}
