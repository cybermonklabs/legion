package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ordinarygrade"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

const (
	ordinaryGradeRosterLimit    = 1000
	ordinaryGradeTicketLifetime = 15 * time.Minute
	// ordinaryGradeSharedRepository publishes its retained results in the shared layout.
	ordinaryGradeSharedRepository = "theorem-labs/linux-manual"
)

// OrdinaryGradeSources supplies the broker's own inputs for grade reads. AllowsRead applies the
// deployment's static scope to an admission and performs no I/O. InstallationToken gives the
// broker an already-scoped read token for the exact installation and repository. ReadRate
// supplies trusted rate evidence when the installation lacks a current allowance.
// PublicationBucket names the protected publication's retained result bucket. Transport carries
// the broker's own GitHub reads; nil is the broker's direct HTTPS transport.
type OrdinaryGradeSources struct {
	Writer            OrdinaryGradeWriter
	Installer         *ordinarygrade.InstallEngine
	InstallationID    int64
	PublicationBucket string
	AllowsRead        func(ordinarygrade.InstallAdmission) bool
	InstallationToken func(ctx context.Context, installationID, repositoryID int64) (string, error)
	ReadRate          func(ctx context.Context, installationID, repositoryID int64) (store.OrdinaryGradeRateReading, error)
	Transport         http.RoundTripper
}

// NewOrdinaryGrades assembles the broker-owned read service when all required sources
// are configured. Its routes remain unavailable when the returned service is nil.
func NewOrdinaryGrades(st *store.Store, sources OrdinaryGradeSources) *OrdinaryGrades {
	if sources.Transport != nil {
		return newOrdinaryGrades(st, sources, sources.Transport)
	}
	return newOrdinaryGrades(st, sources, ordinaryGradeHTTPS)
}

func newOrdinaryGrades(st *store.Store, sources OrdinaryGradeSources, transport http.RoundTripper) *OrdinaryGrades {
	writer := sources.Writer
	if st == nil || st.Pool == nil || writer.Service == "" || writer.Issuer == "" || writer.Subject == "" ||
		sources.InstallationID <= 0 || sources.AllowsRead == nil || sources.InstallationToken == nil || transport == nil {
		return nil
	}
	var installer *ordinarygrade.InstallEngine
	if sources.Installer != nil && sources.Installer.Policy.GitHubInstallationID == sources.InstallationID {
		bound := *sources.Installer
		bound.Store = st
		installer = &bound
	}
	sources.Installer = installer
	reads := &ordinaryGradeReadService{store: st, sources: sources, transport: transport}
	return &OrdinaryGrades{Installer: installer, Reads: reads, Continuations: reads, Imports: reads, Retirements: reads, Writer: writer}
}

type ordinaryGradeReadService struct {
	store     *store.Store
	sources   OrdinaryGradeSources
	transport http.RoundTripper
}

func (s *ordinaryGradeReadService) allowed(admission ordinarygrade.InstallAdmission) bool {
	return admission.InstallationID == s.sources.InstallationID && s.sources.AllowsRead(admission)
}

func (s *ordinaryGradeReadService) readBudget(ctx context.Context, repositoryID int64) (int, int, error) {
	installationID := s.sources.InstallationID
	remaining, writerRemaining, err := s.store.ReadOrdinaryGradeBudget(ctx, installationID)
	var budgetErr *store.OrdinaryGradeBudgetError
	if s.sources.ReadRate == nil || !errors.As(err, &budgetErr) || budgetErr.Reason != "unverified_rate" {
		return remaining, writerRemaining, err
	}
	reading, err := s.sources.ReadRate(ctx, installationID, repositoryID)
	if err != nil {
		return 0, 0, err
	}
	if reading.InstallationID != installationID {
		return 0, 0, ordinarygrade.ErrForwardUnknown
	}
	if err := s.store.SeedOrdinaryGradeBudget(ctx, reading); err != nil {
		return 0, 0, err
	}
	return s.store.ReadOrdinaryGradeBudget(ctx, installationID)
}

type ordinaryGradeRank struct {
	completed time.Time
	runUUID   string
}

