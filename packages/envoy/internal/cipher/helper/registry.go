// packages/envoy/internal/cipher/helper/registry.go
//go:build linux

package helper

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proof"
)

// RecordsNamed is how every message names the records file: by the setting that names it, never
// by its path. A named session's record holds that session's signing key, and the default path
// sits beside the machine file, so its path repeats AGENT_SECRETS_MACHINE_FILE's value.
const RecordsNamed = "the session records AGENT_SECRETS_STATE_FILE names (default sessions.json beside the machine file)"

// Session is one registered host process and the broker identity the helper holds for it. Key
// never leaves this process beyond the records file, which holds it only for a session that has
// an omp session id and is 0600 under a 0700 directory; Record is what survives a restart.
//
// SessionID is the omp session id the launcher named with `register --session-id`, and "" for a
// session registered without one. It is what makes an identity outlive the process: the runtime
// id of a session that has one is `session-<SessionID>`, which is the same string after a reboot,
// while a pid-keyed session's `<host>:<pid>:<start ticks>` is nobody's to come back to: both pids
// and start ticks are counted from boot and both REPEAT after one, so that string names a process
// only within the boot that made it, and a record carries that boot's id (Record.BootID) to say
// which. Paired with the recorded key, the session id is what lets the broker hand the SAME enrollment
// back — and with it the requests the approver has not yet answered and the grants that person
// has given, all of which are bound to the enrollment id alone. What ending the enrollment does
// to them depends on who ends it: a person's revoke of the machine login or of the sign-in
// cancels and revokes them at once, while a launcher's revoke and a lapsed lease leave a named
// session's standing and mark the enrolment dormant, so the session has the carry window to
// take them back somewhere else (enroll.endEnrollment, dispatch://INFRA-1167).
type Session struct {
	PID          int
	StartTicks   uint64
	RegisteredAt time.Time
	// projects are the Dispatch projects the session names (AGENT_SECRETS_PROJECTS at its first
	// register, or its record's after a restart), sorted, nil for none. They are fixed for the
	// session's life: set once before the session is shared and never written again, so a
	// reader needs no lock, and every enrollment of the session states them.
	projects []string

	mu sync.Mutex
	// The four identity fields are mutable: Rename replaces all four at once when a launcher
	// names a session. Every reader takes them together through identity(), under this mutex,
	// never field by field — an enrollment must not pair one generation's runtime id with
	// another's thumbprint, and a signature must not pair an old enrollment id with a
	// replacement key. They are unexported so the compiler finds any reader that tries.
	runtimeID  string
	sessionID  string
	key        *ecdsa.PrivateKey
	thumbprint string
	// generation counts the identities this session has had. An enroll or a renew carries the
	// generation it started under, and its result is dropped when a rename has moved on since
	// (setEnrolledAt): otherwise an enroll in flight when a rename lands would install the old
	// identity's enrollment on the new one.
	generation   uint64
	enrollmentID string
	// confirmed says the broker itself answered with enrollmentID in this process's lifetime
	// (setEnrolledAt), rather than the helper having INHERITED it from a record (Session.inherit,
	// from a reclaim or a re-pin). An inherited id is the right one to sign with and the right
	// one to record — the broker holds it for this key under this runtime id — but nothing has
	// shown it is still live: it may have been revoked while the session was away. So the
	// session reads "enrolling" and `register --wait` waits for the renew that confirms it
	// (confirmInherited) — a renew is signed by the session's own key alone, so it is waited
	// for whether or not the helper holds a launcher credential — rather than answering
	// "enrolled" with an id the broker may refuse.
	confirmed bool
	// confirmSettled closes once the FIRST confirmation of the inherited enrollmentID has been
	// ANSWERED — kept, refused, or an attempt that never reached the broker at all (a 5xx, a
	// timeout, a transport error). It is what a `register --wait` waits on beside the ready
	// channel while the session holds an unconfirmed inherited id (registerReply,
	// Session.confirmationInFlight).
	//
	// THE RULE, written here once and referred to by name everywhere else: the wait covers
	// that ONE attempt and none of its retries. confirmInherited retries an attempt that did
	// not reach the broker rather than reading it as a refusal — a blip between a record and
	// the broker must not cost the session the grants that record exists to keep — so those
	// retries last as long as the outage does, and a register that waited on them would burn
	// its whole wait on every launch for all that time. A register on a helper with no launcher
	// credential waits only while an inherited enrollment's first confirming renew runs, and at
	// most DefaultFirstConfirmBound. A later register waits for nothing it did not see start.
	//
	// Every write is under s.mu: newSession installs a CLOSED channel, since a session that
	// has inherited nothing has no confirmation to wait for; inheritLocked installs a fresh
	// open channel with each inherited id and closes the one it replaces, so nothing waits on
	// the channel of an id the session no longer holds; setEnrolledAt closes it in the same
	// critical section that sets confirmed, so a waiter it wakes reads the confirmed state;
	// lapseLocked closes it, since an id it clears can no longer be confirmed; and
	// settleConfirm closes it for every other answer of the attempt.
	confirmSettled chan struct{}
	// lapsedID is an enrollment of this session's runtime that must be revoked before it enrolls
	// again: one whose renew the broker refused (markLapsed), or, after a helper restart, the
	// re-pinned session's prior one, the one its record named (takeLapsed, from Recover).
	// enrollLoop revokes it first (clearLapsed once done). While the session lives it stays on the
	// session's record, so a restart in between still revokes it once the helper is logged in. A
	// session that ends first leaves the record without it and hands the id to the bounded revoke
	// (revokeLapsed); if that fails too, as it must before a login, the id ends with its lease.
	lapsedID  string
	lastError string
	// ready closes when the session enrolls. A lapse (markLapsed) puts an open one in its place,
	// which the next enrollment closes, so `register --wait` waits for the re-enrollment too.
	ready chan struct{}
	// refused closes when the broker answers an enroll of this session with a refusal no retry
	// can mend (refuse): 403 RESTRICTED_MEMBER_ENROLLS_NOTHING, the machine login's person being
	// one Dispatch calls a restricted member. enrollLoop then asks no more, the session reads
	// "refused", and a `register --wait` waiting on ready wakes on this instead of waiting out its
	// whole wait for an enrollment that cannot come.
	refused chan struct{}
	stop    chan struct{} // closed when the session is removed
	// wake ends the renew wait at once when something OUTSIDE the loops lapses the enrollment —
	// today only a rename. markLapsed alone does not reach renewLoop, which otherwise waits a
	// third of the lease and acts only on a refused renew, so without this a renamed session
	// would keep signing as its old runtime id until that renewal came round. Buffered one and
	// sent to without blocking: a wake nobody is waiting for is one the next wait consumes.
	wake chan struct{}
	peer *Peer
}

