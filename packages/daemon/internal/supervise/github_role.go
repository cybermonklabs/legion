package supervise

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type GitHubRole struct {
	Step            string              `json:"step"`
	LeaseRole       string              `json:"leaseRole"`
	TaskRole        claim.Role          `json:"taskRole"`
	ClaimRole       claim.Role          `json:"claimRole"`
	Session         string              `json:"session"`
	Incarnation     string              `json:"incarnation"`
	Unsent          bool                `json:"unsent,omitempty"`
	PreviousStep    string              `json:"previousStep,omitempty"`
	EndedEnrollment string              `json:"endedEnrollment,omitempty"`
	Pending         *GitHubRoleDelivery `json:"pending,omitempty"`
}

// GitHubRoleDelivery keeps a delivery's attempted role until that delivery settles.
type GitHubRoleDelivery struct {
	ID    string     `json:"id"`
	Role  GitHubRole `json:"role"`
	Asked bool       `json:"asked,omitempty"`
}

// HasStep reports whether the claim records an active or attempted step.
func (r GitHubRole) HasStep() bool { return r.Step != "" || r.Pending != nil }

func (r GitHubRole) holds(c Claim) bool {
	return r.HasStep() && c.Locator != nil && HoldsCapability(c.State) && c.ProcessEndedAt().IsZero() &&
		r.Session == c.Session && r.ClaimRole == c.Role && r.Incarnation == c.Locator.Incarnation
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

// NoGitHubRoleStep is the lease of a role whose type names no Cipher lease role, such as a type that a
// deployment defines. A delivery or a start that holds it takes no Cipher GitHub role step: the worker keeps
// the owner route that main serves it, whose App and token are main's for the App key and for the
// token_command alike. No role name can hold its parentheses or its space.
const NoGitHubRoleStep = "(owner route)"

func (m *Machine) startGitHubDelivery(ctx context.Context, conn runtime.Conn, d *Delivery) error {
	if !m.hasGitHubEnrollmentRoute() {
		return nil
	}
	role, lease := cmp.Or(d.Role, m.claim.Role), d.GitHubLeaseRole
	if d.assignsGitHubRole() && lease == "" {
		if d.TaskLaunch != nil {
			return errors.New("the task's Cipher GitHub role is still pending")
		}
		var err error
		if lease, err = m.resolveGitHubLeaseRole(ctx, role); err != nil {
			return err
		}
		// The lease of the session's own role is the one that the start of the live process recorded, so
		// the delivery keeps none of it: a delivery that a relaunch sends again takes the new start's lease.
		// The delivery keeps the lease of another role, and NoGitHubRoleStep, which leaves the worker the
		// owner route that main serves it.
		if role != m.claim.Role || lease == NoGitHubRoleStep {
			next := *d
			next.GitHubLeaseRole = lease
			if err := m.writeFailed("PutDelivery", m.putDelivery(ctx, next)); err != nil {
				return err
			}
			*d = next
		}
	}
	if lease == NoGitHubRoleStep || !d.assignsGitHubRole() {
		if err := m.discardGitHubDelivery(ctx); err != nil {
			return err
		}
		if lease == NoGitHubRoleStep {
			// A task that takes no role step is sent as main sends it, and the machine asks Cipher nothing
			// for it: a step that no send reached ends, so that it does not start for the task's turn.
			return m.dropUnsentGitHubRole(ctx)
		}
		if err := m.wantGitHubRole(ctx, d); err != nil {
			return err
		}
		return m.reconcileGitHubRole(ctx, conn, m.claim.GitHubRole, "")
	}
	current := m.claim.GitHubRole
	if pending := current.Pending; current.holds(m.claim) && pending != nil && pending.ID == d.ID &&
		pending.Role.TaskRole == role && pending.Role.LeaseRole == lease {
		return m.reconcileGitHubRole(ctx, conn, pending.Role, d.ID)
	}
	if err := m.discardGitHubDelivery(ctx); err != nil {
		return err
	}
	current = m.claim.GitHubRole
	if current.Step != "" && current.holds(m.claim) && current.TaskRole == role && current.LeaseRole == lease {
		return m.reconcileGitHubRole(ctx, conn, current, "")
	}
	desired, err := m.newGitHubRole(role, lease)
	if err != nil {
		return err
	}
	if err := m.persistGitHubRoleAttempt(ctx, desired, d.ID); err != nil {
		return m.githubRoleStartFailed(desired.Step, err)
	}
	return m.reconcileGitHubRole(ctx, conn, desired, d.ID)
}

func (m *Machine) newGitHubRole(role claim.Role, lease string) (GitHubRole, error) {
	if lease == NoGitHubRoleStep {
		return GitHubRole{}, fmt.Errorf("the role %s takes no Cipher GitHub role step: its worker keeps its owner route", role)
	}
	loc := m.claim.Locator
	if loc == nil || m.claim.Session == "" {
		return GitHubRole{}, errors.New("the worker's session is still pending")
	}
	current := m.claim.GitHubRole
	var previous, endedEnrollment string
	if current.holds(m.claim) {
		previous, endedEnrollment = current.PreviousStep, current.EndedEnrollment
		if !current.Unsent {
			previous = current.Step
		}
	}
	return GitHubRole{
		Step: rand.Text(), LeaseRole: lease, TaskRole: role, ClaimRole: m.claim.Role,
		Session: m.claim.Session, Incarnation: loc.Incarnation,
		Unsent: true, PreviousStep: previous, EndedEnrollment: endedEnrollment,
	}, nil
}

func (m *Machine) wantGitHubRole(ctx context.Context, d *Delivery) error {
	if d != nil && d.GitHubLeaseRole == NoGitHubRoleStep {
		return nil
	}
	current := m.claim.GitHubRole
	role, lease := m.claim.Role, ""
	if d != nil && d.assignsGitHubRole() {
		role, lease = cmp.Or(d.Role, role), d.GitHubLeaseRole
		if d.TaskLaunch != nil && lease == "" {
			return errors.New("the task's Cipher GitHub role is still pending")
		}
	} else if current.Step != "" && current.holds(m.claim) {
		return nil
	}
	if lease == "" {
		var err error
		lease, err = m.resolveGitHubLeaseRole(ctx, role)
		if err != nil {
			return err
		}
	}
	if lease == NoGitHubRoleStep {
		return nil
	}
	if current.Step != "" && current.holds(m.claim) && current.TaskRole == role && current.LeaseRole == lease {
		return nil
	}
	desired, err := m.newGitHubRole(role, lease)
	if err != nil {
		return err
	}
	m.clearGitHubRetry(current.Step)
	m.claim.GitHubRole, m.githubRoleWrite = desired, true
	return nil
}

// resolveGitHubLeaseRole is the Cipher lease role of role, or NoGitHubRoleStep for a role that takes no role
// step. For the session's own role of a plan or a repository it is the lease that the start of the live
// process resolved from its read of the role (SessionRun.GitHubLeaseRole, kept for that start's generation),
// so that the machine asks deps.GitHubLeaseRole, which may read the repository's role file, nothing for it;
// main makes no read there. A process whose own start recorded no lease, as one that a daemon without this
// record started or one that a start left unrecorded before a daemon adopted it, takes no role step for its
// own role: it keeps the owner route that main serves it. Another role than the session's, and a role whose
// lease reads no role definition (leaseReadsRoleDefinition), such as a built-in role or the controller, ask
// deps.GitHubLeaseRole.
func (m *Machine) resolveGitHubLeaseRole(ctx context.Context, role claim.Role) (string, error) {
	if m.deps.GitHubLeaseRole == nil {
		return "", errors.New("no daemon authority for the worker's Cipher GitHub role")
	}
	if role == m.claim.Role && leaseReadsRoleDefinition(role) {
		if run := m.claim.SessionRun; run.Role == role && run.GitHubLeaseRole != "" && run.GitHubLeaseGeneration == m.claim.Generation {
			return run.GitHubLeaseRole, nil
		}
		return NoGitHubRoleStep, nil
	}
	lease, err := m.deps.GitHubLeaseRole(ctx, m.claim.Issue, role)
	if err == nil && lease == "" {
		return "", errors.New("the task's Cipher GitHub role is still pending")
	}
	return lease, err
}

// leaseReadsRoleDefinition reports whether deps.GitHubLeaseRole may read role's definition to answer. It reads
// none for Legion's names, as the built-in roles, the controller and the sub-owner, whose lease is the name
// (appauth.RoleApps), nor for the retro, which the daemon's plan reader answers with no read.
func leaseReadsRoleDefinition(role claim.Role) bool {
	return !plan.IsLegionName(string(role)) && role != claim.RoleRetro
}

// turnMayCarryNoStepTask reports whether the working turn may carry p, a task that takes no role step: p is
// confirmed, the agent was asked or prompted for it, or the turn ran before the machine was built again from
// its row, which forgets the ask and the prompt. Such a turn takes no step for the worker's own role.
func (m *Machine) turnMayCarryNoStepTask(p *Delivery) bool {
	return p != nil && p.GitHubLeaseRole == NoGitHubRoleStep && m.claim.State == StateWorking &&
		(!p.ConfirmedAt.IsZero() || m.asked.delivery == p.ID || m.outstandingPrompt(p.ID) || m.restoredTurn)
}

// holdsNoStepTask reports whether the claim holds p, a task that takes no role step, for its worker to run next
// or now: p waits to be sent or asked for in a ready or idle claim, or the working turn may carry it
// (turnMayCarryNoStepTask). A role step that no send reached does not start for it.
func (m *Machine) holdsNoStepTask(p *Delivery) bool {
	if p == nil || p.GitHubLeaseRole != NoGitHubRoleStep {
		return false
	}
	switch m.claim.State {
	case StateReady, StateIdle:
		return p.ConfirmedAt.IsZero()
	}
	return m.turnMayCarryNoStepTask(p)
}

// dropUnsentGitHubRole ends the claim's role step where no send of it or of a step before it reached Cipher,
// so that it does not start for a task that takes no role step: the worker keeps the owner route that main
// serves it. A step that was sent stays, as does one that replaces a sent step, since the shim ends the owner
// route once it serves a step.
func (m *Machine) dropUnsentGitHubRole(ctx context.Context) error {
	current := m.claim.GitHubRole
	if !current.holds(m.claim) || current.Step == "" || !current.Unsent || current.PreviousStep != "" ||
		current.EndedEnrollment != "" || current.Pending != nil {
		return nil
	}
	m.clearGitHubRetry(current.Step)
	current.Step, current.LeaseRole, current.TaskRole, current.Unsent = "", "", "", false
	return m.persistGitHubRole(ctx, current)
}

func (m *Machine) gitHubDeliveryWasNotIssued(d *Delivery) bool {
	if d == nil || !m.hasGitHubEnrollmentRoute() || !d.assignsGitHubRole() ||
		d.Prompted || !d.DeliveredAt.IsZero() || len(m.issuedOf(d.ID)) != 0 {
		return false
	}
	if d.TaskLaunch == nil {
		return true
	}
	// An exact ask can hand out a native launch without leaving a prompt record.
	// A launch with no role attempt still uses the ordinary turn attribution.
	pending := m.claim.GitHubRole.Pending
	return pending != nil && pending.ID == d.ID && !pending.Asked
}

func (m *Machine) markGitHubRoleAsked(ctx context.Context, id string) error {
	current := m.claim.GitHubRole
	pending := current.Pending
	if !m.hasGitHubEnrollmentRoute() || pending == nil || pending.ID != id || pending.Asked {
		return nil
	}
	asked := *pending
	asked.Asked = true
	current.Pending = &asked
	return m.persistGitHubRole(ctx, current)
}

func (m *Machine) discardGitHubDelivery(ctx context.Context) error {
	current := m.claim.GitHubRole
	pending := current.Pending
	if pending == nil {
		return nil
	}
	proposed := pending.Role
	current.Pending = nil
	if !proposed.Unsent && current.Step != "" {
		current.Step, current.PreviousStep, current.Unsent = rand.Text(), proposed.Step, true
	}
	if err := m.persistGitHubRole(ctx, current); err != nil {
		return m.githubRoleStartFailed(proposed.Step, err)
	}
	m.clearGitHubRetry(proposed.Step)
	if !proposed.Unsent {
		m.stopGitHubRoleStep(ctx, GitHubRoleEnd{Enrollment: m.gitHubEnrollmentID(), Step: proposed.Step})
	}
	return nil
}

func (m *Machine) reconcileGitHubRole(ctx context.Context, conn runtime.Conn, desired GitHubRole, delivery string) error {
	if desired.Step == "" || !desired.holds(m.claim) {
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
			return m.githubRoleStartFailed(step, err)
		}
		m.githubRoleWrite = false
	}
	var enrollmentErr error
	if failure := m.githubEnrollmentFailure; failure.incarnation == m.claim.Locator.Incarnation {
		enrollmentErr = failure.err
	}
	if id == "" {
		if githubRoleEnrollmentEnded(enrollmentErr) {
			m.clearGitHubRetry(step)
			return nil
		}
		if githubCipherUnreachable(enrollmentErr) {
			return m.githubRoleUnreachable(desired, enrollmentErr)
		}
		err := errGitHubEnrollmentPending
		if enrollmentErr != nil {
			err = fmt.Errorf("%w: %w", err, enrollmentErr)
		}
		return m.githubRoleStartFailed(step, err)
	}
	if id == desired.EndedEnrollment {
		return nil
	}
	if !m.enrollmentSent {
		return m.githubRoleStartFailed(step, fmt.Errorf("%w: the worker has not taken it yet", errGitHubEnrollmentPending))
	}

	previous, active, err := m.readGitHubRoleStep(ctx, broker, id)
	if err == nil && (previous != step || !active) {
		if desired.Unsent || (active && desired.PreviousStep == "") {
			desired.Unsent = false
			if active {
				desired.PreviousStep = previous
			}
			if err := m.persistGitHubRoleAttempt(ctx, desired, delivery); err != nil {
				return m.githubRoleStartFailed(step, err)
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
		if err := m.persistGitHubRoleAttempt(ctx, desired, delivery); err != nil {
			return m.githubRoleStartFailed(step, err)
		}
		m.log.Warn("supervise: the worker's Cipher enrollment ended; managed gh is unavailable until a new process starts", "enrollment", id)
		m.stopGitHubRoleStep(ctx, GitHubRoleEnd{Enrollment: id, Step: old})
		m.clearGitHubRetry(step)
		return nil
	case githubCipherUnreachable(err):
		return m.githubRoleUnreachable(desired, err)
	case err != nil:
		return m.githubRoleStartFailed(step, fmt.Errorf("authorize the worker's Cipher GitHub role %s: %w", desired.LeaseRole, err))
	}
	if desired.Unsent || desired.PreviousStep != "" || desired.EndedEnrollment != "" {
		old := desired.PreviousStep
		desired.Unsent, desired.PreviousStep, desired.EndedEnrollment = false, "", ""
		if err := m.persistGitHubRoleAttempt(ctx, desired, delivery); err != nil {
			return m.githubRoleStartFailed(step, err)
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
		return m.githubRoleStartFailed(step, err)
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

func (m *Machine) persistGitHubRoleAttempt(ctx context.Context, role GitHubRole, delivery string) error {
	if delivery != "" {
		current := m.claim.GitHubRole
		if !current.holds(m.claim) {
			current = GitHubRole{ClaimRole: role.ClaimRole, Session: role.Session, Incarnation: role.Incarnation}
		}
		asked := current.Pending != nil && current.Pending.ID == delivery && current.Pending.Asked
		current.Pending = &GitHubRoleDelivery{ID: delivery, Role: role, Asked: asked}
		current.EndedEnrollment = role.EndedEnrollment
		role = current
	}
	return m.persistGitHubRole(ctx, role)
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
		return m.githubRoleStartFailed(role.Step, err)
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

func (m *Machine) githubRoleStartFailed(step string, err error) error {
	retry := true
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
	p := m.claim.Pending
	if p != nil && !p.ConfirmedAt.IsZero() && m.claim.State == StateWorking && p.assignsGitHubRole() && !m.waitsForTaskGitHubRole(p) {
		if conn, ok := m.deps.Conns.Conn(m.claim.Token); ok {
			return m.startGitHubDelivery(ctx, conn, p)
		}
	}
	desired, delivery := m.claim.GitHubRole, ""
	if pending := desired.Pending; pending != nil {
		switch {
		case p != nil && p.ID == pending.ID && (!p.ConfirmedAt.IsZero() || m.outstandingPrompt(p.ID) ||
			m.restoredTurn && !p.DeliveredAt.IsZero()):
			desired, delivery = pending.Role, p.ID
		case p != nil && p.ID == pending.ID && m.claim.State != StateWorking:
			return nil
		default:
			if err := m.discardGitHubDelivery(ctx); err != nil {
				return err
			}
			desired = m.claim.GitHubRole
		}
	}
	if delivery == "" && m.holdsNoStepTask(p) {
		if err := m.dropUnsentGitHubRole(ctx); err != nil {
			return err
		}
		desired = m.claim.GitHubRole
	}
	if desired.Step == "" && m.claim.State == StateWorking {
		var confirmed *Delivery
		if p != nil && !p.ConfirmedAt.IsZero() {
			if m.waitsForTaskGitHubRole(p) {
				return nil
			}
			confirmed = p
		} else if m.turnMayCarryNoStepTask(p) {
			// The agent holds a task that takes no role step, and its turn may start before the turn is
			// known to carry it: no step for the worker's own role starts in its place.
			confirmed = p
		}
		if err := m.wantGitHubRole(ctx, confirmed); err != nil {
			return err
		}
		desired = m.claim.GitHubRole
	}
	conn, ok := m.deps.Conns.Conn(m.claim.Token)
	if !ok {
		if m.githubRoleRetry != "" {
			m.arm(TimerGitHubRole, gitHubRoleRetryDelay, m.githubRoleRetry)
		}
		return nil
	}
	return m.reconcileGitHubRole(ctx, conn, desired, delivery)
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
		return m.githubRoleStartFailed(m.claim.GitHubRole.Step, errGitHubConnectionPending)
	}
	return m.reconcileGitHubRole(ctx, conn, m.claim.GitHubRole, "")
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