func compareOrdinaryGradeRank(a, b ordinaryGradeRank) int {
	if a.completed.IsZero() != b.completed.IsZero() {
		if a.completed.IsZero() {
			return 1
		}
		return -1
	}
	if order := a.completed.Compare(b.completed); order != 0 {
		return order
	}
	return cmp.Compare(a.runUUID, b.runUUID)
}

type ordinaryGradeRosterCandidate struct {
	rank      ordinaryGradeRank
	admission ordinarygrade.InstallAdmission
	row       OrdinaryGradeRow
}

// Installs lists the current admissions in scope with their observation tickets, oldest pending
// producer first. A store with no current admission is a verified empty roster: rows is an empty
// list. The roster reads each listed row's ref tip, and the caller file there when the tip is new,
// from GitHub under the durable budget. When the budget refuses that read, the admission is
// deferred to a later roster: it has no row and does not set PendingEvidenceUnavailable, and the
// oldest such admission with a pending grade is OldestDeferred. Without a verified allowance the
// rows carry no ticket and the roster reads nothing from GitHub.
func (s *ordinaryGradeReadService) Installs(ctx context.Context) (OrdinaryGradeRoster, error) {
	roster := OrdinaryGradeRoster{Rows: []OrdinaryGradeRow{}}
	var selected []ordinaryGradeRosterCandidate
	var excluded *ordinaryGradeRank
	var budgetErr error
	var budgetRead bool
	// Every row of one roster shares the broker's clock at its start, in whole seconds.
	cutoff := time.Now().UTC().Truncate(time.Second)
	for after := ""; ; {
		admissions, err := s.store.ListOrdinaryGradeInstalls(ctx, after, ordinaryGradeRosterLimit)
		if err != nil {
			return OrdinaryGradeRoster{}, err
		}
		for _, admission := range admissions {
			if !s.allowed(admission) {
				continue
			}
			if cutoff.Before(admission.Install.Push.At()) {
				// Pushed within the roster's own second: the next roster lists it.
				continue
			}
			pending, err := s.store.ReadOrdinaryGradePendingProducer(ctx, admission.AdmissionID)
			if err != nil {
				return OrdinaryGradeRoster{}, err
			}
			row, err := s.ordinaryGradeRow(admission, cutoff, ordinaryGradeKnownCallers(admission, pending), pending)
			if err == nil {
				err = store.CheckOrdinaryGradeObservationScope(s.ticketScope(admission, row))
			}
			if err != nil {
				roster.PendingEvidenceUnavailable = true
				continue
			}
			rank := ordinaryGradeRank{runUUID: admission.Install.RunUUID}
			if pending != nil {
				rank.completed = pending.CompletedAt
			}
			if excluded != nil && compareOrdinaryGradeRank(rank, *excluded) >= 0 {
				continue
			}
			if !budgetRead {
				roster.Remaining, roster.WriterRemaining, budgetErr = s.readBudget(ctx, admission.Install.RepositoryID)
				if budgetErr != nil {
					roster.Remaining, roster.WriterRemaining = 0, 0
				}
				budgetRead = true
			}
			position, _ := slices.BinarySearchFunc(selected, rank, func(candidate ordinaryGradeRosterCandidate, rank ordinaryGradeRank) int {
				return compareOrdinaryGradeRank(candidate.rank, rank)
			})
			selected = slices.Insert(selected, position, ordinaryGradeRosterCandidate{rank: rank, admission: admission, row: row})
			if len(selected) > ordinaryGradeRosterLimit {
				youngest := selected[len(selected)-1]
				selected = selected[:len(selected)-1]
				excluded = &youngest.rank
				roster.OldestDeferred = nil
				if youngest.row.PendingGrade != nil {
					roster.OldestDeferred = &OrdinaryGradeDeferred{RunUUID: youngest.rank.runUUID, PendingGrade: *youngest.row.PendingGrade}
				}
			}
		}
		if len(admissions) < ordinaryGradeRosterLimit {
			break
		}
		after = admissions[len(admissions)-1].Install.RunUUID
	}
	if budgetErr != nil {
		if len(selected) == 0 || selected[0].row.PendingGrade == nil {
			return OrdinaryGradeRoster{}, budgetErr
		}
		for _, candidate := range selected {
			roster.Rows = append(roster.Rows, candidate.row)
		}
		return roster, nil
	}
	budgetDeferred := false
	for _, candidate := range selected {
		row, err := s.withCallerTip(ctx, candidate.admission, candidate.row)
		var refusal *store.OrdinaryGradeBudgetError
		if errors.As(err, &refusal) {
			// Deferred to a later roster with no flag. Rows come oldest pending grade first, and
			// a row the limit excluded is younger than every selected one, so the first deferred
			// row with a pending grade is the oldest deferred one.
			if !budgetDeferred && candidate.row.PendingGrade != nil {
				budgetDeferred = true
				roster.OldestDeferred = &OrdinaryGradeDeferred{RunUUID: candidate.rank.runUUID, PendingGrade: *candidate.row.PendingGrade}
			}
			continue
		}
		if err != nil {
			roster.PendingEvidenceUnavailable = true
			continue
		}
		id, err := s.createTicket(ctx, s.ticketScope(candidate.admission, row), row.PendingGrade)
		if errors.Is(err, ordinarygrade.ErrForwardDenied) {
			roster.PendingEvidenceUnavailable = true
			continue
		}
		if err != nil {
			return OrdinaryGradeRoster{}, err
		}
		row.ReadID = id
		roster.Rows = append(roster.Rows, row)
	}
	if len(selected) != 0 {
		// The tip reads spent allowance: report what is left after them.
		remaining, writerRemaining, err := s.store.ReadOrdinaryGradeBudget(ctx, s.sources.InstallationID)
		if err != nil {
			remaining, writerRemaining = 0, 0
		}
		roster.Remaining, roster.WriterRemaining = remaining, writerRemaining
	}
	return roster, nil
}

