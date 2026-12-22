package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"slices"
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
	// replicaBeat is how often a process beats its policy_replicas row and reads whether it can
	// still reach the committed head, and how often a staged process asks again whether its
	// commit may run.
	replicaBeat = 5 * time.Second
	// replicaLiveFor is how long after its last beat a process's row still counts at its address:
	// three beats, so a beat that is late does not take a serving process off its address, and a
	// process that died without deleting its row stops counting within seconds.
	replicaLiveFor = 3 * replicaBeat
)

// activationWaitMessage is the line a staged process logs, at INFO, whenever the addresses its
// commit waits at change: generation, this process's profile generation, and addresses
// (store.ActivationWaiting), in order. Its policy is prepared and its listeners bound, and it
// serves nobody until the wait ends.
const activationWaitMessage = "broker: waiting to activate this process's profile generation until every serving address has a process of it"

// errHeadBeyond is what GET /healthz answers while the committed head is one this process cannot
// reach: a higher profile generation, or its generation with another profile file or
// configuration. Every decision of such a process refuses, so it takes no new traffic.
var errHeadBeyond = errors.New("the committed policy head is of a profile generation, profile file or configuration this process cannot reach")

// policyReplica is this process's row of policy_replicas (store.PolicyReplica) and its part in
// activating a higher profile generation (policy.Activation): the broker's two Deployments serve
// one database at two addresses and roll on their own schedules. It also reads, at each beat,
// whether the committed head is still one this process can reach (Ready).
type policyReplica struct {
	store *store.Store
	// serving is the context the beat runs on once Announce has written the row: the serving
	// context, so the row counts while the process serves and drains, and is deleted once that
	// context ends (Ended). main sets it once the boot has made it, before Activate.
	serving context.Context
	// row is this process's row: its id and address from the start, and its candidacy from its
	// last Announce.
	row     atomic.Pointer[store.PolicyReplica]
	beating sync.Once
	beats   sync.WaitGroup
	// beyond is set once a beat has read a head this process cannot reach.
	beyond atomic.Bool
}

// newPolicyReplica is the replica of a process serving the address serves (servingAddress), under
// an id of its own.
func newPolicyReplica(st *store.Store, serves string) *policyReplica {
	r := &policyReplica{store: st}
	r.row.Store(&store.PolicyReplica{Process: uuid.NewString(), Serves: serves, LiveFor: replicaLiveFor})
	return r
}

// servingAddress is the address policy_addresses records for a process of BROKER_PUBLIC_URL
// publicURL: its scheme and host, lowercased, the port left out where it is the scheme's own, and
// nothing else, so no user name, password, path, query or fragment the setting holds reaches the
// database or a peer's log, and two spellings of one address record one.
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

// Announce writes candidacy as this process's row, once, on ctx, and on its first call starts the
// beat on the serving context. policy.Current.Activate runs it once everything of the process's
// start that can fail has succeeded and its policy is ready, so a row says its process can take
// traffic at the cutover.
func (r *policyReplica) Announce(ctx context.Context, candidacy policy.Candidacy) error {
	row := *r.row.Load()
	row.ProfileGeneration, row.ProfileFileDigest, row.ConfigurationDigest, row.SnapshotDigest =
		candidacy.Generation, candidacy.ProfileFile, candidacy.Configuration, candidacy.Snapshot
	if err := r.beat(ctx, row); err != nil {
		return fmt.Errorf("broker: record this process's candidacy in policy_replicas: %w", err)
	}
	r.row.Store(&row)
	r.beating.Do(func() { r.beats.Go(func() { r.run(r.serving) }) })
	return nil
}

// Ended waits for the beat to end and delete the row, which it does once the serving context has
// ended; the caller ends that context first. It answers at once for a process that never
// announced.
func (r *policyReplica) Ended() { r.beats.Wait() }