// identity is one coherent reading of a session's broker identity: the four fields a rename
// replaces together, the generation that reading belongs to, and both enrollment ids — the live
// one and the lapsed one awaiting revocation — live at the same moment. Every caller that needs
// more than one of them takes an identity, so none can pair values from either side of a rename
// or of a lapse.
type identity struct {
	RuntimeID    string
	SessionID    string
	Key          *ecdsa.PrivateKey
	Thumbprint   string
	Generation   uint64
	EnrollmentID string
	// Confirmed says the broker itself answered with EnrollmentID; an inherited one has not
	// been shown to be live yet (Session.confirmed).
	Confirmed bool
	// LapsedID is the enrollment of this session's runtime that must still be revoked: one
	// whose renew the broker refused, or one a restart or a reclaim inherited. A record keeps
	// it in its own field, never folded into the live one, so a restart can tell the
	// enrollment the recorded key holds from one it only has to end.
	LapsedID string
	// Projects are the session's projects (Session.projects), which its every enrollment states.
	Projects []string
}

func (s *Session) identity() identity {
	s.mu.Lock()
	defer s.mu.Unlock()
	return identity{RuntimeID: s.runtimeID, SessionID: s.sessionID, Key: s.key, Thumbprint: s.thumbprint,
		Generation: s.generation, EnrollmentID: s.enrollmentID, Confirmed: s.confirmed, LapsedID: s.lapsedID, Projects: s.projects}
}

// confirmationInFlight is the channel a `register --wait` waits on beside the ready channel,
// and nil when there is nothing for it to wait for. It is the channel only while the session
// holds an enrollment it took from a record whose FIRST confirmation is still in flight: the
// broker has neither kept it nor refused it, and the attempt has not failed to reach it
// either. confirmInherited's renew may still make that enrollment this session's own, with no
// launcher credential, which is why that wait is worth taking at all; it covers one attempt
// and not the enroll loop's retries (Session.confirmSettled).
//
// A session holding a LAPSED id gets nil, and not because of who is asking: while that id is
// held no confirmation of the inherited one can be in flight at all. enrollLoop revokes the
// lapsed id BEFORE it ever reaches confirmInherited, so no renew of the inherited enrollment
// has been sent yet, whatever credential the helper holds. What a credential changes is how
// long that lasts: Broker.Revoke signs with a person's sign-in (SignIns.Current) before falling
// back to the machine credential, so with either the revoke goes through, the lapsed id clears
// and the confirmation follows — a register arriving after that finds it in flight and waits
// for it. With neither, no revoke can land, no renew is ever sent, and nothing can answer a
// wait taken for one.
//
// Reading the channel never blocks. The nil this answers with is a case of waitForRegister's
// select that never fires, which is exactly "nothing here".
func (s *Session) confirmationInFlight() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.enrollmentID == "" || s.confirmed || s.lapsedID != "" {
		return nil
	}
	select {
	case <-s.confirmSettled:
		return nil
	default:
		return s.confirmSettled
	}
}

// RuntimeID and SessionID are the single-field readings a log line or a reply needs; anything
// that needs two takes identity().
func (s *Session) RuntimeID() string { return s.identity().RuntimeID }
func (s *Session) SessionID() string { return s.identity().SessionID }

// newSession makes a session around key, or around a fresh key when key is nil. A caller passes
// one in only to keep an identity the broker already knows: Recover re-pinning a recorded
// session, or a register reclaiming a dormant one.
//
// confirmSettled starts CLOSED: a session that has inherited nothing has no confirmation
// anything could wait for, and inheritLocked installs an open one the moment it does inherit.
// So every reader has a channel to read and none has a nil to special-case.
func newSession(pid int, ticks uint64, runtimeID, sessionID string, key *ecdsa.PrivateKey, peer *Peer) (*Session, error) {
	if key == nil {
		generated, err := proof.NewKey()
		if err != nil {
			return nil, err
		}
		key = generated
	}
	tp, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		return nil, err
	}
	settled := make(chan struct{})
	close(settled)
	return &Session{
		PID: pid, StartTicks: ticks, runtimeID: runtimeID, sessionID: sessionID, key: key, thumbprint: tp,
		RegisteredAt: time.Now(), ready: make(chan struct{}), refused: make(chan struct{}), stop: make(chan struct{}),
		confirmSettled: settled, wake: make(chan struct{}, 1), peer: peer,
	}, nil
}

// rename replaces the session's identity AND retires the enrollment that identity had, in one
// critical section, bumping the generation so an enroll or a renew already in flight cannot
// install its result afterwards. Both halves must be one step: between a new key and a cleared
// enrollment id, an identity() reading would pair the replacement key with the old enrollment,
// and sign and Renew would make a proof that enrollment's key cannot verify.
//
// enrollmentID is the enrollment the REPLACEMENT key already holds at the broker, when the key
// comes from a dormant record: the session takes it as its own, so the record's enrollment is
// not lost between the rename and the first enroll, and a sign in that window pairs the
// reclaimed key with the enrollment that key really holds. It is installed after the old one
// has been lapsed, so the record keeps both in their own fields — the live one and the one
// enrollLoop must still revoke — and a restart in between can tell them apart. "" leaves the
// session enrolling, as a fresh key must.
//
// Only Registry.ClaimName calls this, having already decided under its own mutex that the name
// is free. A session that already has an id answers false and is left untouched.
func (s *Session) rename(sessionID, runtimeID string, key *ecdsa.PrivateKey, enrollmentID, reason string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessionID != "" {
		return false
	}
	s.sessionID, s.runtimeID, s.generation = sessionID, runtimeID, s.generation+1
	if key != nil {
		tp, err := proof.Thumbprint(&key.PublicKey)
		if err != nil {
			// The key cannot be used, so the enrollment it holds is not this session's either;
			// it keeps the key it had and enrols afresh under the new name.
			enrollmentID = ""
		} else {
			s.key, s.thumbprint = key, tp
		}
	}
	s.lapseLocked(reason)
	if enrollmentID != "" {
		// Inherited, not confirmed: the broker holds it for this key under this runtime id,
		// so it is the right id to sign with and to record, but nothing has shown it is still
		// live. confirmInherited's renew, woken now, settles that; only the broker refusing
		// that renew falls through to an enroll (Session.inherit).
		s.inheritLocked(enrollmentID)
	}
	return true
}

// wakeEnroll tells the session's loops to enrol again now; wakeCh is what they wait on.
func (s *Session) wakeEnroll() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Session) wakeCh() <-chan struct{} { return s.wake }

// SessionRuntimeID is the runtime id of a session named by an omp session id. It is the one place
// the shape is written; scripts/agentbox builds the same string for an agent box, so a session
// that moves between a box and the host keeps one enrollment.
func SessionRuntimeID(sessionID string) string { return "session-" + sessionID }

// enrollmentState is a session's enrollment as one read sees it: its id, the state that id means,
// and the last attempt's error. It is the only way to read the state or the error, so every reply
// built from them takes them from one moment.
type enrollmentState struct {
	EnrollmentID string
	State        string
	LastError    string
}

// snapshot reads the session's enrollment under one lock, so a reply built from it cannot pair
// one moment's id with another's state or error, however a lapse or an enrollment interleaves.
// The state is "enrolled" only for an id the broker itself answered with (confirmed); an id
// inherited from a record reads "enrolling" until confirmInherited's renew confirms it, since
// nothing has shown the broker still honours it. A session the broker refused for good (refuse)
// and that holds no confirmed enrollment reads "refused".
func (s *Session) snapshot() enrollmentState {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := "enrolled"
	if s.enrollmentID == "" || !s.confirmed {
		state = "enrolling"
		select {
		case <-s.refused:
			state = "refused"
		default:
		}
	}
	return enrollmentState{EnrollmentID: s.enrollmentID, State: state, LastError: s.lastError}
}

