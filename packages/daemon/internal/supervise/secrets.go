package supervise

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

type Enrollment struct {
	ID          string
	Incarnation string
}

type PodEnrollment struct {
	PodUID, Slot, Thumbprint, PodToken, Session, Claim string
}

type AgentSecretsIdentity struct {
	Thumbprint, PodToken string
}

type Enroller interface {
	Enroll(ctx context.Context, e PodEnrollment) (string, error)
	EnrollTmux(ctx context.Context, claim string, generation int64, thumbprint string) (string, error)
	GitHubRoleStep(ctx context.Context, enrollment string) (step string, active bool, err error)
	SetGitHubRoleStep(ctx context.Context, enrollment, step, previous, role string, active bool) error
	Revoke(ctx context.Context, id string) error
	Carried(ctx context.Context, sessionIDs []string) ([]CarriedEnrollment, error)
}

type CarriedEnrollment struct {
	SessionID, EnrollmentID, State string
	EndsAt                         time.Time
}

const (
	CarriedLive    = "live"
	CarriedDormant = "dormant"
)

type PermanentError interface{ Permanent() bool }

type ExpiredTokenError interface{ TokenExpired() bool }

type Registrar interface {
	KeepPodSession(ctx context.Context, r PodSession) (stop func(), err error)
	ReleasePodSessions(ctx context.Context, names []string) error
}

type PodSession struct {
	PodUID, Session, Thumbprint string
	Generation                  uint64
	Binding                     bool
	Taken                       func()
	Latest                      func() uint64
	Token                       func(ctx context.Context) (string, error)
	After                       func(d time.Duration, f func()) (stop func() bool)
	Now                         func() time.Time
	Bound                       time.Duration
}

type podRegistration struct {
	incarnation, session string
	stop                 func()
}

type registrationKey struct{ incarnation, session string }

type helloKey struct {
	incarnation, thumbprint string
}

func (m *Machine) registers() bool {
	return m.deps.Registrar != nil
}

func (m *Machine) pinHelloKey(incarnation, thumbprint string) {
	switch {
	case thumbprint == "":
	case m.helloKey.incarnation != incarnation || m.helloKey.thumbprint == "":
		m.helloKey = helloKey{incarnation: incarnation, thumbprint: thumbprint}
	case thumbprint != m.helloKey.thumbprint:
		m.log.Warn("supervise: agent-secrets: a later hello of the same process names another key; its session's registration keeps the key the first hello named",
			"incarnation", incarnation, "first", m.helloKey.thumbprint, "named", thumbprint)
	}
}

const (
	revokeAttempts   = 3
	revokeRetryDelay = 10 * time.Second
	podTokenSkew     = time.Minute
)

type heldIdentity struct {
	incarnation string
	AgentSecretsIdentity
}

type enrollmentFailure struct {
	incarnation string
	err         error
}

