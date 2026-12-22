package main

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/store"
)

const (
	// replicaBeat is how often a process beats its policy_replicas row, and how often a first
	// load that waits to activate its profile generation asks again whether it may.
	replicaBeat = 5 * time.Second
	// replicaLiveFor is how long after its last beat a process's row still counts at its address:
	// three beats, so a beat that is late does not take a serving process off its address, and a
	// process that died without deleting its row stops counting within seconds.
	replicaLiveFor = 3 * replicaBeat
)

// activationWaitMessage is the line a first policy load logs, at INFO, whenever the addresses its
// commit waits at change: generation, this process's profile generation, and addresses
// (store.ActivationWaiting), in order. The process has bound nothing, so it serves nobody until
// the wait ends.
const activationWaitMessage = "broker: the first policy load waits to activate this process's profile generation"

// policyReplica is this process's row of policy_replicas (store.PolicyReplica) and its part in
// activating a higher profile generation (policy.Activation). The address it serves is
// BROKER_PUBLIC_URL, the one its Deployment's callers reach: the broker's two Deployments serve
// one database at two addresses and roll on their own schedules.
type policyReplica struct {
	store *store.Store
	// signal is the process's signal context: a stop asked for while the first load waits ends
	// the wait, since a process that has bound nothing has nothing to drain.
	signal context.Context
	// row is this process's row: its id and address from the start, and its generation and both
	// digests from its first Announce on, which the beat and Wait read.
	row     store.PolicyReplica
	beating sync.Once
	beats   sync.WaitGroup
}

// newPolicyReplica is the replica of a process serving the address serves, under an id of its own.
func newPolicyReplica(signal context.Context, st *store.Store, serves string) *policyReplica {
	return &policyReplica{store: st, signal: signal, row: store.PolicyReplica{Process: uuid.NewString(), Serves: serves, LiveFor: replicaLiveFor}}
}

// Announce beats the row of generation, profileFile and configuration once, so the commit after it
// counts this process at its address, and on its first call starts the beat on ctx, the first
// load's: the serving context, so the row counts while the process serves and drains, and is
// deleted once that context ends (Ended).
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
// announced. Without it the process would exit with its row counting at its address until the row
// aged out, and a new process that exits before the head moves would let a process at another
// address activate its generation while this address had no process able to serve it.
func (r *policyReplica) Ended() { r.beats.Wait() }

// Wait asks every replicaBeat at which addresses a commit of this process's generation would wait
// (store.ActivationWaiting), logging activationWaitMessage whenever they change, and answers nil
// once there are none: no address waits, or the head is already at this generation or later, and
// the load that follows commits, adopts that head or refuses it. A read that fails refuses the
// start. The signal ends the wait, a read in flight included.
func (r *policyReplica) Wait(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(r.signal, cancel)()
	var logged []string
	for {
		addresses, err := r.store.ActivationWaiting(ctx, r.row.ProfileGeneration, r.row.ProfileFileDigest, r.row.ConfigurationDigest)
		if r.signal.Err() != nil {
			return fmt.Errorf("broker: signalled while the first policy load waited to activate profile generation %d", r.row.ProfileGeneration)
		}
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
		case <-next.C:
		}
	}
}

// run beats the row every replicaBeat until ctx ends, then deletes it. A run of failed beats logs
// once, when it starts, and once more when a beat succeeds again.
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
		}
	}
}

// beat writes row once, bounded by replicaBeat.
func (r *policyReplica) beat(ctx context.Context, row store.PolicyReplica) error {
	ctx, cancel := context.WithTimeout(ctx, replicaBeat)
	defer cancel()
	return r.store.BeatPolicyReplica(ctx, row)
}

// end deletes the row once ctx, the serving context, has ended, bounded by replicaBeat.
func (r *policyReplica) end(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), replicaBeat)
	defer cancel()
	if err := r.store.EndPolicyReplica(ctx, r.row.Process); err != nil {
		slog.Warn("broker: this process's policy_replicas row was not deleted at its stop, and counts at its address until it ages out", "live_for", replicaLiveFor, "error", err)
	}
}
