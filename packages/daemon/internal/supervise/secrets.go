package supervise

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

type Enrollment struct {
	ID          string
	Incarnation string
}

// EnrollmentResult distinguishes an explicit creation from an existing ID.
// A missing response establishes neither creation nor refusal.
type EnrollmentResult struct {
	ID      string
	Created bool
	Refused bool
}

// EnrollmentReceipt carries no credentials. Before the broker answers, only
// the local attempt ID and the process binding are durable.
type EnrollmentReceipt struct {
	Claim                                       claim.Token
	OwnerRevision                               string `json:"owner_revision,omitempty"`
	Generation                                  uint64
	Session, Incarnation, PodUID, Slot, Attempt string
	BrokerID                                    string
	Created                                     bool
	Refused                                     bool `json:"-"`
}

func enrollmentTarget(c Claim) (string, string) {
	incarnation := c.Locator.Incarnation
	podUID, slot := incarnation, ""
	if loc := c.Locator; loc.Runtime == runtime.RuntimeSandbox && loc.Sandbox != nil {
		podUID = loc.Sandbox.PodUID
		slot = fmt.Sprintf("%s-g%d", c.Slot(), loc.Sandbox.Generation)
	}
	return podUID, slot
}

func NewEnrollmentAttempt(c Claim) EnrollmentReceipt {
	pod, slot := enrollmentTarget(c)
	return EnrollmentReceipt{Claim: c.Token, OwnerRevision: c.OwnerRevision, Generation: c.Generation, Session: c.Session,
		Incarnation: c.Locator.Incarnation, PodUID: pod, Slot: slot, Attempt: rand.Text()}
}

func (r EnrollmentReceipt) WithResult(result EnrollmentResult) EnrollmentReceipt {
	r.BrokerID = base64.RawStdEncoding.EncodeToString([]byte(result.ID))
	r.Created, r.Refused = result.Created, result.Refused
	return r
}

// result checks the response independently of the current session. Only an
// exact pending intent can authorize recording a displaced owner's answer.
func (r EnrollmentReceipt) result() (string, error) {
	raw, err := base64.RawStdEncoding.DecodeString(r.BrokerID)
	if err != nil || base64.RawStdEncoding.EncodeToString(raw) != r.BrokerID || r.Claim == "" ||
		r.Session == "" || r.Incarnation == "" || r.Attempt == "" || r.Created && len(raw) == 0 || r.Refused && len(raw) != 0 {
		return "", runtime.ErrHarnessRetirementChanged
	}
	return string(raw), nil
}

func (r EnrollmentReceipt) ForClaim(c Claim) (id string, committed bool, err error) {
	if c.Locator == nil || c.Locator.Claim != c.Token || r.Claim != c.Token || r.Generation != c.Generation ||
		r.OwnerRevision != c.OwnerRevision || r.Session != c.Session || r.Incarnation != c.Locator.Incarnation {
		return "", false, runtime.ErrHarnessRetirementChanged
	}
	pod, slot := enrollmentTarget(c)
	id, err = r.result()
	if err != nil || r.PodUID != pod || r.Slot != slot {
		return "", false, runtime.ErrHarnessRetirementChanged
	}
	return id, id != "" && c.Enrollment != nil && c.Enrollment.ID == storetext.Text(id), nil
}