// ordinaryGradeKnownCallers is the caller blob at each revision the broker already verified for
// the admission: the installation push and the pending producer's commit, whose caller an earlier
// observation verified.
func ordinaryGradeKnownCallers(admission ordinarygrade.InstallAdmission, pending *ordinarygrade.PendingGrade) map[string]string {
	install := admission.Install
	blobs := map[string]string{install.Push.After: install.CallerBlob}
	if pending != nil {
		blobs[pending.Push] = install.CallerBlob
	}
	return blobs
}

// withCallerTip adds the ref's current revision and the caller blob there to the row's verified
// callers. A gone ref or an absent caller file adds nothing.
func (s *ordinaryGradeReadService) withCallerTip(ctx context.Context, admission ordinarygrade.InstallAdmission, row OrdinaryGradeRow) (OrdinaryGradeRow, error) {
	tip, blob, err := s.readCallerTip(ctx, admission, row.CallerBlobs)
	if err != nil {
		return OrdinaryGradeRow{}, err
	}
	if tip == "" || blob == "" {
		return row, nil
	}
	if known, ok := row.CallerBlobs[tip]; ok {
		if known != blob {
			return OrdinaryGradeRow{}, ordinarygrade.ErrForwardUnknown
		}
		return row, nil
	}
	blobs := maps.Clone(row.CallerBlobs)
	blobs[tip] = blob
	row.CallerBlobs = blobs
	if err := store.CheckOrdinaryGradeObservationScope(s.ticketScope(admission, row)); err != nil {
		return OrdinaryGradeRow{}, ordinarygrade.ErrForwardUnknown
	}
	return row, nil
}

var ordinaryGradeObjectID = regexp.MustCompile(`^[0-9a-f]{40}$`)

