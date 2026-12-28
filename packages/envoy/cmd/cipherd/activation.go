package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

const (
	replicaBeat    = 5 * time.Second
	replicaLiveFor = 3 * replicaBeat
	// replicaEndFor bounds the tries to delete this process's row, and replicaStopTimeout the whole
	// of what the row costs a stop: a write in progress, and then those tries.
	replicaEndFor      = 10 * time.Second
	replicaStopTimeout = replicaBeat + replicaEndFor
)

const activationWaitMessage = "broker: waiting for an activation of this process's profile generation to commit; it serves nobody until then"

const policyAdoptFailedMessage = "broker: switching to the prepared policy the committed head names failed; the next beat tries again"

const replicaKeptMessage = "broker: this process stops while a handler of it still runs, so it leaves its policy_replicas row; the row blocks an activation until the next process of this pod finds this one's lock free"

const replicaExitedMessage = "broker: a process of this pod left its policy_replicas row and has exited; the row is taken off"

const replicaUnprovedMessage = "broker: a process of this pod left its policy_replicas row, and nothing proves that it has exited; the row blocks an activation"

const processLockLostMessage = "broker: this process no longer holds its lock in BROKER_PROCESS_LOCK_DIR; its policy_replicas row names none from here on, so nothing can prove its exit"

const replicaMissingMessage = "broker: this process's policy_replicas row is gone while it runs; it takes no request until it has registered again"

const replicaRejoinedMessage = "broker: this process has registered its policy_replicas row again, and takes requests"

var errHeadBeyond = errors.New("the committed policy head is of a profile generation, profile file or configuration this process cannot reach, and a process of it serves at this address")

// policyIdentity is what the committed head certifies of a policy beside its snapshot.
type policyIdentity struct {
	generation          int64
	file, configuration string
}

func headIdentity(head policyrev.Head) policyIdentity {
	return policyIdentity{head.ProfileGeneration, head.ProfileFileDigest, head.ConfigurationDigest}
}

func (p policyIdentity) of(head policyrev.Head) bool {
	return head.Exactly(p.generation, p.file, p.configuration)
}

func (p policyIdentity) String() string {
	return fmt.Sprintf("generation=%d file=%s configuration=%s", p.generation, p.file, p.configuration)
}

// givenIdentity identifies a policy this process is given, before a head says at which descriptor
// version: converts is whether its profiles file converts the store, and configurations holds the
// digest of its configuration at each version, by version.
type givenIdentity struct {
	generation     int64
	file           string
	converts       bool
	configurations [policy.DescriptorVersion + 1]string
}

func newGivenIdentity(profiles policy.Profiles, configuration policy.Configuration) (givenIdentity, error) {
	given := givenIdentity{generation: profiles.Generation(), file: profiles.FileDigest(), converts: profiles.ConvertsPolicy()}
	for version := 1; version <= policy.DescriptorVersion; version++ {
		_, digest, err := configuration.DescriptorOf(version)
		if err != nil {
			return givenIdentity{}, err
		}
		given.configurations[version] = digest
	}
	return given, nil
}

// at is what a revision of this policy certifies where it is head, or is committed over head
// (policy.DescriptorVersionOver, by which a load takes the version too).
func (g givenIdentity) at(head policyrev.Head) policyIdentity {
	return policyIdentity{g.generation, g.file, g.configurations[policy.DescriptorVersionOver(head, g.generation, g.converts)]}
}

func (g givenIdentity) of(head policyrev.Head) bool { return g.at(head).of(head) }

type replicaStore interface {
	RegisterPolicyReplica(ctx context.Context, r store.PolicyReplica) (policyrev.Head, error)
	BeatPolicyReplica(ctx context.Context, r store.PolicyReplica) error
	WithdrawPolicyCandidacy(ctx context.Context, process string) error
	EndPolicyReplica(ctx context.Context, process string) error
	RetireExitedReplica(ctx context.Context, r store.PolicyReplica) (bool, error)
	PolicyIdentity(ctx context.Context) (policyrev.Head, error)
	ServingSuccessor(ctx context.Context, serves string, head policyrev.Head) (bool, error)
	PolicyAddresses(ctx context.Context) ([]store.PolicyAddress, error)
}