// inherit gives the session an enrollment a record named for the key it is signing with: the
// right id to sign with and to record, but not one this helper has seen the broker honour, so
// it does not count as enrolled and does not close the ready channel. The session's own renew
// confirms it: confirmInherited authenticates with the session's retained key, so it needs no
// launcher credential. Only the broker refusing that renew falls through to an enroll, which
// replaces it.
func (s *Session) inherit(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inheritLocked(id)
}

// inheritLocked is inherit's body, for a caller already holding s.mu: Session.rename installs the
// enrollment the replacement key already holds this way too, inside its own critical section.
// Each inherited id gets a fresh open confirmSettled, and the one it replaces is closed: a
// register waiting on the channel of an id this session has just stopped holding waits for an
// answer that can never come for it.
func (s *Session) inheritLocked(id string) {
	s.settleLocked()
	s.enrollmentID, s.confirmed, s.confirmSettled = id, false, make(chan struct{})
}

// settleLocked closes the confirmSettled channel, for a caller already holding s.mu, and may be
// called whatever has happened before it: the channel always exists (newSession makes a closed
// one), and several answers can reach one channel (a refusal the enroll loop records and the
// lapse that follows it), so closing is a fact to be reached and not an event to be counted.
func (s *Session) settleLocked() {
	select {
	case <-s.confirmSettled:
	default:
		close(s.confirmSettled)
	}
}

// setEnrolledAt records an enrollment an attempt that began at generation produced. A rename
// since then has made that attempt the OLD identity's, whose enrollment this session must not
// take, so the result is dropped and false returned; the caller enrols again under the name it
// now has. Nothing else can change the generation, so a true answer means this id is this
// session's own. This is the only place an id becomes confirmed: the broker has just answered
// with it. The confirmation a register waits for is settled in this same critical section, so a
// waiter this wakes reads the confirmed state and never the enrolling one it came in on.
func (s *Session) setEnrolledAt(id string, generation uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.generation != generation {
		return false
	}
	s.enrollmentID, s.confirmed, s.lastError = id, true, ""
	s.settleLocked()
	select {
	case <-s.ready:
	default:
		close(s.ready)
	}
	return true
}

// settleConfirm records that the first confirmation of the enrollment an inherited identity
// arrived holding has been ANSWERED, for a confirmation that began at generation: the broker
// refused it, or the attempt never reached the broker at all. A rename since then has made that
// confirmation the OLD identity's, whose enrollment this session no longer has, so the answer is
// dropped; the enrollment id is checked for the same reason, since an answer speaks only for the
// id it was asked about. Nothing else can change the generation, so an answer that is kept means
// the attempt a waiting register saw begin has ended: the id stays — the record must still name
// it, and enrollLoop confirms it again or enrols afresh — but nothing waits on that attempt any
// longer (Session.confirmationInFlight), and a register arriving later waits for no retry it did
// not see start, which is the rule Session.confirmSettled states. The confirmation that SUCCEEDS
// settles through setEnrolledAt instead.
func (s *Session) settleConfirm(id string, generation uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.generation == generation && s.enrollmentID == id {
		s.settleLocked()
	}
}

// readyCh is the channel that closes when the session next enrolls (or already has).
func (s *Session) readyCh() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ready
}

func (s *Session) setError(msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastError = msg
}

// refuse records a refusal of this session's enrollment no retry can mend, with reason as its last
// error, and closes the refused channel, which a `register --wait` waits on beside ready.
func (s *Session) refuse(reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastError = reason
	select {
	case <-s.refused:
	default:
		close(s.refused)
	}
}

// markLapsed is what a refused renew does: the broker no longer honours this enrollment (its lease
// lapsed, or it was revoked), so the session stops counting as enrolled at once — sign and
// sign-request answer as for any session still enrolling — and the enrollment becomes the lapsed
// id. reason becomes the session's last error, which those answers and a register reply report,
// until the next attempt replaces it. The session gets an open ready channel, which its
// re-enrollment closes. Returns the lapsed id.
func (s *Session) markLapsed(reason string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lapseLocked(reason)
	return s.lapsedID
}

// markLapsedAt is markLapsed for a refusal that speaks for ONE enrollment: the reading that
// signed the renew. It lapses the session only while that identity is still the one it has —
// same generation, same enrollment id — and otherwise changes nothing and answers false. A
// rename landing while the renew was in flight has given the session another identity, often
// one just reclaimed from a dormant record; lapsing that one on the old enrollment's refusal
// would have enrollLoop revoke it, destroying the grants the reclaim exists to keep.
func (s *Session) markLapsedAt(renewed identity, reason string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.generation != renewed.Generation || s.enrollmentID != renewed.EnrollmentID {
		return "", false
	}
	s.lapseLocked(reason)
	return s.lapsedID, true
}

// lapseLocked is markLapsed's body, for a caller already holding s.mu. An enrollment id this
// session holds becomes the lapsed one; an EMPTY one leaves the lapsed id where it is, since
// overwriting it with nothing would drop an enrollment the helper has promised to revoke and
// leave it to its lease. The confirmation the cleared id was waiting for is settled: no renew
// can confirm an enrollment this session no longer holds, so nothing waits for one.
func (s *Session) lapseLocked(reason string) {
	if s.enrollmentID != "" {
		s.lapsedID = s.enrollmentID
	}
	s.enrollmentID, s.confirmed, s.lastError = "", false, reason
	s.settleLocked()
	select {
	case <-s.ready:
		s.ready = make(chan struct{})
	default:
	}
}

// swapLapsed puts id in the lapsed slot whatever is there, and answers what it displaced ("" when
// the slot was free). Only an id that BLOCKS the session's next enroll earns that (takeLapsed).
func (s *Session) swapLapsed(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	displaced := s.lapsedID
	s.lapsedID = id
	if displaced == id {
		return ""
	}
	return displaced
}

// adoptLapsed takes id as the enrollment this session must revoke before it enrols again, but
// only when the slot is free: an id already there is one this session's own runtime holds, and
// dropping it would leave an enrollment the helper has promised to end with nothing but its
// lease. A false answer hands id back to the caller, which revokes it independently.
func (s *Session) adoptLapsed(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lapsedID != "" {
		return false
	}
	s.lapsedID = id
	return true
}

// lapsed is the session's lapsed id, "" when it has none.
func (s *Session) lapsed() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lapsedID
}

// clearLapsedIf forgets the lapsed id once its revoke is done — but only while it is still the
// one that was revoked. A rename landing under that revoke puts the enrollment BLOCKING the
// session's new runtime id in the slot (takeLapsed), and forgetting that one would leave the
// next enroll refused 409 ALREADY_ENROLLED for as long as its row lives, with nothing left to
// revoke it. Answers whether it cleared.
func (s *Session) clearLapsedIf(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lapsedID != id {
		return false
	}
	s.lapsedID = ""
	return true
}

