package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// The routes of a person's confirmation that the workspace of an issue pod no path can read may go
// (the workspace-release-confirmation entry). An idle release, the close of a left pod and an
// update round over a drift that does not break the pod each read the issue's workspace before they
// delete the pod's disk. Where no path of the pod can make that read, the daemon keeps the pod,
// records the observation and tells the architect that owns the issue (store's recordNoReader). The
// architect or controller can record the person's consent, name and the reference to their answer
// (`POST /legion/v1/issues/pod-release-confirmation`, the `legion` tool's confirm_pod_release), and
// the operator records it under the operator's bearer (`POST
// /legion/v1/operator/issues/pod-release-confirmation`, `legion issue confirm-pod-release`). Both
// go through one service (confirmPodRelease): it refuses a pod that is not the issue's pod in the
// runtime now, then records the confirmation and reads the issue's records in one transaction. The
// confirmation holds only for its recorded pod and start/turn fence (pods.ReleaseConfirmation.Holds).
// Pause protection can still prevent an act from using the confirmation. Recording consent stops no
// role and ends no turn. The two reads (`GET /legion/v1/issues/pod-release-records?issue=` and its
// operator twin) answer the same records, and the state's issue carries them too
// (Issue.PodReleaseRecords).

// PodReleaseConfirmer is the store's record of a person's confirmation (store.Store) as the
// confirmation routes write it: in the transaction the route opens, which ConfirmPodRelease joins.
// The result distinguishes a new record, an existing record and an applicable pause-stop warning.
type PodReleaseConfirmer interface {
	ConfirmPodRelease(ctx context.Context, project string, request store.PodReleaseRequest) (store.PodReleaseConfirmationResult, error)
}

// PodReleaseConfirmationRequest is the POST /legion/v1/issues/pod-release-confirmation of the
// controller or of the architect that owns the issue: its grant, the issue, the exact uid of the
// pod a person lets go (podUid), why (reason), the person (confirmedBy), and the reference to that
// person's word, such as the answered Dispatch ask (source). Every field is required.
type PodReleaseConfirmationRequest struct {
	GrantID     string `json:"grantId"`
	Issue       string `json:"issue"`
	PodUID      string `json:"podUid"`
	Reason      string `json:"reason"`
	ConfirmedBy string `json:"confirmedBy"`
	Source      string `json:"source"`
}

// OperatorPodReleaseConfirmationRequest is the operator's POST
// /legion/v1/operator/issues/pod-release-confirmation (`legion issue confirm-pod-release`): the
// plugin route's request without a grant. The operator may omit the person and reference. With no
// person the record names `operator`.
type OperatorPodReleaseConfirmationRequest struct {
	Issue       string `json:"issue"`
	PodUID      string `json:"podUid"`
	Reason      string `json:"reason"`
	ConfirmedBy string `json:"confirmedBy,omitempty"`
	Source      string `json:"source,omitempty"`
}

// PodReleaseRecordsView is what the daemon holds of an issue's pods that no path could read
// (store.WorkspaceReleaseRecords): each observation, newest first, with its notices, and each
// confirmation, newest first. Both lists are never null. The confirmation routes and the two
// reads answer it, and the state's issue carries it.
type PodReleaseRecordsView struct {
	Observations  []NoReaderObservationView    `json:"observations"`
	Confirmations []PodReleaseConfirmationView `json:"confirmations"`
}