// servedPolicy is the part of *policy.Current the replica and the activation runner use.
type servedPolicy interface {
	Get() *policy.Set
	Activated() <-chan struct{}
	PreparedCandidate() (policyrev.Candidate, time.Time, bool)
	CandidateIdentity() (policyrev.Candidate, time.Time, bool)
	CandidateRequest(request policyrev.ActivationRequest) (policyrev.Candidate, error)
	Prepared(head policyrev.Head) bool
	SelectPrepared(ctx context.Context, head policyrev.Head) (bool, error)
	SeekHead() bool
}

type policyReplica struct {
	store   replicaStore
	serving context.Context
	// policy, requests and candidateReady are set before Current.Activate announces this process.
	// requests is nil where the deployment names no activation request file, and candidateReady
	// where nothing beside the candidate's own load has to be ready for this process to serve it.
	policy         servedPolicy
	requests       *activationRequests
	candidateReady func() bool
	// followed runs after each look at the head, so what this process sets by its live generation
	// follows a switch, whichever caller made it. nil sets nothing.
	followed func()
	// beat is the interval of the beats and of the looks at the head, and retry the pause before a
	// write that must land is tried again. A test shortens both.
	beat, retry time.Duration
	woken       chan struct{}
	writes      sync.Mutex
	row         store.PolicyReplica
	live        bool
	ended       bool
	beating     sync.Once
	beats       sync.WaitGroup
	beyond      atomic.Bool
	// switchFailed is whether the last switch to the candidate failed: this process then refuses
	// every decision under the new head, though it still holds the candidate.
	switchFailed atomic.Bool
	// lock proves the exit of this process to the next one of its pod, and is nil where the
	// deployment sets no BROKER_PROCESS_LOCK_DIR. unproved is the silent rows of this pod that
	// retireExited has logged and left.
	lock     *processLock
	unproved map[string]bool
	// answering is whether a handler of this process outlasted its stop.
	answering atomic.Bool
	// admission is held for writing while this process has no row and is not known to be allowed one
	// (rejoin): whatever would have it decide waits in mayServe. refuse ends the process where it may
	// not have one, and does not return outside a test.
	admission sync.RWMutex
	refuse    func(error)
}

func newPolicyReplica(st replicaStore, serves string) *policyReplica {
	return &policyReplica{store: st, beat: replicaBeat, retry: time.Second, woken: make(chan struct{}, 1), refuse: fatal,
		row: store.PolicyReplica{Process: uuid.NewString(), Pod: os.Getenv("HOSTNAME"), Serves: serves, LiveFor: replicaLiveFor}}
}

// hold puts lock in the row. It runs before Announce: a row must never name a lock that is not held.
func (r *policyReplica) hold(lock *processLock) {
	r.lock, r.row.ExitLock = lock, lock.file
}

// mayServe returns once this process may take a request: at once, except while rejoin runs, and it then
// answers true. What was decided before it waited may be of a policy that was activated meanwhile.
func (r *policyReplica) mayServe() (waited bool) {
	if r.admission.TryRLock() {
		r.admission.RUnlock()
		return false
	}
	r.admission.RLock()
	defer r.admission.RUnlock()
	return true
}

// admitting is next, given each request once this process may take it.
func (r *policyReplica) admitting(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mayServe()
		next.ServeHTTP(w, req)
	})
}

func servingAddress(publicURL string) (string, error) {
	u, err := url.Parse(publicURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("broker: BROKER_PUBLIC_URL names no scheme and host to record this process's address by")
	}
	scheme, host, port := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname()), u.Port()
	if scheme == "https" && port == "443" || scheme == "http" && port == "80" {
		port = ""
	}
	if port != "" {
		return scheme + "://" + net.JoinHostPort(host, port), nil
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return scheme + "://" + host, nil
}

// activated reports whether this process publishes a committed policy. Until then its row holds
// what Announce offered, which a beat must not replace: Withdraw takes that offer back.
func (r *policyReplica) activated() bool {
	if r.policy == nil {
		return false
	}
	select {
	case <-r.policy.Activated():
		return true
	default:
		return false
	}
}

