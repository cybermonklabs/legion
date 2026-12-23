package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// PodUpdateRequest is the project's controller, or the architect that owns the issue, asking the
// daemon to replace the pod one issue of its project runs in (POST /legion/v1/issues/pod-update,
// issuePodUpdate): its grant and the issue. The round it opens is the one a drift opens (the
// daemon's requestPodUpdate): each role of the pod is asked to push its work and answer
// ready_for_update, and the round reaches its end once each has answered, no turn runs and no
// role with a process in the pod reports background work that runs or has sent no report since
// its last turn started (the daemon's roundEnd.holding), or at the round's bound. At its end the
// daemon reads the pod's workspace, and replaces the pod only where that read finds nothing that
// no branch or tag on origin holds. Where the read finds such work, or fails, the round keeps the
// pod and ends with no replacement, and the open phase's worker or the issue's architect is told
// (the daemon's roundKeeps). The request opens its round over a pod an earlier round kept as well,
// over which the daemon's sweep opens none. A suspension by the operator or the controller over a
// role the round asks keeps the pod past the bound until a resume lifts it (the daemon's
// heldClaims).
// The controller's own suspension counts too, so a controller that suspended a role and then asks
// for the replacement waits on itself, and the issue's architect is told that the round is held
// (update-stalled). It is the one way the controller or the architect removes an issue pod whose
// workspace may hold work.
type PodUpdateRequest struct {
	GrantID string `json:"grantId"`
	Issue   string `json:"issue"`
}

// PodUpdateResponse is the round over the issue's pod after the request: its id
// (supervise.PodRound), the reasons it records — which its ask to each role states — and whether
// this request opened it. Opened is false where a round was open over the pod already, a drift's
// or an earlier request's, which the request leaves as it stands and answers instead.
type PodUpdateResponse struct {
	Round   string `json:"round"`
	Reasons string `json:"reasons"`
	Opened  bool   `json:"opened"`
}

// PodUpdateRefusal is what refused a request for a pod's update round, each answered with its
// own status and code (podUpdateRefusal).
type PodUpdateRefusal int

const (
	// PodUpdateNoClaim: this daemon supervises no claim of the issue that has not retired — an
	// issue it never ran, one whose every claim retired, or an issue of another project. 404
	// NO_CLAIM, the code the agent actions give a claim this daemon does not supervise, which is
	// the form another project's claim takes there (agentDoor).
	PodUpdateNoClaim PodUpdateRefusal = iota + 1
	// PodUpdateNoPod: the issue's claims run no worker in a pod a round could ask, in either of two
	// ways: no claim records a process in a pod (each is suspended or between launches, or the
	// runtime runs no pods), and no hold of a pause stands unused over the runtime's pod of the
	// issue (the daemon's podHolds.unused, for which the request takes that pod); or the claims
	// record a pod and none of them is a worker the round could ask (none has a session or waits
	// on that pod for its launch, or each one that does has failed), so no claim would record the
	// round. 404 NO_POD: the claims are there, and a worker in the pod the round is opened over is
	// what is missing.
	PodUpdateNoPod
	// PodUpdatePodChanging: the issue's pod is changing under the request — its claims record two
	// pods, a replacement in flight, or a round over the pod before this one is still ending — and
	// a sweep settles it once that replacement or that round ends. 409 POD_CHANGING.
	PodUpdatePodChanging
	// PodUpdateLimited: a limit of the project (`pod_update_max_open_rounds` or
	// `pod_update_rounds_per_minute`) holds the opening back, as it holds a drift's opening back
	// at a sweep. 409 POD_UPDATE_LIMITED, whose sentence names the limit.
	PodUpdateLimited
	// PodUpdateNotRecorded: the daemon posted the round, and no claim of the issue recorded it
	// within the request's bound — a claim's machine is held in a long decision, a relaunch, or the
	// claim's agent stopped — so it is no round the sweeps carry yet, and none a restart would
	// find. 503 POD_UPDATE_NOT_RECORDED: the post may still land, and a later request answers the
	// round once a claim records it. A 200 is only ever a round a claim records.
	PodUpdateNotRecorded
	// PodUpdateBusy: a sweep's walk over the project's issues held the turn the request waits for
	// until the request's own context ended, or for the whole of the daemon's bound on that wait,
	// the bound of its wait for a claim's record of the round (30 seconds), so it read nothing and
	// opened nothing; its sentence names which of the two ended the wait, and the bound. 503
	// POD_UPDATE_BUSY, with a Retry-After of the sweep's interval (PodUpdateRefused.RetryAfter).
	PodUpdateBusy
	// PodUpdatePauseHeld: a project's pause holds the pod that a claim of the issue records, and
	// the hold is still needed (the daemon's podHolds.held). No update round opens over such a pod,
	// whoever asks for it. 409 POD_HELD_BY_PAUSE. The daemon's postRequestedPodUpdate says which
	// holds come this far, and which refuse nothing.
	PodUpdatePauseHeld
)

