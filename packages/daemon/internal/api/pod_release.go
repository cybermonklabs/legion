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

// PodReleaseConfirmer is the store's record of a person's confirmation (store.Store) as the
// confirmation routes write it: in the transaction the route opens, which ConfirmPodRelease joins.
// The result distinguishes a new record, an existing record and an applicable pause-stop warning.
type PodReleaseConfirmer interface {
	ConfirmPodRelease(ctx context.Context, project string, request store.PodReleaseRequest) (store.PodReleaseConfirmationResult, error)
}

// PodReleaseConfirmationRequest is the controller's POST /legion/v1/issues/pod-release-confirmation:
// its grant, the issue, the exact uid of the pod a person lets go (podUid), why (reason), the person
// (confirmedBy), and the reference to that person's word, such as the answered Dispatch ask
// (source). Every field is required.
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
// controller's request with no grant, whose person and reference the operator may leave out. With
// no person the record names `operator`.
type OperatorPodReleaseConfirmationRequest struct {
	Issue       string `json:"issue"`
	PodUID      string `json:"podUid"`
	Reason      string `json:"reason"`
	ConfirmedBy string `json:"confirmedBy,omitempty"`
	Source      string `json:"source,omitempty"`
}

// PodReleaseRecordsView is what the daemon holds of an issue's pods that no path could read
// (store.WorkspaceReleaseRecords): each observation, newest first, with the record of its two
// notices, and each confirmation, newest first. Both lists are never null. The confirmation routes
// and the two reads answer it, and the state's issue carries it.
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
// notice and of the controller's.
type NoReaderObservationView struct {
	PodUID           string             `json:"podUid"`
	Operation        string             `json:"operation"`
	Evidence         []string           `json:"evidence"`
	ObservedAt       time.Time          `json:"observedAt"`
	LastReadAt       *time.Time         `json:"lastReadAt,omitempty"`
	LastEvidence     []string           `json:"lastEvidence,omitempty"`
	ArchitectNotice  NoReaderNoticeView `json:"architectNotice"`
	ControllerNotice NoReaderNoticeView `json:"controllerNotice"`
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
// the pod, who recorded it (caller, a pause's actor view: the controller with its session, or the
// operator), the person who confirmed (confirmedBy), the reference to that person's word (source,
// absent where the operator gave none), why, when the daemon took it, and the fence it was taken at:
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
		view.Observations = append(view.Observations, NoReaderObservationView{PodUID: o.PodUID, Operation: string(o.Operation),
			Evidence: evidence, ObservedAt: o.ObservedAt.UTC(), LastReadAt: record.KnownTime(o.LastReadAt), LastEvidence: o.LastEvidence,
			ArchitectNotice: noReaderNoticeViewOf(o.Architect), ControllerNotice: noReaderNoticeViewOf(o.Controller)})
	}
	for _, c := range records.Confirmations {
		view.Confirmations = append(view.Confirmations, PodReleaseConfirmationView{ID: c.ID, PodUID: c.PodUID,
			Caller:      pauseActorViewOf(c.By),
			ConfirmedBy: c.ConfirmedBy, Source: c.Source, Reason: c.Reason, ConfirmedAt: c.ConfirmedAt.UTC(),
			StartedRow: c.StartedRow, TurnStart: record.KnownTime(c.TurnStart), UsedAt: record.KnownTime(c.UsedAt), UsedAct: string(c.UsedAct)})
	}
	return view
}

func noReaderNoticeViewOf(d store.NoReaderDelivery) NoReaderNoticeView {
	return NoReaderNoticeView{OutboxID: d.OutboxID, Queued: d.Queued, Attempts: d.Attempts, LastError: d.LastError,
		NextAt: record.KnownTime(d.NextAt), Outcome: d.Outcome, DeliveredAt: record.KnownTime(d.DeliveredAt)}
}

// PodReleaseWarningHeader carries the complete warning for a successful confirmation that a
// recorded pause stop covers while the workflow or a retro keeps the pod live. The success body
// is unchanged so clients that do not read the header can still parse it.
const PodReleaseWarningHeader = "Legion-Pod-Release-Warning"

const podPauseStopped = "POD_PAUSE_STOPPED"

const (
	podNotNoReader        = "POD_NOT_NO_READER"
	podUIDMismatch        = "POD_UID_MISMATCH"
	podInTurn             = "POD_IN_TURN"
	podUnread             = "POD_UNREAD"
	podReleaseUnavailable = "POD_RELEASE_UNAVAILABLE"
	podReleaseFailed      = "POD_RELEASE_FAILED"
)

const podReleaseNothing = " Nothing is recorded."

func (s *server) issuePodReleaseConfirmation(w http.ResponseWriter, r *http.Request) {
	var req PodReleaseConfirmationRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) {
		return
	}
	if !s.podReleaseFields(w, r, req.Issue, req.PodUID, field{"grantId", req.GrantID}, field{"issue", req.Issue},
		field{"podUid", req.PodUID}, field{"reason", req.Reason}, field{"confirmedBy", req.ConfirmedBy}, field{"source", req.Source}) {
		return
	}
	by, ok := s.controllerActor(w, r, req.GrantID, "a confirmation of the release of an issue pod requires a controller grant. Nothing is recorded.")
	if !ok {
		s.log.Info("api: refused a confirmation of the release of an issue pod: its grant is no controller grant that redeems",
			"issue", req.Issue, "pod", req.PodUID)
		return
	}
	s.confirmPodRelease(w, r, AnswerPodReleaseRecords, store.PodReleaseRequest{Issue: req.Issue, PodUID: req.PodUID,
		By: by, ConfirmedBy: req.ConfirmedBy, Source: req.Source, Reason: req.Reason, OutOfWorkflow: record.OutOfWorkflow})
}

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
		OutOfWorkflow: record.OutOfWorkflow})
}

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

func (s *server) confirmPodRelease(w http.ResponseWriter, r *http.Request, answer AnswerID, request store.PodReleaseRequest) {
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
	var result store.PodReleaseConfirmationResult
	var records store.WorkspaceReleaseRecords
	err := store.TransactScoped(r.Context(), s.pool, "confirm a pod release", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if result, err = s.podReleases.ConfirmPodRelease(ctx, s.project, request); err != nil {
			return err
		}
		records, err = store.WorkspaceReleaseRecordsTx(ctx, tx, s.project, request.Issue)
		return err
	})
	switch {
	case errors.Is(err, store.ErrPodReleaseConsentMissing):
		refuse(http.StatusBadRequest, "MISSING_FIELD", fmt.Sprintf(
			"The confirmation of %s's pod %s needs the pod and a reason, and from the controller the person and the reference to that person's word.",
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
