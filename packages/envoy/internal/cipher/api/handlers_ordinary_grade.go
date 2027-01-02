package api

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ordinarygrade"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
)

const ordinaryInstallRoute = "/v1/linux/ordinary/installs"
const ordinaryObservationRoute = ordinaryInstallRoute + "/{admission}/observations/{observation}"

var ordinaryGradeHandle = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,200}$`)

// ordinaryGradeRunUUID is an MLflow run UUID as an admission stores it.
var ordinaryGradeRunUUID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// OrdinaryGrades connects the scoped service to the broker's authenticated listener.
// Writer names the one workload admitted to the read routes.
type OrdinaryGrades struct {
	Installer      *ordinarygrade.InstallEngine
	Reads          OrdinaryGradeReads
	Continuations  OrdinaryGradeContinuations
	Imports        OrdinaryGradeImports
	Retirements    OrdinaryGradeRetirements
	RetireRequests OrdinaryGradeRetireRequests
	Writer         OrdinaryGradeWriter
}

type OrdinaryGradeWriter struct {
	Service, Issuer, Subject string
}

// OrdinaryGradeReads owns durable observations and outbound requests, returning
// bounded, validated upstream bodies and allowlisted response headers.
type OrdinaryGradeReads interface {
	Installs(ctx context.Context) (OrdinaryGradeRoster, error)
	Runs(ctx context.Context, admission, observation string, start, end time.Time) ([]ordinarygrade.ForwardRunHint, error)
	Forward(ctx context.Context, admission, observation, target string) (ordinarygrade.ForwardResponse, error)
}

type OrdinaryGradeContinuations interface {
	ResumeOrdinaryGradeObservation(ctx context.Context, admission, observation, previous string) (ordinarygrade.ForwardContinuation, error)
}

// OrdinaryGradeImports records the writer's receipt. A receipt with another journal reference for a
// producer that already has one is ordinarygrade.ErrGradeImportConflict.
type OrdinaryGradeImports interface {
	AcknowledgeImport(ctx context.Context, admission, observation string, receipt ordinarygrade.GradeImportReceipt) error
}

// OrdinaryGradeRetirements records that the writer retired a stored admission. An unknown
// admission is ordinarygrade.ErrInstallUnverified.
type OrdinaryGradeRetirements interface {
	RetireInstall(ctx context.Context, admission string) error
}

// OrdinaryGradeRetireRequests records a configured installer's request that the writer retire the
// stored admission of a run whose install push it names (store.RequestOrdinaryGradeRetirement).
type OrdinaryGradeRetireRequests interface {
	// ConfiguredInstaller reports whether the actor acts for a configured installer, the one
	// actor that may ask.
	ConfiguredInstaller(actor ordinarygrade.InstallActor) bool
	RequestRetirement(ctx context.Context, runUUID, push, operator string) (store.OrdinaryGradeRetireRequest, error)
}

// ordinaryGradeRetireRequest asks that the writer retire the stored admission of a run whose
// install push it names.
type ordinaryGradeRetireRequest struct {
	// The admission's MLflow run UUID, 32 lower-case hex digits.
	RunUUID string `json:"run_uuid"`
	// The admission's install push: its after revision, 40 lower-case hex digits.
	Push string `json:"push"`
}

// OrdinaryGradeRetireRequested is a configured installer's stored retire request.
type OrdinaryGradeRetireRequested struct {
	// The install push the request named: the admission's push after revision.
	Push string `json:"push"`
	// When the broker stored the request, in UTC and whole seconds.
	RequestedAt time.Time `json:"requested_at"`
}

// ordinaryGradeRetireRequestAnswer is the stored retire request and the admission it names.
type ordinaryGradeRetireRequestAnswer struct {
	// The admission whose retirement the request asks for.
	AdmissionID string `json:"admission_id"`
	// The stored request, which a repeat does not change.
	RetireRequested OrdinaryGradeRetireRequested `json:"retire_requested"`
}

type ordinaryGradeAdmissionResponse = ordinarygrade.InstallAdmission
type ordinaryGradeRunHints = []ordinarygrade.ForwardRunHint

type ordinaryGradeCoordinate struct {
	// The admitted numerical GitHub repository ID.
	RepositoryID int64 `json:"repository_id"`
	// The admitted full Git ref.
	Ref string `json:"ref"`
	// The commit before the transition, or the all-zero revision for creation.
	Before string `json:"before"`
	// The commit after the transition, or the all-zero revision for deletion.
	After string `json:"after"`
	// The GitHub activity type that identifies the transition.
	ActivityType string `json:"activity_type"`
	// The exact GitHub activity ID as a string.
	ActivityID string `json:"activity_id"`
	// The verified UTC transition time.
	Timestamp time.Time `json:"timestamp"`
	// The absolute position of the transition in the admitted history.
	Position int64 `json:"position"`
}

type ordinaryGradeContinuation struct {
	// The prior observation's starting point.
	From ordinaryGradeCoordinate `json:"from"`
	// The starting point for the new observation.
	Boundary ordinaryGradeCoordinate `json:"boundary"`
	// The independently observed ref revision at closure.
	Tip string `json:"tip"`
	// The prior observation's cutoff in UTC.
	Cutoff time.Time `json:"cutoff"`
}

// ordinaryGradeResumed is the answer when the admission, observation and previous query fields select a resume.
type ordinaryGradeResumed struct {
	// The current installation's admission handle.
	AdmissionID string `json:"admission_id"`
	// The new observation that can read from the returned boundary.
	ReadID string `json:"read_id"`
	// The prior observation whose closed evidence supplied the boundary.
	PreviousRead string `json:"previous_read_id"`
	// The transition, positions and cutoff checked during resume.
	Continuation ordinaryGradeContinuation `json:"continuation"`
}

type OrdinaryGradeRow struct {
	// The verified installation's admission handle.
	AdmissionID string `json:"admission_id"`
	// The admitted installation pins and push.
	Install OrdinaryGradeObservedInstall `json:"install"`
	// The observation handle required for the scoped evidence routes.
	ReadID string `json:"read_id"`
	// The latest UTC time admissible for this observation: the broker's clock at the start of the
	// roster, in whole seconds, the same for every row of one roster.
	Cutoff time.Time `json:"cutoff"`
	// The verified caller blobs keyed by revision: the installation push, the pending producer's
	// commit, and the ref's current revision when the caller file exists there.
	CallerBlobs map[string]string `json:"caller_blobs"`
	// PendingGrade is the newest grading producer that a broker observation verified for this
	// admission. It is absent when that newest producer already has an import receipt (an older
	// producer never comes back), and for a fresh admission.
	PendingGrade *ordinarygrade.PendingGrade `json:"pending_grade,omitempty"`
	// RetireRequested is a configured installer's stored request that the writer retire this
	// admission. It is absent while none is stored.
	RetireRequested *OrdinaryGradeRetireRequested `json:"retire_requested,omitempty"`

	// The bucket for the protected publication's retained result objects.
	PublicationBucket string `json:"publication_bucket,omitempty"`
	// The object layout used by that protected publication.
	PublicationLayout string `json:"publication_layout,omitempty"`
}

type OrdinaryGradeObservedInstall struct {
	ordinarygrade.AdmittedInstall
	// The protected reusable workflow path and tag used by the admitted caller.
	CallerWorkflow string `json:"caller_workflow"`
	// The independently verified installation push and its GitHub activity type.
	Push OrdinaryGradeObservedPush `json:"push"`
}

type OrdinaryGradeObservedPush struct {
	ordinarygrade.InstallPush
	// The verified GitHub activity type of the installation push.
	ActivityType string `json:"activity_type"`
}

// OrdinaryGradeRoster is the answer to an install listing with an empty query.
type OrdinaryGradeRoster struct {
	// The scheduled observations that have verified current installations.
	Rows []OrdinaryGradeRow `json:"rows"`
	// The oldest pending producer with no row in this roster: the oldest admission with a pending
	// grade that the budget deferred or that the roster's time budget left unreached, else the
	// oldest one the roster limit excluded.
	OldestDeferred *OrdinaryGradeDeferred `json:"oldest_deferred,omitempty"`
	// At least one admission in scope has no row: the broker could not read its ref tip or caller
	// file from GitHub, the roster's time budget ended before that read did (an unreached row, which
	// the next roster reads first), its scope failed the check, or its ticket was refused. An
	// admission with no verified producer yet is not such a case, nor is one the budget deferred.
	// It is true exactly when unavailable is not empty, which names each such admission.
	PendingEvidenceUnavailable bool `json:"pending_evidence_unavailable"`
	// Each admission in scope that has no row because its evidence was unavailable, once, in rank
	// order: oldest pending grade first, then those with no pending grade, each tie by run UUID.
	// The writer reads each listed run as unknown. It is an empty list when there is none. An
	// admission the budget deferred or the roster limit excluded is not listed.
	Unavailable []OrdinaryGradeUnavailable `json:"unavailable"`
	// The current conservative GitHub request allowance for the installation, after the roster's
	// own ref-tip and caller-file reads. The broker reads it whenever it selected an admission for
	// the roster, also when none got a row. It is 0 when no admission in scope was selected or the
	// broker could not read its budget.
	Remaining int `json:"remaining"`
	// The forwards the writer can still reserve under its hourly limit. The roster's own reads do
	// not spend it. It is also 0 when Remaining is 0 for either of those reasons.
	WriterRemaining int `json:"writer_remaining"`
}

// OrdinaryGradeDeferred describes a pending producer without granting a read ticket.
type OrdinaryGradeDeferred struct {
	// The tracking run UUID for the deferred job.
	RunUUID string `json:"run_uuid"`
	// The oldest pending job deferred by the budget, left unreached by the roster's time budget,
	// or excluded by the roster limit.
	PendingGrade ordinarygrade.PendingGrade `json:"pending_grade"`
}

// OrdinaryGradeUnavailable names an admission in scope that has no row in the roster because its
// evidence was unavailable, and why.
type OrdinaryGradeUnavailable struct {
	// The admission's MLflow run UUID, 32 lower-case hex digits.
	RunUUID string `json:"run_uuid"`
	// The admission's handle.
	AdmissionID string `json:"admission_id"`
	// Why the admission has no row: "unreached" when the roster's time budget cut its read or ended
	// before the read started, also while the in-flight limit refused its lease, or the request
	// ended before its ticket was made; "unreadable" when its installation token, ref tip or caller
	// file read failed or GitHub's answer did not verify, or the ticket's scope check refused it;
	// "unverified" when the broker could not build its row or the row failed the ticket's scope
	// check before any read, such as a pending producer outside its admitted interval.
	Reason string `json:"reason"`
}

// The operations the ordinary grade routes name in the "broker: <operation> failed" line of a 503.
const (
	ordinaryGradeAdmitOp         = "admit an ordinary grade installation"
	ordinaryGradeRosterOp        = "list the ordinary grade installations"
	ordinaryGradeResumeOp        = "resume an ordinary grade observation"
	ordinaryGradeRunsOp          = "read an ordinary grade observation's runs"
	ordinaryGradeForwardOp       = "forward an ordinary grade read to GitHub"
	ordinaryGradeImportOp        = "record an ordinary grade import"
	ordinaryGradeRetireOp        = "retire an ordinary grade installation"
	ordinaryGradeRetireRequestOp = "store an ordinary grade retire request"
)

// errOrdinaryGradesUnconfigured is the cause an ordinary grade route logs on a broker that serves
// no ordinary grades.
var errOrdinaryGradesUnconfigured = errors.New("this broker serves no ordinary grades (BROKER_ORDINARY_GRADE_CONFIG_FILE)")

// errOrdinaryGradeNoRunHints is the cause the runs route logs for a read that answered no list.
var errOrdinaryGradeNoRunHints = errors.New("the ordinary grade run read answered no list")

// ordinaryGradeRosterError answers a roster that could not be built. A refusal or a missing rate
// allowance answers as any read does. Any other failure is the broker's own store failing, so
// the population is unknown. A store read with no admission is not an error: it is an empty roster.
// Each 503 logs err (logUnavailable).
func ordinaryGradeRosterError(w http.ResponseWriter, err error) {
	var refusal *store.OrdinaryGradeBudgetError
	if errors.As(err, &refusal) || errors.Is(err, ordinarygrade.ErrForwardDenied) || errors.Is(err, ordinarygrade.ErrInstallUnverified) ||
		errors.Is(err, ordinarygrade.ErrForwardUnknown) {
		ordinaryGradeError(w, ordinaryGradeRosterOp, err)
		return
	}
	logUnavailable(ordinaryGradeRosterOp, err)
	writeError(w, http.StatusServiceUnavailable, "population_unknown", "the broker could not read its ordinary grade admissions")
}

// ordinaryGradeUnavailable answers 503 install_unverified, whose words name no cause, and logs the
// cause err of op, as every 503 does (logUnavailable).
func ordinaryGradeUnavailable(w http.ResponseWriter, op string, err error) {
	logUnavailable(op, err)
	writeError(w, http.StatusServiceUnavailable, "install_unverified", "ordinary grade evidence is unavailable")
}

func (s *server) admitOrdinaryGrade(w http.ResponseWriter, r *http.Request, who requests.SessionPrincipal) {
	deps := s.deps.OrdinaryGrades
	if deps == nil || deps.Installer == nil {
		ordinaryGradeUnavailable(w, ordinaryGradeAdmitOp, errOrdinaryGradesUnconfigured)
		return
	}
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusBadRequest, "invalid_install_request", "ordinary installation requests do not use a query")
		return
	}
	install, err := ordinarygrade.DecodeInstallRequest(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_install_request", "ordinary installation request is invalid")
		return
	}
	actor := ordinarygrade.InstallActor{Kind: who.Kind, Issuer: who.Issuer, Subject: who.Subject, SessionID: who.Session, Operator: who.Person}
	var admission ordinaryGradeAdmissionResponse
	admission, err = deps.Installer.Admit(r.Context(), actor, install)
	if err != nil {
		ordinaryGradeError(w, ordinaryGradeAdmitOp, err)
		return
	}
	writeJSON(w, http.StatusOK, admission)
}

func (s *server) ordinaryGradeReader(w http.ResponseWriter, r *http.Request, who requests.SessionPrincipal, op string) (OrdinaryGradeReads, bool) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "ordinary grade reads require GET")
		return nil, false
	}
	deps := s.deps.OrdinaryGrades
	if deps == nil || deps.Reads == nil || deps.Writer.Service == "" || deps.Writer.Issuer == "" || deps.Writer.Subject == "" {
		ordinaryGradeUnavailable(w, op, errOrdinaryGradesUnconfigured)
		return nil, false
	}
	if !ordinaryGradeWriterMatches(deps.Writer, who) {
		writeError(w, http.StatusForbidden, "install_unverified", "this session cannot read ordinary grade evidence")
		return nil, false
	}
	return deps.Reads, true
}

func ordinaryGradeWriterMatches(writer OrdinaryGradeWriter, who requests.SessionPrincipal) bool {
	return writer.Service != "" && writer.Issuer != "" && writer.Subject != "" &&
		who.Kind == "pod" && who.Person == "" && who.Service == writer.Service &&
		who.Issuer == writer.Issuer && who.Subject == writer.Subject
}

func (s *server) acknowledgeOrdinaryGradeImport(w http.ResponseWriter, r *http.Request, who requests.SessionPrincipal) {
	w.Header().Set("Cache-Control", "no-store")
	deps := s.deps.OrdinaryGrades
	if deps == nil || deps.Imports == nil || deps.Writer.Service == "" || deps.Writer.Issuer == "" || deps.Writer.Subject == "" {
		ordinaryGradeUnavailable(w, ordinaryGradeImportOp, errOrdinaryGradesUnconfigured)
		return
	}
	if !ordinaryGradeWriterMatches(deps.Writer, who) {
		writeError(w, http.StatusForbidden, "install_unverified", "this session cannot acknowledge ordinary grade imports")
		return
	}
	admission, observation := r.PathValue("admission"), r.PathValue("observation")
	if r.URL.RawQuery != "" || !ordinaryGradeHandle.MatchString(admission) || !ordinaryGradeHandle.MatchString(observation) {
		writeError(w, http.StatusBadRequest, "invalid_import_receipt", "ordinary grade import requires an admission and observation")
		return
	}
	const maximum = 2048
	var receipt ordinarygrade.GradeImportReceipt
	body, err := io.ReadAll(io.LimitReader(r.Body, maximum+1))
	if err != nil || len(body) > maximum || jsonv2.Unmarshal(body, &receipt, jsonv2.RejectUnknownMembers(true)) != nil ||
		!receipt.ValidJournalReference() {
		writeError(w, http.StatusBadRequest, "invalid_import_receipt", "ordinary grade import receipt is invalid")
		return
	}
	err = deps.Imports.AcknowledgeImport(r.Context(), admission, observation, receipt)
	if errors.Is(err, ordinarygrade.ErrGradeImportConflict) {
		writeError(w, http.StatusConflict, "import_conflict", "this producer already has a receipt with another journal reference")
		return
	}
	if err != nil {
		ordinaryGradeError(w, ordinaryGradeImportOp, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) retireOrdinaryGradeInstall(w http.ResponseWriter, r *http.Request, who requests.SessionPrincipal) {
	w.Header().Set("Cache-Control", "no-store")
	deps := s.deps.OrdinaryGrades
	if deps == nil || deps.Retirements == nil || deps.Writer.Service == "" || deps.Writer.Issuer == "" || deps.Writer.Subject == "" {
		ordinaryGradeUnavailable(w, ordinaryGradeRetireOp, errOrdinaryGradesUnconfigured)
		return
	}
	if !ordinaryGradeWriterMatches(deps.Writer, who) {
		writeError(w, http.StatusForbidden, "install_unverified", "this session cannot retire ordinary grade installations")
		return
	}
	admission := r.PathValue("admission")
	body, err := io.ReadAll(io.LimitReader(r.Body, 1))
	if err != nil || len(body) != 0 || r.URL.RawQuery != "" || !ordinaryGradeHandle.MatchString(admission) {
		writeError(w, http.StatusBadRequest, "invalid_install_request", "ordinary grade retirement takes the admission alone, with no query or body")
		return
	}
	if err := deps.Retirements.RetireInstall(r.Context(), admission); err != nil {
		ordinaryGradeError(w, ordinaryGradeRetireOp, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// requestOrdinaryGradeRetirement stores a configured installer's request that the writer retire
// the stored admission of the named run whose install push is the named push. Any other session is
// 403 install_unverified before the body is read, and nothing is stored. No such admission is 404
// install_unknown, and more than one is 409 install_ambiguous. One that holds no request and that
// a later push of its run superseded is 409 install_superseded: no roster lists it, so the writer
// would never see the request. None of these stores anything. A repeat answers the stored
// request, also after a later push superseded its admission.
func (s *server) requestOrdinaryGradeRetirement(w http.ResponseWriter, r *http.Request, who requests.SessionPrincipal) {
	w.Header().Set("Cache-Control", "no-store")
	deps := s.deps.OrdinaryGrades
	if deps == nil || deps.RetireRequests == nil {
		ordinaryGradeUnavailable(w, ordinaryGradeRetireRequestOp, errOrdinaryGradesUnconfigured)
		return
	}
	actor := ordinarygrade.InstallActor{Kind: who.Kind, Issuer: who.Issuer, Subject: who.Subject, SessionID: who.Session, Operator: who.Person}
	if !deps.RetireRequests.ConfiguredInstaller(actor) {
		writeError(w, http.StatusForbidden, "install_unverified", "this session cannot request the retirement of an ordinary grade installation")
		return
	}
	const maximum = 1024
	var request ordinaryGradeRetireRequest
	body, err := io.ReadAll(io.LimitReader(r.Body, maximum+1))
	if err != nil || len(body) > maximum || r.URL.RawQuery != "" || jsonv2.Unmarshal(body, &request, jsonv2.RejectUnknownMembers(true)) != nil ||
		!ordinaryGradeRunUUID.MatchString(request.RunUUID) || !ordinaryGradeObjectID.MatchString(request.Push) {
		writeError(w, http.StatusBadRequest, "invalid_install_request", "an ordinary grade retire request takes a run_uuid and a push, in lower-case hex, and no query")
		return
	}
	stored, err := deps.RetireRequests.RequestRetirement(r.Context(), request.RunUUID, request.Push, actor.Operator)
	switch {
	case errors.Is(err, store.ErrOrdinaryGradeInstallUnknown):
		writeError(w, http.StatusNotFound, "install_unknown", "no stored admission of the run has that install push")
	case errors.Is(err, store.ErrOrdinaryGradeInstallAmbiguous):
		writeError(w, http.StatusConflict, "install_ambiguous", "more than one stored admission of the run has that install push")
	case errors.Is(err, store.ErrOrdinaryGradeInstallSuperseded):
		writeError(w, http.StatusConflict, "install_superseded", "a later push of the run superseded the admission with that install push: name the run's newest install push")
	case err != nil:
		ordinaryGradeError(w, ordinaryGradeRetireRequestOp, err)
	default:
		writeJSON(w, http.StatusOK, ordinaryGradeRetireRequestAnswer{AdmissionID: stored.AdmissionID,
			RetireRequested: OrdinaryGradeRetireRequested{Push: stored.Push, RequestedAt: stored.RequestedAt.UTC()}})
	}
}

func (s *server) ordinaryGradeInstalls(w http.ResponseWriter, r *http.Request, who requests.SessionPrincipal) {
	op := ordinaryGradeRosterOp
	if r.URL.RawQuery != "" {
		op = ordinaryGradeResumeOp
	}
	reader, ok := s.ordinaryGradeReader(w, r, who, op)
	if !ok {
		return
	}
	if r.URL.RawQuery != "" {
		s.resumeOrdinaryGrade(w, r)
		return
	}
	var roster OrdinaryGradeRoster
	roster, err := reader.Installs(r.Context())
	if err != nil {
		ordinaryGradeRosterError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, roster)
}

func (s *server) resumeOrdinaryGrade(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	admission, observation, previous := query.Get("admission"), query.Get("observation"), query.Get("previous")
	if err != nil || len(query) != 3 || len(query["admission"]) != 1 || len(query["observation"]) != 1 ||
		len(query["previous"]) != 1 || !ordinaryGradeHandle.MatchString(admission) ||
		!ordinaryGradeHandle.MatchString(observation) || !ordinaryGradeHandle.MatchString(previous) || observation == previous {
		writeError(w, http.StatusBadRequest, "invalid_install_request", "ordinary grade resume requires the admission and two distinct observation tickets")
		return
	}
	continuations := s.deps.OrdinaryGrades.Continuations
	if continuations == nil {
		ordinaryGradeUnavailable(w, ordinaryGradeResumeOp, errOrdinaryGradesUnconfigured)
		return
	}
	closed, err := continuations.ResumeOrdinaryGradeObservation(r.Context(), admission, observation, previous)
	if err != nil {
		ordinaryGradeError(w, ordinaryGradeResumeOp, err)
		return
	}
	coordinate := func(push ordinarygrade.ForwardPush, position int64) ordinaryGradeCoordinate {
		return ordinaryGradeCoordinate{closed.RepositoryID, closed.Ref, push.Before, push.After, push.Type, push.ID, push.At.UTC(), position}
	}
	writeJSON(w, http.StatusOK, ordinaryGradeResumed{AdmissionID: admission, ReadID: observation, PreviousRead: previous,
		Continuation: ordinaryGradeContinuation{From: coordinate(closed.From, closed.FromPosition),
			Boundary: coordinate(closed.Push, closed.Position), Tip: closed.Tip, Cutoff: closed.Cutoff.UTC()}})
}

func (s *server) ordinaryGradeRuns(w http.ResponseWriter, r *http.Request, who requests.SessionPrincipal) {
	reader, ok := s.ordinaryGradeReader(w, r, who, ordinaryGradeRunsOp)
	if !ok {
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	start, startErr := time.Parse(time.RFC3339Nano, q.Get("start"))
	end, endErr := time.Parse(time.RFC3339Nano, q.Get("end"))
	if err != nil || startErr != nil || endErr != nil || start.After(end) || len(q) != 2 || len(q["start"]) != 1 || len(q["end"]) != 1 {
		writeError(w, http.StatusBadRequest, "invalid_install_request", "ordinary run hints require one start and one end")
		return
	}
	var hints ordinaryGradeRunHints
	hints, err = reader.Runs(r.Context(), r.PathValue("admission"), r.PathValue("observation"), start.UTC(), end.UTC())
	if err == nil && hints == nil {
		err = errOrdinaryGradeNoRunHints
	}
	if err != nil {
		ordinaryGradeError(w, ordinaryGradeRunsOp, err)
		return
	}
	writeJSON(w, http.StatusOK, hints)
}

// ordinaryGradeGitHub answers a permitted read with what the forward made of GitHub's answer
// (writeCarried), with the headers the writer reads. Only three GitHub statuses pass through: a
// 200 that passed the forward's check of its kind, with its body as the forward shaped it; the 404
// of a ref whose deletion the observation's activity shows; and the 404 or 410 of an artifact ZIP.
// The two 404s and the 410 carry no body, and they are GitHub's answers, no refusal of the broker.
// Every other GitHub answer is ordinarygrade.ErrForwardUnknown (Forward.Observe), answered 503.
func (s *server) ordinaryGradeGitHub(w http.ResponseWriter, r *http.Request, who requests.SessionPrincipal) {
	reader, ok := s.ordinaryGradeReader(w, r, who, ordinaryGradeForwardOp)
	if !ok {
		return
	}
	admission, observation := r.PathValue("admission"), r.PathValue("observation")
	prefix := ordinaryInstallRoute + "/" + url.PathEscape(admission) + "/observations/" + url.PathEscape(observation) + "/github"
	target, ok := strings.CutPrefix(r.RequestURI, prefix)
	if !ok || !strings.HasPrefix(target, "/repos/") {
		ordinaryGradeError(w, ordinaryGradeForwardOp, ordinarygrade.ErrForwardDenied)
		return
	}
	answer, err := reader.Forward(r.Context(), admission, observation, target)
	if err != nil {
		ordinaryGradeError(w, ordinaryGradeForwardOp, err)
		return
	}
	header := http.Header{}
	for _, name := range []string{"Content-Type", "Link", "X-RateLimit-Remaining"} {
		if value := answer.Header.Get(name); value != "" {
			header.Set(name, value)
		}
	}
	writeCarried(w, answer.Status, header, answer.Body)
}

// ordinaryGradeError answers err, the failure of op: 403 for a refusal, and otherwise 503, which
// logs err (ordinaryGradeUnavailable).
func ordinaryGradeError(w http.ResponseWriter, op string, err error) {
	if errors.Is(err, ordinarygrade.ErrForwardDenied) || errors.Is(err, ordinarygrade.ErrInstallUnverified) {
		writeError(w, http.StatusForbidden, "install_unverified", "ordinary grade scope is unverified")
		return
	}
	ordinaryGradeUnavailable(w, op, err)
}