func (m *Machine) ensureEnrolled(ctx context.Context) error {
	if err := m.ensureRegistered(ctx); err != nil {
		return err
	}
	if m.deps.Secrets == nil || m.claim.Locator == nil {
		return nil
	}
	incarnation := m.claim.Locator.Incarnation
	tmuxKey := m.claim.Locator.GitHubEnrollmentThumbprint
	podUID, slot := incarnation, ""
	if loc := m.claim.Locator; loc.Runtime == runtime.RuntimeSandbox && loc.Sandbox != nil {
		podUID = loc.Sandbox.PodUID
		slot = fmt.Sprintf("%s-g%d", m.claim.Slot(), loc.Sandbox.Generation)
	}
	if m.claim.Enrollment == nil || m.claim.Enrollment.Incarnation != incarnation {
		m.githubEnrollmentFailure = enrollmentFailure{}
		if m.claim.Session == "" || (tmuxKey == "" && (m.identity == nil || m.identity.incarnation != incarnation)) {
			return nil
		}
		if err := m.holdRecorded(ctx, m.claim.Session, m.claim.SessionFile); err != nil {
			var refusal claim.Refusal
			if errors.As(err, &refusal) {
				m.log.Error("supervise: agent-secrets: not enrolling a session this claim may not take; waiting for the shim's next hello", "incarnation", incarnation, "error", err)
				m.identity = nil
			} else {
				m.logStoreFailure(ctx, err, slog.LevelWarn, enrollHoldUnanswered, "incarnation", incarnation)
			}
			return nil
		}
		if tmuxKey == "" && !m.freshToken(ctx, incarnation) {
			return nil
		}
		enrolling, cancel := context.WithTimeout(ctx, m.deps.Timeouts.RPC)
		var id string
		var err error
		if tmuxKey != "" {
			id, err = m.deps.Secrets.EnrollTmux(enrolling, string(m.claim.Token), int64(m.claim.Generation), tmuxKey)
		} else {
			id, err = m.deps.Secrets.Enroll(enrolling, PodEnrollment{
				PodUID: podUID, Slot: slot, Thumbprint: m.identity.Thumbprint, PodToken: m.identity.PodToken, Session: m.claim.Session,
				Claim: string(m.claim.Token),
			})
		}
		cancel()
		if err != nil {
			m.githubEnrollmentFailure = enrollmentFailure{incarnation, err}
			var expired ExpiredTokenError
			var permanent PermanentError
			switch {
			case m.identity != nil && errors.As(err, &expired) && expired.TokenExpired():
				m.log.Warn("supervise: agent-secrets: the broker found the pod token expired; keeping the key for a fresh token", "incarnation", incarnation, "error", err)
				m.identity.PodToken = ""
			case errors.As(err, &permanent) && permanent.Permanent():
				m.log.Error("supervise: agent-secrets: enrollment refused; waiting for the shim's next hello", "incarnation", incarnation, "error", err)
				m.identity = nil
			default:
				m.log.Warn("supervise: agent-secrets: enrollment failed; retrying on the next observation", "incarnation", incarnation, "error", err)
			}
			return nil
		}
		m.claim.Enrollment = &Enrollment{ID: storetext.Text(id), Incarnation: incarnation}
		m.githubEnrollmentFailure = enrollmentFailure{}
		if m.identity != nil {
			m.identity.PodToken = ""
		}
		m.enrollmentSent = false
		m.log.Info("supervise: agent-secrets: enrolled", "incarnation", incarnation, "enrollment", id)
		if err := m.persist(ctx); err != nil {
			return err
		}
	}
	if err := m.holdRecorded(ctx, m.claim.Session, m.claim.SessionFile); err != nil {
		var refusal claim.Refusal
		if !errors.As(err, &refusal) {
			m.logStoreFailure(ctx, err, slog.LevelWarn, handOverHoldUnanswered, "enrollment", m.claim.Enrollment.ID)
			return nil
		}
		return m.revokeUnheld(ctx, err)
	}
	if m.enrollmentSent {
		return nil
	}
	conn, ok := m.deps.Conns.Conn(m.claim.Token)
	if !ok {
		return nil
	}
	sending, cancel := context.WithTimeout(ctx, m.deps.Timeouts.RPC)
	err := conn.AgentSecretsEnrollment(sending, m.claim.Enrollment.ID)
	cancel()
	if err != nil {
		m.log.Warn("supervise: agent-secrets: the shim did not take the enrollment; retrying on the next observation", "enrollment", m.claim.Enrollment.ID, "error", err)
		return nil
	}
	m.enrollmentSent = true
	return nil
}

func (m *Machine) gitHubEnrollmentID() string {
	loc, enrolled := m.claim.Locator, m.claim.Enrollment
	if m.hasGitHubEnrollmentRoute() && enrolled != nil && enrolled.Incarnation == loc.Incarnation {
		return enrolled.ID
	}
	return ""
}