// observe puts in the row what this process holds now. It reads the candidate before the served
// policy: a switch publishes the new policy and then clears the candidate, so the other order can
// pair the old policy with no candidate, a row the database refuses once the head has moved. A
// candidate this process could not serve yet (candidateReady) is not offered.
func (r *policyReplica) observe() {
	if !r.activated() {
		return
	}
	candidate, at, _ := r.policy.CandidateIdentity()
	if r.candidateReady != nil && !r.candidateReady() {
		candidate, at = policyrev.Candidate{}, time.Time{}
	}
	head := r.policy.Get().Head
	r.row.ProfileGeneration, r.row.ProfileFileDigest, r.row.ConfigurationDigest, r.row.SnapshotDigest =
		head.ProfileGeneration, head.ProfileFileDigest, head.ConfigurationDigest, head.SnapshotDigest
	writePrepared(&r.row, candidate, at)
}

func writePrepared(row *store.PolicyReplica, candidate policyrev.Candidate, at time.Time) {
	row.PreparedGeneration, row.PreparedProfileFileDigest, row.PreparedConfigurationDigest, row.PreparedSnapshotDigest, row.PreparedAt =
		candidate.ProfileGeneration, candidate.ProfileFileDigest, candidate.ConfigurationDigest, candidate.SnapshotDigest, at
}

// write writes this process's row. A caller that has ended writes nothing. A write that has begun
// is not cut short: the database can run a statement whose client has left, and a registration that
// lands after the stop's delete brings the row back for good, so the stop waits for the one write
// in progress on the writes lock instead.
func (r *policyReplica) write(ctx context.Context, announce bool, change func(*store.PolicyReplica)) (store.PolicyReplica, error) {
	r.writes.Lock()
	defer r.writes.Unlock()
	if err := ctx.Err(); err != nil {
		return r.row, err
	}
	r.observe()
	if r.row.ExitLock != "" && r.lock.lost() {
		slog.Error(processLockLostMessage, "process", r.row.Process, "lock", r.lock.path)
		r.row.ExitLock = ""
	}
	change(&r.row)
	if !r.live && (!announce || r.ended) {
		return r.row, nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), replicaBeat)
	defer cancel()
	if r.live {
		err := r.store.BeatPolicyReplica(ctx, r.row)
		if errors.Is(err, store.ErrReplicaMissing) {
			err = r.rejoin(ctx)
		}
		return r.row, err
	}
	return r.row, r.register(ctx)
}

// rejoin registers this process again, whose row is gone though it runs: deleted, or not in a backup
// that was restored. An activation that has committed since counted nothing of this process, so it
// passes the checks of a start again, in the same transaction, and takes no request before it has:
// requests, proxied calls and answers to the hub wait. A start may prepare a policy above the head and
// wait for its activation, but this process serves already, so the head must be exactly a policy it
// holds: a backup from before the last activation ends it. A request that was let in before goes
// on. A check that refuses the process ends it, as it ends a start. A database that does not answer has
// refused nothing, so the registration is tried again until ctx, which bounds a write, ends, and only
// then ends the process. The row stays then, if a try wrote one: this process has served and requests of
// it may still run, so only its clean stop, or its free lock once it has exited, proves its end. A beat
// that fails otherwise never comes here, since it says nothing of the row. The caller holds writes.
func (r *policyReplica) rejoin(ctx context.Context) error {
	r.admission.Lock()
	slog.Error(replicaMissingMessage, "process", r.row.Process, "pod", r.row.Pod)
	r.live = false
	holds := holdsHead
	if r.activated() {
		holds = isOfHead
	}
	refused, err := r.enter(ctx, holds)
	for err != nil && !refused && r.pause(ctx) {
		refused, err = r.enter(ctx, holds)
	}
	if err != nil {
		err = fmt.Errorf("broker: this process's policy_replicas row was gone, and it did not register again: %w", err)
		r.refuse(err)
		return err
	}
	r.admission.Unlock()
	slog.Info(replicaRejoinedMessage, "process", r.row.Process, "pod", r.row.Pod)
	return nil
}