// NoReaderObservationView is one read of a pod that no path could read (store.NoReaderObservation):
// the pod, the act that read it (`idle_release`, `left_pod_close` or `update_round`), the reader
// evidence, one line for each path the read tried (never null), when the read began, the newest
// later read of the same pod that found no reader again (lastReadAt, when it began, and
// lastEvidence, its reader evidence, each absent until a second read of the pod found no reader,
// and lastEvidence absent too where that read named no reader), and the record of the architect's
// notice and of the controller's. The controller's is absent where the observation names no
// controller row: an observation this release writes queues the architect's notice alone, and only
// one an earlier release wrote names a controller row.
type NoReaderObservationView struct {
	PodUID           string              `json:"podUid"`
	Operation        string              `json:"operation"`
	Evidence         []string            `json:"evidence"`
	ObservedAt       time.Time           `json:"observedAt"`
	LastReadAt       *time.Time          `json:"lastReadAt,omitempty"`
	LastEvidence     []string            `json:"lastEvidence,omitempty"`
	ArchitectNotice  NoReaderNoticeView  `json:"architectNotice"`
	ControllerNotice *NoReaderNoticeView `json:"controllerNotice,omitempty"`
}

// NoReaderNoticeView is the record of one notice of an observation (store.NoReaderDelivery): its
// outbox row; whether that row, or a copy the notice executor queued again, is still queued, with
// its attempts, its last error and its next attempt (absent where none); and how the row ended,
// `delivered` with the moment of the delivery or the reason it ended undelivered, absent while it
// has not ended.
type NoReaderNoticeView struct {
	OutboxID    int64      `json:"outboxId"`
	Queued      bool       `json:"queued"`
	Attempts    int        `json:"attempts"`
	LastError   string     `json:"lastError,omitempty"`
	NextAt      *time.Time `json:"nextAt,omitempty"`
	Outcome     string     `json:"outcome,omitempty"`
	DeliveredAt *time.Time `json:"deliveredAt,omitempty"`
}

// PodReleaseConfirmationView is one confirmation on record (store.PodReleaseConfirmation): its id,
// the pod, who recorded it (caller, a pause's actor view: the controller or the architect that owns
// the issue, each with its session, or the operator), the person who confirmed (confirmedBy), the
// reference to that person's word (source, absent where the operator gave none), why, when the
// daemon took it, and the fence it was taken at:
// the newest start row of the issue's claims (startedRow) and their newest turn start (turnStart,
// absent where no claim had a turn). usedAt and usedAct are the last act the confirmation let
// through, recorded at that act's decision, absent where none was. They do not say that the act
// took the pod: its teardown, its suspension or its replacement can still take nothing.
type PodReleaseConfirmationView struct {
	ID          int64          `json:"id"`
	PodUID      string         `json:"podUid"`
	Caller      PauseActorView `json:"caller"`
	ConfirmedBy string         `json:"confirmedBy"`
	Source      string         `json:"source,omitempty"`
	Reason      string         `json:"reason"`
	ConfirmedAt time.Time      `json:"confirmedAt"`
	StartedRow  int64          `json:"startedRow"`
	TurnStart   *time.Time     `json:"turnStart,omitempty"`
	UsedAt      *time.Time     `json:"usedAt,omitempty"`
	UsedAct     string         `json:"usedAct,omitempty"`
}

// PodReleaseRecordsViewOf is records on the wire: every time in UTC, a zero time absent, and each
// list never null.
func PodReleaseRecordsViewOf(records store.WorkspaceReleaseRecords) PodReleaseRecordsView {
	view := PodReleaseRecordsView{
		Observations:  make([]NoReaderObservationView, 0, len(records.Observations)),
		Confirmations: make([]PodReleaseConfirmationView, 0, len(records.Confirmations)),
	}
	for _, o := range records.Observations {
		evidence := o.Evidence
		if evidence == nil {
			evidence = []string{}
		}
		observation := NoReaderObservationView{PodUID: o.PodUID, Operation: string(o.Operation),
			Evidence: evidence, ObservedAt: o.ObservedAt.UTC(), LastReadAt: record.KnownTime(o.LastReadAt), LastEvidence: o.LastEvidence,
			ArchitectNotice: noReaderNoticeViewOf(o.Architect)}
		if o.Controller.OutboxID > 0 {
			observation.ControllerNotice = new(noReaderNoticeViewOf(o.Controller))
		}
		view.Observations = append(view.Observations, observation)
	}
	for _, c := range records.Confirmations {
		view.Confirmations = append(view.Confirmations, PodReleaseConfirmationView{ID: c.ID, PodUID: c.PodUID,
			Caller:      pauseActorViewOf(c.By),
			ConfirmedBy: c.ConfirmedBy, Source: c.Source, Reason: c.Reason, ConfirmedAt: c.ConfirmedAt.UTC(),
			StartedRow: c.StartedRow, TurnStart: record.KnownTime(c.TurnStart), UsedAt: record.KnownTime(c.UsedAt), UsedAct: string(c.UsedAct)})
	}
	return view
}

