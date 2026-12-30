package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ordinarygrade"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

const (
	ordinaryGradeRosterLimit    = 1000
	ordinaryGradeRosterBytes    = 64 << 20
	ordinaryGradeInventoryLimit = 1 << 20
	ordinaryGradeTicketLifetime = 15 * time.Minute
)

// OrdinaryGradeSources supplies verified inputs to the authenticated broker. AllowsRead
// applies current scope and exclusions before a source is read. ReadObservation returns
// the authorized cutoff, release inventory and independently verified caller blobs for
// one admitted run, or false when that run has no scheduled observation. ReadRuns reads
// the approved independent feed for the exact admission and interval up to the given
// limit, and requests exact GitHub discovery only for the named target activity. A nil
// feed without discovery means its evidence is unavailable. InstallationToken gives
// the broker an already-scoped read token for the exact installation and repository.
// ReadRate supplies trusted rate evidence when the installation lacks a current allowance.
type OrdinaryGradeSources struct {
	Writer            OrdinaryGradeWriter
	Installer         *ordinarygrade.InstallEngine
	InstallationID    int64
	DownloadHosts     []string
	AllowsRead        func(context.Context, ordinarygrade.InstallAdmission) bool
	ReadObservation   func(context.Context, ordinarygrade.InstallAdmission) (OrdinaryGradeObservationInput, bool, error)
	ReadRuns          func(ctx context.Context, admission ordinarygrade.InstallAdmission, start, end time.Time, targetActivityID string, limit int) (hints []ordinarygrade.ForwardRunHint, needsDiscovery bool, err error)
	InstallationToken func(ctx context.Context, installationID, repositoryID int64) (string, error)
	ReadRate          func(ctx context.Context, installationID, repositoryID int64) (store.OrdinaryGradeRateReading, error)
}

// OrdinaryGradeObservationInput contains independent evidence for one admitted cutoff.
// PublicationBucket and PublicationLayout identify a protected recovery record
// whose original artifact is still read from GitHub.
type OrdinaryGradeObservationInput struct {
	Cutoff                               time.Time
	Inventory                            []byte
	CallerBlobs                          map[string]string
	PublicationBucket, PublicationLayout string
}

// NewOrdinaryGrades assembles the broker-owned read service when all required sources
// are configured. Its routes remain unavailable when the returned service is nil.
func NewOrdinaryGrades(st *store.Store, sources OrdinaryGradeSources) *OrdinaryGrades {
	return newOrdinaryGrades(st, sources, ordinaryGradeHTTPS)
}

func newOrdinaryGrades(st *store.Store, sources OrdinaryGradeSources, transport http.RoundTripper) *OrdinaryGrades {
	writer := sources.Writer
	if st == nil || st.Pool == nil || writer.Service == "" || writer.Issuer == "" || writer.Subject == "" ||
		sources.InstallationID <= 0 || sources.AllowsRead == nil || sources.ReadObservation == nil ||
		sources.ReadRuns == nil || sources.InstallationToken == nil || transport == nil {
		return nil
	}
	var installer *ordinarygrade.InstallEngine
	if sources.Installer != nil && sources.Installer.Policy.GitHubInstallationID == sources.InstallationID {
		bound := *sources.Installer
		bound.Store = st
		installer = &bound
	}
	sources.Installer = installer
	sources.DownloadHosts = slices.Clone(sources.DownloadHosts)
	reads := &ordinaryGradeReadService{store: st, sources: sources, transport: transport}
	return &OrdinaryGrades{Installer: installer, Reads: reads, Continuations: reads, Activations: reads, Writer: writer}
}

type ordinaryGradeReadService struct {
	store     *store.Store
	sources   OrdinaryGradeSources
	transport http.RoundTripper
}