func (s *Session) Info() SessionInfo {
	st := s.snapshot()
	return SessionInfo{PID: s.PID, RuntimeID: s.RuntimeID(), EnrollmentID: st.EnrollmentID, State: st.State, RegisteredAt: s.RegisteredAt.UTC().Format(time.RFC3339)}
}

// Record is a Session as the records file holds it: enough to re-pin the process after a helper
// restart and to revoke the enrollment it had, and, for a session the launcher named with an omp
// session id, enough to give that identity back to the same session when it comes back — the id
// and the key, as PKCS#8 DER, base64 (standard, padded), the same shape machine.json uses. A
// session with no SessionID carries no Key: its runtime id dies with the process anyway, so
// keeping the key would be exposure that buys nothing.
//
// GoneAt is when the helper last found the session's process gone (Recover) or watched it exit
// (retire): the record is dormant from then, and DormantGrace later its enrollment is revoked.
//
// EnrollmentID is the enrollment the recorded key holds, and LapsedEnrollmentID one of this
// session's runtimes that must still be revoked (a refused renew, or one a rename or a restart
// inherited). They are separate fields because a restart must tell them apart: folded into one,
// a record of a renamed session would name an enrollment its recorded key does NOT hold, and
// Recover would install it as live and never revoke it.
//
// BootID is the boot the PID and StartTicks were read on (readBootID). Both of those are counted
// from boot and both repeat after one, so only together with the boot id do they name one process
// incarnation; Recover re-pins a record only when its boot id is this boot's (Registry.SameBoot)
// and treats every other record as a process that is gone. A record written before this field
// existed has "" and is treated the same way.
type Record struct {
	PID                int        `json:"pid"`
	StartTicks         uint64     `json:"start_ticks"`
	BootID             string     `json:"boot_id,omitempty"`
	RuntimeID          string     `json:"runtime_id"`
	EnrollmentID       string     `json:"enrollment_id"`
	LapsedEnrollmentID string     `json:"lapsed_enrollment_id,omitempty"`
	SessionID          string     `json:"session_id,omitempty"`
	Key                string     `json:"key,omitempty"`
	GoneAt             *time.Time `json:"gone_at,omitempty"`
	// Projects are the session's projects (Session.projects), which the enrollment this record
	// names was made under; none for a session naming none, or a record from before the field.
	Projects []string `json:"projects,omitempty"`
}

// enrollments is every enrollment the record names that is still the helper's to end: the live
// one and the lapsed one, in that order, without the empties.
func (rec Record) enrollments() []string { return nonEmpty(rec.EnrollmentID, rec.LapsedEnrollmentID) }

// nonEmpty is ids without the empty ones, keeping their order; nil when none is left.
func nonEmpty(ids ...string) []string {
	var out []string
	for _, id := range ids {
		if id != "" {
			out = append(out, id)
		}
	}
	return out
}

// PrivateKey reads a record's signing key, nil when it has none and an error when what it has is
// not a P-256 PKCS#8 key (a records file edited or truncated): the caller then makes a fresh key,
// as it did before records carried one at all. The error is this package's own words, never the
// base64 or x509 parser's, since the key is the records file's content.
func (rec Record) PrivateKey() (*ecdsa.PrivateKey, error) {
	if rec.Key == "" {
		return nil, nil
	}
	parsed, err := decodeKeyDER(rec.Key)
	if err != nil {
		return nil, fmt.Errorf("session %s: its recorded key is not a base64 PKCS#8 key", rec.RuntimeID)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("session %s: key is not an ECDSA key", rec.RuntimeID)
	}
	return key, nil
}

// encodeKey is PrivateKey's inverse: the key as PKCS#8 DER, base64. A key that will not marshal
// is an error rather than an empty string, because a record without its key costs the session
// the continuity the record exists to keep — it enrols afresh, under a key the broker has never
// seen, and the requests nobody has answered and the grants a person gave do not come with it —
// and nothing in the file says why. The callers record the session keyless and say so
// (Registry.Save, Server.dormantRecord).
func encodeKey(key *ecdsa.PrivateKey) (string, error) {
	if key == nil {
		return "", nil
	}
	return encodeKeyDER(key)
}

// Registry is the live sessions, the dormant records of sessions that may come back, and the
// path both are saved to.
type Registry struct {
	// Log is where Save says that a record went to the file without the session's signing key,
	// the one thing it writes that it cannot simply return (the file is still written, and for
	// every other session it is whole). nil writes nowhere, as a Broker with no Log does; the
	// helper sets the one its Server logs under.
	Log    *slog.Logger
	mu     sync.Mutex
	saveMu sync.Mutex // serializes Save so the last rename is always the newest snapshot
	// closed, set by Close under saveMu, makes every later Save write nothing.
	closed bool
	path   string
	byPID  map[int]*Session
	// dormant is, by omp session id, the identity of a session whose process is gone but which
	// may come back: the key, the runtime id and the enrollment, kept until the same session id
	// registers again (reclaimDormant), or DormantGrace passes and the broker has taken the revoke
	// of every enrollment it names (Server.SweepDormant). Only a session the launcher named can be
	// here, since only its runtime id is the same after a reboot.
	dormant map[string]Record
	// ending holds the session id of each dormant record the sweep has taken (ExpiredDormant)
	// whose revokes have not all returned (EndedDormant), so a sweep meanwhile fires none of them
	// again.
	ending map[string]bool
	// parent reads a process's parent for the ancestry walks: procParent, or a test's fake.
	parent func(int) (int, error)
	// serviceBroker says whether a process is an omp service broker, envValue reads a variable
	// of a process's own environment, and pinLive pins a process and checks it is the live one
	// its start ticks name, for Signer: procServiceBroker, procEnvValue and pinLiveProcess, or a
	// test's fakes.
	serviceBroker func(int) (bool, error)
	envValue      func(pid int, name string) (string, error)
	pinLive       func(pid int, ticks uint64) (recheck func() bool, err error)
	// bootID is the boot this registry is running on, read once at construction. Every record
	// Save writes carries it, and SameBoot compares a record's against it; a test sets it
	// before the registry is shared with any goroutine.
	bootID string
	// draining is set by Drain on a registry with no sessions and cleared by Undrain, or by
	// EndDrain once that drain's bound passes: the helper is about to be restarted, and a session
	// registered now would lose its grants to the restart. drain numbers the drains that set it,
	// so a bound ends its own drain and never a later one.
	draining bool
	drain    uint64
}

func NewRegistry(path string) *Registry {
	return &Registry{path: path, byPID: map[int]*Session{}, dormant: map[string]Record{}, ending: map[string]bool{}, parent: procParent,
		serviceBroker: procServiceBroker, envValue: procEnvValue, pinLive: pinLiveProcess, bootID: readBootID()}
}

// logger is r.Log, or a logger that writes nowhere when there is none.
func (r *Registry) logger() *slog.Logger {
	if r.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return r.Log
}

// SameBoot reports whether rec was written on the boot this registry is running on, which is
// what makes its PID and StartTicks mean one process incarnation (readBootID). It is false for a
// record from another boot, for one written before records named a boot at all, and for every
// record when this boot's id could not be read: a stranger that happens to match a recorded pid
// and start-ticks pair after a reboot must never be handed the recorded key.
func (r *Registry) SameBoot(rec Record) bool {
	return r.bootID != "" && rec.BootID == r.bootID
}