// noReaderNoticeViewOf is the record of one notice on the wire.
func noReaderNoticeViewOf(d store.NoReaderDelivery) NoReaderNoticeView {
	return NoReaderNoticeView{OutboxID: d.OutboxID, Queued: d.Queued, Attempts: d.Attempts, LastError: d.LastError,
		NextAt: record.KnownTime(d.NextAt), Outcome: d.Outcome, DeliveredAt: record.KnownTime(d.DeliveredAt)}
}

// PodReleaseWarningHeader carries the complete warning for a successful confirmation that a
// recorded pause stop covers while the workflow or a retro keeps the pod live. The success body
// is unchanged so clients that do not read the header can still parse it.
const PodReleaseWarningHeader = "Legion-Pod-Release-Warning"

// podPauseStopped is the would-be refusal code logged with that warning, not an HTTP refusal.
const podPauseStopped = "POD_PAUSE_STOPPED"

// The codes of the confirmation routes' own refusals. Each records nothing.
const (
	// podNotNoReader is a pod the daemon does not keep because no path can read its workspace: no
	// read of it found that, or the decline on record is another, a read that found work or an
	// ordinary failed read, or it keeps the work an earlier read of the same pod found, which a
	// person's word never overrides (store.ErrPodReleaseNotNoReader).
	podNotNoReader = "POD_NOT_NO_READER"
	// podUIDMismatch is a pod that is not the issue's pod in the runtime now, or not the pod the
	// decline on record names (store.ErrPodReleasePodMismatch): a confirmation is for one exact pod.
	podUIDMismatch = "POD_UID_MISMATCH"
	// podInTurn is a request while a role of the issue is in a turn, unless the owning architect
	// records it in its own turn with no other role in a turn (store.ErrPodReleaseInTurn).
	podInTurn = "POD_IN_TURN"
	// podUnread is a request the runtime cannot answer which pod the issue has now.
	podUnread = "POD_UNREAD"
	// podReleaseUnavailable is a daemon given no store of these records (Options.PodReleases).
	podReleaseUnavailable = "POD_RELEASE_UNAVAILABLE"
	// podReleaseFailed is a store that failed the write or the read for another cause.
	podReleaseFailed = "POD_RELEASE_FAILED"
)

// podReleaseNothing ends every refusal of a confirmation: what the refusal leaves.
const podReleaseNothing = " Nothing is recorded."

