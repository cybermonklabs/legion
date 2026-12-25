package supervise

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

var errHoldUnanswered = errors.New("the store did not answer the session's hold")

const MaxHeldNamesPerClaim = 2048

var ErrHeldNamesCap = errors.New("the claim would hold more session names than one claim may")

const heldNamesCapLine = "supervise: refused a session whose names would take the claim past the most one claim may hold; a session it records still resumes, and the release command frees the names of its other sessions for a new one once the secrets broker carries nothing of them"

func ReleaseNamesCommand(token claim.Token) string {
	return "legion claims release-names --claim " + string(token) + " --operator-token-file <the daemon's operator_token_file>"
}

type ReleasedNames struct {
	Freed     []Hold
	Checked   string
	Abandoned string
}

const (
	CheckedByBroker = "the secrets broker carries nothing of them"
	CheckedNoBroker = "this daemon has no secrets broker configured, so no broker was asked"
	CheckedNothing  = "it held no name to free, so no broker was asked"
)

var ErrCarryUnanswered = errors.New("the secrets broker did not answer which of the names it still carries")

var ErrCarryRefused = errors.New("the secrets broker refused the question of which of the names it still carries")

var ErrReleaseUnanswered = errors.New("the secrets broker did not answer that it released the claim's session names")

var ErrReleaseRefused = errors.New("the secrets broker refused to release the claim's session names")

type RouteUnservedError interface{ RouteUnserved() bool }

const releaseAttempts = 3

type UnlistedCarryError interface{ UnlistedCarry() bool }

type NamesCarriedError struct {
	Claim    claim.Token
	Carried  []CarriedEnrollment
	Unlisted error
}

func (e *NamesCarriedError) Error() string {
	if e.Unlisted != nil {
		return fmt.Sprintf("the secrets broker still carries grants or requests for names the release of %s would free, so it frees none: %v; run it again once fewer of them carry, or each has ended",
			e.Claim, e.Unlisted)
	}
	parts := make([]string, len(e.Carried))
	for i, c := range e.Carried {
		switch c.State {
		case CarriedLive:
			parts[i] = fmt.Sprintf("%s (enrollment %s, live: its lease ends at %s unless its process renews it)", c.SessionID, c.EnrollmentID, c.EndsAt.UTC().Format(time.RFC3339))
		default:
			parts[i] = fmt.Sprintf("%s (enrollment %s, %s: its carry ends at %s)", c.SessionID, c.EnrollmentID, c.State, c.EndsAt.UTC().Format(time.RFC3339))
		}
	}
	return fmt.Sprintf("the secrets broker still carries grants or requests for %d of the names the release of %s would free, so it frees none: %s; run it again once each has ended",
		len(e.Carried), e.Claim, strings.Join(parts, "; "))
}