// Dormant is the record kept for sessionID, if any.
func (r *Registry) Dormant(sessionID string) (Record, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.dormant[sessionID]
	return rec, ok
}

// Park keeps rec for its session id, so the same session coming back gets its identity rather
// than a new one. A record with no session id is not parked: nothing could ever claim it.
func (r *Registry) Park(rec Record) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.parkLocked(rec)
}

// parkLocked is Park's body, for a caller already holding r.mu: Retire parks the record its park
// function built in the very critical section that takes the session out of the live set.
func (r *Registry) parkLocked(rec Record) bool {
	if rec.SessionID == "" {
		return false
	}
	r.dormant[rec.SessionID] = rec
	return true
}

// takenDormant is a record ExpiredDormant took. HadKey says the take removed its key, which only a
// record's first take does.
type takenDormant struct {
	Record
	HadKey bool
}

// ExpiredDormant returns every dormant record that went dormant before cutoff and is not being
// ended already: the sessions that did not come back, whose enrollments the caller revokes. Each
// stays in the dormant set, and so in the records file, until the caller reports what it revoked
// (EndedDormant), but without its key. The identity has ended: a session coming back under its
// name gets a fresh one and revokes these enrollments before it enrols (reclaimIdentity), and a
// key nothing will sign with again is exposure that buys nothing.
func (r *Registry) ExpiredDormant(cutoff time.Time) []takenDormant {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []takenDormant
	for id, rec := range r.dormant {
		if r.ending[id] || rec.GoneAt != nil && !rec.GoneAt.Before(cutoff) {
			continue
		}
		hadKey := rec.Key != ""
		rec.Key = ""
		r.dormant[id] = rec
		r.ending[id] = true
		out = append(out, takenDormant{Record: rec, HadKey: hadKey})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SessionID < out[j].SessionID })
	return out
}

// EndedDormant settles what ExpiredDormant began for sessionID: revoked are the enrollments whose
// revoke the broker took. Each comes off the record kept for sessionID now, which is the one the
// sweep took or, if the session came back and went away again meanwhile, the one it left, whose
// lapsed id can be such an enrollment. A record left with no enrollment and no key is forgotten:
// a session coming back gets nothing from it. An enrollment whose revoke failed stays named, for
// the next sweep or a helper started again to revoke. It reports whether the dormant set changed,
// which the caller then saves.
func (r *Registry) EndedDormant(sessionID string, revoked []string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.ending, sessionID)
	rec, ok := r.dormant[sessionID]
	if !ok {
		return false
	}
	left := rec
	if slices.Contains(revoked, left.EnrollmentID) {
		left.EnrollmentID = ""
	}
	if slices.Contains(revoked, left.LapsedEnrollmentID) {
		left.LapsedEnrollmentID = ""
	}
	if left.Key == "" && left.EnrollmentID == "" && left.LapsedEnrollmentID == "" {
		delete(r.dormant, sessionID)
		return true
	}
	r.dormant[sessionID] = left
	return left.EnrollmentID != rec.EnrollmentID || left.LapsedEnrollmentID != rec.LapsedEnrollmentID
}

// claim is what ClaimName decided about one rename.
type claim struct {
	Named   bool     // the session now holds the name
	Held    *Session // another live session holds it, and nothing was changed
	Gone    bool     // this session has left the registry, and nothing was changed
	Orphans []string // dead ids the session's one lapsed slot could not hold
}

// reclaimed is the identity a session named sessionID takes: the runtime id and key it signs
// with, and the enrollments the dormant record it came from named. A fresh identity names
// neither EnrollmentID nor anything to revoke.
type reclaimed struct {
	RuntimeID string
	Key       *ecdsa.PrivateKey
	// EnrollmentID is the enrollment Key still holds at the broker, so the session takes it as
	// its own; "" for a fresh key, which must enrol before it has one.
	EnrollmentID string
	// Revoke are dead enrollments of this session's runtimes, the one that would BLOCK its
	// next enroll first (the broker's conflict is keyed on (launcher credential, runtime id),
	// so a live row under the runtime id it is about to enrol refuses it outright). The first
	// that fits becomes the session's lapsed id, which enrollLoop revokes with its
	// retry-until-gone loop before enrolling; the rest come back as orphans.
	Revoke []string
	// Blocking says Revoke[0] sits under RuntimeID itself, so the session cannot enrol at all
	// until it is gone: it takes the lapsed slot even from an id already there (takeLapsed).
	Blocking bool
}

// takeLapsed gives s as many of ids as its single lapsed slot holds — one — and answers the
// rest, which the caller ends with the bounded revoke instead.
//
// blocking says ids[0] is an enrollment under the runtime id s is ABOUT TO ENROL, which the
// broker would refuse a second row for outright (409 ALREADY_ENROLLED, its conflict keyed on
// (launcher credential, runtime id)). That one takes the slot even from an id already there,
// because only the slot's retry-until-gone loop is a precondition of the enroll; the id it
// displaces belongs to a runtime this session will never enrol again, so it blocks nothing and
// three bounded tries are enough for it.
func takeLapsed(s *Session, ids []string, blocking bool) []string {
	var orphans []string
	for i, id := range ids {
		if i == 0 && blocking {
			if displaced := s.swapLapsed(id); displaced != "" {
				orphans = append(orphans, displaced)
			}
			continue
		}
		if !s.adoptLapsed(id) {
			orphans = append(orphans, id)
		}
	}
	return orphans
}

// ClaimName gives a live session the omp session id sessionID and, with it, the identity a
// dormant record keeps for that name. Everything that decides the name's ownership happens
// under the registry mutex in ONE step: that this session is still a member, that no OTHER live
// session already holds the name, that the record kept for it is consumed, and that the
// session's identity fields are replaced (Session.rename). Split across two locks, two roots
// asking for one name could both find it free and both take it, and a record could be consumed
// by a rename that then does not happen.
//
// take turns the record — and whether there was one — into the identity the session claims; it
// runs under the mutex and must touch nothing else of the registry. The enrollment it names
// becomes the session's own: the broker's idempotent enroll answers the same key under the same
// runtime id with the row it already has, so what the session comes back to is the whole
// identity, its grants included. The enrollment the session held under its OLD name becomes its
// lapsed one, which enrollLoop revokes before enrolling the new runtime id, and the wake makes
// that happen now rather than at the next renewal.
//
// orphans are ids the record named that the session's one lapsed slot could not hold, because
// its own old enrollment is there; each belongs to a runtime this session will never enrol
// again, so none blocks anything, and the caller ends them with the bounded revoke.
//
// Held is the other live session holding the name, and then nothing is changed. Gone says this
// session has left the registry — an unregister or its exit watch retired it while the name was
// being read — so no live session took the name and the caller must not report success for one.
// Neither Named, Held nor Gone means the session took an id of its own meanwhile; the caller
// re-reads it and answers for what it now is.
func (r *Registry) ClaimName(s *Session, sessionID string, take func(rec Record, kept bool) reclaimed) claim {
	r.mu.Lock()
	if cur, member := r.byPID[s.PID]; !member || cur != s {
		r.mu.Unlock()
		return claim{Gone: true}
	}
	for _, other := range r.byPID {
		if other != s && other.SessionID() == sessionID {
			r.mu.Unlock()
			return claim{Held: other}
		}
	}
	rec, kept := r.dormant[sessionID]
	got := take(rec, kept)
	renamed := s.rename(sessionID, got.RuntimeID, got.Key, got.EnrollmentID,
		"this session has been named "+sessionID+"; enrolling it under that name")
	if !renamed {
		r.mu.Unlock()
		return claim{} // the session already has an id of its own; the caller re-reads it
	}
	if kept {
		delete(r.dormant, sessionID)
	}
	orphans := takeLapsed(s, got.Revoke, got.Blocking)
	r.mu.Unlock()
	s.wakeEnroll()
	return claim{Named: true, Orphans: orphans}
}

