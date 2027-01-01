package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ordinarygrade"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
)

const (
	ordinaryGradeRosterLimit    = 1000
	ordinaryGradeTicketLifetime = 15 * time.Minute
	// ordinaryGradeRosterBudget bounds a roster's row reads (each row's tip and caller file),
	// counted from the roster's start.
	// Contract: the writer, the roster's one caller, reads the roster with a 25-second timeout (its
	// roster call sets timeout=25), and the broker writes the answer only once the roster is done,
	// so the whole answer must arrive inside 25 seconds. The row reads stop at 15 seconds; the
	// rest is for the tickets of the rows read by then and for the answer.
	// When the stored budget is unverified, the roster first reads GitHub's rate limit (readBudget)
	// under the request's context. The budget does not cut the first rate read: its own bounds are
	// 8 seconds for the installation token and 8 seconds for /rate_limit (cipherd's
	// ordinaryGradeProviderTimeout), so it can take up to about 16 seconds. A rate read through a
	// later repository, after GitHub reported that the installation cannot read the one before,
	// starts only inside the 15 seconds and ends with them. The rate reads count against the 15
	// seconds, which run from the roster's start, so a slow rate read leaves less time, or none, for
	// the row reads, and the answer still arrives inside 25 seconds.
	// A request whose deadline is nearer than 22.5 seconds gives its roster two thirds of the time
	// it has left; under the broker's 45-second request deadline the budget is 15 seconds.
	ordinaryGradeRosterBudget = 15 * time.Second
	// ordinaryGradeRosterReaders is how many tip reads a roster runs at once: the durable budget's
	// in-flight limit, which the writer's forwards share.
	ordinaryGradeRosterReaders = 4
	// ordinaryGradeRosterInFlightWait is how long a tip read waits before it asks again for a
	// lease that the in-flight limit refused.
	ordinaryGradeRosterInFlightWait = 50 * time.Millisecond
)

// OrdinaryGradeSources supplies the broker's own inputs for grade reads. AllowsRead applies the
// deployment's static scope to an admission and performs no I/O. RepositoryToken gives the broker
// an already-scoped read token for the exact installation and repository, with the repository's
// full name as GitHub reports it for that ID: every read takes its token from it, and the roster
// reads a repository only while that name is the admission's (compared without regard to case).
// Both constructors require it. ReadRate supplies trusted rate evidence when the installation
// lacks a current allowance; its error wraps secrets.ErrRepositoryUnreadable when GitHub reports
// that the installation cannot read the repository.
// PublicationBucket names the protected publication's retained result bucket, and
// SharedLayoutRepository the one repository (owner/name, compared without regard to case) whose
// retained results use the shared layout. ConfiguredInstaller reports whether an actor acts for a
// configured installer, the one actor that may request a retirement; nil refuses every actor.
// Transport carries the broker's own GitHub reads; nil is the broker's direct HTTPS transport.
// Clock is the clock the roster reads its start and arms its time budget and waits on; nil is
// clock.Real().
type OrdinaryGradeSources struct {
	Writer                 OrdinaryGradeWriter
	Installer              *ordinarygrade.InstallEngine
	InstallationID         int64
	PublicationBucket      string
	SharedLayoutRepository string
	AllowsRead             func(ordinarygrade.InstallAdmission) bool
	ConfiguredInstaller    func(ordinarygrade.InstallActor) bool
	RepositoryToken        func(ctx context.Context, installationID, repositoryID int64) (token, repository string, err error)
	ReadRate               func(ctx context.Context, installationID, repositoryID int64) (store.OrdinaryGradeRateReading, error)
	Transport              http.RoundTripper
	Clock                  clock.Clock
}

// NewOrdinaryGrades assembles the broker-owned read service when all required sources
// are configured, RepositoryToken among them. Its routes remain unavailable when the returned
// service is nil.
func NewOrdinaryGrades(st *store.Store, sources OrdinaryGradeSources) *OrdinaryGrades {
	transport := sources.Transport
	if transport == nil {
		transport = ordinaryGradeHTTPS
	}
	return newOrdinaryGrades(st, sources, transport)
}

// newOrdinaryGrades is NewOrdinaryGrades with the transport given, and refuses the same missing
// sources: without RepositoryToken there is no token, and no name to check a repository by.
func newOrdinaryGrades(st *store.Store, sources OrdinaryGradeSources, transport http.RoundTripper) *OrdinaryGrades {
	writer := sources.Writer
	if st == nil || st.Pool == nil || writer.Service == "" || writer.Issuer == "" || writer.Subject == "" ||
		sources.InstallationID <= 0 || sources.AllowsRead == nil || sources.RepositoryToken == nil || transport == nil {
		return nil
	}
	if sources.Clock == nil {
		sources.Clock = clock.Real()
	}
	var installer *ordinarygrade.InstallEngine
	if sources.Installer != nil && sources.Installer.Policy.GitHubInstallationID == sources.InstallationID {
		bound := *sources.Installer
		bound.Store = st
		installer = &bound
	}
	sources.Installer = installer
	reads := &ordinaryGradeReadService{store: st, sources: sources, transport: transport, clock: sources.Clock}
	return &OrdinaryGrades{Installer: installer, Reads: reads, Continuations: reads, Imports: reads, Retirements: reads,
		RetireRequests: reads, Writer: writer}
}

