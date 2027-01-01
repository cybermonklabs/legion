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

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
)

const RecordsNamed = "the session records AGENT_SECRETS_STATE_FILE names (default sessions.json beside the machine file)"

type Session struct {
	PID          int
	StartTicks   uint64
	RegisteredAt time.Time
	projects     []string

	mu             sync.Mutex
	runtimeID      string
	sessionID      string
	key            *ecdsa.PrivateKey
	thumbprint     string
	generation     uint64
	enrollmentID   string
	confirmed      bool
	confirmSettled chan struct{}
	lapsedID       string
	lastError      string
	ready          chan struct{}
	refused        chan struct{}
	stop           chan struct{}
	wake           chan struct{}
	peer           *Peer
}

type identity struct {
	RuntimeID    string
	SessionID    string
	Key          *ecdsa.PrivateKey
	Thumbprint   string
	Generation   uint64
	EnrollmentID string
	Confirmed    bool
	LapsedID     string
	Projects     []string
}

func (s *Session) identity() identity {
	s.mu.Lock()
	defer s.mu.Unlock()
	return identity{RuntimeID: s.runtimeID, SessionID: s.sessionID, Key: s.key, Thumbprint: s.thumbprint,
		Generation: s.generation, EnrollmentID: s.enrollmentID, Confirmed: s.confirmed, LapsedID: s.lapsedID, Projects: s.projects}
}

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

func (s *Session) RuntimeID() string { return s.identity().RuntimeID }
func (s *Session) SessionID() string { return s.identity().SessionID }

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

// rename names the session sessionID, as got gives it: its runtime id, the key it signs with
// where got has one, the enrollment that key already holds, and the enrollments to revoke before
// it enrolls under the name (takeLapsedLocked). It does all of this in one critical section, so
// no reader of the session's identity sees the new name without the enrollment it must revoke
// first: an enroll attempt tells a rename by the generation alone. It returns the ids that found
// no slot, for the caller to revoke, and reports false, changing nothing, for a session that has
// a name already.
func (s *Session) rename(sessionID, reason string, got reclaimed) ([]string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessionID != "" {
		return nil, false
	}
	enrollmentID := got.EnrollmentID
	s.sessionID, s.runtimeID, s.generation = sessionID, got.RuntimeID, s.generation+1
	if got.Key != nil {
		tp, err := proof.Thumbprint(&got.Key.PublicKey)
		if err != nil {
			enrollmentID = ""
		} else {
			s.key, s.thumbprint = got.Key, tp
		}
	}
	s.lapseLocked(reason)
	select {
	case <-s.refused:
		s.refused = make(chan struct{})
	default:
	}
	if enrollmentID != "" {
		s.inheritLocked(enrollmentID)
	}
	return s.takeLapsedLocked(got.Revoke, got.Blocking), true
}

func (s *Session) wakeEnroll() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Session) wakeCh() <-chan struct{} { return s.wake }

func SessionRuntimeID(sessionID string) string { return "session-" + sessionID }

type enrollmentState struct {
	EnrollmentID string
	State        string
	LastError    string
}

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

func (s *Session) settleLocked() {
	select {
	case <-s.confirmSettled:
	default:
		close(s.confirmSettled)
	}
}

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

func (s *Session) retired() bool {
	select {
	case <-s.stop:
		return true
	default:
		return false
	}
}

func (s *Session) settleConfirm(id string, generation uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.generation == generation && s.enrollmentID == id {
		s.settleLocked()
	}
}

func (s *Session) readyCh() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ready
}

func (s *Session) refusedCh() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refused
}

func (s *Session) setError(msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastError = msg
}

// refuseAt ends the session's enrolling under its identity at generation, the identity the broker
// refused for good, with reason as its last error, where the session is still at generation; it
// reports whether it did. A session renamed since (Session.rename) asked under its old identity:
// the refusal answers that one, so the session keeps what the rename gave it, as setEnrolledAt
// keeps no enrollment that arrives for an old identity. A session named after its refusal
// enrolls under its new name (awaitRename), as Session.rename opens a new refused channel. A
// refused session keeps no enrollment id, so it signs nothing under one it came back holding,
// which the broker no longer honoured when it was refused.
func (s *Session) refuseAt(reason string, generation uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.generation != generation {
		return false
	}
	s.lastError = reason
	s.enrollmentID, s.confirmed = "", false
	s.settleLocked()
	select {
	case <-s.refused:
	default:
		close(s.refused)
	}
	return true
}