// readCallerTip reads the admitted ref's current revision and the caller blob at it through the
// broker's GitHub App, one leased request each. An empty revision means the ref is gone, and an
// empty blob means the caller file is absent there. A revision in known costs no blob read.
func (s *ordinaryGradeReadService) readCallerTip(ctx context.Context, admission ordinarygrade.InstallAdmission, known map[string]string) (revision, blob string, err error) {
	install := admission.Install
	branch, isBranch := strings.CutPrefix(install.Ref, "refs/heads/")
	owner, name, isRepository := strings.Cut(install.Repository, "/")
	if !isBranch || !isRepository || branch == "" || install.CallerPath == "" {
		return "", "", ordinarygrade.ErrForwardUnknown
	}
	token, err := s.sources.InstallationToken(ctx, admission.InstallationID, install.RepositoryID)
	if err != nil {
		return "", "", ordinarygrade.ErrForwardUnknown
	}
	repository := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
	var ref struct {
		Ref    string `json:"ref"`
		Object struct {
			SHA  string `json:"sha"`
			Type string `json:"type"`
		} `json:"object"`
	}
	found, err := s.rosterRead(ctx, admission.InstallationID, token, repository+"/git/ref/heads/"+ordinaryGradeEscapePath(branch), &ref)
	if err != nil || !found {
		return "", "", err
	}
	if ref.Ref != install.Ref || ref.Object.Type != "commit" || !ordinaryGradeObjectID.MatchString(ref.Object.SHA) {
		return "", "", ordinarygrade.ErrForwardUnknown
	}
	revision = ref.Object.SHA
	if blob, ok := known[revision]; ok {
		return revision, blob, nil
	}
	var file struct {
		Type string `json:"type"`
		Path string `json:"path"`
		SHA  string `json:"sha"`
	}
	found, err = s.rosterRead(ctx, admission.InstallationID, token,
		repository+"/contents/"+ordinaryGradeEscapePath(install.CallerPath)+"?ref="+revision, &file)
	if err != nil || !found {
		return revision, "", err
	}
	if file.Type != "file" || file.Path != install.CallerPath || !ordinaryGradeObjectID.MatchString(file.SHA) {
		return "", "", ordinarygrade.ErrForwardUnknown
	}
	return revision, file.SHA, nil
}

// ordinaryGradeRosterReadLimit bounds a roster read's body: a ref or one workflow file's metadata.
const ordinaryGradeRosterReadLimit = 1 << 20

// rosterRead sends one GET under a roster lease of the durable budget, which spends the
// installation allowance and not the writer's forward ceiling, and decodes a 200 body into
// answer. It reports false for 404 or 410, and a *store.OrdinaryGradeBudgetError when the budget
// refuses the lease, in which case nothing is sent.
func (s *ordinaryGradeReadService) rosterRead(ctx context.Context, installationID int64, token, target string, answer any) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ordinaryGradeGitHubOrigin+target, nil)
	if err != nil || req.URL.RequestURI() != target {
		return false, ordinarygrade.ErrForwardUnknown
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	attempt, err := startOrdinaryGradeHTTPAttempt(ctx, ordinaryGradeLeasedBudget{Store: s.store}, installationID)
	if err != nil {
		return false, err
	}
	defer attempt.cancel()
	response, redirect, _, err := attempt.githubResponse(req.WithContext(attempt.ctx), s.transport, ordinaryGradeRosterReadLimit, installationID)
	switch {
	case err != nil:
		return false, err
	case redirect != nil:
		return false, ordinarygrade.ErrForwardUnknown
	case response.Status == http.StatusNotFound || response.Status == http.StatusGone:
		return false, nil
	}
	if err := json.Unmarshal(response.Body, answer); err != nil {
		return false, ordinarygrade.ErrForwardUnknown
	}
	return true, nil
}