// Next compares an answer or settlement to the immutable attempt under the
// claim lock. Only a new intent or attachment requires a current socket owner.
func (r EnrollmentReceipt) Next(ctx context.Context, c Claim, revoke func(context.Context, string) error) (*EnrollmentReceipt, error) {
	id, err := r.result()
	if err != nil || r.Claim != c.Token {
		return nil, runtime.ErrHarnessRetirementChanged
	}
	prior := c.PendingEnrollment
	if revoke == nil {
		if id == "" && !r.Refused {
			if _, _, err := r.ForClaim(c); err != nil || c.Over || c.StopHolds() || c.Handoff != nil {
				return nil, runtime.ErrHarnessRetirementChanged
			}
			if prior != nil && *prior != r {
				return nil, runtime.ErrHarnessRetirementChanged
			}
			return &r, nil
		}
		if prior == nil {
			if r.Refused {
				return nil, nil
			}
			return nil, runtime.ErrHarnessRetirementChanged
		}
		if *prior != r && *prior != r.WithResult(EnrollmentResult{}) {
			return nil, runtime.ErrHarnessRetirementChanged
		}
		if r.Refused {
			return nil, nil
		}
		return &r, nil
	}
	if prior == nil {
		return nil, nil
	}
	if *prior != r {
		return nil, runtime.ErrHarnessRetirementChanged
	}
	if id == "" {
		return nil, runtime.ErrHarnessUnconfirmed
	}
	committed := c.Enrollment != nil && c.Enrollment.ID == storetext.Text(id)
	if r.Created && !committed {
		if err := revoke(ctx, id); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

// A transition compares the owner that was read, before the machine changed
// any fields. Freeze the nested locator and harness values as well.
type claimOwner struct {
	token      claim.Token
	generation uint64
	session    string
	file       string
	binding    string
	boot       string
	slot       claim.Agent
	awaiting   bool
	located    bool
	revision   string
}

func ownerOf(c Claim) claimOwner {
	binding, err := json.Marshal([]any{c.Locator, c.Slot(), c.Handoff, c.BoundHarness, append([]byte(nil), c.BootTokenHash...)})
	if err != nil {
		return claimOwner{}
	}
	return claimOwner{token: c.Token, generation: c.Generation, session: storetext.Text(c.Session),
		boot: string(c.BootTokenHash), slot: c.Slot(),
		awaiting: c.Locator == nil && c.Handoff == nil && c.BoundHarness == nil,
		located: c.Locator != nil && c.Locator.Claim == c.Token && c.Handoff == nil && c.BoundHarness == nil &&
			(c.Locator.Sandbox == nil || c.Locator.Sandbox.Generation == c.Generation),
		file: storetext.Text(c.SessionFile), binding: string(binding), revision: c.OwnerRevision}
}

type ownerWriteKey struct{}

type ownerWrite struct {
	prior claimOwner
	saved *atomic.Pointer[claimOwner]
}

// WithClaimTransition authorizes a change only from this exact durable owner.
// A plain snapshot can update the same owner but cannot install a different one.
func WithClaimTransition(ctx context.Context, prior Claim) context.Context {
	return context.WithValue(ctx, ownerWriteKey{}, ownerWrite{prior: ownerOf(prior)})
}

// Each call owns a completion cell. A transaction watcher may fill it long
// after the caller returned. The watcher never receives a machine pointer.
func (m *Machine) ownerWrite(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownerWriteKey{}, ownerWrite{prior: m.owner, saved: new(atomic.Pointer[claimOwner])})
}

// The caller holds the machine lock and consumes only its own successful save.
func (m *Machine) applyOwner(write ownerWrite) {
	if write.saved == nil || write.prior != m.owner {
		return
	}
	next := write.saved.Load()
	if next == nil {
		return
	}
	m.owner = *next
	m.claim.OwnerRevision = next.revision
	m.moveSocketOwner(write.prior, *next)
}

// CompatibleSocketOwner permits only the same movement that the machine
// can publish without retiring the opening socket.
func CompatibleSocketOwner(before, after Claim) bool {
	if before.Over || after.Over || before.StopHolds() || after.StopHolds() || before.Handoff != nil || after.Handoff != nil {
		return false
	}
	first, ok := socketMovement(ownerOf(before), ownerOf(after), after)
	return ok && (!first || before.BoundHarness == nil)
}

// DirectOwnerSuccessor verifies a single transition across the short gap
// before an opening becomes visible. Legacy unlinked updates require redial.
func DirectOwnerSuccessor(before, after Claim) bool {
	previous, _, _ := strings.Cut(before.OwnerRevision, ".")
	current, parent, linked := strings.Cut(after.OwnerRevision, ".")
	return linked && current != "" && current != previous && parent == previous && CompatibleSocketOwner(before, after)
}

func socketMovement(prior, next claimOwner, c Claim) (bool, bool) {
	first := prior.awaiting && next.located && prior.generation != 0 && c.State == StateLaunching && prior.boot != "" && prior.boot == next.boot && prior.slot == next.slot &&
		prior.session == next.session && prior.file == next.file
	refresh := prior.binding == next.binding && (prior.session == "" && next.session != "" ||
		prior.session == next.session && prior.file != next.file)
	return first, prior.token == next.token && prior.generation == next.generation && prior.binding != "" && (first || refresh)
}

func (m *Machine) moveSocketOwner(prior, next claimOwner) {
	var installed *runtime.HelloPermit
	if m.deps.SocketPermit != nil {
		installed = m.deps.SocketPermit(prior.token)
	}
	if first, compatible := socketMovement(prior, next, m.claim); compatible {
		if m.deps.SocketPermit == nil && m.identity != nil {
			installed = m.identity.permit
		}
		if installed != nil && (!first || installed.Incumbent) && ownerOf(m.claim) == next {
			installed.MoveOwnerAndPublish(prior.revision, next.revision, m.publish)
			// Notify after releasing the permit. A permanent decision for the
			// previous file cannot stop renewal for its compatible successor.
			if r := m.registration; r != nil && r.permit == installed && r.ownerChanged != nil &&
				(next.session == "" || r.session == next.session) && installed.Owns(next.revision) {
				r.ownerChanged()
			}
		}
		return
	}
	m.retireSocket(prior)
}

func (m *Machine) retireSocket(prior claimOwner) {
	var installed *runtime.HelloPermit
	if m.deps.SocketPermit != nil {
		installed = m.deps.SocketPermit(prior.token)
	}
	if installed.Owns(prior.revision) {
		installed.Retire()
	}
	if m.identity != nil {
		m.identity.permit.Retire()
	}
	m.identity = nil
	m.enrollmentSent = false
	m.stopRegistration()
}

// SameClaimOwner compares the immutable process and session binding, including
// the revision that distinguishes a later return to the same visible identity.
func SameClaimOwner(a, b Claim) bool {
	left := ownerOf(a)
	return left.binding != "" && left == ownerOf(b) && !a.Over && !b.Over && !a.StopHolds() && !b.StopHolds()
}

var errOwnerChanged = fmt.Errorf("claim owner changed: %w", runtime.ErrHarnessRetirementChanged)

func (m *Machine) checkOwnerWrite(ctx context.Context, err error) {
	if err == nil {
		write, _ := ctx.Value(ownerWriteKey{}).(ownerWrite)
		m.applyOwner(write)
		return
	}
	if m.refusal != nil {
		return
	}
	if errors.Is(err, errOwnerChanged) || errors.Is(err, pg.ErrCommitOutcomeUnknown) && runtime.HarnessRetirementFrom(ctx) == nil {
		m.refusal = &claimRefusal{store: socketClaimWrite, err: err}
	}
}

// PrepareClaimOwner runs under the row lock. Run the returned callback only
// after the outer transaction commits, including any paired delivery.
func PrepareClaimOwner(ctx context.Context, c *Claim, stored Claim) (func(), error) {
	before, next := ownerOf(stored), ownerOf(*c)
	write, authorized := ctx.Value(ownerWriteKey{}).(ownerWrite)
	if next.binding == "" || stored.Token == "" && (next.revision != "" || NeedsSocketCheck(ctx, *c)) {
		return nil, errOwnerChanged
	}
	if stored.Token == "" {
		if write.saved != nil && write.prior != next {
			return func() { write.saved.Store(&next) }, nil
		}
		return nil, nil
	}
	if before.binding == "" || before.token != next.token || before.generation > next.generation ||
		before.revision != next.revision || authorized && write.prior != before {
		return nil, errOwnerChanged
	}
	if stored.EnrollmentCompensating && c.Enrollment != nil && (stored.Enrollment == nil || *c.Enrollment != *stored.Enrollment) {
		return nil, errOwnerChanged
	}
	if before == next {
		return nil, nil
	}
	if !authorized || socketMutation(ctx) {
		return nil, errOwnerChanged
	}
	// Generation alone cannot distinguish a return to the same session.
	// Keep just the immediate predecessor's nonce beside the new nonce.
	// A permit that missed two writes cannot infer continuity from endpoints.
	parent, _, _ := strings.Cut(before.revision, ".")
	next.revision = rand.Text() + "." + parent
	c.OwnerRevision = next.revision
	if write.saved == nil {
		return nil, nil
	}
	return func() { write.saved.Store(&next) }, nil
}

type enrollmentAttachment struct{}

func WithEnrollmentAttachment(ctx context.Context, r EnrollmentReceipt) context.Context {
	return context.WithValue(ctx, enrollmentAttachment{}, r)
}

func EnrollmentAttachment(ctx context.Context) (EnrollmentReceipt, bool) {
	r, ok := ctx.Value(enrollmentAttachment{}).(EnrollmentReceipt)
	return r, ok
}

// A snapshot cannot change a registration marker. Bind the compare-and-set
// to the exact authenticated hello and keep it off the persisted claim.
type registrationWriteKey struct{}

type registrationWrite struct {
	claim                claim.Token
	generation           uint64
	session, incarnation string
	pod, slot, previous  string
}

func WithRegistrationWrite(ctx context.Context, prior Claim, incarnation string) context.Context {
	if prior.Locator == nil || prior.Locator.Claim != prior.Token || incarnation == "" ||
		incarnation != prior.Locator.Incarnation {
		return ctx
	}
	pod, slot := enrollmentTarget(prior)
	return context.WithValue(ctx, registrationWriteKey{}, registrationWrite{
		claim: prior.Token, generation: prior.Generation, session: prior.Session,
		incarnation: incarnation, pod: pod, slot: slot, previous: prior.PodSessionRegistered,
	})
}

func PreviousRegistration(ctx context.Context, c Claim) *string {
	w, ok := ctx.Value(registrationWriteKey{}).(registrationWrite)
	if !ok || c.Locator == nil || c.Locator.Claim != c.Token || c.Token != w.claim || c.Generation != w.generation ||
		c.Session != w.session || c.Locator.Incarnation != w.incarnation || c.PodSessionRegistered != w.incarnation ||
		runtime.HarnessRetirementFrom(ctx) == nil {
		return nil
	}
	if pod, slot := enrollmentTarget(c); pod != w.pod || slot != w.slot {
		return nil
	}
	return &w.previous
}

// A socket snapshot can race another session in the same generation. Compare
// it with the locked owner before any part of that snapshot replaces the row.
func NeedsSocketCheck(ctx context.Context, c Claim) bool {
	return socketMutation(ctx) || c.PendingEnrollment != nil
}

func socketMutation(ctx context.Context) bool {
	_, attach := EnrollmentAttachment(ctx)
	_, register := ctx.Value(registrationWriteKey{}).(registrationWrite)
	return attach || register
}

func CheckSocketWrite(ctx context.Context, c, stored Claim) error {
	if socketMutation(ctx) && !sameSocketOwner(c, stored) {
		return runtime.ErrHarnessRetirementChanged
	}
	if saved := c.PendingEnrollment; saved != nil && (stored.PendingEnrollment == nil || *saved != *stored.PendingEnrollment) {
		return runtime.ErrHarnessRetirementChanged
	}
	if _, register := ctx.Value(registrationWriteKey{}).(registrationWrite); register && PreviousRegistration(ctx, c) == nil {
		return runtime.ErrHarnessRetirementChanged
	}
	receipt, attach := EnrollmentAttachment(ctx)
	if !attach {
		return nil
	}
	if stored.EnrollmentCompensating || stored.PendingEnrollment == nil || *stored.PendingEnrollment != receipt || runtime.HarnessRetirementFrom(ctx) == nil {
		return runtime.ErrHarnessRetirementChanged
	}
	if _, _, err := receipt.ForClaim(stored); err != nil {
		return err
	}
	_, committed, err := receipt.ForClaim(c)
	if err != nil || !committed || c.Enrollment.Incarnation != receipt.Incarnation {
		return runtime.ErrHarnessRetirementChanged
	}
	return nil
}

type PodEnrollment struct {
	PodUID, Slot, Thumbprint, PodToken, Session, Claim string
}

type AgentSecretsIdentity struct {
	Thumbprint, PodToken string
}

type Enroller interface {
	Enroll(ctx context.Context, e PodEnrollment) (EnrollmentResult, error)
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
	Verified                    func(time.Time)
	Latest                      func() uint64
	OwnerRevision               func() string
	OnOwnerChange               func(func())
	Prepare                     func(context.Context) (int, func(context.Context, func(string) error) error, error)
	Token                       func(ctx context.Context) (string, error)
	After                       func(d time.Duration, f func()) (stop func() bool)
	Now                         func() time.Time
	Bound                       time.Duration
}

type podRegistration struct {
	incarnation, session, thumbprint string
	verifiedUntil, expires           time.Time
	wakeTask                         bool
	ownerChanged                     func()
	stop                             func()
	permit                           *runtime.HelloPermit
}

type registrationKey struct{ incarnation, session string }

type helloKey struct {
	incarnation, thumbprint string
}

func (m *Machine) registers() bool {
	return m.deps.Registrar != nil
}

func (m *Machine) pinHelloKey(incarnation, thumbprint string) bool {
	switch {
	case thumbprint == "":
	case m.helloKey.incarnation != incarnation || m.helloKey.thumbprint == "":
		m.helloKey = helloKey{incarnation: incarnation, thumbprint: thumbprint}
	case thumbprint != m.helloKey.thumbprint:
		return true
	}
	return false
}

// ProcessKey is the thumbprint of the key that the claim's present process named in its hello, or "" when
// no hello of this process named one. It takes no lock, so a look at every claim waits for no decision.
func (m *Machine) ProcessKey() string {
	view := m.view.Load()
	if loc := view.Claim.Locator; loc == nil || view.key.incarnation != loc.Incarnation {
		return ""
	}
	return view.key.thumbprint
}

const (
	revokeAttempts   = 3
	revokeRetryDelay = 10 * time.Second
	podTokenSkew     = time.Minute
)

type heldIdentity struct {
	incarnation    string
	permit         *runtime.HelloPermit
	withoutSecrets bool
	AgentSecretsIdentity
}

// The socket controls cancellation, but no transport lock spans a store or
// registrar call. A response must still pass admission before use.
func permitContext(ctx context.Context, p *runtime.HelloPermit) (context.Context, context.CancelFunc) {
	if p == nil {
		return ctx, func() {}
	}
	scoped, cancel := context.WithCancel(runtime.WithHelloPermit(ctx, p))
	stop := context.AfterFunc(p.Revoked, cancel)
	if !p.Current() {
		cancel()
	}
	return scoped, func() {
		stop()
		cancel()
	}
}

func (m *Machine) recordEnrollmentAttempt(ctx context.Context, r EnrollmentReceipt) error {
	writing, cancel := m.bounded(context.WithoutCancel(ctx))
	defer cancel()
	return m.deps.EnrollmentReceipt(writing, r, nil)
}

// Retry only the exact known result. A lost write reply is safe to replay
// because Next matches the locked intent or its identical recorded outcome.
func (m *Machine) recordEnrollmentResult(ctx context.Context, r EnrollmentReceipt) error {
	if err := m.recordEnrollmentAttempt(ctx, r); err != nil {
		if err := m.recordEnrollmentAttempt(ctx, r); err != nil {
			m.retryEnrollmentResult = &r
			return err
		}
	}
	return nil
}

func (m *Machine) unresolvedEnrollment(ctx context.Context, cause error) error {
	m.giveBackHeld()
	m.reread(context.WithoutCancel(ctx), socketClaimWrite, 0)
	return errors.Join(runtime.ErrHarnessUnconfirmed, cause)
}

func (m *Machine) clearEnrollmentReceipt(ctx context.Context, receipt EnrollmentReceipt) error {
	if m.deps.EnrollmentReceipt == nil || m.deps.Secrets == nil {
		return runtime.ErrHarnessUnconfirmed
	}
	writing, cancel := m.bounded(ctx)
	defer cancel()
	return m.deps.EnrollmentReceipt(writing, receipt, func(ctx context.Context, id string) error {
		revoking, stop := context.WithTimeout(ctx, m.deps.Timeouts.RPC)
		defer stop()
		return m.deps.Secrets.Revoke(revoking, id)
	})
}

// The real listener can replace a connection while an event is queued. A
// delayed rejection can cancel only the permit carried by that event.
func (m *Machine) admitSocket(ctx context.Context, hello StreamHello) bool {
	p := hello.Permit
	if m.deps.SocketPermit != nil {
		if p == nil || m.deps.SocketPermit(m.claim.Token) != p || p.Incumbent && !p.Owns(m.claim.OwnerRevision) {
			p.Retire()
			return false
		}
		row, found, err := ReadAfterSocketWrite(ctx, &m.deps, m.claim)
		if err != nil || !found || !SameClaimOwner(m.claim, row) || row.PendingEnrollment != nil {
			p.Retire()
			m.giveBackHeld()
			m.reread(context.WithoutCancel(ctx), socketClaimWrite, 0)
			return false
		}
	}
	if !m.acceptHello(hello) {
		p.Retire()
		return false
	}
	return true
}

func (m *Machine) deliveryCurrent(ctx context.Context, permit *runtime.HelloPermit) bool {
	if m.deps.SocketPermit != nil && !permit.Owns(m.claim.OwnerRevision) {
		return false
	}
	if !m.claim.acceptsHelloPermit(permit) || !permit.Current() {
		return false
	}
	if m.deps.SocketPermit == nil {
		return true
	}
	if m.deps.SocketPermit(m.claim.Token) != permit {
		return false
	}
	row, found, err := ReadAfterSocketWrite(ctx, &m.deps, m.claim)
	if err != nil || !found {
		return false
	}
	if !SameClaimOwner(m.claim, row) || !sameSocketOwner(m.claim, row) || row.PendingEnrollment != nil ||
		(row.Enrollment == nil) != (m.claim.Enrollment == nil) || row.Enrollment != nil && *row.Enrollment != *m.claim.Enrollment {
		permit.Retire()
		m.giveBackHeld()
		m.reread(context.WithoutCancel(ctx), socketClaimWrite, 0)
		return false
	}
	return m.deps.SocketPermit(m.claim.Token) == permit && permit.Current()
}

func (m *Machine) ensureEnrolled(ctx context.Context) error {
	if m.rereadOwed == socketClaimWrite {
		return m.rereadWait()
	}
	if m.identity == nil || m.identity.withoutSecrets || m.claim.Locator == nil || m.identity.incarnation != m.claim.Locator.Incarnation {
		return nil
	}
	permit := m.identity.permit
	if !m.deliveryCurrent(ctx, permit) {
		return nil
	}
	if err := m.ensureRegistered(ctx); err != nil {
		return err
	}
	if m.deps.Secrets == nil || m.claim.Locator == nil {
		return nil
	}
	incarnation := m.claim.Locator.Incarnation
	podUID, slot := enrollmentTarget(m.claim)
	if m.claim.Enrollment == nil || m.claim.Enrollment.Incarnation != incarnation {
		if m.identity == nil || m.identity.incarnation != incarnation || m.claim.Session == "" {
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
		if !m.freshToken(ctx, incarnation) {
			return nil
		}
		if !permit.Current() {
			return nil
		}
		if m.deps.EnrollmentReceipt == nil {
			return runtime.ErrHarnessUnconfirmed
		}
		receipt := NewEnrollmentAttempt(m.claim)
		if err := m.recordEnrollmentAttempt(ctx, receipt); err != nil {
			// The broker was never called. Cancel only this exact attempt
			// if the first transaction landed but its reply was lost.
			receipt.Refused = true
			if cancelErr := m.recordEnrollmentAttempt(ctx, receipt); cancelErr != nil {
				m.retryEnrollmentResult = &receipt
			}
			return m.unresolvedEnrollment(ctx, err)
		}
		if !permit.Current() {
			receipt.Refused = true
			if err := m.recordEnrollmentResult(ctx, receipt); err != nil {
				return m.unresolvedEnrollment(ctx, err)
			}
			return nil
		}
		active, release := permitContext(ctx, permit)
		enrolling, cancel := context.WithTimeout(active, m.deps.Timeouts.RPC)
		result, err := m.deps.Secrets.Enroll(enrolling, PodEnrollment{
			PodUID: podUID, Slot: slot, Thumbprint: m.identity.Thumbprint, PodToken: m.identity.PodToken, Session: m.claim.Session,
			Claim: string(m.claim.Token),
		})
		cancel()
		release()
		if err != nil && (!result.Refused || result.ID != "" || result.Created) ||
			err == nil && (result.ID == "" || result.Refused) {
			m.identity.PodToken = ""
			return m.unresolvedEnrollment(ctx, err)
		}
		receipt = receipt.WithResult(result)
		if recordErr := m.recordEnrollmentResult(ctx, receipt); recordErr != nil {
			m.identity.PodToken = ""
			return m.unresolvedEnrollment(ctx, recordErr)
		}
		if err != nil {
			var expired ExpiredTokenError
			var permanent PermanentError
			switch {
			case errors.As(err, &expired) && expired.TokenExpired():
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
		id := result.ID
		enrolled := Enrollment{ID: storetext.Text(id), Incarnation: incarnation}
		identity := m.identity
		writing := WithEnrollmentAttachment(ctx, receipt)
		if err := m.persistHello(writing, permit, func(c *Claim) {
			c.RetiringEnrollment = c.Enrollment
			c.Enrollment = &enrolled
		}); err != nil {
			if errors.Is(err, runtime.ErrHarnessUnconfirmed) {
				identity.PodToken = ""
				m.enrollmentSent = false
			}
			if !errors.Is(err, pg.ErrCommitOutcomeUnknown) &&
				(m.claim.Enrollment == nil || m.claim.Enrollment.ID != enrolled.ID) {
				if cleanup := m.clearEnrollmentReceipt(context.WithoutCancel(ctx), receipt); cleanup != nil {
					return m.unresolvedEnrollment(ctx, errors.Join(err, cleanup))
				}
			}
			if errors.Is(err, runtime.ErrHarnessRetirementChanged) && !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
				return nil
			}
			return err
		}
		m.identity.PodToken = ""
		m.enrollmentSent = false
		m.log.Info("supervise: agent-secrets: enrolled", "incarnation", incarnation, "enrollment", id, "thumbprint", m.identity.Thumbprint)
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
	if !m.deliveryCurrent(ctx, permit) {
		return nil
	}
	active, release := m.secretContext(ctx, m.claim, permit, true)
	sending, cancel := context.WithTimeout(active, m.deps.Timeouts.RPC)
	err := conn.AgentSecretsEnrollment(sending, m.claim.Enrollment.ID)
	cancel()
	release()
	if err != nil {
		m.log.Warn("supervise: agent-secrets: the shim did not take the enrollment; retrying on the next observation", "enrollment", m.claim.Enrollment.ID, "error", err)
		if !errors.Is(err, runtime.ErrSecretFrameWritten) {
			return nil
		}
		// The frame left this socket. Keep the attachment and suppress a
		// second send on this permit, even if releasing the row failed.
	}
	if m.deps.SocketPermit == nil || m.deps.SocketPermit(m.claim.Token) == permit && permit.Owns(m.claim.OwnerRevision) {
		permit.Use(m.claim.Token, m.claim.Generation, func() { m.enrollmentSent = true })
	}
	return nil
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

// persistHello writes a detached candidate. Neither publication nor an owed
// write may retain a refused socket's marker. Only the live observation is
// carried into the transaction, never a lock across the database call.
func (m *Machine) persistHello(ctx context.Context, p *runtime.HelloPermit, change func(*Claim)) error {
	if m.rereadOwed == socketClaimWrite {
		return m.rereadWait()
	}
	if !m.claim.acceptsHelloPermit(p) {
		return runtime.ErrHarnessRetirementChanged
	}
	owner, generation := m.claim.Token, m.claim.Generation
	previous := runtime.HarnessRetirementFrom(ctx)
	valid := func() bool {
		return (previous == nil || previous()) && p.Use(owner, generation, func() {})
	}
	if !valid() {
		return runtime.ErrHarnessRetirementChanged
	}
	guarded := runtime.WithHarnessRetirement(ctx, valid)
	c := m.stored()
	change(&c)
	guarded = WithRegistrationWrite(guarded, m.claim, c.PodSessionRegistered)
	var err error
	carried := m.carriesPending()
	if carried {
		err = m.putClaimAndDelivery(guarded, c, *m.claim.Pending)
	} else {
		err = m.writeClaim(guarded, func(writing context.Context) (bool, error) {
			return m.deps.Store.PutClaim(writing, c)
		})
	}
	if errors.Is(err, pg.ErrCommitOutcomeUnknown) {
		// A missing commit reply cannot authorize a new socket or a stale
		// upsert. Join the normal durable reread path, including its retry.
		m.giveBackHeld()
		m.reread(context.WithoutCancel(ctx), socketClaimWrite, 0)
		return errors.Join(runtime.ErrHarnessUnconfirmed, err)
	}
	if err != nil {
		return err
	}
	// Commit established these facts. Losing this connection must not erase
	// them on the next upsert or cause another delivery of carried work.
	change(&m.claim)
	if carried {
		m.wroteCarried()
	} else {
		m.confirmWork(c.WorkAdvance)
		m.rowState = c.State
	}
	m.confirmPodRegistration()
	m.publish()
	m.settleOwedWrite(ctx, "socket registration committed")
	m.recorded(ctx, nil)
	if !valid() {
		return runtime.ErrHarnessUnconfirmed
	}
	return nil
}

func (m *Machine) recordRegistration(ctx context.Context, p *runtime.HelloPermit, incarnation string) error {
	err := m.persistHello(ctx, p, func(c *Claim) { c.PodSessionRegistered = incarnation })
	if err != nil && m.registration != nil && m.registration.permit == p {
		m.stopRegistration()
	}
	return err
}

func (m *Machine) ensureRegistered(ctx context.Context) error {
	if m.rereadOwed == socketClaimWrite {
		return m.rereadWait()
	}
	loc := m.claim.Locator
	if !m.registers() || loc == nil || loc.Runtime != runtime.RuntimeSandbox || loc.Sandbox == nil {
		return nil
	}
	if m.identity == nil || m.identity.withoutSecrets || !m.identity.permit.Current() || m.identity.incarnation != loc.Incarnation {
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
	if r := m.registration; r != nil && r.incarnation == loc.Incarnation && r.session == session && r.permit == m.identity.permit {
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
	permit := m.identity.permit
	registration := &podRegistration{incarnation: loc.Incarnation, session: session, thumbprint: thumbprint, permit: permit}
	token := m.claim.Token
	taken := func(expires time.Time) {
		if !permit.Current() {
			return
		}
		ev := PodSessionTaken{Claim: token, Incarnation: registration.incarnation, registration: registration, expires: expires}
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
	if !permit.Current() {
		return nil
	}
	active, release := permitContext(m.ctx, permit)
	selectToken := m.podToken(m.identity.PodToken)
	var prepare func(context.Context) (int, func(context.Context, func(string) error) error, error)
	if m.deps.SocketPermit != nil {
		prepare = m.registrationAttempt(permit, selectToken)
		selectToken = nil
	}
	var ownerChanged func()
	var verified func(time.Time)
	if m.deps.AgentRun != nil && m.deps.AgentRun(m.claim.Token, m.claim.Generation) {
		verified = taken
	}
	stop, err := m.deps.Registrar.KeepPodSession(active, PodSession{
		PodUID: loc.Sandbox.PodUID, Session: session, Thumbprint: thumbprint, Generation: loc.Sandbox.Generation, Bound: m.deps.Timeouts.RPC,
		Binding: binding, Taken: func() { taken(time.Time{}) }, Verified: verified, Now: m.deps.Clock.Now,
		Latest:        m.latestGeneration(loc.Sandbox.Generation),
		OwnerRevision: func() string { return m.Published().OwnerRevision },
		OnOwnerChange: func(f func()) { ownerChanged = f },
		Token:         selectToken, Prepare: prepare,
		After: func(d time.Duration, f func()) func() bool { return m.deps.Clock.AfterFunc(d, f).Stop },
	})
	if stop == nil {
		stop = func() {}
	}
	if !permit.Use(m.claim.Token, m.claim.Generation, func() {
		registration.ownerChanged = ownerChanged
		registration.stop = func() {
			release()
			stop()
		}
		m.registration = registration
	}) {
		release()
		stop()
		return nil
	}
	if verified == nil && binding && err == nil {
		return m.recordRegistration(ctx, permit, loc.Incarnation)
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
	Claim        claim.Token
	Incarnation  string
	registration *podRegistration
	expires      time.Time
}

func podSessionTaken(m *Machine, ctx context.Context, ev Event) error {
	r := m.notePodRegistration(ev.(PodSessionTaken))
	if r == nil {
		return nil
	}
	return m.savePodRegistration(ctx, r)
}

func (m *Machine) notePodRegistration(taken PodSessionTaken) *podRegistration {
	r := taken.registration
	if r == nil || m.registration != r || !r.permit.Current() || r.permit.Displaced() ||
		taken.Claim != m.claim.Token || taken.Incarnation != r.incarnation || m.claim.Locator == nil ||
		m.claim.Locator.Incarnation != r.incarnation {
		return nil
	}
	if taken.expires.After(r.verifiedUntil) {
		r.verifiedUntil = taken.expires
	}
	return r
}

func (m *Machine) savePodRegistration(ctx context.Context, r *podRegistration) error {
	if m.registration != r || !r.permit.Current() || r.permit.Displaced() || m.claim.Locator == nil || m.claim.Locator.Incarnation != r.incarnation {
		return nil
	}
	if m.claim.PodSessionRegistered == r.incarnation {
		if m.owedWrite == nil {
			m.confirmPodRegistration()
		}
		return nil
	}
	return m.recordRegistration(ctx, r.permit, r.incarnation)
}

func (m *Machine) claimedPodRegistration() *podRegistration {
	r := m.registration
	if r == nil || r.permit.Displaced() || m.claim.Locator == nil || r.incarnation != m.claim.Locator.Incarnation ||
		r.session != m.claim.Session || m.claim.PodSessionRegistered != r.incarnation {
		return nil
	}
	return r
}

// The broker's answer is usable only after the claim has recorded the exact registration.
func (m *Machine) confirmPodRegistration() {
	r := m.claimedPodRegistration()
	if r == nil || !r.verifiedUntil.After(r.expires) {
		return
	}
	now := m.deps.Clock.Now()
	r.wakeTask = r.wakeTask || !r.expires.After(now) && r.verifiedUntil.After(now)
	r.expires = r.verifiedUntil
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

// secretContext captures an immutable owner. The transport runs the final
// check after acquiring its writer slot, before emitting any bytes. Nothing
// inside this callback may wait for a reply or start a broker request.
func (m *Machine) secretContext(ctx context.Context, expected Claim, p *runtime.HelloPermit, enrollment bool) (context.Context, context.CancelFunc) {
	active, release := permitContext(ctx, p)
	selected, withClaim := m.deps.SocketPermit, m.deps.WithSocketClaim
	if selected == nil || withClaim == nil || p == nil {
		return active, release
	}
	expected = copyClaim(expected)
	guard := func(ctx context.Context, emit func() error) error {
		return withClaim(ctx, expected.Token, func(row Claim) error {
			if selected(expected.Token) != p || !p.Owns(row.OwnerRevision) || !SameClaimOwner(expected, row) ||
				!sameSocketOwner(expected, row) || row.PendingEnrollment != nil || row.EnrollmentCompensating {
				return runtime.ErrTokenRefused
			}
			if enrollment && (expected.Enrollment == nil || row.Enrollment == nil || *expected.Enrollment != *row.Enrollment ||
				row.Enrollment.Incarnation != row.Locator.Incarnation) {
				return runtime.ErrTokenRefused
			}
			return emit()
		})
	}
	return runtime.WithSecretWrite(active, guard), release
}

// Publish the result under the row lock and live admission. An error after
// the callback, including an uncertain transaction outcome, withholds it.
func (m *Machine) publishToken(ctx context.Context, expected Claim, permit *runtime.HelloPermit, value string) (string, error) {
	if m.deps.SocketPermit == nil {
		if !permit.Current() {
			return "", runtime.ErrTokenRefused
		}
		return value, nil
	}
	active, release := m.secretContext(ctx, expected, permit, false)
	defer release()
	var result string
	if err := runtime.WriteSecret(active, permit, func() error {
		result = value
		return nil
	}); err != nil {
		return "", err
	}
	if ctx.Err() != nil {
		return "", context.Cause(ctx)
	}
	return result, nil
}

// registrationAttempt returns the encoded size and a capability scoped to
// one selection. It rechecks that exact owner for each transport read and
// the terminal receipt. No network operation runs in the callback.
func (m *Machine) registrationAttempt(p *runtime.HelloPermit, selectToken func(context.Context) (string, error)) func(context.Context) (int, func(context.Context, func(string) error) error, error) {
	return func(ctx context.Context) (int, func(context.Context, func(string) error) error, error) {
		expected := m.Published()
		value, err := selectToken(ctx)
		if err != nil {
			return 0, nil, err
		}
		encoded, err := json.Marshal(value)
		if err != nil || value == "" || ctx.Err() != nil {
			return 0, nil, runtime.ErrTokenRefused
		}
		release := func(reading context.Context, use func(string) error) error {
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			active, cancel := m.secretContext(reading, expected, p, false)
			defer cancel()
			return runtime.WriteSecret(active, p, func() error {
				if ctx.Err() != nil {
					return context.Cause(ctx)
				}
				return use(value)
			})
		}
		return len(encoded), release, nil
	}
}

func (m *Machine) podToken(held string) func(ctx context.Context) (string, error) {
	token, conns, clock, skew := m.claim.Token, m.deps.Conns, m.deps.Clock, m.deps.Timeouts.RPC+podTokenSkew
	var permit *runtime.HelloPermit
	if m.identity != nil {
		permit = m.identity.permit
	}
	selected := m.deps.SocketPermit
	current := func() bool {
		return permit.Current() && (selected == nil || permit != nil && selected(token) == permit && permit.Owns(m.Published().OwnerRevision))
	}
	return func(ctx context.Context) (string, error) {
		if selected != nil {
			// This callback can run outside the machine lock. Use only the
			// published claim and the permit captured by this registration.
			live := m.Published()
			row, found, err := ReadAfterSocketWrite(ctx, &m.deps, live)
			if err != nil || !found || !sameSocketOwner(live, row) || !SameClaimOwner(live, row) || !permit.Owns(row.OwnerRevision) {
				return "", runtime.ErrTokenRefused
			}
		}
		if !current() {
			return "", runtime.ErrTokenRefused
		}
		if held != "" {
			first := held
			held = ""
			if expires, ok := podTokenExpiry(first); ok && expires.After(clock.Now().Add(skew)) && current() {
				return m.publishToken(ctx, m.Published(), permit, first)
			}
		}
		conn, ok := conns.Conn(token)
		if !ok {
			return "", errors.New("the claim's shim is not connected to read its projected token")
		}
		expected := m.Published()
		active, release := m.secretContext(ctx, expected, permit, false)
		defer release()
		value, err := conn.AgentSecretsToken(active)
		if !current() {
			return "", runtime.ErrTokenRefused
		}
		if err != nil {
			return "", err
		}
		return m.publishToken(ctx, expected, permit, value)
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
	if !m.deliveryCurrent(ctx, m.identity.permit) {
		return false
	}
	active, release := m.secretContext(ctx, m.claim, m.identity.permit, false)
	defer release()
	reading, cancel := context.WithTimeout(active, m.deps.Timeouts.RPC)
	token, err := conn.AgentSecretsToken(reading)
	cancel()
	if !m.identity.permit.Current() {
		return false
	}
	switch {
	case errors.Is(err, runtime.ErrTokenRefused):
		m.log.Error("supervise: agent-secrets: the shim did not read its projected token again; waiting for its next hello", "incarnation", incarnation, "error", err)
		m.identity = nil
		return false
	case err != nil:
		m.log.Warn("supervise: agent-secrets: the shim did not answer for its projected token; retrying on the next observation", "incarnation", incarnation, "error", err)
		return false
	}
	return m.identity.permit.Use(m.claim.Token, m.claim.Generation, func() { m.identity.PodToken = token })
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