func (m *Machine) hasGitHubEnrollmentRoute() bool {
	return m.claim.Locator.HasGitHubRoleRoute()
}

func githubCipherUnreachable(err error) bool {
	return errors.Is(err, runtime.ErrGitHubCipherUnreachable)
}

type GitHubRole struct {
	Step            string     `json:"step"`
	LeaseRole       string     `json:"leaseRole"`
	TaskRole        claim.Role `json:"taskRole"`
	ClaimRole       claim.Role `json:"claimRole"`
	Session         string     `json:"session"`
	Incarnation     string     `json:"incarnation"`
	Unsent          bool       `json:"unsent,omitempty"`
	PreviousStep    string     `json:"previousStep,omitempty"`
	EndedEnrollment string     `json:"endedEnrollment,omitempty"`
}

func (r GitHubRole) holds(c Claim) bool {
	return r.Step != "" && c.Locator != nil && HoldsCapability(c.State) && c.ProcessEndedAt().IsZero() &&
		r.Session == c.Session && r.ClaimRole == c.Role && r.Incarnation == c.Locator.Incarnation
}

func (m *Machine) startGitHubDelivery(ctx context.Context, conn runtime.Conn, d *Delivery) error {
	if !m.hasGitHubEnrollmentRoute() {
		return nil
	}
	if d != nil && d.TaskLaunch == nil && d.GitHubLeaseRole == "" && d.assignsGitHubRole() {
		next := *d
		lease, err := m.resolveGitHubLeaseRole(ctx, cmp.Or(d.Role, m.claim.Role))
		if err != nil {
			return err
		}
		next.GitHubLeaseRole = lease
		if err := m.writeFailed("PutDelivery", m.putDelivery(ctx, next)); err != nil {
			return err
		}
		*d = next
	}
	if err := m.wantGitHubRole(ctx, d); err != nil {
		return err
	}
	return m.reconcileGitHubRole(ctx, conn)
}

func (m *Machine) wantGitHubRole(ctx context.Context, d *Delivery) error {
	loc := m.claim.Locator
	if loc == nil || m.claim.Session == "" {
		return errors.New("the worker's session is still pending")
	}
	current := m.claim.GitHubRole
	role, lease := m.claim.Role, ""
	if d != nil {
		role, lease = cmp.Or(d.Role, role), d.GitHubLeaseRole
		if d.TaskLaunch != nil && lease == "" {
			return errors.New("the task's Cipher GitHub role is still pending")
		}
	}
	if current.holds(m.claim) && (d == nil || !d.assignsGitHubRole()) {
		return nil
	}
	if lease == "" {
		var err error
		lease, err = m.resolveGitHubLeaseRole(ctx, role)
		if err != nil {
			return err
		}
	}
	if current.holds(m.claim) && current.TaskRole == role && current.LeaseRole == lease {
		return nil
	}
	var previous, endedEnrollment string
	if current.holds(m.claim) {
		previous, endedEnrollment = current.PreviousStep, current.EndedEnrollment
		if !current.Unsent {
			previous = current.Step
		}
		m.clearGitHubRetry(current.Step)
	}
	m.claim.GitHubRole = GitHubRole{
		Step: rand.Text(), LeaseRole: lease, TaskRole: role, ClaimRole: m.claim.Role,
		Session: m.claim.Session, Incarnation: loc.Incarnation,
		Unsent: true, PreviousStep: previous, EndedEnrollment: endedEnrollment,
	}
	m.githubRoleWrite = true
	return nil
}

func (m *Machine) resolveGitHubLeaseRole(ctx context.Context, role claim.Role) (string, error) {
	if m.deps.GitHubLeaseRole == nil {
		return "", errors.New("no daemon authority for the worker's Cipher GitHub role")
	}
	lease, err := m.deps.GitHubLeaseRole(ctx, m.claim.Issue, role)
	if err == nil && lease == "" {
		return "", errors.New("the task's Cipher GitHub role is still pending")
	}
	return lease, err
}