type ordinaryGradeReadService struct {
	store     *store.Store
	sources   OrdinaryGradeSources
	transport http.RoundTripper
	clock     clock.Clock
}

func (s *ordinaryGradeReadService) allowed(admission ordinarygrade.InstallAdmission) bool {
	return admission.InstallationID == s.sources.InstallationID && s.sources.AllowsRead(admission)
}

// forwardToken gives the broker's read token for a forward of the reservation r, from
// RepositoryToken, only while GitHub names the repository ID with the name the forward reads under
// (the scope's repository), compared without regard to case, as an admission and the roster
// compare it (readCallerTip). A ticket the roster issued before a rename so reads nothing under the
// old name, which another repository can hold now, and an installation token can read any public
// repository. A renamed repository, and a token answer that names no repository, are unknown
// evidence. Each failure names its cause: the token source's own error, or the two names.
func (s *ordinaryGradeReadService) forwardToken(ctx context.Context, r store.OrdinaryGradeObservationReservation) (string, error) {
	token, current, err := s.sources.RepositoryToken(ctx, r.Admission.InstallationID, r.Scope.RepositoryID)
	if err != nil {
		return "", ordinaryGradeTokenUnknown(r.Scope.RepositoryID, err)
	}
	if !strings.EqualFold(current, r.Scope.Repository) {
		return "", ordinarygrade.UnknownEvidence(fmt.Sprintf("GitHub names repository %d %q, not %q", r.Scope.RepositoryID, current, r.Scope.Repository), nil)
	}
	return token, nil
}

// ordinaryGradeTokenUnknown is the failure err of RepositoryToken for repositoryID as unknown
// evidence with err as its cause. A refusal (ordinarygrade.ErrForwardDenied) is named and not
// wrapped, so that it stays unknown evidence and the route still answers 503, as before.
func ordinaryGradeTokenUnknown(repositoryID int64, err error) error {
	step := fmt.Sprintf("take a read token for repository %d", repositoryID)
	if errors.Is(err, ordinarygrade.ErrForwardDenied) {
		return ordinarygrade.UnknownEvidence(step+": "+err.Error(), nil)
	}
	return ordinarygrade.UnknownEvidence(step, err)
}