func (s *Session) markLapsed(reason string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lapseLocked(reason)
	return s.lapsedID
}

func (s *Session) markLapsedAt(renewed identity, reason string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.generation != renewed.Generation || s.enrollmentID != renewed.EnrollmentID {
		return "", false
	}
	s.lapseLocked(reason)
	return s.lapsedID, true
}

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

func (s *Session) swapLapsedLocked(id string) string {
	displaced := s.lapsedID
	s.lapsedID = id
	if displaced == id {
		return ""
	}
	return displaced
}

func (s *Session) adoptLapsed(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.adoptLapsedLocked(id)
}

func (s *Session) adoptLapsedLocked(id string) bool {
	if s.lapsedID != "" {
		return false
	}
	s.lapsedID = id
	return true
}

func (s *Session) lapsed() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lapsedID
}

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

func (rec Record) enrollments() []string { return nonEmpty(rec.EnrollmentID, rec.LapsedEnrollmentID) }

func nonEmpty(ids ...string) []string {
	var out []string
	for _, id := range ids {
		if id != "" {
			out = append(out, id)
		}
	}
	return out
}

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

func encodeKey(key *ecdsa.PrivateKey) (string, error) {
	if key == nil {
		return "", nil
	}
	return encodeKeyDER(key)
}

type Registry struct {
	Log           *slog.Logger
	mu            sync.Mutex
	saveMu        sync.Mutex
	closed        bool
	path          string
	byPID         map[int]*Session
	dormant       map[string]Record
	ending        map[string]bool
	parent        func(int) (int, error)
	serviceBroker func(int) (bool, error)
	envValue      func(pid int, name string) (string, error)
	pinLive       func(pid int, ticks uint64) (recheck func() bool, err error)
	bootID        string
	draining      bool
	drain         uint64
}

func NewRegistry(path string) *Registry {
	return &Registry{path: path, byPID: map[int]*Session{}, dormant: map[string]Record{}, ending: map[string]bool{}, parent: procParent,
		serviceBroker: procServiceBroker, envValue: procEnvValue, pinLive: pinLiveProcess, bootID: readBootID()}
}

func (r *Registry) logger() *slog.Logger {
	if r.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return r.Log
}

func (r *Registry) SameBoot(rec Record) bool {
	return r.bootID != "" && rec.BootID == r.bootID
}

func (r *Registry) Dormant(sessionID string) (Record, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.dormant[sessionID]
	return rec, ok
}

func (r *Registry) Park(rec Record) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.parkLocked(rec)
}

func (r *Registry) parkLocked(rec Record) bool {
	if rec.SessionID == "" {
		return false
	}
	r.dormant[rec.SessionID] = rec
	return true
}

type takenDormant struct {
	Record
	HadKey bool
}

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

type claim struct {
	Named   bool
	Held    *Session
	Gone    bool
	Orphans []string
}

type reclaimed struct {
	RuntimeID    string
	Key          *ecdsa.PrivateKey
	EnrollmentID string
	Revoke       []string
	Blocking     bool
}

// takeLapsed is takeLapsedLocked for a session whose lock the caller does not hold: a session
// no enroll loop runs for yet, as a register or Recover builds one.
func takeLapsed(s *Session, ids []string, blocking bool) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.takeLapsedLocked(ids, blocking)
}

// takeLapsedLocked takes ids as enrollments the session revokes before it enrolls, and returns
// those that found no slot, for the caller to revoke. Where blocking, the first id takes the slot
// and displaces what it held; each other id takes the slot only if it is empty.
func (s *Session) takeLapsedLocked(ids []string, blocking bool) []string {
	var orphans []string
	for i, id := range ids {
		if i == 0 && blocking {
			if displaced := s.swapLapsedLocked(id); displaced != "" {
				orphans = append(orphans, displaced)
			}
			continue
		}
		if !s.adoptLapsedLocked(id) {
			orphans = append(orphans, id)
		}
	}
	return orphans
}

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
	orphans, renamed := s.rename(sessionID, "this session has been named "+sessionID+"; enrolling it under that name", got)
	if !renamed {
		r.mu.Unlock()
		return claim{}
	}
	if kept {
		delete(r.dormant, sessionID)
	}
	r.mu.Unlock()
	s.wakeEnroll()
	return claim{Named: true, Orphans: orphans}
}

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