func (m *Machine) ReleaseNames(ctx context.Context) (ReleasedNames, error) {
	m.mu.Lock()
	defer m.unlock()
	m.section = "ReleaseNames"
	if err := m.rereadWait(); err != nil {
		return ReleasedNames{}, err
	}
	reading, cancel := m.bounded(ctx)
	holds, err := m.deps.Store.ClaimHolds(reading, m.claim.Project, m.claim.Token)
	cancel()
	if err != nil {
		return ReleasedNames{}, err
	}
	free := releasable(holds, m.claim.Session, m.claim.SessionFile)
	if r := m.registration; r != nil && r.session != m.claim.Session {
		free = releasable(free, r.session, "")
	}
	a := m.claim.Abandoned
	current := a.Session == m.claim.Session || m.registration != nil && a.Session == m.registration.session
	mark := a.Session != "" && !current && a.Released.IsZero()
	released := ReleasedNames{Checked: CheckedNothing}
	switch {
	case len(free) == 0:
		if !mark {
			return released, nil
		}
	case m.deps.Secrets == nil:
		released.Checked = CheckedNoBroker
	default:
		names := make([]string, len(free))
		for i, h := range free {
			names[i] = h.Name
		}
		slices.Sort(names)
		names = slices.Compact(names)
		asking, cancel := context.WithTimeout(ctx, m.deps.Timeouts.RPC)
		carried, err := m.deps.Secrets.Carried(asking, names)
		cancel()
		var unlisted UnlistedCarryError
		var permanent PermanentError
		switch {
		case errors.As(err, &unlisted) && unlisted.UnlistedCarry():
			return ReleasedNames{}, m.refuseCarried(&NamesCarriedError{Claim: m.claim.Token, Unlisted: err}, len(free))
		case errors.As(err, &permanent) && permanent.Permanent():
			return ReleasedNames{}, fmt.Errorf("release the names of %s: %w: %w", m.claim.Token, ErrCarryRefused, err)
		case err != nil:
			return ReleasedNames{}, fmt.Errorf("release the names of %s: %w: %w", m.claim.Token, ErrCarryUnanswered, err)
		case len(carried) > 0:
			return ReleasedNames{}, m.refuseCarried(&NamesCarriedError{Claim: m.claim.Token, Carried: carried}, len(free))
		}
		released.Checked = CheckedByBroker
	}
	if m.deps.Registrar != nil {
		if err := m.releaseSessions(ctx, free); err != nil {
			return ReleasedNames{}, err
		}
	}
	if err := m.writeCarried(ctx); err != nil {
		return ReleasedNames{}, err
	}
	c := m.stored()
	if mark {
		c.Abandoned.Released, released.Abandoned = m.deps.Clock.Now(), a.Session
	}
	if err = m.withheld(); err == nil {
		releasing, cancel := m.bounded(ctx)
		released.Freed, err = m.deps.Store.ReleaseHolds(releasing, c, free)
		cancel()
	}
	for _, h := range free {
		delete(m.heldNames, h)
	}
	if err != nil {
		m.recorded(ctx, err)
		return ReleasedNames{}, m.writeFailed("ReleaseHolds", err)
	}
	m.confirmWork(c.WorkAdvance)
	m.rowState = c.State
	m.claim.Abandoned.Released = c.Abandoned.Released
	if len(m.owedStops()) == 0 {
		m.settleOwedWrite(ctx, "ReleaseHolds")
	}
	m.recorded(ctx, nil)
	m.log.Info("supervise: released the names of a claim's other sessions",
		"freed", len(released.Freed), "checked", released.Checked, "abandoned", released.Abandoned)
	return released, nil
}

func (m *Machine) refuseCarried(refusal *NamesCarriedError, names int) error {
	m.log.Warn("supervise: refused a release of a claim's names: the secrets broker still carries some of them",
		"names", names, "carried", len(refusal.Carried), "error", refusal.Error())
	return &RefusedError{State: m.claim.State, Request: "release-names", Err: refusal}
}