// readBudget reads the installation's stored allowance. When it is unverified, it reads GitHub's
// rate limit through the first of repositories, and through the next one only when the rate read
// fails because GitHub reports that the installation cannot read that repository
// (secrets.ErrRepositoryUnreadable), so that one repository the App can no longer read does not
// stop the others. Any other failure, such as a secret-store read, a refused App key or a failed
// /rate_limit read, does not depend on the repository, so the next repository would fail the same
// way: the rate read stops there with that failure, as it does once ctx ends. The first rate read
// has its own bounds; a later one starts only before readsEnd, the end of the roster's read
// budget, and ends there.
func (s *ordinaryGradeReadService) readBudget(ctx context.Context, repositories []int64, readsEnd time.Time) (int, int, error) {
	installationID := s.sources.InstallationID
	remaining, writerRemaining, err := s.store.ReadOrdinaryGradeBudget(ctx, installationID)
	var budgetErr *store.OrdinaryGradeBudgetError
	if s.sources.ReadRate == nil || !errors.As(err, &budgetErr) || budgetErr.Reason != "unverified_rate" {
		return remaining, writerRemaining, err
	}
	var reading store.OrdinaryGradeRateReading
	for i, repositoryID := range repositories {
		readCtx, cancel := ctx, context.CancelFunc(func() {})
		if i > 0 {
			if !s.clock.Now().Before(readsEnd) {
				break
			}
			readCtx, cancel = s.clock.WithDeadline(ctx, readsEnd)
		}
		reading, err = s.sources.ReadRate(readCtx, installationID, repositoryID)
		cancel()
		if err == nil || ctx.Err() != nil || !errors.Is(err, secrets.ErrRepositoryUnreadable) {
			break
		}
	}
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

// rosterReadsEnd is the end of a roster's read budget: ordinaryGradeRosterBudget after started, or
// two thirds of the time to the request's deadline when that is sooner.
func rosterReadsEnd(ctx context.Context, started time.Time) time.Time {
	budget := ordinaryGradeRosterBudget
	if deadline, ok := ctx.Deadline(); ok {
		budget = min(budget, deadline.Sub(started)*2/3)
	}
	return started.Add(budget)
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

// The reasons a roster lists an admission in scope in unavailable (OrdinaryGradeUnavailable).
const (
	// ordinaryGradeRosterUnreachedReason is a selected admission whose read the roster's time
	// budget cut or never started: an ordinaryGradeRosterUnreached outcome.
	ordinaryGradeRosterUnreachedReason = "unreached"
	// ordinaryGradeRosterUnreadableReason is a selected admission whose token, tip or caller read
	// failed, or whose ticket the scope check refused: an ordinaryGradeRosterUnavailable outcome.
	ordinaryGradeRosterUnreadableReason = "unreadable"
	// ordinaryGradeRosterUnverifiedReason is an admission whose row the broker could not build, or
	// whose row failed the ticket's scope check, before any read (Installs).
	ordinaryGradeRosterUnverifiedReason = "unverified"
)

// ordinaryGradeRosterGap is an admission in scope that a roster lists in unavailable, with its
// rank, which orders the list.
type ordinaryGradeRosterGap struct {
	rank ordinaryGradeRank
	OrdinaryGradeUnavailable
}

func rosterGap(rank ordinaryGradeRank, admission ordinarygrade.InstallAdmission, reason string) ordinaryGradeRosterGap {
	return ordinaryGradeRosterGap{rank: rank, OrdinaryGradeUnavailable: OrdinaryGradeUnavailable{
		RunUUID: admission.Install.RunUUID, AdmissionID: admission.AdmissionID, Reason: reason}}
}

// ordinaryGradeRosterFailure is what the one line of a roster that could not read some rows from
// GitHub names (logRosterFailure): the cause of the first row whose read or ticket failed and how
// many rows failed, or the cause of the failed rate read and how many rows the roster selected. A
// nil cause writes no line.
type ordinaryGradeRosterFailure struct {
	cause error
	rows  int
}

// Installs lists the current admissions in scope with their observation tickets, oldest pending
// producer first. A store with no current admission is a verified empty roster: rows and
// unavailable are empty lists. With more than ordinaryGradeRosterLimit admissions in scope, the
// admissions take turns (rosterSelection). The roster reads each listed row's ref tip, and the
// caller file there when the tip is new, from GitHub under the durable budget, up to four rows at
// a time and within the roster's time budget (readRosterTips). When the budget refuses that read,
// the admission is deferred to a later roster: it has no row and is not in unavailable. A row
// whose read the time budget cut or never started is unreached, and a row whose read failed is
// unreadable; an admission whose row the broker could not build or check is unverified. Each of
// these has no row and is in unavailable (answerRoster). The oldest deferred, unreached or
// excluded admission with a pending grade is OldestDeferred. Without a verified allowance the
// roster reads GitHub's rate limit through the first selected admission's repository, and through
// the next repository only when GitHub reports that the installation cannot read that one
// (readBudget). When no rate read succeeds, the rows carry no ticket and the roster reads nothing
// more from GitHub.
func (s *ordinaryGradeReadService) Installs(ctx context.Context) (OrdinaryGradeRoster, error) {
	started := s.clock.Now()
	roster := OrdinaryGradeRoster{Rows: []OrdinaryGradeRow{}}
	// Every row of one roster shares the broker's clock at its start, in whole seconds.
	cutoff := started.UTC().Truncate(time.Second)
	var listed []ordinarygrade.InstallAdmission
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
			listed = append(listed, admission)
		}
		if len(admissions) < ordinaryGradeRosterLimit {
			break
		}
		after = admissions[len(admissions)-1].Install.RunUUID
	}
	// One read of the store gives every listed admission's pending producer.
	ids := make([]string, len(listed))
	for i, admission := range listed {
		ids[i] = admission.AdmissionID
	}
	producers, err := s.store.ReadOrdinaryGradePendingProducers(ctx, ids)
	if err != nil {
		return OrdinaryGradeRoster{}, err
	}
	var gaps []ordinaryGradeRosterGap
	var candidates []ordinaryGradeRosterCandidate
	for _, admission := range listed {
		var pending *ordinarygrade.PendingGrade
		rank := ordinaryGradeRank{runUUID: admission.Install.RunUUID}
		if grade, ok := producers[admission.AdmissionID]; ok {
			pending = &grade
			rank.completed = grade.CompletedAt
		}
		row, err := s.ordinaryGradeRow(admission, cutoff, ordinaryGradeKnownCallers(admission, pending), pending)
		if err == nil {
			err = store.CheckOrdinaryGradeObservationScope(s.ticketScope(admission, row))
		}
		if err != nil {
			gaps = append(gaps, rosterGap(rank, admission, ordinaryGradeRosterUnverifiedReason))
			continue
		}
		candidates = append(candidates, ordinaryGradeRosterCandidate{rank: rank, admission: admission, row: row})
	}
	selected, tickets, err := s.rosterSelection(ctx, candidates, &roster)
	if err != nil {
		return OrdinaryGradeRoster{}, err
	}
	if len(selected) != 0 {
		remaining, writerRemaining, err := s.readBudget(ctx, rosterRepositories(selected), rosterReadsEnd(ctx, started))
		if err != nil {
			if selected[0].row.PendingGrade == nil && roster.OldestDeferred == nil {
				return OrdinaryGradeRoster{}, err
			}
			for _, candidate := range selected {
				roster.Rows = append(roster.Rows, candidate.row)
			}
			return s.answerRoster(ctx, roster, gaps, ordinaryGradeRosterFailure{cause: err, rows: len(selected)})
		}
		roster.Remaining, roster.WriterRemaining = remaining, writerRemaining
	}
	unread, failure, err := s.readRosterTips(ctx, started, selected, tickets, &roster)
	if err != nil {
		return OrdinaryGradeRoster{}, err
	}
	gaps = append(gaps, unread...)
	if len(selected) != 0 {
		// The tip reads spent allowance: report what is left after them, also when no selected
		// admission got a row.
		remaining, writerRemaining, err := s.store.ReadOrdinaryGradeBudget(ctx, s.sources.InstallationID)
		if err != nil {
			remaining, writerRemaining = 0, 0
		}
		roster.Remaining, roster.WriterRemaining = remaining, writerRemaining
	}
	return s.answerRoster(ctx, roster, gaps, failure)
}