func (m *Machine) reconcileGitHubRole(ctx context.Context, conn runtime.Conn) error {
	desired := m.claim.GitHubRole
	if !desired.holds(m.claim) {
		return nil
	}
	step := desired.Step
	if conn == nil || !conn.SupportsGitHubRoleStep() {
		return errors.New("this launch requires a Cipher GitHub session, which the worker does not support")
	}
	broker := m.deps.Secrets
	if broker == nil {
		return errors.New("no daemon authority for the worker's Cipher GitHub session")
	}
	id := m.gitHubEnrollmentID()
	if m.githubRoleWrite {
		if err := m.persist(ctx); err != nil {
			return m.githubRoleStartFailed(step, err, true)
		}
		m.githubRoleWrite = false
	}
	var enrollmentErr error
	if failure := m.githubEnrollmentFailure; failure.incarnation == m.claim.Locator.Incarnation {
		enrollmentErr = failure.err
	}
	if id == "" {
		if githubCipherUnreachable(enrollmentErr) {
			return m.githubRoleUnreachable(desired, enrollmentErr)
		}
		err := errGitHubEnrollmentPending
		if enrollmentErr != nil {
			err = fmt.Errorf("%w: %w", err, enrollmentErr)
		}
		return m.githubRoleStartFailed(step, err, true)
	}
	if id == desired.EndedEnrollment {
		return nil
	}
	if !m.enrollmentSent {
		return m.githubRoleStartFailed(step, fmt.Errorf("%w: the worker has not taken it yet", errGitHubEnrollmentPending), true)
	}

	previous, active, err := m.readGitHubRoleStep(ctx, broker, id)
	if err == nil && (previous != step || !active) {
		if desired.Unsent || (active && desired.PreviousStep == "") {
			desired.Unsent = false
			if active {
				desired.PreviousStep = previous
			}
			if err := m.persistGitHubRole(ctx, desired); err != nil {
				return m.githubRoleStartFailed(step, err, true)
			}
		}
		calling, cancel := context.WithTimeout(ctx, m.deps.Timeouts.RPC)
		err = broker.SetGitHubRoleStep(calling, id, step, previous, desired.LeaseRole, true)
		cancel()
	}
	switch {
	case githubRoleEnrollmentEnded(err):
		old := cmp.Or(desired.PreviousStep, step)
		desired.Unsent, desired.PreviousStep, desired.EndedEnrollment = true, "", id
		if err := m.persistGitHubRole(ctx, desired); err != nil {
			return m.githubRoleStartFailed(step, err, true)
		}
		m.stopGitHubRoleStep(ctx, GitHubRoleEnd{Enrollment: id, Step: old})
		m.clearGitHubRetry(step)
		return nil
	case githubCipherUnreachable(err):
		return m.githubRoleUnreachable(desired, err)
	case err != nil:
		return m.githubRoleStartFailed(step, fmt.Errorf("authorize the worker's Cipher GitHub role %s: %w", desired.LeaseRole, err), false)
	}
	if desired.Unsent || desired.PreviousStep != "" || desired.EndedEnrollment != "" {
		old := desired.PreviousStep
		desired.Unsent, desired.PreviousStep, desired.EndedEnrollment = false, "", ""
		if err := m.persistGitHubRole(ctx, desired); err != nil {
			return m.githubRoleStartFailed(step, err, true)
		}
		if old != "" && old != step {
			m.stopGitHubRoleStep(ctx, GitHubRoleEnd{Enrollment: id, Step: old})
		}
	}

	starting, cancel := context.WithTimeout(ctx, m.deps.Timeouts.RPC+25*time.Second)
	err = conn.GitHubSessionStep(starting, id, step, m.claim.Session, true)
	cancel()
	switch {
	case githubCipherUnreachable(err):
		return m.githubRoleUnreachable(desired, err)
	case err != nil:
		return m.githubRoleStartFailed(step, err, true)
	default:
		m.clearGitHubRetry(step)
		return nil
	}
}