func ordinaryGradeEscapePath(path string) string {
	segments := strings.Split(path, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	return strings.Join(segments, "/")
}

func (s *ordinaryGradeReadService) ordinaryGradeRow(admission ordinarygrade.InstallAdmission, cutoff time.Time, blobs map[string]string, pending *ordinarygrade.PendingGrade) (OrdinaryGradeRow, error) {
	install := admission.Install
	if cutoff.IsZero() || cutoff.Before(install.Push.At()) || blobs[install.Push.After] != install.CallerBlob {
		return OrdinaryGradeRow{}, ordinarygrade.ErrForwardUnknown
	}
	if pending != nil {
		copy := *pending
		if !copy.ValidAt(install.Push.At(), cutoff) || blobs[copy.Push] != install.CallerBlob {
			return OrdinaryGradeRow{}, ordinarygrade.ErrForwardUnknown
		}
		copy.CompletedAt = copy.CompletedAt.UTC()
		pending = &copy
	}
	layout := "ordinary-v1"
	if strings.EqualFold(install.Repository, ordinaryGradeSharedRepository) {
		layout = "shared-v1"
	}
	return OrdinaryGradeRow{AdmissionID: admission.AdmissionID, Cutoff: cutoff,
		Install: OrdinaryGradeObservedInstall{AdmittedInstall: install,
			CallerWorkflow: admission.ProtectedWorkflow + "@" + strings.TrimPrefix(admission.ProtectedWorkflowRef, "refs/tags/"),
			Push:           OrdinaryGradeObservedPush{InstallPush: install.Push, ActivityType: admission.EventType}},
		CallerBlobs: maps.Clone(blobs), PendingGrade: pending,
		PublicationBucket: s.sources.PublicationBucket, PublicationLayout: layout,
	}, nil
}

func (s *ordinaryGradeReadService) ticketScope(admission ordinarygrade.InstallAdmission, row OrdinaryGradeRow) ordinarygrade.ForwardScope {
	install := admission.Install
	return ordinarygrade.ForwardScope{
		AdmissionID: admission.AdmissionID, ExperimentID: install.ExperimentID,
		Repository: install.Repository, RepositoryID: install.RepositoryID, Ref: install.Ref,
		WorkflowID: install.WorkflowID, CallerPath: install.CallerPath, CallerBlob: install.CallerBlob,
		ProtectedWorkflow: admission.ProtectedWorkflow, ProtectedWorkflowRef: admission.ProtectedWorkflowRef,
		WorkflowSHA: install.WorkflowSHA, Cutoff: row.Cutoff,
		Boundary: ordinarygrade.ForwardPush{ID: strconv.FormatInt(install.Push.EventID, 10), Before: install.Push.Before,
			After: install.Push.After, Type: admission.EventType, At: install.Push.At()},
		BoundaryPosition: 1, VerifiedCallerRevisions: row.CallerBlobs,
		GradingImages: []string{install.GradingImage},
		CopyBucket:    row.PublicationBucket, CopyLayout: row.PublicationLayout,
	}
}

func (s *ordinaryGradeReadService) createTicket(ctx context.Context, scope ordinarygrade.ForwardScope, pending *ordinarygrade.PendingGrade) (string, error) {
	obs, err := s.store.CreateScheduledOrdinaryGradeObservation(ctx, scope, time.Now().Add(ordinaryGradeTicketLifetime), pending)
	if err != nil {
		return "", err
	}
	return obs.Scope.ObservationID, nil
}

func (s *ordinaryGradeReadService) AcknowledgeImport(ctx context.Context, admission, observation string, receipt ordinarygrade.GradeImportReceipt) error {
	current, found, err := s.store.GetOrdinaryGradeInstall(ctx, admission)
	if err != nil {
		return err
	}
	if !found || !s.allowed(current) {
		return ordinarygrade.ErrForwardDenied
	}
	return s.store.AcknowledgeOrdinaryGradeImport(ctx, admission, observation, receipt)
}

// RetireInstall records the writer's retirement of a stored admission whose run has ended.
func (s *ordinaryGradeReadService) RetireInstall(ctx context.Context, admission string) error {
	return s.store.RetireOrdinaryGradeInstall(ctx, admission)
}

func (s *ordinaryGradeReadService) ResumeOrdinaryGradeObservation(ctx context.Context, admission, observation, previous string) (ordinarygrade.ForwardContinuation, error) {
	current, found, err := s.store.GetOrdinaryGradeInstall(ctx, admission)
	if err != nil {
		return ordinarygrade.ForwardContinuation{}, err
	}
	if !found || !s.allowed(current) {
		return ordinarygrade.ForwardContinuation{}, ordinarygrade.ErrForwardDenied
	}
	return s.store.ResumeOrdinaryGradeObservation(ctx, admission, observation, previous)
}

func (s *ordinaryGradeReadService) Runs(ctx context.Context, admission, observation string, start, end time.Time) ([]ordinarygrade.ForwardRunHint, error) {
	var hints []ordinarygrade.ForwardRunHint
	discover := false
	lookup := func(ctx context.Context, r store.OrdinaryGradeObservationReservation, f *ordinarygrade.Forward) ([]byte, error) {
		target, err := f.RunHintLookup(r.Envelope, start, end)
		if err != nil {
			return nil, err
		}
		if search, err := f.DiscoveryTarget(r.Envelope); err == nil {
			next, _, err := s.fetch(ctx, r, f, search, true)
			if err == nil {
				hints, err = f.RunHints(next)
			}
			return next, err
		}
		// The broker has no independent runs feed. It records an empty feed and, when the
		// observation has a target activity, asks for exact GitHub discovery of that activity's runs.
		var missing *ordinarygrade.ForwardMissingRun
		if target != "" {
			missing = &ordinarygrade.ForwardMissingRun{ActivityID: target}
		}
		next, err := f.RecordRunHints(r.Envelope, []ordinarygrade.ForwardRunHint{}, missing)
		if err != nil {
			return next, err
		}
		if _, err := f.DiscoveryTarget(next); err == nil {
			discover = true
			return next, nil
		}
		hints, err = f.RunHints(next)
		return next, err
	}
	if err := s.withObservation(ctx, admission, observation, lookup); err != nil {
		return nil, err
	}
	if discover {
		if err := s.withObservation(ctx, admission, observation, lookup); err != nil {
			return nil, err
		}
	}
	return hints, nil
}

func (s *ordinaryGradeReadService) Forward(ctx context.Context, admission, observation, target string) (ordinarygrade.ForwardResponse, error) {
	var answer ordinarygrade.ForwardResponse
	err := s.withObservation(ctx, admission, observation, func(ctx context.Context, r store.OrdinaryGradeObservationReservation, f *ordinarygrade.Forward) ([]byte, error) {
		next, safe, err := s.fetch(ctx, r, f, target, false)
		answer = safe
		return next, err
	})
	if err != nil {
		return ordinarygrade.ForwardResponse{}, err
	}
	return answer, nil
}

func (s *ordinaryGradeReadService) fetch(ctx context.Context, r store.OrdinaryGradeObservationReservation, f *ordinarygrade.Forward, target string, discover bool) ([]byte, ordinarygrade.ForwardResponse, error) {
	permit, err := f.Authorize(r.Envelope, ordinarygrade.ForwardRequest{
		AdmissionID: r.Scope.AdmissionID, ObservationID: r.Scope.ObservationID, Method: http.MethodGet,
		Target: target, StartedAt: time.Now().UTC(),
	})
	if err != nil {
		return nil, ordinarygrade.ForwardResponse{}, err
	}
	if permit.RunDiscovery() != discover {
		return nil, ordinarygrade.ForwardResponse{}, ordinarygrade.ErrForwardDenied
	}
	token, err := s.sources.InstallationToken(ctx, r.Admission.InstallationID, r.Scope.RepositoryID)
	if err != nil {
		return nil, ordinarygrade.ForwardResponse{}, ordinarygrade.ErrForwardUnknown
	}
	budget := ordinaryGradeLeasedBudget{Store: s.store, observation: &r}
	response, remaining, err := forwardOrdinaryGradeWithTransport(ctx, budget, r.Admission.InstallationID, token, f, permit, s.transport)
	if err != nil && (errors.Is(err, errOrdinaryGradeNotSent) || !errors.Is(err, ordinarygrade.ErrForwardUnknown)) {
		return nil, ordinarygrade.ForwardResponse{}, err
	}
	next, safe, err := f.Observe(r.Envelope, permit, response)
	if err == nil && remaining > 0 && safe.Header != nil {
		safe.Header.Set("X-RateLimit-Remaining", strconv.Itoa(remaining))
	}
	return next, safe, err
}

func (s *ordinaryGradeReadService) withObservation(ctx context.Context, admission, observation string, use func(context.Context, store.OrdinaryGradeObservationReservation, *ordinarygrade.Forward) ([]byte, error)) error {
	r, err := s.store.ReserveOrdinaryGradeObservation(ctx, admission, observation)
	if err != nil {
		return err
	}
	var next []byte
	bounded, cancel := context.WithDeadline(ctx, r.ExpiresAt)
	defer cancel()
	if s.allowed(r.Admission) {
		var f *ordinarygrade.Forward
		f, err = ordinarygrade.NewForward(r.Scope)
		if err == nil {
			next, err = use(bounded, r, f)
		}
	} else {
		err = ordinarygrade.ErrForwardDenied
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	if len(next) != 0 {
		if settle := s.store.FinishOrdinaryGradeObservation(cleanup, r, next); settle != nil {
			return settle
		}
	} else if settle := s.store.AbortOrdinaryGradeObservation(cleanup, r); settle != nil {
		return settle
	}
	return err
}