// Wait asks every replicaBeat whether the head is still the revision candidacy's load read over
// and at which addresses a commit of its snapshot would wait (store.ActivationWaiting), and answers
// nil once the head has moved or no address waits. Whenever the addresses, or the live processes
// at them, change, it logs activationWaitMessage with each waiting address and the identity of
// each live process there, so an address whose processes can never offer this candidacy (another
// profile file or configuration at this generation) is named with what it runs. Where every
// waiting address offers this generation, profile file and configuration but another snapshot,
// the store moved between the loads, and from the second poll on it answers
// policy.ErrPrepareAgain, so each process loads again at most once a beat and they meet on the
// store as it is. It ends with ctx, a read in flight included, and a read that fails refuses the
// start.
func (r *policyReplica) Wait(ctx context.Context, candidacy policy.Candidacy) error {
	candidate := policyrev.Candidate{ProfileGeneration: candidacy.Generation, ProfileFileDigest: candidacy.ProfileFile,
		ConfigurationDigest: candidacy.Configuration, SnapshotDigest: candidacy.Snapshot}
	var logged string
	for polls := 0; ; polls++ {
		head, err := r.store.PolicyIdentity(ctx)
		if err != nil {
			return fmt.Errorf("broker: read the policy head while waiting to activate profile generation %d: %w", candidacy.Generation, err)
		}
		if head.Revision != candidacy.Base {
			return nil
		}
		waiting, err := r.store.ActivationWaiting(ctx, candidate)
		if err != nil {
			return fmt.Errorf("broker: read the addresses the activation of profile generation %d waits at: %w", candidacy.Generation, err)
		}
		if len(waiting) == 0 {
			return nil
		}
		addresses, err := r.store.PolicyAddresses(ctx)
		if err != nil {
			return fmt.Errorf("broker: read the processes at the addresses the activation of profile generation %d waits at: %w", candidacy.Generation, err)
		}
		running, apart := waitingAt(waiting, addresses, candidacy)
		if line := strings.Join(running, "; "); line != logged {
			slog.Info(activationWaitMessage, "generation", candidacy.Generation, "snapshot", candidacy.Snapshot, "addresses", waiting, "running", running)
			logged = line
		}
		if !apart && polls > 0 {
			return policy.ErrPrepareAgain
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

// waitingAt describes each address of waiting, in order, with the identity of each live process
// there as addresses reads it, and reports whether any waiting address lacks a live process of
// candidacy's generation, profile file and configuration: false means every one offers another
// snapshot of this very candidacy, and a load brings them together.
func waitingAt(waiting []string, addresses []store.PolicyAddress, candidacy policy.Candidacy) (running []string, apart bool) {
	for _, serves := range waiting {
		at := slices.IndexFunc(addresses, func(a store.PolicyAddress) bool { return a.Serves == serves })
		var processes []string
		ours := false
		if at >= 0 {
			for _, p := range addresses[at].Processes {
				processes = append(processes, fmt.Sprintf("generation=%d profile_file=%s configuration=%s snapshot=%s", p.ProfileGeneration, p.ProfileFileDigest, p.ConfigurationDigest, p.SnapshotDigest))
				ours = ours || p.ProfileGeneration == candidacy.Generation && p.ProfileFileDigest == candidacy.ProfileFile && p.ConfigurationDigest == candidacy.Configuration
			}
		}
		if len(processes) == 0 {
			processes = []string{"no live process"}
		}
		running = append(running, serves+": "+strings.Join(processes, ", "))
		apart = apart || !ours
	}
	return running, apart
}

// Serving marks this process's row as serving its API, once, and beats it at once, so a process
// of an older head at its address may leave readiness (Ready). main runs it just before the API
// serves. A beat that fails is logged, and the next beat carries the mark.
func (r *policyReplica) Serving(ctx context.Context) {
	row := *r.row.Load()
	row.Serving = true
	r.row.Store(&row)
	if err := r.beat(ctx, row); err != nil {
		slog.Warn("broker: this process's policy_replicas row was not marked serving; its next beat marks it", "error", err)
	}
}

// Ready is GET /healthz's policy check (api.Deps.PolicyReady): errHeadBeyond once a beat has read a
// committed head this process cannot reach and a serving process of that head at this process's
// own address, and nil until then. Until such a process serves there, this one stays ready and
// answers each decision 503 POLICY_STALE, which callers retry, rather than leave its address with
// no ready process, which they would not.
func (r *policyReplica) Ready() error {
	if r.beyond.Load() {
		return errHeadBeyond
	}
	return nil
}

// run beats the row and reads the head every replicaBeat until ctx ends, then deletes the row. A
// run of failed beats logs once, when it starts, and once more when a beat succeeds again; a read
// that fails leaves Ready as it was, since the database ping already fails the health check.
func (r *policyReplica) run(ctx context.Context) {
	ticks := time.NewTicker(replicaBeat)
	defer ticks.Stop()
	failing := false
	for {
		select {
		case <-ctx.Done():
			r.end(ctx)
			return
		case <-ticks.C:
			row := *r.row.Load()
			err := r.beat(ctx, row)
			switch {
			case err != nil && ctx.Err() == nil && !failing:
				slog.Warn("broker: the beat of this process's policy_replicas row failed, so it stops counting at its address once its row ages out", "live_for", replicaLiveFor, "error", err)
				failing = true
			case err == nil && failing:
				slog.Info("broker: the beat of this process's policy_replicas row succeeds again")
				failing = false
			}
			if beyond, err := r.headBeyond(ctx, row); err == nil {
				r.beyond.Store(beyond)
			}
		}
	}
}

// headBeyond reports whether the committed head is one row cannot reach and a serving process of
// it is at row's address, bounded by replicaBeat.
func (r *policyReplica) headBeyond(ctx context.Context, row store.PolicyReplica) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, replicaBeat)
	defer cancel()
	head, err := r.store.PolicyIdentity(ctx)
	if err != nil || head.Revision == 0 || head.Admits(row.ProfileGeneration, row.ProfileFileDigest, row.ConfigurationDigest) {
		return false, err
	}
	return r.store.ServingSuccessor(ctx, row.Serves, head)
}

// beat writes row once, bounded by replicaBeat.
func (r *policyReplica) beat(ctx context.Context, row store.PolicyReplica) error {
	ctx, cancel := context.WithTimeout(ctx, replicaBeat)
	defer cancel()
	return r.store.BeatPolicyReplica(ctx, row)
}

// end deletes the row once ctx has ended, bounded by replicaBeat.
func (r *policyReplica) end(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), replicaBeat)
	defer cancel()
	if err := r.store.EndPolicyReplica(ctx, r.row.Load().Process); err != nil {
		slog.Warn("broker: this process's policy_replicas row was not deleted at its stop, and counts at its address until it ages out", "live_for", replicaLiveFor, "error", err)
	}
}