func (m *Machine) readGitHubRoleStep(ctx context.Context, broker Enroller, enrollment string) (string, bool, error) {
	calling, cancel := context.WithTimeout(ctx, m.deps.Timeouts.RPC)
	defer cancel()
	return broker.GitHubRoleStep(calling, enrollment)
}

func (m *Machine) persistGitHubRole(ctx context.Context, role GitHubRole) error {
	m.claim.GitHubRole, m.githubRoleWrite = role, true
	if err := m.persist(ctx); err != nil {
		return err
	}
	m.githubRoleWrite = false
	return nil
}

func githubRoleEnrollmentEnded(err error) bool {
	var refusal interface{ GitHubEnrollmentEnded() bool }
	return errors.As(err, &refusal) && refusal.GitHubEnrollmentEnded()
}

func (m *Machine) githubRoleUnreachable(role GitHubRole, err error) error {
	if role.PreviousStep != "" {
		return m.githubRoleStartFailed(role.Step, err, true)
	}
	m.githubRoleRetry = role.Step
	m.arm(TimerGitHubRole, gitHubRoleRetryDelay, role.Step)
	return nil
}

const gitHubRoleRetryDelay = 5 * time.Second

var errGitHubEnrollmentPending = errors.New("the worker's Cipher enrollment is still pending")
var errGitHubConnectionPending = errors.New("the worker's connection for its Cipher GitHub session is still pending")

// ControllerReadyRetry asks the registered controller to retry its ready request.
type ControllerReadyRetry struct{ cause error }

func (e ControllerReadyRetry) Error() string             { return e.cause.Error() }
func (e ControllerReadyRetry) Unwrap() error             { return e.cause }
func (e ControllerReadyRetry) RetryAfter() time.Duration { return gitHubRoleRetryDelay }

func (m *Machine) clearGitHubRetry(step string) {
	if m.githubRoleRetry == step {
		m.githubRoleRetry = ""
		m.disarm(TimerGitHubRole)
	}
}

func (m *Machine) githubRoleStartFailed(step string, err error, retry bool) error {
	retry = retry || m.githubRoleRetry == step
	var permanent PermanentError
	if errors.As(err, &permanent) {
		retry = !permanent.Permanent()
	}
	if retry {
		if m.claim.Role == claim.RoleController && m.claim.State == StateRegistered {
			return ControllerReadyRetry{cause: err}
		}
		m.githubRoleRetry = step
		m.arm(TimerGitHubRole, gitHubRoleRetryDelay, step)
	} else {
		m.clearGitHubRetry(step)
	}
	return err
}

func (m *Machine) restoreGitHubRole(ctx context.Context) error {
	if !m.hasGitHubEnrollmentRoute() {
		return nil
	}
	desired := m.claim.GitHubRole
	if desired.Step == "" && m.claim.State == StateWorking {
		if p := m.claim.Pending; p != nil && !p.ConfirmedAt.IsZero() && !m.waitsForTaskGitHubRole(p) {
			if err := m.wantGitHubRole(ctx, p); err != nil {
				return err
			}
		}
	}
	conn, ok := m.deps.Conns.Conn(m.claim.Token)
	if !ok {
		if m.githubRoleRetry != "" {
			m.arm(TimerGitHubRole, gitHubRoleRetryDelay, m.githubRoleRetry)
		}
		return nil
	}
	return m.reconcileGitHubRole(ctx, conn)
}