// Holds says whether this very session is still the registry's live one for its pid. A session
// found by a walk is a reading of a moment, and a retire — an unregister, or its exit watch —
// can land before the caller answers for it; ClaimName makes the same check inside its one
// locked step, and this is it for a caller that has no claim to make.
func (r *Registry) Holds(s *Session) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur, member := r.byPID[s.PID]
	return member && cur == s
}

func (r *Registry) Add(s *Session) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.byPID[s.PID] = s
}

// Retire takes s out of the live sessions and, when park answers a record to keep, puts that
// record in the dormant set — both in ONE critical section. Between the two a process coming
// back under the same omp session id would find neither a live owner nor a dormant record, make
// itself a new identity, and strand the old one beside it where nothing could ever reclaim it.
// park is given the session's identity read under the same mutex, so a rename cannot land
// between that reading and the record built from it.
//
// It closes s.stop, which ends the session's enroll and exit-watch goroutines, and it removes
// only that very session (a later session may hold the same pid once the pidfd is released), so
// retiring twice — an unregister followed by the exit watch firing — does nothing the second
// time, which is what the false answer says.
func (r *Registry) Retire(s *Session, park func(cur identity) (Record, bool)) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cur, ok := r.byPID[s.PID]; !ok || cur != s {
		return false
	}
	close(s.stop)
	delete(r.byPID, s.PID)
	if park == nil {
		return true
	}
	if rec, keep := park(s.identity()); keep {
		r.parkLocked(rec)
	}
	return true
}

// Remove is Retire for a caller with nothing to park: an unnamed session ending, a registration
// rolled back before it ever reached the dormant set, and a test's cleanup.
func (r *Registry) Remove(s *Session) bool { return r.Retire(s, nil) }

func (r *Registry) Get(pid int) *Session {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.byPID[pid]
}

func (r *Registry) List() []*Session {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*Session, 0, len(r.byPID))
	for _, s := range r.byPID {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	return out
}

// Root is the session pid belongs to: the one registered for pid itself or, failing that, for the
// nearest of its ancestors. nil when pid is in no session, or when a walk could not tell, which
// register treats as a new root. Sign, sign-request and unregister ask Signer instead.
func (r *Registry) Root(pid int) *Session {
	sess, _ := r.RootOrUnknown(pid)
	return sess
}

// RootOrUnknown is Root for a caller that must show pid is in no session: beside a nil session
// it answers an error when the walk from pid ended short of init (nearestAncestor: an unreadable
// parent, a loop, the hop limit), since pid may then be inside a session.
func (r *Registry) RootOrUnknown(pid int) (*Session, error) {
	r.mu.Lock()
	roots := maps.Clone(r.byPID)
	r.mu.Unlock()
	return nearestRoot(pid, roots, r.parent)
}

// nearestRoot is the session of roots rooted at pid itself or at the nearest of pid's ancestors
// (nearestAncestor's walk, with its error when the walk ends short of a root and of init). The
// nearest, never merely one: a pid inside two sessions' trees belongs to the one rooted nearer
// it, so a root above another session's — which a restart re-pins from records, or which held
// none of it when it registered — never takes that session's sign calls and requests.
func nearestRoot(pid int, roots map[int]*Session, parent func(int) (int, error)) (*Session, error) {
	if len(roots) == 0 {
		return nil, nil
	}
	at, in, err := nearestAncestor(pid, parent, func(p int) bool { _, ok := roots[p]; return ok })
	if !in {
		return nil, err
	}
	return roots[at], nil
}