// issuePodReleaseConfirmation is confirm_pod_release: a controller grant, the controller session's
// or one the operator's bearer minted, or the grant of the architect that owns the issue
// (podActorOf, podOwner), records that the person confirmedBy let the workspace of the issue's pod
// podUid go, with the reference to that person's word and why. Every field is required (400
// MISSING_FIELD), and a phase worker's grant is refused 403 CONTROLLER_OR_ARCHITECT_REQUIRED. An
// architect's request is refused, as the controller's is, for an issue key the daemon cannot read
// (400 INVALID_ISSUE) and an issue of another project (403 ISSUE_OF_ANOTHER_PROJECT), and then for
// an issue it does not own now (403 ISSUE_NOT_OWNED) and one the daemon records nothing of (404
// ISSUE_NOT_FOUND). The confirmation is the operator's where the operator's bearer minted the
// grant, and names the architect and its session where the architect asked. Its answer is a
// plugin's (AnswerPodReleaseRecords).
func (s *server) issuePodReleaseConfirmation(w http.ResponseWriter, r *http.Request) {
	var req PodReleaseConfirmationRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) {
		return
	}
	if !s.podReleaseFields(w, r, req.Issue, req.PodUID, field{"grantId", req.GrantID}, field{"issue", req.Issue},
		field{"podUid", req.PodUID}, field{"reason", req.Reason}, field{"confirmedBy", req.ConfirmedBy}, field{"source", req.Source}) {
		return
	}
	actor, ok := s.podActorOf(w, r, req.GrantID,
		"A confirmation of the release of an issue pod requires a controller grant or the grant of the architect that owns the issue."+podReleaseNothing)
	if !ok {
		s.log.Info("api: refused a confirmation of the release of an issue pod: its grant is no controller or architect grant that redeems",
			"issue", req.Issue, "pod", req.PodUID)
		return
	}
	if actor.architect != "" {
		refuse := func(status int, code, message string, _ ...any) {
			s.writeFailure(w, r, status, code, message+podReleaseNothing)
		}
		if !s.podReleaseIssue(req.Issue, refuse) || !s.podOwner(w, r, actor, req.Issue, "confirms the release of the pod", podReleaseNothing) {
			return
		}
	}
	s.confirmPodRelease(w, r, AnswerPodReleaseRecords, store.PodReleaseRequest{Issue: req.Issue, PodUID: req.PodUID,
		By: actor.by, ConfirmedBy: req.ConfirmedBy, Source: req.Source, Reason: req.Reason,
		OutOfWorkflow: record.OutOfWorkflow}, actor.architect)
}

// operatorIssuePodReleaseConfirmation is `legion issue confirm-pod-release <issue> --pod-uid <uid>
// --reason <text> [--confirmed-by <person>] [--source <reference>]`: the operator's bearer records
// the confirmation, as the operator's, naming `operator` as the person where the request names
// none. Its answer is the `legion` command's, which no plugin parses (answerUnparsed).
func (s *server) operatorIssuePodReleaseConfirmation(w http.ResponseWriter, r *http.Request) {
	var req OperatorPodReleaseConfirmationRequest
	if !s.readBody(w, r, &req, nil) {
		return
	}
	if !s.podReleaseFields(w, r, req.Issue, req.PodUID, field{"issue", req.Issue}, field{"podUid", req.PodUID}, field{"reason", req.Reason}) {
		return
	}
	s.confirmPodRelease(w, r, answerUnparsed, store.PodReleaseRequest{Issue: req.Issue, PodUID: req.PodUID,
		By: store.PauseActor{Kind: store.PauseByOperator}, ConfirmedBy: req.ConfirmedBy, Source: req.Source, Reason: req.Reason,
		OutOfWorkflow: record.OutOfWorkflow}, "")
}

// podReleaseFields refuses the first blank field 400 MISSING_FIELD (requireFailureFields), and
// logs the refusal with the issue and the pod the request names.
func (s *server) podReleaseFields(w http.ResponseWriter, r *http.Request, issue, pod string, fields ...field) bool {
	for _, f := range fields {
		if strings.TrimSpace(f.value) == "" {
			s.log.Info("api: refused a confirmation of the release of an issue pod", "issue", issue, "pod", pod,
				"code", "MISSING_FIELD", "field", f.name)
			return s.requireFailureFields(w, r, f)
		}
	}
	return true
}