func (m *Machine) startControllerGitHub(ctx context.Context) error {
	if m.claim.Role != claim.RoleController || !m.hasGitHubEnrollmentRoute() {
		return nil
	}
	if m.claim.State == StateRegistered && !m.enrollmentSent {
		if err := m.ensureEnrolled(ctx); err != nil {
			return err
		}
	}
	if err := m.wantGitHubRole(ctx, nil); err != nil {
		return err
	}
	conn, ok := m.deps.Conns.Conn(m.claim.Token)
	if !ok {
		return m.githubRoleStartFailed(m.claim.GitHubRole.Step, errGitHubConnectionPending, true)
	}
	return m.reconcileGitHubRole(ctx, conn)
}

func (m *Machine) stopGitHubRoleStep(ctx context.Context, end GitHubRoleEnd) {
	m.clearGitHubRetry(end.Step)
	conn, ok := m.deps.Conns.Conn(m.claim.Token)
	if !ok {
		return
	}
	if !conn.SupportsGitHubRoleStep() {
		return
	}
	stopping, cancel := context.WithTimeout(ctx, m.deps.Timeouts.RPC)
	defer cancel()
	if err := conn.GitHubSessionStep(stopping, end.Enrollment, end.Step, "", false); err != nil {
		m.log.Warn("supervise: stop the worker's Cipher GitHub socket", "delivery", end.Step, "error", err)
	}
}

type GitHubRoleEnd struct {
	Enrollment string
	Step       string
}

var (
	enrollHoldUnanswered = storeFailureLines{
		failed:  "supervise: agent-secrets: the store did not hold the session; retrying on the next observation",
		stopped: "supervise: agent-secrets: the daemon's stop cut short the hold of the session; the enrollment is tried again at the claim's next decision that enrolls, the shim's next hello at the latest",
	}
	handOverHoldUnanswered = storeFailureLines{
		failed:  "supervise: agent-secrets: the store did not hold the session; handing the enrollment over at the next observation",
		stopped: "supervise: agent-secrets: the daemon's stop cut short the hold of the session; the enrollment is handed over at the claim's next decision that enrolls, the shim's next hello at the latest",
	}
	registerHoldUnanswered = storeFailureLines{
		failed:  "supervise: agent-secrets: the store did not hold the session; registering it at the next decision",
		stopped: "supervise: agent-secrets: the daemon's stop cut short the hold of the session; registering it at the next decision",
	}
)

func (m *Machine) revokeUnheld(ctx context.Context, refused error) error {
	e := *m.claim.Enrollment
	revoking, cancel := context.WithTimeout(ctx, m.deps.Timeouts.RPC)
	err := m.deps.Secrets.Revoke(revoking, e.ID)
	cancel()
	var permanent PermanentError
	switch {
	case err == nil:
		m.log.Warn("supervise: agent-secrets: revoked the enrollment of a claim that does not hold its session; once the claim holds it, its next hello or observation enrolls the process again, and its next launch enrolls it with a renewer",
			"enrollment", e.ID, "incarnation", e.Incarnation, "session", m.claim.Session, "error", refused)
	case errors.As(err, &permanent) && permanent.Permanent():
		m.log.Error("supervise: agent-secrets: the broker refused to revoke the enrollment of a claim that does not hold its session; it is recorded no longer, and the process renews it until it stops",
			"enrollment", e.ID, "incarnation", e.Incarnation, "session", m.claim.Session, "error", refused, "revocation", err)
	default:
		m.log.Warn("supervise: agent-secrets: the revocation of the enrollment of a claim that does not hold its session failed; trying again at the next observation",
			"enrollment", e.ID, "incarnation", e.Incarnation, "session", m.claim.Session, "error", err)
		return nil
	}
	ClearEnrollment(&m.claim)
	m.enrollmentSent = false
	return m.persist(ctx)
}