// pause waits for r.retry, and answers false once ctx has ended.
func (r *policyReplica) pause(ctx context.Context) bool {
	again := time.NewTimer(r.retry)
	defer again.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-again.C:
		return true
	}
}

// register writes the row of this process at its start, when it has none. Every error ends the
// process and is never retried. It deletes the row on each, since a write whose answer was lost may
// have landed, and the row of a process that never served would block every activation until its exit
// was proved.
func (r *policyReplica) register(ctx context.Context) error {
	_, err := r.enter(ctx, holdsHead)
	if err != nil {
		r.unregister()
	}
	return err
}

// enter tries the registration once. holds says whether this process can have the head it was made
// under. refused is whether a check answered it, that one, the database's own of a row that cannot hold
// the head and policyrev.ErrCandidateAccess among them: another try gets the same answer. With any error
// the row may have landed.
func (r *policyReplica) enter(ctx context.Context, holds func(store.PolicyReplica, policyrev.Head) bool) (refused bool, err error) {
	head, err := r.store.RegisterPolicyReplica(ctx, r.row)
	switch {
	case err != nil:
		return store.RegistrationRefused(err), err
	case !holds(r.row, head):
		return true, fmt.Errorf("%w: it serves %s and prepares %s; the head is revision=%d %s",
			errHeadNotHeld, servedIdentity(r.row), preparedIdentity(r.row), head.Revision, headIdentity(head))
	}
	r.live = true
	return false, nil
}

var errHeadNotHeld = errors.New("the committed policy head is one this process can hold neither as the policy it serves nor as its candidate")

// unregister deletes this process's row, and tries again for replicaEndFor: a row left behind by a
// process that has stopped blocks every later activation. The caller holds writes.
func (r *policyReplica) unregister() {
	ctx, cancel := context.WithTimeout(context.Background(), replicaEndFor)
	defer cancel()
	for {
		attempt, done := context.WithTimeout(ctx, replicaBeat)
		err := r.store.EndPolicyReplica(attempt, r.row.Process)
		done()
		if err == nil {
			return
		}
		again := time.NewTimer(r.retry)
		select {
		case <-again.C:
		case <-ctx.Done():
			again.Stop()
			slog.Warn("broker: this process's policy_replicas row was not deleted; it blocks an activation until the next process of this pod finds this one's lock free", "process", r.row.Process, "tried_for", replicaEndFor, "error", err)
			return
		}
	}
}

func servedIdentity(row store.PolicyReplica) policyIdentity {
	return policyIdentity{row.ProfileGeneration, row.ProfileFileDigest, row.ConfigurationDigest}
}

func preparedIdentity(row store.PolicyReplica) string {
	if row.PreparedSnapshotDigest == "" {
		return "no candidate"
	}
	return policyIdentity{row.PreparedGeneration, row.PreparedProfileFileDigest, row.PreparedConfigurationDigest}.String()
}

// servesHead reports whether the policy row says this process serves is head's, or of a generation
// above it: a process that waits for its activation, or a head read just before this process
// switched.
func servesHead(row store.PolicyReplica, head policyrev.Head) bool {
	return head.Revision == 0 || head.Admits(row.ProfileGeneration, row.ProfileFileDigest, row.ConfigurationDigest)
}

// holdsHead reports whether the process of row can hold head, by the rule the database refuses a
// row with (the policy_replicas trigger refuse_replica_beyond_head).
func holdsHead(row store.PolicyReplica, head policyrev.Head) bool {
	return servesHead(row, head) || isOfHead(row, head)
}

// isOfHead reports whether head is exactly the policy that the process of row serves, or the candidate
// it holds.
func isOfHead(row store.PolicyReplica, head policyrev.Head) bool {
	return servedIdentity(row).of(head) ||
		row.PreparedSnapshotDigest != "" && head.Exactly(row.PreparedGeneration, row.PreparedProfileFileDigest, row.PreparedConfigurationDigest)
}