// answerRoster finishes a roster that answers 200. It lists gaps in unavailable in rank order, an
// empty list when there is none, and sets PendingEvidenceUnavailable exactly when the list is not
// empty. It gives each row its stored retire request (withRetireRequests). Only once that read
// succeeded does it write the roster's one line for the rows it could not read from GitHub
// (logRosterFailure), when failure has a cause: a roster that fails answers 503, whose own line is
// its only one.
func (s *ordinaryGradeReadService) answerRoster(ctx context.Context, roster OrdinaryGradeRoster, gaps []ordinaryGradeRosterGap, failure ordinaryGradeRosterFailure) (OrdinaryGradeRoster, error) {
	slices.SortStableFunc(gaps, func(a, b ordinaryGradeRosterGap) int { return compareOrdinaryGradeRank(a.rank, b.rank) })
	roster.Unavailable = make([]OrdinaryGradeUnavailable, len(gaps))
	for i, gap := range gaps {
		roster.Unavailable[i] = gap.OrdinaryGradeUnavailable
	}
	roster.PendingEvidenceUnavailable = len(gaps) != 0
	roster, err := s.withRetireRequests(ctx, roster)
	if err != nil {
		return OrdinaryGradeRoster{}, err
	}
	if failure.cause != nil {
		logRosterFailure(failure.cause, failure.rows)
	}
	return roster, nil
}

// withRetireRequests gives each row the retire request a configured installer stored for its
// admission, when there is one. A failed read of the store fails the roster.
func (s *ordinaryGradeReadService) withRetireRequests(ctx context.Context, roster OrdinaryGradeRoster) (OrdinaryGradeRoster, error) {
	if len(roster.Rows) == 0 {
		return roster, nil
	}
	admissions := make([]string, len(roster.Rows))
	for i, row := range roster.Rows {
		admissions[i] = row.AdmissionID
	}
	stored, err := s.store.ReadOrdinaryGradeRetireRequests(ctx, admissions)
	if err != nil {
		return OrdinaryGradeRoster{}, err
	}
	for i := range roster.Rows {
		if request, ok := stored[roster.Rows[i].AdmissionID]; ok {
			roster.Rows[i].RetireRequested = &OrdinaryGradeRetireRequested{Push: request.Push, RequestedAt: request.RequestedAt.UTC()}
		}
	}
	return roster, nil
}

// rosterRepositories is each repository of the selected admissions once, in rank order.
func rosterRepositories(selected []ordinaryGradeRosterCandidate) []int64 {
	seen := make(map[int64]bool)
	var repositories []int64
	for _, candidate := range selected {
		if id := candidate.admission.Install.RepositoryID; !seen[id] {
			seen[id] = true
			repositories = append(repositories, id)
		}
	}
	return repositories
}

