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

	"github.com/sjawhar/envoy/internal/cipher/ordinarygrade"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

const ordinaryInstallRoute = "/v1/linux/ordinary/installs"
const ordinaryObservationRoute = ordinaryInstallRoute + "/{admission}/observations/{observation}"

var ordinaryGradeHandle = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,200}$`)

// OrdinaryGrades connects the scoped service to the broker's authenticated listener.
// Writer names the one workload admitted to the read routes.
type OrdinaryGrades struct {
	Installer     *ordinarygrade.InstallEngine
	Reads         OrdinaryGradeReads
	Continuations OrdinaryGradeContinuations
	Activations   OrdinaryGradeActivations
	Imports       OrdinaryGradeImports
	Writer        OrdinaryGradeWriter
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

type OrdinaryGradeActivations interface {
	ActivationWindow(ctx context.Context, admission, observation string) (time.Time, string, error)
}

type OrdinaryGradeImports interface {
	AcknowledgeImport(ctx context.Context, admission, observation string, receipt ordinarygrade.GradeImportReceipt) error
}

type ordinaryGradeAdmissionResponse = ordinarygrade.InstallAdmission
type ordinaryGradeRunHints = []ordinarygrade.ForwardRunHint

type ordinaryGradeActivationResponse struct {
	// The verified installation's admission handle.
	AdmissionID string `json:"admission_id"`
	// The exact closed observation used for this check.
	ReadID string `json:"read_id"`
	// The clearance deadline in UTC, or null if the check refused it.
	ExpiresAt *time.Time `json:"expires_at"`
	// The refusal reason, or an empty string when the clearance is current.
	Reason string `json:"reason"`
}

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
	// The latest UTC time admissible for this observation.
	Cutoff time.Time `json:"cutoff"`
	// The pinned inventory used to interpret checked counts.
	Inventory OrdinaryGradeInventory `json:"inventory"`
	// The verified caller blobs keyed by revision.
	CallerBlobs map[string]string `json:"caller_blobs"`
	// PendingGrade describes a producer queued for import, independent of result verification.
	PendingGrade *ordinarygrade.PendingGrade `json:"pending_grade,omitempty"`

	// Optional bucket for the protected publication's retained result objects.
	PublicationBucket string `json:"publication_bucket,omitempty"`
	// Optional object layout used by that protected publication.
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

type OrdinaryGradeInventory struct {
	// The inventory bytes encoded as base64.
	Bytes []byte `json:"base64"`
}

// OrdinaryGradeRoster is the answer to an install listing with an empty query.
type OrdinaryGradeRoster struct {
	// The scheduled observations that have verified current installations.
	Rows []OrdinaryGradeRow `json:"rows"`
	// The oldest known pending producer omitted by the roster limits.
	OldestDeferred *OrdinaryGradeDeferred `json:"oldest_deferred,omitempty"`
	// At least one admission lacked readable, unexpired scope, a readable and valid observation, a settled
	// pending-grade check, or a permitted forward.
	PendingEvidenceUnavailable bool `json:"pending_evidence_unavailable"`
	// The current conservative GitHub request allowance for the installation.
	Remaining int `json:"remaining"`
	// The forwards the writer can still reserve under its hourly limit.
	WriterRemaining int `json:"writer_remaining"`
}

// OrdinaryGradeDeferred describes a pending producer without granting a read ticket.
type OrdinaryGradeDeferred struct {
	// The tracking run UUID for the deferred job.
	RunUUID string `json:"run_uuid"`
	// The oldest pending job deferred by the roster limits.
	PendingGrade ordinarygrade.PendingGrade `json:"pending_grade"`
}

func ordinaryGradeUnavailable(w http.ResponseWriter) {
	writeError(w, http.StatusServiceUnavailable, "install_unverified", "ordinary grade evidence is unavailable")
}

func (s *server) admitOrdinaryGrade(w http.ResponseWriter, r *http.Request, who requests.SessionPrincipal) {
	deps := s.deps.OrdinaryGrades
	if deps == nil || deps.Installer == nil {
		ordinaryGradeUnavailable(w)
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
	actor := ordinarygrade.InstallActor{Kind: who.Kind, Issuer: who.Issuer, Subject: who.Subject, SessionID: who.Session}
	var admission ordinaryGradeAdmissionResponse
	admission, err = deps.Installer.Admit(r.Context(), actor, install)
	if err != nil {
		ordinaryGradeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, admission)
}

func (s *server) ordinaryGradeReader(w http.ResponseWriter, r *http.Request, who requests.SessionPrincipal) (OrdinaryGradeReads, bool) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "ordinary grade reads require GET")
		return nil, false
	}
	deps := s.deps.OrdinaryGrades
	if deps == nil || deps.Reads == nil || deps.Writer.Service == "" || deps.Writer.Issuer == "" || deps.Writer.Subject == "" {
		ordinaryGradeUnavailable(w)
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
		ordinaryGradeUnavailable(w)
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
	if err := deps.Imports.AcknowledgeImport(r.Context(), admission, observation, receipt); err != nil {
		ordinaryGradeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) ordinaryGradeInstalls(w http.ResponseWriter, r *http.Request, who requests.SessionPrincipal) {
	reader, ok := s.ordinaryGradeReader(w, r, who)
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
		ordinaryGradeError(w, err)
		return
	}
	if roster.Rows == nil {
		writeError(w, http.StatusServiceUnavailable, "population_unknown", "no verified ordinary installation is available")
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
		ordinaryGradeUnavailable(w)
		return
	}
	closed, err := continuations.ResumeOrdinaryGradeObservation(r.Context(), admission, observation, previous)
	if err != nil {
		ordinaryGradeError(w, err)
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
	reader, ok := s.ordinaryGradeReader(w, r, who)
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
	if err != nil || hints == nil {
		ordinaryGradeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, hints)
}

func (s *server) ordinaryGradeActivation(w http.ResponseWriter, r *http.Request, who requests.SessionPrincipal) {
	if _, ok := s.ordinaryGradeReader(w, r, who); !ok {
		return
	}
	admission, observation := r.PathValue("admission"), r.PathValue("observation")
	if r.URL.RawQuery != "" || !ordinaryGradeHandle.MatchString(admission) || !ordinaryGradeHandle.MatchString(observation) {
		writeError(w, http.StatusBadRequest, "invalid_install_request", "activation requires the exact admission and observation")
		return
	}
	activations := s.deps.OrdinaryGrades.Activations
	if activations == nil {
		ordinaryGradeUnavailable(w)
		return
	}
	expires, reason, err := activations.ActivationWindow(r.Context(), admission, observation)
	if err != nil {
		ordinaryGradeError(w, err)
		return
	}
	if !expires.IsZero() && !s.clock.Now().Before(expires) {
		expires = time.Time{}
		reason = "activation_clearance_expired"
	}
	var expiry *time.Time
	if !expires.IsZero() {
		utc := expires.UTC()
		expiry = &utc
	}
	writeJSON(w, http.StatusOK, ordinaryGradeActivationResponse{
		AdmissionID: admission, ReadID: observation, ExpiresAt: expiry, Reason: reason,
	})
}

func (s *server) ordinaryGradeGitHub(w http.ResponseWriter, r *http.Request, who requests.SessionPrincipal) {
	reader, ok := s.ordinaryGradeReader(w, r, who)
	if !ok {
		return
	}
	admission, observation := r.PathValue("admission"), r.PathValue("observation")
	prefix := ordinaryInstallRoute + "/" + url.PathEscape(admission) + "/observations/" + url.PathEscape(observation) + "/github"
	target, ok := strings.CutPrefix(r.RequestURI, prefix)
	if !ok || !strings.HasPrefix(target, "/repos/") {
		ordinaryGradeError(w, ordinarygrade.ErrForwardDenied)
		return
	}
	answer, err := reader.Forward(r.Context(), admission, observation, target)
	if err != nil {
		ordinaryGradeError(w, err)
		return
	}
	for _, name := range []string{"Content-Type", "Link", "X-RateLimit-Remaining"} {
		if value := answer.Header.Get(name); value != "" {
			w.Header().Set(name, value)
		}
	}
	w.WriteHeader(answer.Status)
	_, _ = w.Write(answer.Body)
}

func ordinaryGradeError(w http.ResponseWriter, err error) {
	if errors.Is(err, ordinarygrade.ErrForwardDenied) || errors.Is(err, ordinarygrade.ErrInstallUnverified) {
		writeError(w, http.StatusForbidden, "install_unverified", "ordinary grade scope is unverified")
		return
	}
	ordinaryGradeUnavailable(w)
}