func (m *Machine) releaseSessions(ctx context.Context, free []Hold) error {
	var names []string
	for _, h := range free {
		if h.Kind == HoldSessionID {
			names = append(names, h.Name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	releasing, cancel := context.WithTimeout(ctx, m.deps.Timeouts.RPC)
	defer cancel()
	var err error
	for attempt := 1; ; attempt++ {
		if err = m.deps.Registrar.ReleasePodSessions(releasing, names); err == nil {
			return nil
		}
		m.log.Warn("supervise: the secrets broker did not release a claim's session names; they stay held",
			"names", len(names), "attempt", attempt, "error", err)
		if attempt == releaseAttempts || m.deps.Clock.Sleep(releasing, time.Duration(attempt)*time.Second) != nil {
			break
		}
	}
	var permanent PermanentError
	var unserved RouteUnservedError
	if errors.As(err, &permanent) && permanent.Permanent() && !(errors.As(err, &unserved) && unserved.RouteUnserved()) {
		return fmt.Errorf("release the names of %s: %w: %w", m.claim.Token, ErrReleaseRefused, err)
	}
	return fmt.Errorf("release the names of %s: %w: %w", m.claim.Token, ErrReleaseUnanswered, err)
}

func releasable(holds []Hold, session, sessionFile string) []Hold {
	var free []Hold
	for _, h := range holds {
		current := session != "" && strings.Contains(h.Name, session) || sessionFile != "" && strings.Contains(sessionFile, h.Name)
		if !current {
			free = append(free, h)
		}
	}
	return free
}

func SQLLiteral(s string) string {
	return "E'" + strings.NewReplacer(`\`, `\\`, `'`, `''`).Replace(s) + "'"
}

type HoldKind string

const (
	HoldSessionID HoldKind = "session"
	HoldFileName  HoldKind = "file-name"
	HoldFileID    HoldKind = "file-id"
)

type Hold struct {
	Kind HoldKind
	Name string
}

func CompareHolds(a, b Hold) int {
	return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name))
}

func RecordedHolds(session, sessionFile string) []Hold {
	var holds []Hold
	if session != "" && len(session) <= claim.MaxSessionNameBytes {
		holds = append(holds, Hold{Kind: HoldSessionID, Name: session})
	}
	if sessionFile == "" {
		return holds
	}
	base := filepath.Base(sessionFile)
	if len(base) > claim.MaxSessionNameBytes || base == "." || base == ".." {
		return holds
	}
	holds = append(holds, Hold{Kind: HoldFileName, Name: base})
	if stem, ok := strings.CutSuffix(base, ".jsonl"); ok {
		if id := ompSessionFileID(stem); id != "" {
			holds = append(holds, Hold{Kind: HoldFileID, Name: id})
		}
		if claudelaunch.IsSessionID(stem) && stem != session {
			holds = append(holds, Hold{Kind: HoldSessionID, Name: stem})
		}
	}
	return holds
}

func ompSessionFileID(stem string) string {
	_, id, _ := strings.Cut(stem, "_")
	return id
}

func byIDHolds(session string) []Hold {
	if session == "" || len(session) > claim.MaxSessionNameBytes {
		return nil
	}
	return []Hold{{Kind: HoldSessionID, Name: session}, {Kind: HoldFileID, Name: session}}
}

type invalidName struct {
	hold    Hold
	why     string
	refusal claim.Refusal
}

func invalidSessionNames(session, sessionFile string) []invalidName {
	var invalid []invalidName
	if len(session) > claim.MaxSessionNameBytes {
		invalid = append(invalid, invalidName{Hold{Kind: HoldSessionID, Name: session}, pastTheBound(len(session)), claim.SessionNameTooLong("session id", len(session))})
	}
	if sessionFile == "" {
		return invalid
	}
	if filepath.Clean(sessionFile) != sessionFile {
		return append(invalid, invalidName{Hold{Kind: HoldFileName, Name: sessionFile}, "that is not a clean path", claim.SessionFileNotClean(sessionFile)})
	}
	if base := filepath.Base(sessionFile); len(base) > claim.MaxSessionNameBytes {
		invalid = append(invalid, invalidName{Hold{Kind: HoldFileName, Name: base}, pastTheBound(len(base)), claim.SessionNameTooLong("session file's name", len(base))})
	}
	return invalid
}

func pastTheBound(n int) string {
	return fmt.Sprintf("of %d bytes, past the bound of %d", n, claim.MaxSessionNameBytes)
}

func (m *Machine) paneDataDirs() []string {
	if m.deps.PaneDataDirs == nil {
		return nil
	}
	return m.deps.PaneDataDirs(m.claim)
}

func checkSessionNames(session, sessionFile string, paneData []string) error {
	if invalid := invalidSessionNames(session, sessionFile); len(invalid) > 0 {
		return invalid[0].refusal
	}
	switch {
	case len(paneData) == 0:
		return nil
	case sessionFile == "":
		return claim.SessionFileUnnamed(paneData)
	case !runtime.UnderPaneData(sessionFile, paneData):
		return claim.SessionFileOutsideThePanesData(sessionFile, paneData)
	}
	return nil
}

func UnholdableNames(session, sessionFile string) []Hold {
	invalid := invalidSessionNames(session, sessionFile)
	names := make([]Hold, len(invalid))
	for i, n := range invalid {
		names[i] = n.hold
	}
	return names
}

func (m *Machine) holdRecorded(ctx context.Context, session, sessionFile string) error {
	return m.holdNames(ctx, session, sessionFile, RecordedHolds(session, sessionFile))
}

func (m *Machine) holdByID(ctx context.Context, session string) error {
	return m.holdNames(ctx, session, "", byIDHolds(session))
}

func (m *Machine) holdNames(ctx context.Context, session, sessionFile string, names []Hold) error {
	if invalid := invalidSessionNames(session, sessionFile); len(invalid) > 0 {
		n := invalid[0]
		what := "session id"
		if n.hold.Kind == HoldFileName {
			what = "session file"
		}
		m.warnRefusal("supervise: refused a session whose name this daemon cannot hold",
			"kind", n.hold.Kind, "name", n.hold.Name, "bytes", len(n.hold.Name), "why", n.why, "holder", "none")
		return fmt.Errorf("%s as %s %s: %w", m.claim.Token, what, n.why, claim.SessionNameUnheldRefusal(what))
	}
	var ask []Hold
	for _, h := range names {
		if !m.heldNames[h] {
			ask = append(ask, h)
		}
	}
	if len(ask) == 0 {
		m.refusalLogged = ""
		m.admitted.Store(&admittedSession{session, sessionFile})
		return nil
	}
	var holders []claim.Token
	if err := m.write(ctx, func(ctx context.Context) error {
		var err error
		holders, err = m.deps.Store.HoldSessions(ctx, m.claim.Project, m.claim.Token, ask)
		return err
	}); errors.Is(err, ErrHeldNamesCap) {
		m.log.Warn(heldNamesCapLine,
			"names", len(ask), "cap", MaxHeldNamesPerClaim, "error", err,
			"release", ReleaseNamesCommand(m.claim.Token))
		return fmt.Errorf("hold the session of %s: %w", m.claim.Token, claim.HeldNamesCapRefusal(MaxHeldNamesPerClaim))
	} else if err != nil {
		return fmt.Errorf("hold the session of %s: %w: %w", m.claim.Token, errHoldUnanswered, err)
	}
	if len(holders) != len(ask) {
		return fmt.Errorf("hold the session of %s: %w: it answered %d holders for %d names", m.claim.Token, errHoldUnanswered, len(holders), len(ask))
	}
	if h, holder, refused := firstHeldElsewhere(ask, holders, m.claim.Token); refused {
		named := string(holder)
		if named == "" {
			named = "none"
		}
		m.warnRefusal("supervise: refused a session another claim recorded first",
			"kind", h.Kind, "name", h.Name, "holder", named)
		return &heldElsewhereError{hold: h, holder: holder, err: fmt.Errorf("%s as %s %s: %w", m.claim.Token, h.Kind, h.Name, claim.SessionHeldRefusal(h.Name))}
	}
	if m.heldNames == nil {
		m.heldNames = map[Hold]bool{}
	}
	for _, h := range ask {
		m.heldNames[h] = true
	}
	m.refusalLogged = ""
	m.admitted.Store(&admittedSession{session, sessionFile})
	return nil
}

func firstHeldElsewhere(holds []Hold, holders []claim.Token, token claim.Token) (h Hold, holder claim.Token, refused bool) {
	for i, h := range holds {
		if holders[i] != token {
			return h, holders[i], true
		}
	}
	return Hold{}, "", false
}

type heldElsewhereError struct {
	hold   Hold
	holder claim.Token
	err    error
}

func (e *heldElsewhereError) Error() string { return e.err.Error() }
func (e *heldElsewhereError) Unwrap() error { return e.err }

func IsSessionHeldElsewhere(err error) bool {
	var held *heldElsewhereError
	return errors.As(err, &held)
}

// HoldsSuspendedSession reports whether a manual suspension retains the claim's original session.
func (c Claim) HoldsSuspendedSession() bool {
	return c.State == StateSuspended && c.SuspendedBy.Holds() && c.Locator == nil && c.Session != ""
}

func (m *Machine) suspendAfterReportCustody(ctx context.Context, request RequestSuspend,
	reportPending func(context.Context, Claim) (bool, error)) error {
	if m.held != nil {
		return &RefusedError{State: m.claim.State, Request: "suspend", Err: ErrSuspendHeld}
	}
	request, err := suspendRequest(m, request)
	if err != nil {
		return err
	}
	const decision = "fresh-session"
	if session := m.claim.Session; session != "" {
		if err := m.checkSessionBeforeForgetting(ctx, decision, session); err != nil {
			return err
		}
		if err := m.checkPendingReportWork(ctx, decision, "stopped", reportPending); err != nil {
			return err
		}
		if m.deps.CheckBoundReports != nil {
			waiting, err := m.deps.CheckBoundReports(ctx, m.current())
			if err != nil {
				return fmt.Errorf("fresh-session: check the recorded session's report custody before stopping it: %w", err)
			}
			if waiting != (ReportWait{}) {
				return &RefusedError{State: m.claim.State, Request: decision,
					Err: wait.New("the recorded session has an accepted report that must settle before it can be stopped")}
			}
		}
	}
	return m.suspendNow(ctx, request, false)
}

func (m *Machine) checkPendingReportWork(ctx context.Context, request, action string,
	reportPending func(context.Context, Claim) (bool, error)) error {
	if reportPending == nil || m.deps.RetireBoundReports == nil {
		return nil
	}
	pending, err := reportPending(ctx, m.current())
	if err != nil {
		return err
	}
	if pending {
		return &RefusedError{State: m.claim.State, Request: request,
			Err: wait.Errorf("the recorded session has a report read or a return notice that must finish before it can be %s", action)}
	}
	return nil
}

func (m *Machine) mayForget(ctx context.Context, request string) error {
	return m.mayForgetAfterReportWork(ctx, request, nil)
}

func (m *Machine) mayForgetAfterReportWork(ctx context.Context, request string,
	reportPending func(context.Context, Claim) (bool, error)) error {
	session := m.claim.Session
	if session == "" {
		return nil
	}
	if err := m.checkSessionBeforeForgetting(ctx, request, session); err != nil {
		return err
	}
	if m.claim.HoldsSuspendedSession() {
		if err := m.checkPendingReportWork(ctx, request, "cleared", reportPending); err != nil {
			return err
		}
	}
	if m.deps.RetireBoundReports == nil || !m.claim.Launched() {
		return nil
	}
	retired, err := m.deps.RetireBoundReports(ctx, m.current())
	if err != nil {
		return fmt.Errorf("%s: check reports for the recorded session before clearing it: %w", request, err)
	}
	if retired.Waiting != (ReportWait{}) {
		return &RefusedError{State: m.claim.State, Request: request,
			Err: wait.New("the recorded session has an accepted report that must settle before it can be cleared")}
	}
	return nil
}

func (m *Machine) checkSessionBeforeForgetting(ctx context.Context, request, session string) error {
	err := m.holdRecorded(ctx, session, m.claim.SessionFile)
	if err == nil {
		return nil
	}
	var refusal claim.Refusal
	if !errors.As(err, &refusal) {
		return fmt.Errorf("%s: ask whether %s holds session %s before clearing it: %w", request, m.claim.Token, session, err)
	}
	if m.deps.RoleHolder == nil {
		return nil
	}
	asking, cancel := context.WithTimeout(ctx, m.deps.Timeouts.RPC)
	holder, state, lookupErr := m.deps.RoleHolder(asking, string(m.claim.Token))
	cancel()
	if lookupErr != nil {
		if refusedLookup := (*notify.RoleLookupRefused)(nil); errors.As(lookupErr, &refusedLookup) {
			return &RefusedError{State: m.claim.State, Request: request, Err: fmt.Errorf(
				"%s records session %s, which it does not hold (%v), and the Envoy listener refuses the lookup of which session holds its role, as it will each time it is asked, so the session is not cleared until an operator fixes what the listener refuses: %w",
				m.claim.Token, session, err, lookupErr)}
		}
		return &RefusedError{State: m.claim.State, Request: request, Err: forgetWait{fmt.Errorf(
			"%s records session %s, which it does not hold (%v), and the Envoy listener did not say which session holds its role, so clearing the session could let the role's messages reach another claim's process; try again once the listener answers: %w",
			m.claim.Token, session, err, lookupErr)}}
	}
	if holder != session {
		return nil
	}
	whose := "the process registered under it"
	stop := "first stop it, through the daemon (a pod or pane stopped by hand is relaunched under the same id)"
	var held *heldElsewhereError
	if errors.As(err, &held) && held.holder != "" && held.hold == (Hold{Kind: HoldSessionID, Name: session}) {
		whose = fmt.Sprintf("the claim that holds it, %s", held.holder)
		stop = fmt.Sprintf("first stop %s's process, through the daemon, if it runs (the operator's `legion claims suspend --claim %s`, or the `suspend` of the controller's `legion` tool; a pod or pane stopped by hand is relaunched under the same id); if %s is suspended, retired or failed, no process of it runs under %s, and the process under it may be this claim's own, which the wait below ends", held.holder, held.holder, held.holder, session)
	}
	return &RefusedError{State: m.claim.State, Request: request, Err: forgetWait{fmt.Errorf(
		"%s records session %s, which it does not hold (%v), and the Envoy listener names %s (%s) as the holder of its role, so with the session cleared the role's messages would reach %s: %s; then ask again once GET /v1/roles/%s answers 404 with no holder (reason unclaimed) or names another session, at most %s after that process's last registration (ten minutes with the defaults, about 65 minutes where the session bucket keeps records past the gone horizon), longer across a listener restart or a reaper read that fails",
		m.claim.Token, session, err, session, state, whose, stop, m.claim.Token, roleFreedBound)}}
}

const roleFreedBound = "max(min(ENVOY_SESSION_MAX_AGE, ENVOY_SESSION_GONE_HORIZON), ENVOY_SESSION_LIVE_WINDOW) + ENVOY_ROLE_CLAIM_REAP_INTERVAL"

var ErrForgetWaitsForRole = errors.New("the clear of the session waits for the Envoy listener to free the claim's role")

type forgetWait struct{ error }

func (forgetWait) Is(target error) bool {
	return target == ErrForgetWaitsForRole || target == wait.ErrWaiting
}
func (w forgetWait) Unwrap() error { return w.error }

type admittedSession struct{ session, file string }

func (m *Machine) Admits(session, sessionFile string) bool {
	a := m.admitted.Load()
	return a != nil && *a == (admittedSession{session, sessionFile})
}

func (m *Machine) HoldsItsSession(ctx context.Context) error {
	c := m.View().Claim
	if m.Admits(c.Session, c.SessionFile) {
		return nil
	}
	if err := HoldRecordedSession(ctx, &m.deps, &c); err != nil {
		return err
	}
	m.admitted.Store(&admittedSession{c.Session, c.SessionFile})
	return nil
}

func HoldRecordedSession(ctx context.Context, deps *Deps, c *Claim) error {
	if invalid := invalidSessionNames(c.Session, c.SessionFile); len(invalid) > 0 {
		what := "session id"
		if invalid[0].hold.Kind == HoldFileName {
			what = "session file"
		}
		return fmt.Errorf("%s as %s: %w", c.Token, what, claim.SessionNameUnheldRefusal(what))
	}
	holds := RecordedHolds(c.Session, c.SessionFile)
	if len(holds) > 0 {
		asking, cancel := boundClaimWrite(ctx, deps)
		holders, err := deps.Store.HoldSessions(asking, c.Project, c.Token, holds)
		cancel()
		switch {
		case errors.Is(err, ErrHeldNamesCap):
			return fmt.Errorf("hold the session of %s: %w", c.Token, claim.HeldNamesCapRefusal(MaxHeldNamesPerClaim))
		case err != nil:
			return fmt.Errorf("hold the session of %s: %w: %w", c.Token, errHoldUnanswered, err)
		case len(holders) != len(holds):
			return fmt.Errorf("hold the session of %s: %w: it answered %d holders for %d names", c.Token, errHoldUnanswered, len(holders), len(holds))
		}
		if h, _, refused := firstHeldElsewhere(holds, holders, c.Token); refused {
			return fmt.Errorf("%s as %s %s: %w", c.Token, h.Kind, h.Name, claim.SessionHeldRefusal(h.Name))
		}
	}
	return nil
}

func (m *Machine) warnRefusal(msg string, args ...any) {
	line := fmt.Sprint(append([]any{msg}, args...)...)
	if line == m.refusalLogged {
		return
	}
	m.refusalLogged = line
	m.log.Warn(msg, args...)
}