func (m *Machine) ensureRegistered(ctx context.Context) error {
	loc := m.claim.Locator
	if !m.registers() || loc == nil || loc.Runtime != runtime.RuntimeSandbox || loc.Sandbox == nil {
		return nil
	}
	if m.identity == nil || m.identity.incarnation != loc.Incarnation {
		return nil
	}
	if m.helloKey.incarnation != loc.Incarnation || m.helloKey.thumbprint == "" {
		return nil
	}
	thumbprint := m.helloKey.thumbprint
	session := m.claim.Session
	if session == "" {
		if namer, ok := m.deps.Runtime.(runtime.LaunchSessionNamer); ok {
			session, _ = namer.LaunchSession(*loc)
		}
	}
	if session == "" {
		return nil
	}
	if r := m.registration; r != nil && r.incarnation == loc.Incarnation && r.session == session {
		return nil
	}
	m.stopRegistration()
	file := ""
	if session == m.claim.Session {
		file = m.claim.SessionFile
	}
	if err := m.holdRecorded(ctx, session, file); err != nil {
		var refusal claim.Refusal
		switch {
		case !errors.As(err, &refusal):
			m.logStoreFailure(ctx, err, slog.LevelWarn, registerHoldUnanswered, "incarnation", loc.Incarnation, "session", session)
		case m.registrationRefused != registrationKey{loc.Incarnation, session}:
			m.registrationRefused = registrationKey{loc.Incarnation, session}
			m.log.Error("supervise: agent-secrets: not registering a session this claim may not take for its pod to trade",
				"incarnation", loc.Incarnation, "session", session, "error", err)
		}
		return nil
	}
	m.registrationRefused = registrationKey{}
	binding := BindingWrite(&m.claim, loc, m.deps.Clock.Now())
	ev := PodSessionTaken{Claim: m.claim.Token, Incarnation: loc.Incarnation}
	taken := func() {
		m.registrationEvents.Add(1)
		go func() {
			defer func() {
				m.mu.Lock()
				m.registrationEvents.Add(-1)
				m.idle.Broadcast()
				m.mu.Unlock()
			}()
			if err := m.Handle(m.worker(), ev); err != nil {
				m.log.Error("supervise: recording the pod-session registration", "incarnation", ev.Incarnation, "error", err)
			}
		}()
	}
	stop, err := m.deps.Registrar.KeepPodSession(m.ctx, PodSession{
		PodUID: loc.Sandbox.PodUID, Session: session, Thumbprint: thumbprint, Generation: loc.Sandbox.Generation, Bound: m.deps.Timeouts.RPC,
		Binding: binding, Taken: taken, Now: m.deps.Clock.Now,
		Latest: m.latestGeneration(loc.Sandbox.Generation),
		Token:  m.podToken(m.identity.PodToken),
		After:  func(d time.Duration, f func()) func() bool { return m.deps.Clock.AfterFunc(d, f).Stop },
	})
	m.registration = &podRegistration{incarnation: loc.Incarnation, session: session, stop: stop}
	if binding && err == nil {
		m.claim.PodSessionRegistered = loc.Incarnation
		return m.persist(ctx)
	}
	return nil
}

const unrecordedRegistrationBindingAge = 30 * time.Minute

func BindingWrite(c *Claim, loc *runtime.Locator, now time.Time) bool {
	if c.PodSessionRegistered != "" {
		return c.PodSessionRegistered != loc.Incarnation
	}
	return slices.Contains(unready, c.State) || c.LastReady.After(now.Add(-unrecordedRegistrationBindingAge))
}

type PodSessionTaken struct {
	Claim       claim.Token
	Incarnation string
}

func podSessionTaken(m *Machine, ctx context.Context, ev Event) error {
	taken := ev.(PodSessionTaken)
	if m.claim.Locator == nil || m.claim.Locator.Incarnation != taken.Incarnation ||
		m.claim.PodSessionRegistered == taken.Incarnation {
		return nil
	}
	m.claim.PodSessionRegistered = taken.Incarnation
	return m.persist(ctx)
}

func (m *Machine) latestGeneration(own uint64) func() uint64 {
	return func() uint64 {
		return max(m.view.Load().Claim.Generation, own)
	}
}