// PodUpdateRefused is the daemon's refusal of a request for a pod's update round
// (Options.RequestPodUpdate): what refused it, the sentence the answer carries, which names the
// issue and, for a limit, the limit, and how long the caller should wait before it asks again,
// which the answer carries as its Retry-After in whole seconds, zero for none. No round is
// recorded on any claim.
type PodUpdateRefused struct {
	Refusal    PodUpdateRefusal
	Message    string
	RetryAfter time.Duration
}

func (r *PodUpdateRefused) Error() string { return r.Message }

// podUpdateRefusal is the status and code each refusal is answered with.
func podUpdateRefusal(refusal PodUpdateRefusal) (int, string) {
	switch refusal {
	case PodUpdateNoClaim:
		return http.StatusNotFound, "NO_CLAIM"
	case PodUpdateNoPod:
		return http.StatusNotFound, "NO_POD"
	case PodUpdatePodChanging:
		return http.StatusConflict, "POD_CHANGING"
	case PodUpdateLimited:
		return http.StatusConflict, "POD_UPDATE_LIMITED"
	case PodUpdateNotRecorded:
		return http.StatusServiceUnavailable, "POD_UPDATE_NOT_RECORDED"
	case PodUpdateBusy:
		return http.StatusServiceUnavailable, "POD_UPDATE_BUSY"
	case PodUpdatePauseHeld:
		return http.StatusConflict, "POD_HELD_BY_PAUSE"
	default:
		return http.StatusInternalServerError, "POD_UPDATE_FAILED"
	}
}