// Announce records candidacy. A process that waits for its generation to activate serves no
// snapshot, so it names its generation as the one it serves with an empty snapshot digest and
// offers the load it holds as its candidate, which is what Withdraw takes back.
func (r *policyReplica) Announce(ctx context.Context, candidacy policy.Candidacy) error {
	if _, err := r.write(ctx, true, func(row *store.PolicyReplica) {
		row.ProfileGeneration, row.ProfileFileDigest, row.ConfigurationDigest, row.SnapshotDigest =
			candidacy.Generation, candidacy.ProfileFile, candidacy.Configuration, candidacy.Snapshot
		if r.policy != nil && !r.activated() {
			_, at, _ := r.policy.PreparedCandidate()
			row.SnapshotDigest = ""
			writePrepared(row, policyrev.Candidate{ProfileGeneration: candidacy.Generation, ProfileFileDigest: candidacy.ProfileFile,
				ConfigurationDigest: candidacy.Configuration, SnapshotDigest: candidacy.Snapshot}, at)
		}
	}); err != nil {
		return fmt.Errorf("broker: record this process in policy_replicas: %w", err)
	}
	r.beating.Do(func() { r.beats.Go(func() { r.run(r.serving) }) })
	return nil
}

func (r *policyReplica) Withdraw(ctx context.Context) error {
	r.writes.Lock()
	defer r.writes.Unlock()
	writePrepared(&r.row, policyrev.Candidate{}, time.Time{})
	if !r.live {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, replicaBeat)
	defer cancel()
	if err := r.store.WithdrawPolicyCandidacy(ctx, r.row.Process); err != nil {
		return fmt.Errorf("broker: withdraw this process's candidacy from policy_replicas: %w", err)
	}
	return nil
}

// Ended returns once the beats and the switch have ended and the row is deleted, or kept where a
// handler still runs, within replicaStopTimeout of the end of the serving context.
func (r *policyReplica) Ended() { r.beats.Wait() }

// Wait answers nil once the head is no longer the revision the candidacy's load read over. It
// reads no inventory: whether every process holds the candidate is decided inside the activation's
// own transaction (store.ActivatePolicy), and an answer read outside it can already be wrong.
func (r *policyReplica) Wait(ctx context.Context, candidacy policy.Candidacy) error {
	for logged := false; ; logged = true {
		head, err := r.store.PolicyIdentity(ctx)
		if err != nil {
			return fmt.Errorf("broker: read the policy head while waiting for an activation of profile generation %d: %w", candidacy.Generation, err)
		}
		if head.Revision != candidacy.Base {
			return nil
		}
		if !logged {
			slog.Info(activationWaitMessage, "generation", candidacy.Generation, "snapshot", candidacy.Snapshot,
				"head_revision", head.Revision, "head_generation", head.ProfileGeneration)
		}
		next := time.NewTimer(replicaBeat)
		select {
		case <-ctx.Done():
			next.Stop()
			return ctx.Err()
		case <-next.C:
		}
	}
}

// HandOver marks this process serving once its own health check passes, and tries again until the
// row says so: an address counts for an activation only while one of its rows does.
func (r *policyReplica) HandOver(ctx context.Context, addr string) {
	client := &http.Client{Timeout: time.Second}
	for warned := false; ; {
		if healthy(ctx, client, "http://"+addr+"/healthz") {
			_, err := r.write(ctx, false, func(row *store.PolicyReplica) { row.Serving = !row.Draining })
			if err == nil {
				r.wake()
				return
			}
			if !warned && ctx.Err() == nil {
				slog.Warn("broker: this process's policy_replicas row was not marked serving; it is tried again until it is", "error", err)
				warned = true
			}
		}
		next := time.NewTimer(r.retry)
		select {
		case <-ctx.Done():
			next.Stop()
			return
		case <-next.C:
		}
	}
}

// Draining marks the row draining and leaves it registered until the process stops: a draining
// process still answers, so it still blocks an activation it cannot serve.
func (r *policyReplica) Draining(ctx context.Context) {
	if _, err := r.write(ctx, false, func(row *store.PolicyReplica) { row.Serving, row.Draining = false, true }); err != nil {
		slog.Warn("broker: this process's policy_replicas row was not marked draining at its drain; its next beat marks it", "error", err)
	}
}

