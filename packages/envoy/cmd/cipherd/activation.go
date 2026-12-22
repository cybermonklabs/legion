package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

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
// (store.ActivationWaiting), in order. Its listeners are bound and serve nothing until the wait
// ends.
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
	// row is this process's row: its id and address from the start, and its generation and both
	// digests from its Announce on, which the beat and Wait read.
	row     store.PolicyReplica
	beating sync.Once
	beats   sync.WaitGroup
	// beyond is set once a beat has read a head this process cannot reach.
	beyond atomic.Bool
}

// newPolicyReplica is the replica of a process serving the address serves (servingAddress), under
// an id of its own.
func newPolicyReplica(st *store.Store, serves string) *policyReplica {
	return &policyReplica{store: st, row: store.PolicyReplica{Process: uuid.NewString(), Serves: serves, LiveFor: replicaLiveFor}}
}

// servingAddress is the address policy_addresses records for a process of BROKER_PUBLIC_URL
// publicURL: its scheme and host, lowercased, and nothing else, so no user name, password, path,
// query or fragment the setting holds reaches the database or a peer's log.
func servingAddress(publicURL string) (string, error) {
	u, err := url.Parse(publicURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("broker: BROKER_PUBLIC_URL names no scheme and host to record this process's address by")
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host), nil
}

// Announce beats the row of generation, profileFile and configuration once and starts the beat on
// ctx, the serving context, so the row counts while the process serves and drains and is deleted
// once that context ends (Ended). Current.Activate runs it once the process's start has succeeded
// but for the activation itself, so a row says its process can serve.
func (r *policyReplica) Announce(ctx context.Context, generation int64, profileFile, configuration string) error {
	row := r.row
	row.ProfileGeneration, row.ProfileFileDigest, row.ConfigurationDigest = generation, profileFile, configuration
	if err := r.beat(ctx, row); err != nil {
		return fmt.Errorf("broker: record this process's profile generation in policy_replicas: %w", err)
	}
	r.beating.Do(func() {
		r.row = row
		r.beats.Go(func() { r.run(ctx) })
	})
	return nil
}

// Ended waits for the beat to end and delete the row, which it does once the serving context has
// ended; the caller ends that context first. It answers at once for a process that never
// announced.
func (r *policyReplica) Ended() { r.beats.Wait() }

// Wait asks every replicaBeat at which addresses a commit of this process's generation would wait
// (store.ActivationWaiting), logging activationWaitMessage whenever they change, and answers nil
// once there are none: every address has a process of it, or the head is already at this
// generation or later, and the load that follows commits, adopts that head or refuses it. It ends
// with ctx, a read in flight included, and a read that fails refuses the start.
func (r *policyReplica) Wait(ctx context.Context) error {
	var logged []string
	for {
		addresses, err := r.store.ActivationWaiting(ctx, r.row.ProfileGeneration, r.row.ProfileFileDigest, r.row.ConfigurationDigest)
		if err != nil {
			return fmt.Errorf("broker: read the addresses the activation of profile generation %d waits at: %w", r.row.ProfileGeneration, err)
		}
		if len(addresses) == 0 {
			return nil
		}
		if !slices.Equal(addresses, logged) {
			slog.Info(activationWaitMessage, "generation", r.row.ProfileGeneration, "addresses", addresses)
			logged = addresses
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

// Ready is GET /healthz's policy check (api.Deps.PolicyReady): errHeadBeyond once a beat has read a
// committed head this process cannot reach, and nil until then.
func (r *policyReplica) Ready() error {
	if r.beyond.Load() {
		return errHeadBeyond
	}
	return nil
}

// run beats the row and reads the head every replicaBeat until ctx ends, then deletes the row. A
// run of failed beats logs once, when it starts, and once more when a beat succeeds again; a head
// read that fails leaves Ready as it was, since the database ping already fails the health check.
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
			err := r.beat(ctx, r.row)
			switch {
			case err != nil && ctx.Err() == nil && !failing:
				slog.Warn("broker: the beat of this process's policy_replicas row failed, so it stops counting at its address once its row ages out", "live_for", replicaLiveFor, "error", err)
				failing = true
			case err == nil && failing:
				slog.Info("broker: the beat of this process's policy_replicas row succeeds again")
				failing = false
			}
			read, cancel := context.WithTimeout(ctx, replicaBeat)
			head, err := r.store.PolicyIdentity(read)
			cancel()
			if err == nil {
				r.beyond.Store(head.Revision != 0 && !head.Admits(r.row.ProfileGeneration, r.row.ProfileFileDigest, r.row.ConfigurationDigest))
			}
		}
	}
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
	if err := r.store.EndPolicyReplica(ctx, r.row.Process); err != nil {
		slog.Warn("broker: this process's policy_replicas row was not deleted at its stop, and counts at its address until it ages out", "live_for", replicaLiveFor, "error", err)
	}
}