// issuePodUpdate is replace_pod: the request of the controller, or of the architect that owns the
// issue, for the replacement of one issue's pod (PodUpdateRequest). It takes the controller's grant
// or an architect's (podActorOf): a phase worker's grant is refused `403
// CONTROLLER_OR_ARCHITECT_REQUIRED`. An issue of another project is refused `404 NO_CLAIM`. An
// architect's request for an issue it does not own now is refused `403 ISSUE_NOT_OWNED`, and one
// for an issue the daemon records nothing of `404 ISSUE_NOT_FOUND` (podOwner).
//
// While the project release holds starts, the route refuses `409 PROJECT_RELEASED`
// (releaseRefused), before the pause's refusal: a round asks each role for a turn and can
// replace the pod, acts the release holds until the daemon's next boot. While the project is
// paused, the route refuses `409 PROJECT_PAUSED`, with the pause that stands (refusedForPause):
// a round would ask each role of the pod for a turn and could replace the pod the pause keeps
// for its stopped roles. Otherwise the daemon (Options.RequestPodUpdate) is told the architect
// that asked, so the round's reasons name who asked. It answers 200 with a round a claim of the
// issue records in the store, opened by this request or already open, or refuses with a
// PodUpdateRefused and a Retry-After header where the refusal names a wait.
//
// The round's ask, its bound and its end are the sweep's, as for a round a drift opened: the ask
// reaches each role at the first sweep that reads the round recorded on its claim, and a round
// once open is carried to its end whatever the pod's drift says: the replacement of its pod, or
// its keep where the read of the workspace before the replacement finds work that no branch or
// tag on origin holds, or fails.
func (s *server) issuePodUpdate(w http.ResponseWriter, r *http.Request) {
	var req PodUpdateRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r,
		field{"grantId", req.GrantID}, field{"issue", req.Issue}) {
		return
	}
	if !claim.IsIssueKey(req.Issue) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ISSUE", "issue must be a Dispatch issue key")
		return
	}
	actor, ok := s.podActorOf(w, r, req.GrantID,
		"a pod update requires a controller grant or the grant of the architect that owns the issue")
	if !ok {
		return
	}
	if !s.ownDispatchIssue(req.Issue) {
		s.writeFailure(w, r, http.StatusNotFound, "NO_CLAIM", fmt.Sprintf(
			"%s is an issue of another project than this daemon's %s, so this daemon runs no claim and no pod of it",
			req.Issue, s.dispatchProject))
		return
	}
	if !s.podOwner(w, r, actor, req.Issue, "asks for the replacement of the pod", " Nothing was opened.") {
		return
	}
	if s.stopped(w, r, "the pod update of "+req.Issue) || s.releaseRefused(w, r, "the pod update of "+req.Issue) {
		return
	}
	if s.refusedForPause(w, r, "the pod update", req.Issue,
		"a paused project opens no update round, which would ask each role of the issue's pod for a turn and could then replace the pod the pause keeps for the roles it stopped",
		"issue", req.Issue) {
		return
	}
	if s.requestPodUpdate == nil {
		s.writeFailure(w, r, http.StatusNotFound, "NO_POD", "this daemon runs no pod update rounds, so it replaces no pod")
		return
	}
	answer, err := s.requestPodUpdate(r.Context(), req.Issue, actor.architect)
	var ownerRefused *record.ArchitectActRefused
	var refused *PodUpdateRefused
	switch {
	case errors.As(err, &ownerRefused):
		s.refusePodOwner(w, r, actor.architect, req.Issue, "asks for the replacement of the pod", " Nothing was opened.", ownerRefused)
		return
	case errors.As(err, &refused):
		status, code := podUpdateRefusal(refused.Refusal)
		if refused.RetryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(refused.RetryAfter.Seconds()))))
		}
		s.writeFailure(w, r, status, code, refused.Message)
		return
	case err != nil:
		s.logRequestFailure(r, err, "api: open the update round of an issue's pod", "issue", req.Issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "POD_UPDATE_FAILED", err.Error())
		return
	}
	if actor.architect != "" {
		s.log.Info("api: the architect that owns the issue asked for the replacement of an issue's pod", "architect", actor.architect,
			"issue", req.Issue, "round", answer.Round, "opened", answer.Opened, "reasons", answer.Reasons, "status", http.StatusOK)
	} else {
		s.log.Info("api: "+callerName(supervise.SuspendedByController)+" asked for the replacement of an issue's pod",
			"issue", req.Issue, "round", answer.Round, "opened", answer.Opened, "reasons", answer.Reasons, "status", http.StatusOK)
	}
	s.writeAnswer(w, r, AnswerPodUpdate, http.StatusOK, answer)
}

// podActor is who acts on an issue's pod through the two pod routes, replace_pod's
// (issuePodUpdate) and confirm_pod_release's (issuePodReleaseConfirmation), and on an agent of the
// issue through the resume (agentDoor): by, the caller as a confirmation records it, and
// architect, the claim of the architect that acts, empty where the controller or the operator acts.
type podActor struct {
	by        store.PauseActor
	architect claim.Token
}

const (
	// controllerOrArchitectRequired is a grant that is neither a controller's nor an architect's:
	// a phase worker's.
	controllerOrArchitectRequired = "CONTROLLER_OR_ARCHITECT_REQUIRED"
	issueNotOwned                 = "ISSUE_NOT_OWNED"
)

func (s *server) podActorOf(w http.ResponseWriter, r *http.Request, grantID, refusal string) (podActor, bool) {
	grant, ok := s.redeem(w, r, grantID)
	if !ok {
		return podActor{}, false
	}
	return s.actorOfGrant(w, r, grant, refusal)
}