// confirmPodRelease is the one service behind both confirmation routes. It refuses an issue key
// it cannot read (400 INVALID_ISSUE) and an issue of another project (403
// ISSUE_OF_ANOTHER_PROJECT), whose pods only that project's daemon keeps, and, on a daemon given no
// store of the records, every request (503 POD_RELEASE_UNAVAILABLE). It then asks the runtime which
// pod the issue's Sandbox holds now (Options.IssuePods), and refuses a pod that is not that one (409
// POD_UID_MISMATCH), or a request the runtime cannot answer (503 POD_UNREAD). Only then does it
// record the confirmation (store.Store.ConfirmPodRelease, at the database's clock) and read the
// issue's records, in one transaction, and answer the records as answer. The store refuses a pod no
// read found unreadable, one whose decline on record is a read that found work or an ordinary
// failed read, and one whose decline keeps the work an earlier read of the same pod found (409
// POD_NOT_NO_READER), a pod other than the one that decline names (409 POD_UID_MISMATCH), a
// request while a role of the issue is in a turn (409 POD_IN_TURN) unless the caller is the owning
// architect in the issue's only open turn, and a request that lacks what consent needs
// (400 MISSING_FIELD). If those checks pass, a recorded pause stop that covers the
// pod while the workflow or a retro keeps it live adds PodReleaseWarningHeader and a structured
// would-be refusal log, without changing the 200 body. A repeat at the same pod and fence answers
// the original record and receives any applicable warning again. The operation stops no role
// and ends no turn.
func (s *server) confirmPodRelease(w http.ResponseWriter, r *http.Request, answer AnswerID, request store.PodReleaseRequest, architect claim.Token) {
	refuse := func(status int, code, message string, args ...any) {
		s.log.Info("api: refused a confirmation of the release of an issue pod", append([]any{"issue", request.Issue,
			"pod", request.PodUID, "caller", string(request.By.Kind), "caller_session", request.By.Session, "code", code}, args...)...)
		s.writeFailure(w, r, status, code, message+podReleaseNothing)
	}
	if !s.podReleaseIssue(request.Issue, refuse) {
		return
	}
	if s.podReleases == nil || s.pool == nil {
		refuse(http.StatusServiceUnavailable, podReleaseUnavailable, "This daemon keeps no records of issue pods that no path can read.")
		return
	}
	if s.issuePods == nil {
		refuse(http.StatusConflict, podUIDMismatch, fmt.Sprintf(
			"This daemon's runtime runs no issue pods, so %s is not a pod of %s.", request.PodUID, request.Issue))
		return
	}
	current, read := s.issuePods.IssuePod(request.Issue)
	switch {
	case !read:
		refuse(http.StatusServiceUnavailable, podUnread, fmt.Sprintf(
			"The runtime cannot say which pod %s has now, so the daemon cannot make sure that %s is that pod. Ask again later.",
			request.Issue, request.PodUID))
		return
	case current == "":
		refuse(http.StatusConflict, podUIDMismatch, fmt.Sprintf(
			"%s has no pod now, so %s is not its pod. A confirmation is for the one exact pod that the daemon keeps.",
			request.Issue, request.PodUID), "current_pod", current)
		return
	case current != strings.TrimSpace(request.PodUID):
		refuse(http.StatusConflict, podUIDMismatch, fmt.Sprintf(
			"%s is not the pod of %s now: its pod is %s. A confirmation is for the one exact pod that the daemon keeps.",
			request.PodUID, request.Issue, current), "current_pod", current)
		return
	}
	if architect != "" {
		request.Architect = architect
		request.CheckOwner = func(ctx context.Context, tx pgx.Tx) error {
			return record.RequireOwningArchitect(ctx, s.records, tx, s.project, request.Issue, architect)
		}
	}
	var result store.PodReleaseConfirmationResult
	var records store.WorkspaceReleaseRecords
	// The confirmation takes the project barrier exclusive (ConfirmPodRelease joins this
	// transaction), so the route's transaction runs under the runner.
	err := store.TransactScoped(r.Context(), s.pool, "confirm a pod release", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if result, err = s.podReleases.ConfirmPodRelease(ctx, s.project, request); err != nil {
			return err
		}
		records, err = store.WorkspaceReleaseRecordsTx(ctx, tx, s.project, request.Issue)
		return err
	})
	var ownerRefused *record.ArchitectActRefused
	switch {
	case errors.As(err, &ownerRefused):
		s.refusePodOwner(w, r, architect, request.Issue, "confirms the release of the pod", podReleaseNothing, ownerRefused)
	case errors.Is(err, store.ErrPodReleaseConsentMissing):
		refuse(http.StatusBadRequest, "MISSING_FIELD", fmt.Sprintf(
			"The confirmation of %s's pod %s needs the pod and a reason, and from the controller or the architect the person and the reference to that person's word.",
			request.Issue, request.PodUID), "error", err)
	case errors.Is(err, store.ErrPodReleaseOtherProject):
		refuse(http.StatusForbidden, "ISSUE_OF_ANOTHER_PROJECT", fmt.Sprintf(
			"%s is not an issue of this daemon's project, and only the daemon of its own project keeps its pods.", request.Issue), "error", err)
	case errors.Is(err, store.ErrPodReleaseNotNoReader):
		refuse(http.StatusConflict, podNotNoReader, fmt.Sprintf(
			"A confirmation is only for a pod that the daemon keeps because no path can read its workspace, and whose decline names no work. "+
				"The pod %s of %s is not such a pod. A read that found work keeps the pod, and so does a read that failed for another cause. "+
				"Work that an earlier read of the same pod found also keeps the pod after a read that found no reader, until a role pushes that work. "+
				"A person's word does not change that.",
			request.PodUID, request.Issue), "error", err)
	case errors.Is(err, store.ErrPodReleasePodMismatch):
		refuse(http.StatusConflict, podUIDMismatch, fmt.Sprintf(
			"%s is not the pod that the daemon keeps for %s: the decline on record names another pod. A confirmation is for the one exact pod that the daemon keeps.",
			request.PodUID, request.Issue), "error", err)
	case errors.Is(err, store.ErrPodReleaseInTurn):
		refuse(http.StatusConflict, podInTurn, fmt.Sprintf(
			"The confirmation of the pod %s of %s is refused because a role of %s is in a turn, and the work of that turn can write to the disk. Confirm once the pod is idle.",
			request.PodUID, request.Issue, request.Issue), "error", err)
	case err != nil:
		s.logRequestFailure(r, err, "api: record a confirmation of the release of an issue pod", "issue", request.Issue,
			"pod", request.PodUID, "caller", string(request.By.Kind), "caller_session", request.By.Session)
		s.writeFailure(w, r, http.StatusInternalServerError, podReleaseFailed, fmt.Sprintf(
			"The daemon did not record the confirmation of %s's pod %s: %v.", request.Issue, request.PodUID, err)+podReleaseNothing)
	default:
		confirmed := result.Confirmation
		if result.PauseStopped {
			warning := fmt.Sprintf(
				"A recorded pause stop covers the pod %s of %s while the workflow or a retro keeps it live. "+
					"Idle release, an update round and a launch cannot use this confirmation. "+
					"Only a later left-pod close may use it once %s has left the workflow and no retro holds the pod. "+
					"To preserve work on the disk, follow docs/kubernetes/carrying-unpushed-work-out-of-an-issues-pod.md, \"Carrying unpushed work out of an issue's pod\".",
				confirmed.PodUID, confirmed.Issue, confirmed.Issue)
			w.Header().Set(PodReleaseWarningHeader, warning)
			s.log.Warn("api: would refuse a confirmation of the release of an issue pod",
				"code", podPauseStopped, "issue", confirmed.Issue, "pod", confirmed.PodUID,
				"confirmation", confirmed.ID, "recorded", result.Recorded, "warning", warning)
		}
		// A repeat at the same fence records nothing: the answer is the record on file, its first
		// person and moment kept, so its line says so and names who asked again.
		line := "api: recorded a person's confirmation that the workspace of an issue pod may go"
		if !result.Recorded {
			line = "api: answered a confirmation of the release of an issue pod with the record on file; nothing new is recorded"
		}
		s.log.Info(line, "issue", request.Issue,
			"pod", confirmed.PodUID, "confirmation", confirmed.ID, "caller", string(confirmed.By.Kind),
			"caller_session", confirmed.By.Session, "confirmed_by", confirmed.ConfirmedBy, "source", confirmed.Source,
			"confirmed_at", confirmed.ConfirmedAt.UTC(), "requested_by", string(request.By.Kind), "requested_session", request.By.Session,
			"requested_confirmed_by", request.ConfirmedBy, "requested_source", request.Source)
		s.writeAnswer(w, r, answer, http.StatusOK, PodReleaseRecordsViewOf(records))
	}
}