// RootOrUnknown is the session pid belongs to by ancestry alone: the one registered for pid itself
// or, failing that, for the nearest of its ancestors. nil when pid is in no session, and nil with
// an error when a walk could not tell. Every op asks Signer, which knows omp's service broker;
// sign-launcher asks this beside it, for the error.
func (r *Registry) RootOrUnknown(pid int) (*Session, error) {
	r.mu.Lock()
	roots := maps.Clone(r.byPID)
	r.mu.Unlock()
	return nearestRoot(pid, roots, r.parent)
}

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

// Signer is the session pid signs, sign-requests and unregisters as (Server.resolveDescendant), and
// the one a register from pid joins. sign-launcher refuses a pid it names a session or an error for.
// It is RootOrUnknown's, unless the walk from pid passes an omp service broker before it reaches a root
// (procServiceBroker), or reaches none. Such a broker is one long-lived process per project or per
// user that runs the `bash` services of every omp session there, whichever session started it, so
// every service descends from that one session and the walk alone would hand the others' calls to it.
//
// Below a broker the caller's own RequesterVar names the process that asked for the service: the
// omp itself, which pi-envoy names at load over any inherited value, or the session root
// `agent-secrets register --exec` names before its exec (the process it started, unless the
// register joined a session rooted at another process). The caller signs as that process's
// session: RootOrUnknown's, from that process, so a session switch, a branch or a resumed transcript in it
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
// the call, as it would above any other process. nil and no error: pid is in no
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
// does. Other ancestors are read by pid and not pinned, as RootOrUnknown's walk reads them: an ancestor
// that exits and whose pid another process takes during a walk is read as that process, both for
// a root and for the broker.
//
// service is true for a caller under a broker, with a session and with an error: its session's
// root need not be above it, and only the value it was started with leads to that session.
func (r *Registry) Signer(pid int) (sess *Session, service bool, err error) {
	r.mu.Lock()
	roots := maps.Clone(r.byPID)
	r.mu.Unlock()
	return r.signer(pid, roots)
}

func (r *Registry) signer(pid int, roots map[int]*Session) (sess *Session, service bool, err error) {
	sess, broker, err := r.rootOrBroker(pid, roots)
	if err != nil {
		return nil, true, fmt.Errorf("pid %d may run under omp's service broker, so it signs only as the session of the omp process that asked for the service, and %w", pid, err)
	}
	if broker == 0 {
		return sess, false, nil
	}
	sess, err = r.requesterSession(pid, broker, roots)
	return sess, true, err
}

func (r *Registry) requesterSession(pid, broker int, roots map[int]*Session) (*Session, error) {
	under := fmt.Sprintf("pid %d runs under omp's service broker (pid %d), which runs the services of several omp sessions, so it signs only as the session of the omp process that asked for the service, which its own %s names", pid, broker, RequesterVar)
	value, err := r.envValue(pid, RequesterVar)
	if err != nil {
		return nil, fmt.Errorf("%s; reading it failed: %w", under, err)
	}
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

const maxRequesterHops = 4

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

type admission struct {
	Session      *Session
	Won          bool
	Held         bool
	Covers       bool
	Draining     bool
	Unidentified bool
	Service      bool
	Refused      error
	Err          error
	Record       Record
	Took         bool
}

func (r *Registry) AdmitRoot(pid int, sessionID string, build func(rec Record, kept bool) (*Session, error), commit func() bool) admission {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.draining {
		return admission{Draining: true}
	}
	s, service, refused := r.signer(pid, r.byPID)
	if refused != nil {
		return admission{Service: service, Refused: refused}
	}
	if s != nil {
		if commit != nil && !commit() {
			return admission{Unidentified: true}
		}
		return admission{Session: s, Service: service}
	}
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

func (r *Registry) Undrain() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.draining = false
}

func (r *Registry) EndDrain(drain uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.draining || r.drain != drain {
		return false
	}
	r.draining = false
	return true
}

func (r *Registry) Draining() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.draining
}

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

func (r *Registry) LoadDormant(recs []Record) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rec := range recs {
		if rec.SessionID != "" && rec.GoneAt != nil {
			r.dormant[rec.SessionID] = rec
		}
	}
}

func (r *Registry) Close() {
	r.saveMu.Lock()
	defer r.saveMu.Unlock()
	r.closed = true
}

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