func healthy(ctx context.Context, client *http.Client, url string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func (r *policyReplica) Ready() error {
	if r.beyond.Load() {
		return errHeadBeyond
	}
	return nil
}

// run beats the row until ctx ends, and then deletes it once nothing of this process can write it
// again. The switch runs beside the beats (follow): it can take a load, and a row that is silent
// for that long would block the next activation.
func (r *policyReplica) run(ctx context.Context) {
	var follower sync.WaitGroup
	follower.Go(func() { r.follow(ctx) })
	ticks := time.NewTicker(r.beat)
	defer ticks.Stop()
	failing := false
	for {
		select {
		case <-ctx.Done():
			follower.Wait()
			r.end()
			return
		case <-ticks.C:
			r.wake()
			row, err := r.write(ctx, false, func(*store.PolicyReplica) {})
			switch {
			case err != nil && ctx.Err() == nil && !failing:
				slog.Warn("broker: the beat of this process's policy_replicas row failed; once the row is older than live_for it blocks an activation until a beat succeeds", "live_for", replicaLiveFor, "error", err)
				failing = true
			case err == nil && failing:
				slog.Info("broker: the beat of this process's policy_replicas row succeeds again")
				failing = false
			}
			r.setReady(ctx, row)
		}
	}
}

// followAtStart is the last look at the head of a start, before its first request: an activation that
// counted this process's candidate can have committed since the start read the head, and that request could
// otherwise find it a generation behind. A switch that fails is tried again by follow and by each operation
// that meets the head, so the start goes on, but it is not ready where another process at its address
// serves the head: a rollout ends that one on the answers this one gives before its first beat.
func (r *policyReplica) followAtStart(ctx context.Context, follow func(context.Context) error) {
	err := follow(ctx)
	if err == nil {
		return
	}
	slog.Warn(policyAdoptFailedMessage, "error", err)
	r.switchFailed.Store(true)
	row, _ := r.write(ctx, false, func(*store.PolicyReplica) {})
	r.setReady(ctx, row)
}

// setReady sets whether the process of row is ready under the head it reads. A read that fails leaves what
// the last one said.
func (r *policyReplica) setReady(ctx context.Context, row store.PolicyReplica) {
	head, err := r.head(ctx)
	if err != nil {
		return
	}
	if beyond, err := r.headBeyond(ctx, row, head); err == nil {
		r.beyond.Store(beyond)
	}
}

// wake makes follow look at the head now. It never waits, so the listener of the activations'
// notifications can call it.
func (r *policyReplica) wake() {
	select {
	case r.woken <- struct{}{}:
	default:
	}
}

// follow is the one goroutine that switches this process and acts on an activation request, each
// time it is woken: at every beat, and at once by an activation's notification.
func (r *policyReplica) follow(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.woken:
		}
		head, err := r.head(ctx)
		if err != nil {
			continue
		}
		r.adopt(ctx, head)
		if r.followed != nil {
			r.followed()
		}
		if r.requests != nil && r.marked() {
			r.requests.beat(ctx, head)
		}
		r.retireExited(ctx)
	}
}

// retireExited takes off the silent row of each other process of this pod whose lock is free, so
// that the restart of a crashed container ends the wait its row causes. It leaves a row whose lock
// is held, whose process then still runs, and one whose lock it cannot find: a missing or replaced
// file proves nothing. Only follow calls it.
func (r *policyReplica) retireExited(ctx context.Context) {
	if r.lock == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, replicaBeat)
	defer cancel()
	addresses, err := r.store.PolicyAddresses(ctx)
	if err != nil {
		return
	}
	for _, address := range addresses {
		for _, other := range address.Processes {
			if other.Live || other.Pod != r.row.Pod || other.Process == r.row.Process {
				continue
			}
			free, err := false, errors.New("its row names no lock")
			if other.ExitLock != "" {
				free, err = lockIsFree(r.lock.ofPeer(other.Process), other.ExitLock)
			}
			if !free {
				if !r.unproved[other.Process] {
					slog.Warn(replicaUnprovedMessage, "process", other.Process, "pod", other.Pod, "lock_held", err == nil, "error", err)
					if r.unproved == nil {
						r.unproved = map[string]bool{}
					}
					r.unproved[other.Process] = true
				}
				continue
			}
			// Where this fails, the next look finds the row again.
			if retired, err := r.store.RetireExitedReplica(ctx, other); err == nil && retired {
				slog.Info(replicaExitedMessage, "process", other.Process, "pod", other.Pod)
			}
		}
	}
}