// podReleaseIssue refuses, through refuse, an issue key the daemon cannot read (400 INVALID_ISSUE)
// and an issue of another Dispatch project than the daemon's (403 ISSUE_OF_ANOTHER_PROJECT), and
// answers whether the issue is the daemon's to answer for.
func (s *server) podReleaseIssue(issue string, refuse func(status int, code, message string, args ...any)) bool {
	if !claim.IsIssueKey(issue) {
		refuse(http.StatusBadRequest, "INVALID_ISSUE", fmt.Sprintf("%q is not a Dispatch issue key.", issue))
		return false
	}
	if !s.ownDispatchIssue(issue) {
		project, _, _ := strings.Cut(issue, "-")
		refuse(http.StatusForbidden, "ISSUE_OF_ANOTHER_PROJECT", fmt.Sprintf(
			"%s is an issue of the Dispatch project %s, and this daemon runs the Dispatch project %s. Only the daemon of that project keeps its pods.",
			issue, project, s.dispatchProject))
		return false
	}
	return true
}

// podReleaseRecords is `GET /legion/v1/issues/pod-release-records?issue=<key>`, under the read
// policy `GET /legion/v1/state` has (stateReader: a credential of this daemon, since the state's
// issue carries the same records), and its operator twin, `legion issue pod-release-records
// <issue>`, under the operator's bearer: the records of the issue's pods that no path could read,
// read in a read-only transaction of their own. An issue that holds none answers
// two empty lists. Its body is one no plugin parses (answerUnparsed): the controller reads the same
// records on the issue of the state. It refuses no issue (400 MISSING_FIELD), an issue key it cannot
// read and an issue of another project, as a confirmation is refused, and answers 503
// POD_RELEASE_UNAVAILABLE where it has no store.
func (s *server) podReleaseRecords(w http.ResponseWriter, r *http.Request) {
	issue := r.URL.Query().Get("issue")
	refuse := func(status int, code, message string, _ ...any) { s.writeFailure(w, r, status, code, message) }
	if !s.requireFailureFields(w, r, field{"issue", issue}) || !s.podReleaseIssue(issue, refuse) {
		return
	}
	if s.pool == nil {
		refuse(http.StatusServiceUnavailable, podReleaseUnavailable, "This daemon keeps no records of issue pods that no path can read.")
		return
	}
	records, err := store.ReadOnly(r.Context(), s.pool, "read the records of "+issue+"'s pods that no path could read",
		func(ctx context.Context, tx pgx.Tx) (store.WorkspaceReleaseRecords, error) {
			return store.WorkspaceReleaseRecordsTx(ctx, tx, s.project, issue)
		})
	if err != nil {
		s.logRequestFailure(r, err, "api: read the records of an issue's pods that no path could read", "issue", issue)
		refuse(http.StatusInternalServerError, podReleaseFailed, fmt.Sprintf("The daemon did not read the records of %s's pods: %v.", issue, err))
		return
	}
	s.writeUnparsedAnswer(w, r, http.StatusOK, PodReleaseRecordsViewOf(records))
}