// actorOfGrant is who acts through grant, a redeemed grant, on an issue's pod or on an agent of
// the issue (the resume, agentDoor): for a controller grant, the controller or the operator
// (controllerGrantActor); for an architect's grant, the architect, naming its claim and the
// session its claim registered. It refuses any other grant 403 CONTROLLER_OR_ARCHITECT_REQUIRED,
// with refusal as the sentence. An architect acts only on an issue it owns, which podOwner judges
// once the route has read the issue.
func (s *server) actorOfGrant(w http.ResponseWriter, r *http.Request, grant credential.Grant, refusal string) (podActor, bool) {
	if grant.Controller {
		return podActor{by: controllerGrantActor(grant)}, true
	}
	if grant.Role != claim.RoleArchitect {
		s.writeFailure(w, r, http.StatusForbidden, controllerOrArchitectRequired, refusal)
		return podActor{}, false
	}
	machine, supervised := s.supervisor.Machine(grant.Claim)
	if !supervised {
		s.writeFailure(w, r, http.StatusForbidden, "GRANT_REVOKED", grantRevoked)
		return podActor{}, false
	}
	return podActor{by: store.PauseActor{Kind: store.PodReleaseByArchitect, Session: machine.Claim().Session}, architect: grant.Claim}, true
}

// podOwner refuses an architect's act on the pod, or on an agent, of an issue it does not own now,
// and says whether actor may act. The owner is the architect claim the owner walk from issue ends
// at, over the claims the store records (issueOwner): the issue's own architect while its claim
// holds its role, else the nearest one above it whose claim does, else the tree root's. That is
// the walk the daemon's pod notices take (its noticeArchitect, from the issue itself), so the
// architect a pod notice reaches is the one that may act on that pod and resume that issue's
// agents (agentDoor). The controller and the operator act on the pod of any issue of the project.
// An issue the daemon records nothing of is refused 404 ISSUE_NOT_FOUND, and an issue another
// architect owns 403 ISSUE_NOT_OWNED, naming that architect; act is what an architect does, and
// nothing ends each sentence.
func (s *server) podOwner(w http.ResponseWriter, r *http.Request, actor podActor, issue, act, nothing string) bool {
	if actor.architect == "" {
		return true
	}
	recorded, owner, err := s.issueOwner(r.Context(), issue)
	if err == nil && recorded && owner == actor.architect {
		return true
	}
	s.refusePodOwner(w, r, actor.architect, issue, act, nothing, &record.ArchitectActRefused{Recorded: recorded, Owner: owner, Cause: err})
	return false
}

func (s *server) refusePodOwner(w http.ResponseWriter, r *http.Request, architect claim.Token, issue, act, nothing string, refused *record.ArchitectActRefused) {
	switch {
	case refused.Cause != nil:
		s.logRequestFailure(r, refused.Cause, "api: read the architect that owns an issue", "issue", issue, "architect", architect)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "The daemon could not read the architect that owns "+issue+"."+nothing)
	case !refused.Recorded:
		s.writeFailure(w, r, http.StatusNotFound, "ISSUE_NOT_FOUND", "The daemon has no record of "+issue+"."+nothing)
	default:
		s.writeFailure(w, r, http.StatusForbidden, issueNotOwned, fmt.Sprintf(
			"You do not own %s now: the architect that owns it is %s. An architect %s of its own issue only.%s", issue, refused.Owner, act, nothing))
	}
	s.log.Info("api: refused an architect's act on an issue it does not own", "issue", issue, "architect", architect,
		"owner", refused.Owner, "recorded", refused.Recorded)
}

// issueOwner reads issue's record and the architect claim that owns it now, the end of the owner
// walk from issue itself over its tree's architect claims as the store records them
// (record.OwnerWalk.Architect), in one read-only transaction. recorded is false where the daemon
// holds no record of issue.
func (s *server) issueOwner(ctx context.Context, issue string) (recorded bool, owner claim.Token, err error) {
	if s.pool == nil || s.records == nil {
		return false, "", errors.New("record dependencies are unavailable")
	}
	err = store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		recorded, owner, err = record.IssueArchitect(ctx, s.records, tx, s.project, issue)
		return err
	})
	return recorded, owner, err
}