// marked reports whether the row says this process serves, and so not that it drains.
func (r *policyReplica) marked() bool {
	r.writes.Lock()
	defer r.writes.Unlock()
	return r.row.Serving
}

// wantsListing says whether an activation needs the candidate this process holds listed again, for a
// candidate of a store of its own (policy.Loader.ListAgain): a request names it and has not
// committed, so its validation must be young, or another live process holds another snapshot of it,
// so the two do not agree until each has listed again. A read that fails says nothing.
func (r *policyReplica) wantsListing(ctx context.Context) bool {
	if r.requests != nil && r.requests.waits.Load() {
		return true
	}
	held, _, holds := r.policy.CandidateIdentity()
	if !holds {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, replicaBeat)
	defer cancel()
	addresses, err := r.store.PolicyAddresses(ctx)
	if err != nil {
		return false
	}
	for _, address := range addresses {
		for _, other := range address.Processes {
			if other.Live && other.PreparedSnapshotDigest != "" && other.PreparedSnapshotDigest != held.SnapshotDigest &&
				other.PreparedGeneration == held.ProfileGeneration && other.PreparedProfileFileDigest == held.ProfileFileDigest &&
				other.PreparedConfigurationDigest == held.ConfigurationDigest {
				return true
			}
		}
	}
	return false
}

func (r *policyReplica) head(ctx context.Context) (policyrev.Head, error) {
	ctx, cancel := context.WithTimeout(ctx, replicaBeat)
	defer cancel()
	return r.store.PolicyIdentity(ctx)
}

// adopt switches this process to the candidate it holds where head is of it, draining or not: it
// answers requests either way. A process that switched below the head and has not reached it asks its
// reload to try again, at each look (policy.Current.SeekHead). The bound is a candidate load's, since the
// switch of a candidate no activation bound can read the secret store (policy.Current.SelectPrepared).
// Only follow calls it.
func (r *policyReplica) adopt(ctx context.Context, head policyrev.Head) {
	if !r.activated() || !r.policy.Prepared(head) {
		r.switchFailed.Store(false)
		if r.activated() {
			r.policy.SeekHead()
		}
		return
	}
	bounded, cancel := context.WithTimeout(ctx, policy.PrepareEvery)
	defer cancel()
	_, err := r.policy.SelectPrepared(bounded, head)
	if err != nil && ctx.Err() != nil {
		return
	}
	if failedBefore := r.switchFailed.Swap(err != nil); err != nil {
		if !failedBefore {
			slog.Warn(policyAdoptFailedMessage, "revision", head.Revision, "generation", head.ProfileGeneration, "error", err)
		}
		return
	}
	// Where this write fails, the next beat says what this process serves now.
	_, _ = r.write(ctx, false, func(*store.PolicyReplica) {})
}

// headBeyond reports whether this process must leave readiness: it cannot serve head, and a process
// at its address does. A candidate it holds counts only while no switch to it has failed.
func (r *policyReplica) headBeyond(ctx context.Context, row store.PolicyReplica, head policyrev.Head) (bool, error) {
	if servesHead(row, head) || !r.switchFailed.Load() && holdsHead(row, head) {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, replicaBeat)
	defer cancel()
	return r.store.ServingSuccessor(ctx, row.Serves, head)
}

// end deletes the row, unless a handler still runs: this process can then still answer, and only
// its exit ends that.
func (r *policyReplica) end() {
	r.writes.Lock()
	defer r.writes.Unlock()
	r.live, r.ended = false, true
	if r.answering.Load() {
		slog.Error(replicaKeptMessage, "process", r.row.Process, "pod", r.row.Pod)
		return
	}
	r.unregister()
}