// rosterSelection takes the roster's turn among the candidates: at most ordinaryGradeRosterLimit
// of them in rosterTurn's order, and returns them in rank order with the candidates' newest
// tickets. A candidate left out takes its turn in a later roster, once the selected ones hold
// newer tickets, so with more than the limit every admission still gets a ticket in turn. The
// oldest one left out with a pending grade is OldestDeferred.
func (s *ordinaryGradeReadService) rosterSelection(ctx context.Context, candidates []ordinaryGradeRosterCandidate, roster *OrdinaryGradeRoster) ([]ordinaryGradeRosterCandidate, map[string]time.Time, error) {
	ids := make([]string, len(candidates))
	for i, candidate := range candidates {
		ids[i] = candidate.admission.AdmissionID
	}
	tickets, err := s.store.ReadOrdinaryGradeNewestTickets(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	slices.SortFunc(candidates, rosterTurn(tickets))
	selected := candidates[:min(len(candidates), ordinaryGradeRosterLimit)]
	for _, left := range candidates[len(selected):] {
		if left.row.PendingGrade == nil {
			continue
		}
		if d := roster.OldestDeferred; d == nil || compareOrdinaryGradeRank(left.rank, deferredRank(*d)) < 0 {
			roster.OldestDeferred = &OrdinaryGradeDeferred{RunUUID: left.rank.runUUID, PendingGrade: *left.row.PendingGrade}
		}
	}
	slices.SortFunc(selected, func(a, b ordinaryGradeRosterCandidate) int { return compareOrdinaryGradeRank(a.rank, b.rank) })
	return selected, tickets, nil
}

// rosterTurn orders admissions for a roster's selection and its tip reads: first each admission
// with no ticket, then the others by their newest ticket, oldest first, each in rank order on a
// tie. A roster that runs out of time leaves its last rows unticketed, so the next roster reads
// them first. Every ticket expires a fixed lifetime after it was made, so its expiry orders it.
func rosterTurn(tickets map[string]time.Time) func(a, b ordinaryGradeRosterCandidate) int {
	return func(a, b ordinaryGradeRosterCandidate) int {
		first, second := tickets[a.admission.AdmissionID], tickets[b.admission.AdmissionID]
		if first.IsZero() != second.IsZero() {
			if first.IsZero() {
				return -1
			}
			return 1
		}
		if order := first.Compare(second); order != 0 {
			return order
		}
		return compareOrdinaryGradeRank(a.rank, b.rank)
	}
}

func deferredRank(d OrdinaryGradeDeferred) ordinaryGradeRank {
	return ordinaryGradeRank{completed: d.PendingGrade.CompletedAt, runUUID: d.RunUUID}
}

// ordinaryGradeRosterOutcome is what one selected admission's tip read and ticket gave the roster.
// Its zero kind is unreached: a read that the time budget cut or never started.
type ordinaryGradeRosterOutcome struct {
	kind ordinaryGradeRosterOutcomeKind
	row  OrdinaryGradeRow
	// err is a failure of the broker's own store, which fails the roster.
	err error
}

type ordinaryGradeRosterOutcomeKind int

const (
	ordinaryGradeRosterUnreached ordinaryGradeRosterOutcomeKind = iota
	ordinaryGradeRosterListed
	ordinaryGradeRosterDeferred
	ordinaryGradeRosterUnavailable
)

// readRosterTips reads the selected admissions' tips and tickets the rows it read, then adds the
// rows to the roster in rank order. The reads run up to ordinaryGradeRosterReaders at a time,
// under a context that ends at the roster's time budget; a row whose read ended in time gets its
// ticket under the request's context, so a started row finishes. The rows take their first leases
// in rosterTurn's order, so the budget's last lease goes to the earlier row. Every selected
// admission without a row is reported: an unreached or unreadable one is a gap it returns, and the
// oldest deferred or unreached one with a pending grade is OldestDeferred when it is older than the
// one rosterSelection left out. It returns the cause of the first row whose read or ticket failed,
// and how many failed, for the roster to log once it answers (answerRoster).
func (s *ordinaryGradeReadService) readRosterTips(ctx context.Context, started time.Time, selected []ordinaryGradeRosterCandidate, tickets map[string]time.Time, roster *OrdinaryGradeRoster) ([]ordinaryGradeRosterGap, ordinaryGradeRosterFailure, error) {
	if len(selected) == 0 {
		return nil, ordinaryGradeRosterFailure{}, nil
	}
	order := make([]int, len(selected))
	for i := range order {
		order[i] = i
	}
	turn := rosterTurn(tickets)
	slices.SortFunc(order, func(a, b int) int { return turn(selected[a], selected[b]) })
	readCtx, cancel := s.clock.WithDeadline(ctx, rosterReadsEnd(ctx, started))
	defer cancel()
	reads := &ordinaryGradeRosterReads{service: s, tokens: make(map[[2]int64]*ordinaryGradeRosterToken)}
	outcomes := make([]ordinaryGradeRosterOutcome, len(selected))
	leased := make([]chan struct{}, len(order))
	for i := range leased {
		leased[i] = make(chan struct{})
	}
	var next atomic.Int64
	var readers sync.WaitGroup
	for range min(ordinaryGradeRosterReaders, len(order)) {
		readers.Go(func() {
			for {
				i := int(next.Add(1)) - 1
				if i >= len(order) {
					return
				}
				row := &ordinaryGradeRowReads{roster: reads, leased: leased[i]}
				if i > 0 {
					row.turn = leased[i-1]
				}
				outcomes[order[i]] = row.rosterRow(ctx, readCtx, selected[order[i]])
			}
		})
	}
	readers.Wait()
	var gaps []ordinaryGradeRosterGap
	reported := false
	for i, candidate := range selected {
		outcome := outcomes[i]
		switch {
		case outcome.err != nil:
			return nil, ordinaryGradeRosterFailure{}, outcome.err
		case outcome.kind == ordinaryGradeRosterListed:
			roster.Rows = append(roster.Rows, outcome.row)
			continue
		case outcome.kind == ordinaryGradeRosterUnavailable:
			gaps = append(gaps, rosterGap(candidate.rank, candidate.admission, ordinaryGradeRosterUnreadableReason))
			continue
		case outcome.kind == ordinaryGradeRosterUnreached:
			gaps = append(gaps, rosterGap(candidate.rank, candidate.admission, ordinaryGradeRosterUnreachedReason))
		}
		// Deferred or unreached. Candidates come oldest pending grade first, so the first such
		// one with a pending grade is the oldest.
		if !reported && candidate.row.PendingGrade != nil {
			reported = true
			if d := roster.OldestDeferred; d == nil || compareOrdinaryGradeRank(candidate.rank, deferredRank(*d)) < 0 {
				roster.OldestDeferred = &OrdinaryGradeDeferred{RunUUID: candidate.rank.runUUID, PendingGrade: *candidate.row.PendingGrade}
			}
		}
	}
	return gaps, reads.failure, nil
}

// ordinaryGradeRosterReads is what one roster's tip reads share: one installation token for each
// repository, asked for once by the first row that needs it.
type ordinaryGradeRosterReads struct {
	service *ordinaryGradeReadService
	mu      sync.Mutex
	tokens  map[[2]int64]*ordinaryGradeRosterToken
	// failure is the cause of the first row whose read or ticket failed, and how many rows failed,
	// for the roster's one line (logRosterFailure).
	failure ordinaryGradeRosterFailure
}

// failed notes a row whose token, tip or caller read, or whose ticket, failed with err.
func (r *ordinaryGradeRosterReads) failed(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failure.cause == nil {
		r.failure.cause = err
	}
	r.failure.rows++
}

// logRosterFailure writes the one line, at WARN, of a roster that answers 200 but could not read
// some rows from GitHub: the cause of the first failure, and rows, how many rows failed. A row
// fails when its token, tip or caller read, or its ticket, fails: it has no row and is listed in
// unavailable. When the rate read fails, the cause is that failure and rows is how many rows the
// roster selected: it lists them with no ticket. The line tells an operator why, such as a secret
// store that refuses the broker, a refused App key, an unreachable GitHub or GitHub's 5xx.
func logRosterFailure(cause error, rows int) {
	slog.Warn("broker: an ordinary grade roster could not read some rows from GitHub", "error", cause, "rows", rows)
}

type ordinaryGradeRosterToken struct {
	ready      chan struct{}
	token      string
	repository string
	err        error
}

// rosterToken gives the roster's token for the installation and repository from RepositoryToken,
// and the repository's full name as GitHub reported it for the ID with the token, which can be ""
// when the token source names no repository. The first caller asks the token source and the others
// wait for its answer, a failure included, while ctx lasts.
func (r *ordinaryGradeRosterReads) rosterToken(ctx context.Context, installationID, repositoryID int64) (string, string, error) {
	key := [2]int64{installationID, repositoryID}
	r.mu.Lock()
	entry, asked := r.tokens[key]
	if !asked {
		entry = &ordinaryGradeRosterToken{ready: make(chan struct{})}
		r.tokens[key] = entry
	}
	r.mu.Unlock()
	if !asked {
		entry.token, entry.repository, entry.err = r.service.sources.RepositoryToken(ctx, installationID, repositoryID)
		close(entry.ready)
	}
	select {
	case <-entry.ready:
		return entry.token, entry.repository, entry.err
	case <-ctx.Done():
		return "", "", ctx.Err()
	}
}

// ordinaryGradeRowReads makes one roster row's leased GitHub reads, in one goroutine.
type ordinaryGradeRowReads struct {
	roster *ordinaryGradeRosterReads
	// turn is closed once the row before has its first lease or will take none.
	turn <-chan struct{}
	// leased is closed once this row has its first lease or will take none.
	leased chan struct{}
}

// rosterRow reads one admission's tip under readCtx and, when that read ended in time, tickets
// the row under ctx, the request's context.
func (r *ordinaryGradeRowReads) rosterRow(ctx, readCtx context.Context, candidate ordinaryGradeRosterCandidate) ordinaryGradeRosterOutcome {
	defer r.leaseTaken()
	if readCtx.Err() != nil {
		return ordinaryGradeRosterOutcome{kind: ordinaryGradeRosterUnreached}
	}
	row, err := r.withCallerTip(readCtx, candidate.admission, candidate.row)
	var refusal *store.OrdinaryGradeBudgetError
	switch {
	case errors.As(err, &refusal) && refusal.Reason != "in_flight":
		// Deferred to a later roster with no flag.
		return ordinaryGradeRosterOutcome{kind: ordinaryGradeRosterDeferred}
	case errors.As(err, &refusal), err != nil && readCtx.Err() != nil:
		// An in-flight refusal is asked again until the time budget ends.
		return ordinaryGradeRosterOutcome{kind: ordinaryGradeRosterUnreached}
	case err != nil:
		r.roster.failed(err)
		return ordinaryGradeRosterOutcome{kind: ordinaryGradeRosterUnavailable}
	}
	service := r.roster.service
	id, err := service.createTicket(ctx, service.ticketScope(candidate.admission, row), row.PendingGrade)
	switch {
	case errors.Is(err, ordinarygrade.ErrForwardDenied):
		r.roster.failed(fmt.Errorf("the ticket's scope check refused the row: %w", err))
		return ordinaryGradeRosterOutcome{kind: ordinaryGradeRosterUnavailable}
	case err != nil && ctx.Err() != nil:
		return ordinaryGradeRosterOutcome{kind: ordinaryGradeRosterUnreached}
	case err != nil:
		return ordinaryGradeRosterOutcome{err: err}
	}
	row.ReadID = id
	return ordinaryGradeRosterOutcome{kind: ordinaryGradeRosterListed, row: row}
}

func (r *ordinaryGradeRowReads) leaseTaken() {
	if r.leased != nil {
		close(r.leased)
		r.leased = nil
	}
}

// rosterLease takes a roster lease of the durable budget for one read. A row's first lease waits
// for the row before it to take its own, so the rows take leases in the roster's order. A lease
// the in-flight limit refuses is asked for again while ctx lasts: the writer's forwards and the
// roster's other reads hold a slot for one request each.
func (r *ordinaryGradeRowReads) rosterLease(ctx context.Context, installationID int64) (*ordinaryGradeHTTPAttempt, error) {
	if r.turn != nil {
		select {
		case <-r.turn:
		case <-ctx.Done():
			return nil, errOrdinaryGradeNotSent
		}
		r.turn = nil
	}
	defer r.leaseTaken()
	for {
		attempt, err := startOrdinaryGradeHTTPAttempt(ctx, ordinaryGradeLeasedBudget{Store: r.roster.service.store}, installationID)
		var refusal *store.OrdinaryGradeBudgetError
		if !errors.As(err, &refusal) || refusal.Reason != "in_flight" {
			return attempt, err
		}
		wait := r.roster.service.clock.NewTimer(ordinaryGradeRosterInFlightWait)
		select {
		case <-wait.C():
		case <-ctx.Done():
			wait.Stop()
			return nil, err
		}
	}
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
func (r *ordinaryGradeRowReads) withCallerTip(ctx context.Context, admission ordinarygrade.InstallAdmission, row OrdinaryGradeRow) (OrdinaryGradeRow, error) {
	tip, blob, err := r.readCallerTip(ctx, admission, row.CallerBlobs)
	if err != nil {
		return OrdinaryGradeRow{}, err
	}
	if tip == "" || blob == "" {
		return row, nil
	}
	if known, ok := row.CallerBlobs[tip]; ok {
		if known != blob {
			return OrdinaryGradeRow{}, ordinarygrade.UnknownEvidence("the caller blob at the tip is not the one the broker verified there", nil)
		}
		return row, nil
	}
	blobs := maps.Clone(row.CallerBlobs)
	blobs[tip] = blob
	row.CallerBlobs = blobs
	if err := store.CheckOrdinaryGradeObservationScope(r.roster.service.ticketScope(admission, row)); err != nil {
		return OrdinaryGradeRow{}, ordinarygrade.UnknownEvidence("the row with the tip's caller fails the ticket's scope check", err)
	}
	return row, nil
}

var ordinaryGradeObjectID = regexp.MustCompile(`^[0-9a-f]{40}$`)

// readCallerTip reads the admitted ref's current revision and the caller blob at it through the
// broker's GitHub App, one leased request each, with the roster's token for the repository. It
// reads by the admission's repository name only while GitHub named the admission's repository ID
// so with the token, compared without regard to case, as an admission compares it: a repository
// renamed since its admission is unknown evidence, and its old name, which another repository can
// hold now, is not read. A token answer that names no repository is unknown evidence too. An empty
// revision means the ref is gone, and an empty blob means the caller file is absent there. A
// revision in known costs no blob read.
func (r *ordinaryGradeRowReads) readCallerTip(ctx context.Context, admission ordinarygrade.InstallAdmission, known map[string]string) (revision, blob string, err error) {
	install := admission.Install
	branch, isBranch := strings.CutPrefix(install.Ref, "refs/heads/")
	owner, name, isRepository := strings.Cut(install.Repository, "/")
	if !isBranch || !isRepository || branch == "" || install.CallerPath == "" {
		return "", "", ordinarygrade.UnknownEvidence("the admission's ref, repository or caller path has no shape a roster reads", nil)
	}
	token, current, err := r.roster.rosterToken(ctx, admission.InstallationID, install.RepositoryID)
	if err != nil {
		return "", "", ordinaryGradeTokenUnknown(install.RepositoryID, err)
	}
	if !strings.EqualFold(current, install.Repository) {
		return "", "", ordinarygrade.UnknownEvidence(fmt.Sprintf("GitHub names repository %d %q, not %q", install.RepositoryID, current, install.Repository), nil)
	}
	repository := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
	var ref struct {
		Ref    string `json:"ref"`
		Object struct {
			SHA  string `json:"sha"`
			Type string `json:"type"`
		} `json:"object"`
	}
	found, err := r.rosterRead(ctx, admission.InstallationID, token, repository+"/git/ref/heads/"+ordinaryGradeEscapePath(branch), &ref)
	if err != nil || !found {
		return "", "", err
	}
	if ref.Ref != install.Ref || ref.Object.Type != "commit" || !ordinaryGradeObjectID.MatchString(ref.Object.SHA) {
		return "", "", ordinarygrade.UnknownEvidence("GitHub's ref answer is not a commit of the admitted ref", nil)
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
	found, err = r.rosterRead(ctx, admission.InstallationID, token,
		repository+"/contents/"+ordinaryGradeEscapePath(install.CallerPath)+"?ref="+revision, &file)
	if err != nil || !found {
		return revision, "", err
	}
	if file.Type != "file" || file.Path != install.CallerPath || !ordinaryGradeObjectID.MatchString(file.SHA) {
		return "", "", ordinarygrade.UnknownEvidence("GitHub's caller file answer is not a file at the admitted caller path", nil)
	}
	return revision, file.SHA, nil
}

// ordinaryGradeRosterReadLimit bounds a roster read's body: a ref or one workflow file's metadata.
const ordinaryGradeRosterReadLimit = 1 << 20

// rosterRead sends one GET under a roster lease of the durable budget (rosterLease), which spends
// the installation allowance and not the writer's forward ceiling, and decodes a 200 body into
// answer. It reports false for 404 or 410, and a *store.OrdinaryGradeBudgetError when the budget
// refuses the lease, in which case nothing is sent.
func (r *ordinaryGradeRowReads) rosterRead(ctx context.Context, installationID int64, token, target string, answer any) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ordinaryGradeGitHubOrigin+target, nil)
	if err != nil || req.URL.RequestURI() != target {
		return false, ordinarygrade.UnknownEvidence("make a roster read of GitHub", nil)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	attempt, err := r.rosterLease(ctx, installationID)
	if err != nil {
		return false, err
	}
	defer attempt.cancel()
	response, redirect, _, err := attempt.githubResponse(req.WithContext(attempt.ctx), r.roster.service.transport, ordinaryGradeRosterReadLimit, installationID)
	switch {
	case err != nil:
		return false, err
	case redirect != nil:
		return false, ordinarygrade.UnknownEvidence("read GitHub's "+req.URL.Path+": GitHub redirected it", nil)
	case response.Status == http.StatusNotFound || response.Status == http.StatusGone:
		return false, nil
	}
	if err := json.Unmarshal(response.Body, answer); err != nil {
		return false, ordinarygrade.UnknownEvidence("decode GitHub's "+req.URL.Path, nil)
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
	if strings.EqualFold(install.Repository, s.sources.SharedLayoutRepository) {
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
	// The store bounds a ticket by the database's clock, so its expiry is on the real clock.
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

// ConfiguredInstaller reports whether the actor acts for a configured installer.
func (s *ordinaryGradeReadService) ConfiguredInstaller(actor ordinarygrade.InstallActor) bool {
	return s.sources.ConfiguredInstaller != nil && s.sources.ConfiguredInstaller(actor)
}

// RequestRetirement stores a configured installer's retire request for the stored admission of
// runUUID whose install push is push, and records operator, the person the installer acted for.
func (s *ordinaryGradeReadService) RequestRetirement(ctx context.Context, runUUID, push, operator string) (store.OrdinaryGradeRetireRequest, error) {
	return s.store.RequestOrdinaryGradeRetirement(ctx, runUUID, push, operator)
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
		// The broker has no independent runs feed. It records the observation's target activity,
		// or none when no activity can hold a run, and asks exact GitHub discovery for its runs.
		next, err := f.RecordMissingRun(r.Envelope, target)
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
	token, err := s.forwardToken(ctx, r)
	if err != nil {
		return nil, ordinarygrade.ForwardResponse{}, err
	}
	budget := ordinaryGradeLeasedBudget{Store: s.store, observation: &r}
	response, remaining, sendErr := forwardOrdinaryGradeWithTransport(ctx, budget, r.Admission.InstallationID, token, f, permit, s.transport)
	if sendErr != nil && (errors.Is(sendErr, errOrdinaryGradeNotSent) || !errors.Is(sendErr, ordinarygrade.ErrForwardUnknown)) {
		return nil, ordinarygrade.ForwardResponse{}, sendErr
	}
	next, safe, err := f.Observe(r.Envelope, permit, response)
	switch {
	case err == nil:
		if remaining > 0 && safe.Header != nil {
			safe.Header.Set("X-RateLimit-Remaining", strconv.Itoa(remaining))
		}
	case sendErr != nil && errors.Is(err, ordinarygrade.ErrForwardUnknown):
		// The read's own failure names its step and GitHub's status or the transport's error.
		err = sendErr
	case errors.Is(err, ordinarygrade.ErrForwardUnknown):
		err = fmt.Errorf("%w: GitHub's %d answer to %s failed the forward's check", err, response.Status, permit.Target())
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