// Signer is the session pid signs, sign-requests and unregisters as (Server.resolveDescendant).
// It is Root's, unless the walk from pid passes an omp service broker before it reaches a root
// (procServiceBroker), or reaches none. Such a broker is one long-lived process per project that
// runs the `bash` services of every omp session there, whichever session started it, so every
// service descends from that one session and the walk alone would hand the others' calls to it.
//
// Below a broker the caller's own RequesterVar names the process that asked for the service: the
// omp itself, which pi-envoy names at load over any inherited value, or the session root
// `agent-secrets register --exec` names before its exec (the process it started, unless the
// register joined a session rooted at another process). The caller signs as that process's
// session: Root's, from that process, so a session switch, a branch or a resumed transcript in it
// keeps the identity its other commands have. Each requester must be of this boot, live and no
// zombie, and started at the start ticks named; it is pinned while its ancestry and environment
// are read and checked again after them (pinLiveProcess). A requester already followed is not
// checked again later.
//
// A requester that itself runs under the broker is an omp started as another omp's service, which
// names itself: the value it was started with (/proc/<pid>/environ, which pi-envoy's own value in
// its process environment does not replace) names the process it was started for, and that
// process is taken in its place, with the same checks, up to maxRequesterHops processes and never
// one twice. So an omp run as a service, its own commands and its services sign as the session that
// value names: the omp it is a service of, where that omp's value reached it, or, for one `register
// --exec` started, the root of the session that register joined.
//
// A caller under a broker whose variable, or the variable a requester under the broker was started
// with, is unset or empty, malformed or names another boot's process, a process that exited or is
// another one, or a process in no registered session, gets no session and an error saying why
// (CodeServiceSession), as does one whose requesters stay under the broker past maxRequesterHops or
// name one twice, and one whose walk meets a process that names the broker's argument but whose
// executable cannot be read. A root between the caller and the broker is the nearer one and takes
// the call, as it would above any other process. nil and no error is Root's nil: pid is in no
// session, or the walk could not tell.
//
// The broker gives a service whose environment lacks the variable the broker's own value, that of
// the omp that started it. So the services of an omp whose environment lacks it, one that loads no
// pi-envoy and was not started by `register --exec`, sign as the session of the omp that started
// the broker, or are refused where that omp holds none; and those of such an omp that inherited
// another session's value sign as that other session, also where it runs its own broker.
//
// The value is the requester's claim: any process of the same user can set it, as it can stop this
// helper or run `agent-secrets enroll --helper`, and the helper does not authenticate it.
//
// The caller's pid, and so the variable read from it, is trusted only once the caller's pidfd
// still names it after the walk (Server.resolveDescendant), and the requester only while its pin
// does. Other ancestors are read by pid and not pinned, as Root's walk reads them: an ancestor
// that exits and whose pid another process takes during a walk is read as that process, both for
// a root and for the broker.
func (r *Registry) Signer(pid int) (*Session, error) {
	r.mu.Lock()
	roots := maps.Clone(r.byPID)
	r.mu.Unlock()
	sess, broker, err := r.rootOrBroker(pid, roots)
	if err != nil {
		return nil, fmt.Errorf("pid %d may run under omp's service broker, so it signs only as the session of the omp process that asked for the service, and %w", pid, err)
	}
	if broker == 0 {
		return sess, nil
	}
	under := fmt.Sprintf("pid %d runs under omp's service broker (pid %d), which runs the services of every omp session in its project, so it signs only as the session of the omp process that asked for the service, which its own %s names", pid, broker, RequesterVar)
	value, err := r.envValue(pid, RequesterVar)
	if err != nil {
		return nil, fmt.Errorf("%s; reading it failed: %w", under, err)
	}
	// what names where the value came from in each refusal: the caller's own, then the variable
	// each requester under the broker was started with.
	what := "it"
	var seen [maxRequesterHops]int
	for hop := 1; ; hop++ {
		if value == "" {
			return nil, fmt.Errorf("%s, and %s has none", under, what)
		}
		boot, requester, ticks, ok := parseRequester(value)
		if !ok {
			return nil, fmt.Errorf("%s, and %s, %q, is not <boot id>:<pid>:<start ticks>", under, what, value)
		}
		if r.bootID == "" || boot != r.bootID {
			return nil, fmt.Errorf("%s, and %s names a process of another boot (%s), or this boot's id cannot be read", under, what, boot)
		}
		if slices.Contains(seen[:hop-1], requester) {
			return nil, fmt.Errorf("%s, and %s names pid %d again, a process already on the way", under, what, requester)
		}
		seen[hop-1] = requester
		recheck, err := r.pinLive(requester, ticks)
		if err != nil {
			return nil, fmt.Errorf("%s, and the process %s names (pid %d) is gone: %w", under, what, requester, err)
		}
		session, itsBroker, walkErr := r.rootOrBroker(requester, roots)
		var next string
		var readErr error
		if walkErr == nil && itsBroker != 0 {
			next, readErr = r.envValue(requester, RequesterVar)
		}
		if !recheck() {
			return nil, fmt.Errorf("%s, and the process %s names (pid %d) exited while its session was read", under, what, requester)
		}
		switch {
		case walkErr != nil:
			return nil, fmt.Errorf("%s, and for the process %s names (pid %d) %w", under, what, requester, walkErr)
		case itsBroker == 0 && session == nil:
			return nil, fmt.Errorf("%s, and the process %s names (pid %d) is in no session registered with this helper", under, what, requester)
		case itsBroker == 0:
			return session, nil
		case readErr != nil:
			return nil, fmt.Errorf("%s, and the process %s names (pid %d) itself runs under omp's service broker (pid %d), and reading the %s it was started with failed: %w", under, what, requester, itsBroker, RequesterVar, readErr)
		case hop == maxRequesterHops:
			return nil, fmt.Errorf("%s, and the processes it leads to still run under omp's service broker after %d of them", under, maxRequesterHops)
		}
		value = next
		what = fmt.Sprintf("the %s that pid %d, itself under the broker, was started with", RequesterVar, requester)
	}
}

// maxRequesterHops bounds how many requesters Signer follows below a broker: the caller's own,
// and each one under the broker whose start names the next (an omp run as another omp's service).
const maxRequesterHops = 4

// rootOrBroker walks from pid, pid itself first, to the nearest process that is a registered
// root of roots or an omp service broker: the root's session, or the broker's pid, or neither
// where the walk reaches init first or cannot tell (as nearestRoot). err says only that whether a
// process on the way is the broker cannot be read.
func (r *Registry) rootOrBroker(pid int, roots map[int]*Session) (sess *Session, broker int, err error) {
	var unreadable error
	at, found, _ := nearestAncestor(pid, r.parent, func(p int) bool {
		if _, ok := roots[p]; ok {
			return true
		}
		isBroker, err := r.serviceBroker(p)
		if err != nil {
			unreadable = err
			return true
		}
		return isBroker
	})
	switch {
	case !found:
		return nil, 0, nil
	case unreadable != nil:
		return nil, 0, fmt.Errorf("whether pid %d is that broker cannot be read: %w", at, unreadable)
	case roots[at] != nil:
		return roots[at], 0, nil
	}
	return nil, at, nil
}

// admission is what AdmitRoot decided about one registration.
type admission struct {
	// Session is the session the pid belongs to now: the newly inserted one when Won, else the
	// one it turned out to be inside already, the live holder of the name when Held, or a live
	// session whose root descends from pid when Covers.
	Session *Session
	Won     bool // build's session was inserted; it is the pid's root from now on
	Held    bool // another live session already holds sessionID, and nothing was changed
	// Covers: a live session's root descends from pid, so a session rooted at pid would hold
	// that session's processes too; nothing was changed.
	Covers bool
	// Draining: the registry is about to be restarted and took nothing.
	Draining bool
	// Unidentified: commit refused the registration, and nothing was changed.
	Unidentified bool
	Err          error // build's error; nothing was changed
	// Record and Took are the dormant record the new session was built from, for a caller's
	// log line. Nothing has to be put back: a registration that does not commit consumes it.
	Record Record
	Took   bool
}

// AdmitRoot makes pid a session root, deciding the whole registration under the registry mutex
// in ONE step: that the registry is not draining, that pid is inside no live session already,
// that no live session's root is inside pid's tree, that no live session holds sessionID, that
// the peer still names pid, that the dormant record kept for sessionID is consumed, and that the
// new session is inserted. Each of those split into its own lock is a race a registration can
// lose: two roots both finding a name free and both taking it, two registrations for one
// unregistered pid both winning, or a record consumed by a registration that then does not
// happen.
//
// build turns the dormant record — and whether there was one — into the session to insert. It
// runs under the mutex and must touch nothing else of the registry. Its error is returned
// unchanged with nothing consumed and nothing inserted, so a key that will not generate costs
// the session nothing it could have kept.
//
// commit is the caller's last word before the session becomes visible: register re-reads the
// peer's pid there, since the ancestry walk above and the build both ran while the kernel could
// have reused the pid number (Peer's doc comment). It is the LAST thing done before the insert,
// under the same lock, so a refused registration is never published at all — never found by
// another request, and never written to the records file by a Save running beside it, which a
// rollback after the fact cannot promise.
func (r *Registry) AdmitRoot(pid int, sessionID string, build func(rec Record, kept bool) (*Session, error), commit func() bool) admission {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.draining {
		return admission{Draining: true}
	}
	if s, _ := nearestRoot(pid, r.byPID, r.parent); s != nil {
		// This walk is as much the kernel's to invalidate as the one before the insert:
		// the pid may have been reused since the caller's own Root walk, and the session
		// found is then a STRANGER's, which must not be handed the name — or the dormant
		// identity — this registration asked for.
		if commit != nil && !commit() {
			return admission{Unidentified: true}
		}
		return admission{Session: s}
	}
	// A root above a live session's root would hold that session's processes in its own tree:
	// named from outside both (a register from another window of the tmux server above them,
	// say), it would take the processes of a session that is not its caller's. A walk from a
	// live root that cannot be read (one that exited and is not yet retired) does not refuse:
	// the lookup's nearest-root rule already keeps that session's processes its own.
	for _, s := range r.byPID {
		if below, _ := descendsFrom(s.PID, pid, r.parent); below {
			return admission{Session: s, Covers: true}
		}
	}
	if sessionID != "" {
		for _, s := range r.byPID {
			if s.SessionID() == sessionID {
				return admission{Session: s, Held: true}
			}
		}
	}
	var rec Record
	kept := false
	if sessionID != "" {
		rec, kept = r.dormant[sessionID]
	}
	sess, err := build(rec, kept)
	if err != nil {
		return admission{Err: err}
	}
	if commit != nil && !commit() {
		return admission{Unidentified: true}
	}
	if kept {
		delete(r.dormant, sessionID)
	}
	r.byPID[sess.PID] = sess
	return admission{Session: sess, Won: true, Record: rec, Took: kept}
}