func (m *Machine) stopRegistration() {
	if m.registration != nil {
		m.registration.stop()
		m.registration = nil
	}
}

func (m *Machine) podToken(held string) func(ctx context.Context) (string, error) {
	token, conns, clock, skew := m.claim.Token, m.deps.Conns, m.deps.Clock, m.deps.Timeouts.RPC+podTokenSkew
	return func(ctx context.Context) (string, error) {
		if held != "" {
			first := held
			held = ""
			if expires, ok := podTokenExpiry(first); ok && expires.After(clock.Now().Add(skew)) {
				return first, nil
			}
		}
		conn, ok := conns.Conn(token)
		if !ok {
			return "", errors.New("the claim's shim is not connected to read its projected token")
		}
		return conn.AgentSecretsToken(ctx)
	}
}

func (m *Machine) freshToken(ctx context.Context, incarnation string) bool {
	if expires, ok := podTokenExpiry(m.identity.PodToken); ok && expires.After(m.deps.Clock.Now().Add(m.deps.Timeouts.RPC+podTokenSkew)) {
		return true
	}
	conn, ok := m.deps.Conns.Conn(m.claim.Token)
	if !ok {
		return false
	}
	reading, cancel := context.WithTimeout(ctx, m.deps.Timeouts.RPC)
	token, err := conn.AgentSecretsToken(reading)
	cancel()
	switch {
	case errors.Is(err, runtime.ErrTokenRefused):
		m.log.Error("supervise: agent-secrets: the shim did not read its projected token again; waiting for its next hello", "incarnation", incarnation, "error", err)
		m.identity = nil
		return false
	case err != nil:
		m.log.Warn("supervise: agent-secrets: the shim did not answer for its projected token; retrying on the next observation", "incarnation", incarnation, "error", err)
		return false
	}
	m.identity.PodToken = token
	return true
}

func podTokenExpiry(token string) (time.Time, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, false
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.Exp == 0 {
		return time.Time{}, false
	}
	return time.Unix(claims.Exp, 0), true
}

func (m *Machine) revoke(e Enrollment) {
	m.goroutines++
	go func() {
		defer m.finishGoroutine()
		RevokeEnrollment(m.ctx, m.deps, m.log, e)
	}()
}

func RevokeEnrollment(ctx context.Context, deps Deps, log *slog.Logger, e Enrollment) {
	if deps.Secrets == nil {
		log.Warn("supervise: agent-secrets: enrollment recorded with no broker configured; its lease ends it", "enrollment", e.ID)
		return
	}
	revokeEnrollmentAttempt(ctx, deps, log, e, 1)
}

func revokeEnrollmentAttempt(ctx context.Context, deps Deps, log *slog.Logger, e Enrollment, attempt int) {
	revoking, cancel := context.WithTimeout(ctx, deps.Timeouts.RPC)
	err := deps.Secrets.Revoke(revoking, e.ID)
	cancel()
	if err == nil {
		log.Info("supervise: agent-secrets: enrollment revoked", "enrollment", e.ID, "incarnation", e.Incarnation, "attempt", attempt)
		return
	}
	var permanent PermanentError
	if errors.As(err, &permanent) && permanent.Permanent() {
		log.Warn("supervise: agent-secrets: enrollment revocation refused; its lease ends it once its pod stops renewing", "enrollment", e.ID, "error", err)
		return
	}
	log.Warn("supervise: agent-secrets: revocation failed", "enrollment", e.ID, "attempt", attempt, "error", err)
	if attempt >= revokeAttempts || ctx.Err() != nil {
		log.Error("supervise: agent-secrets: enrollment not revoked after every attempt; the lease ends it", "enrollment", e.ID, "attempts", attempt)
		return
	}
	deps.Clock.AfterFunc(revokeRetryDelay, func() { revokeEnrollmentAttempt(ctx, deps, log, e, attempt+1) })
}