func (s *ordinaryGradeReadService) allowed(ctx context.Context, admission ordinarygrade.InstallAdmission) bool {
	return admission.InstallationID == s.sources.InstallationID && s.sources.AllowsRead(ctx, admission)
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

func (s *ordinaryGradeReadService) Installs(ctx context.Context) (OrdinaryGradeRoster, error) {
	var roster OrdinaryGradeRoster
	var size int
	for after := ""; ; {
		admissions, err := s.store.ListOrdinaryGradeInstalls(ctx, after, ordinaryGradeRosterLimit)
		if err != nil {
			return OrdinaryGradeRoster{}, err
		}
		for _, admission := range admissions {
			if !s.allowed(ctx, admission) {
				continue
			}
			input, scheduled, err := s.sources.ReadObservation(ctx, admission)
			if err != nil {
				return OrdinaryGradeRoster{}, err
			}
			if !scheduled {
				continue
			}
			if len(roster.Rows) == 0 {
				roster.Remaining, roster.WriterRemaining, err = s.readBudget(ctx, admission.Install.RepositoryID)
				if err != nil {
					return OrdinaryGradeRoster{}, err
				}
				overhead, err := json.Marshal(roster)
				if err != nil {
					return OrdinaryGradeRoster{}, err
				}
				size = len(overhead) + 1
			}
			if len(roster.Rows) == ordinaryGradeRosterLimit {
				return OrdinaryGradeRoster{}, ordinarygrade.ErrForwardUnknown
			}
			row, err := s.createRow(ctx, admission, input)
			if err != nil {
				return OrdinaryGradeRoster{}, err
			}
			wire, err := json.Marshal(row)
			if err != nil {
				return OrdinaryGradeRoster{}, err
			}
			size += len(wire) + 1
			if size > ordinaryGradeRosterBytes {
				return OrdinaryGradeRoster{}, ordinarygrade.ErrForwardUnknown
			}
			roster.Rows = append(roster.Rows, row)
		}
		if len(admissions) < ordinaryGradeRosterLimit {
			return roster, nil
		}
		after = admissions[len(admissions)-1].Install.RunUUID
	}
}

func (s *ordinaryGradeReadService) createRow(ctx context.Context, admission ordinarygrade.InstallAdmission, input OrdinaryGradeObservationInput) (OrdinaryGradeRow, error) {
	install := admission.Install
	now := time.Now()
	cutoff := input.Cutoff.UTC()
	if cutoff.After(now) || len(input.Inventory) == 0 || len(input.Inventory) > ordinaryGradeInventoryLimit ||
		input.CallerBlobs[install.Push.After] != install.CallerBlob {
		return OrdinaryGradeRow{}, ordinarygrade.ErrForwardUnknown
	}
	callerBlobs := maps.Clone(input.CallerBlobs)
	obs, err := s.store.CreateOrdinaryGradeObservation(ctx, ordinarygrade.ForwardScope{
		AdmissionID: admission.AdmissionID, ExperimentID: install.ExperimentID,
		Repository: install.Repository, RepositoryID: install.RepositoryID, Ref: install.Ref,
		WorkflowID: install.WorkflowID, CallerPath: install.CallerPath, CallerBlob: install.CallerBlob,
		ProtectedWorkflow: admission.ProtectedWorkflow, ProtectedWorkflowRef: admission.ProtectedWorkflowRef,
		WorkflowSHA: install.WorkflowSHA, Cutoff: cutoff,
		Boundary: ordinarygrade.ForwardPush{ID: strconv.FormatInt(install.Push.EventID, 10), Before: install.Push.Before,
			After: install.Push.After, Type: admission.EventType, At: install.Push.At()},
		BoundaryPosition: 1, VerifiedCallerRevisions: callerBlobs,
		GradingImages: []string{install.GradingImage}, DownloadHosts: s.sources.DownloadHosts,
		CopyBucket: input.PublicationBucket, CopyLayout: input.PublicationLayout,
	}, now.Add(ordinaryGradeTicketLifetime))
	if err != nil {
		return OrdinaryGradeRow{}, err
	}
	return OrdinaryGradeRow{
		AdmissionID: admission.AdmissionID, ReadID: obs.Scope.ObservationID, Cutoff: cutoff,
		Install: OrdinaryGradeObservedInstall{AdmittedInstall: install,
			CallerWorkflow: admission.ProtectedWorkflow + "@" + strings.TrimPrefix(admission.ProtectedWorkflowRef, "refs/tags/"),
			Push:           OrdinaryGradeObservedPush{InstallPush: install.Push, ActivityType: admission.EventType}},
		Inventory: OrdinaryGradeInventory{Bytes: bytes.Clone(input.Inventory)}, CallerBlobs: callerBlobs,
	}, nil
}

func (s *ordinaryGradeReadService) ResumeOrdinaryGradeObservation(ctx context.Context, admission, observation, previous string) (ordinarygrade.ForwardContinuation, error) {
	current, found, err := s.store.GetOrdinaryGradeInstall(ctx, admission)
	if err != nil {
		return ordinarygrade.ForwardContinuation{}, err
	}
	if !found || !s.allowed(ctx, current) {
		return ordinarygrade.ForwardContinuation{}, ordinarygrade.ErrForwardDenied
	}
	return s.store.ResumeOrdinaryGradeObservation(ctx, admission, observation, previous)
}

func (s *ordinaryGradeReadService) ActivationWindow(ctx context.Context, admission, observation string) (time.Time, string, error) {
	var expires time.Time
	var reason string
	err := s.withObservation(ctx, admission, observation, func(ctx context.Context, r store.OrdinaryGradeObservationReservation, f *ordinarygrade.Forward) ([]byte, error) {
		if _, err := f.Continuation(r.Envelope); err != nil {
			return nil, ordinarygrade.ErrForwardDenied
		}
		expires, reason = s.sources.Installer.ActivationWindow(ctx, r.Admission)
		return nil, nil
	})
	return expires, reason, err
}

func (s *ordinaryGradeReadService) Runs(ctx context.Context, admission, observation string, start, end time.Time) ([]ordinarygrade.ForwardRunHint, error) {
	var hints []ordinarygrade.ForwardRunHint
	discover := false
	lookup := func(ctx context.Context, r store.OrdinaryGradeObservationReservation, f *ordinarygrade.Forward) ([]byte, error) {
		target, limit, err := f.RunHintLookup(r.Envelope, start, end)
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
		rows, needsDiscovery, err := s.sources.ReadRuns(ctx, r.Admission, start, end, target, limit)
		var missing *ordinarygrade.ForwardMissingRun
		if err != nil {
			rows = nil
		} else if needsDiscovery {
			missing = &ordinarygrade.ForwardMissingRun{ActivityID: target}
		}
		next, err := f.RecordRunHintsWithHistory(r.Envelope, rows, missing, func(wanted map[string]bool) (map[string]bool, error) {
			return s.store.ReadOrdinaryGradeSupersededHeads(ctx, r, wanted)
		})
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
	budget := ordinaryGradeObservationBudget{Store: s.store, reservation: r}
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
	if s.allowed(bounded, r.Admission) {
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