// Drain returns the live sessions and, only when there are none, marks the registry draining,
// atomically with the check, so no session can register between an empty answer and the
// restart it licenses. It also returns the token of the drain it started, which EndDrain takes,
// and 0 when it found sessions and started none.
func (r *Registry) Drain() (live []*Session, drain uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	live = make([]*Session, 0, len(r.byPID))
	for _, s := range r.byPID {
		live = append(live, s)
	}
	if len(live) == 0 {
		r.drain++
		r.draining = true
		return live, r.drain
	}
	return live, 0
}

// Undrain clears what Drain set, for a restart that did not happen.
func (r *Registry) Undrain() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.draining = false
}

// EndDrain clears what the drain whose token is drain set, when that drain is the one still
// holding the registry, and reports whether it did: false once it was undrained, ended already,
// or followed by another drain, whose own bound ends it.
func (r *Registry) EndDrain(drain uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.draining || r.drain != drain {
		return false
	}
	r.draining = false
	return true
}

// Draining reports whether Drain has marked the registry draining.
func (r *Registry) Draining() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.draining
}

// record is the record one reading of a live session's identity belongs in: the pid, start ticks
// and boot id that together name the process incarnation a restart may re-pin (SameBoot), the
// identity's runtime id, session id and both enrollment ids, and its key — the key only for a
// named session, since an unnamed one's runtime id dies with its process and keeping the key
// would be exposure that buys nothing. Save writes it for every live session and retire's park
// function builds the dormant record from it (Server.dormantRecord, which adds GoneAt), so a
// record a restart re-pins and one a returning session reclaims carry the same fields.
//
// The caller passes one identity() reading, taken under whichever lock it holds: a record must
// not pair one generation's runtime id with another's key, nor this moment's live enrollment
// with another's lapsed one.
//
// The error is a key that would not marshal — which a P-256 key generated by proof.NewKey
// never is, so this is the path nobody expects rather than one anybody plans for. The record
// comes back anyway, keyless: everything else in it still re-pins the process and still names
// the enrollments the helper must end, and dropping the whole record would cost more than the
// key does. What the key costs is the session's continuity, so the caller logs the error
// rather than dropping it.
func (r *Registry) record(s *Session, cur identity) (Record, error) {
	rec := Record{PID: s.PID, StartTicks: s.StartTicks, BootID: r.bootID, RuntimeID: cur.RuntimeID,
		EnrollmentID: cur.EnrollmentID, LapsedEnrollmentID: cur.LapsedID, SessionID: cur.SessionID, Projects: cur.Projects}
	if cur.SessionID == "" {
		return rec, nil
	}
	key, err := encodeKey(cur.Key)
	rec.Key = key
	if err != nil {
		return rec, fmt.Errorf("session %s: key: %w", cur.RuntimeID, err)
	}
	return rec, nil
}

// Save writes every live session's record and every dormant one, atomically, 0600 in a directory
// it makes 0700: a record of a named session holds that session's signing key, so nothing but
// this user may read the file or list the directory. After Close it writes nothing. A write that
// fails is an error naming the file as RecordsNamed.
//
// Live and dormant are snapshotted under ONE registry lock. Read in two, a retire landing
// between them would put the same session in the file twice — live and dormant at once, so a
// restart would re-pin it AND keep a record the sweep later revokes the live session's own
// enrollment from — and a registration landing between them would write neither.
//
// A session whose key will not marshal is written without one and logged, outside the lock and
// before the file is written, so the journal says which session lost its continuity and why.
// It is not returned: the file is still this registry's whole state, and the other sessions'
// records are whole.
func (r *Registry) Save() error {
	r.saveMu.Lock()
	defer r.saveMu.Unlock()
	if r.closed {
		return nil
	}
	r.mu.Lock()
	recs := make([]Record, 0, len(r.byPID)+len(r.dormant))
	var keyErrs []error
	for _, s := range r.byPID {
		// One reading of the identity, so a record cannot pair one generation's runtime id
		// with another's key, nor this moment's live enrollment with another's lapsed one.
		rec, err := r.record(s, s.identity())
		if err != nil {
			keyErrs = append(keyErrs, err)
		}
		recs = append(recs, rec)
	}
	for _, rec := range r.dormant {
		recs = append(recs, rec)
	}
	r.mu.Unlock()
	for _, err := range keyErrs {
		r.logger().Error("this session's signing key could not be recorded; it is recorded without one, so if its process goes away it enrols afresh and the requests and grants of the enrollment it holds do not come back with it",
			"error", err)
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].RuntimeID < recs[j].RuntimeID })
	data, err := json.MarshalIndent(recs, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileOwnerOnly(r.path, data); err != nil {
		return fileError("write", RecordsNamed, err)
	}
	return nil
}

// LoadDormant takes the dormant records out of recs and keeps them, so a session that comes back
// after this helper restarted finds its identity where a session that came back after a process
// restart does. Recover calls it with what LoadRecords read.
func (r *Registry) LoadDormant(recs []Record) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rec := range recs {
		if rec.SessionID != "" && rec.GoneAt != nil {
			r.dormant[rec.SessionID] = rec
		}
	}
}

// Close waits for a Save in progress, then makes every later Save write nothing, so a caller can
// remove the directory the records live in while a registration, a retire or an enrollment is
// still finishing: Serve returning does not wait for those, and each saves the records after the
// registry has changed. A test's cleanup calls it; the helper never does, since a session retired
// while the helper stops must still be recorded.
func (r *Registry) Close() {
	r.saveMu.Lock()
	defer r.saveMu.Unlock()
	r.closed = true
}

// LoadRecords reads what Save wrote; no file means no sessions. An error names the file as
// RecordsNamed, and holds neither path nor the decoder's words about the file's content (a time
// error quotes the value it could not read).
func LoadRecords(path string) ([]Record, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fileError("read", RecordsNamed, err)
	}
	var recs []Record
	if err := json.Unmarshal(data, &recs); err != nil {
		return nil, fmt.Errorf("%s do not read as a JSON list of session records", RecordsNamed)
	}
	return recs, nil
}
