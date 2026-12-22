package main

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

const (
	// replicaBeat is how often a process beats its policy_replicas row, and how often a first
	// load that waits to activate its profile generation asks again whether it may.
	replicaBeat = 5 * time.Second
	// replicaLiveFor is how long after its last beat a process's row still counts at its address:
	// three beats, so a beat that is late does not take a serving process off its address, and a
	// process that died stops holding back an activation within seconds.
	replicaLiveFor = 3 * replicaBeat
)

// activationWaitMessage is the line a first policy load logs, at INFO, whenever the addresses its
// commit waits at change: generation, this process's profile generation, and addresses, each
// address (BROKER_PUBLIC_URL) that a process of a lower generation still serves and none of this
// one, in order. The process has bound nothing, so it serves nobody until the wait ends.
const activationWaitMessage = "broker: the first policy load waits to activate this process's profile generation"

// policyReplica is this process's row of policy_replicas (store.PolicyReplica) and its part in
// activating a higher profile generation (policy.Activation). The address it serves is
// BROKER_PUBLIC_URL, the one its Deployment's callers reach: the broker's two Deployments serve
// one database at two addresses and roll on their own schedules, and an address whose processes
// are all behind a head they cannot reach refuses every decision until its own new process
// serves.
type policyReplica struct {
	store *store.Store
	row   store.PolicyReplica
	// signal is the process's signal context: a stop asked for while the first load waits ends
	// the wait, since a process that has bound nothing has nothing to drain.
	signal  context.Context
	beating sync.Once
}

// newPolicyReplica is the replica of a process serving cfg.PublicURL with profiles and cfg's
// policy configuration, under an id of its own.
func newPolicyReplica(signal context.Context, st *store.Store, cfg config.Config, profiles policy.Profiles) (*policyReplica, error) {
	_, digest, err := cfg.PolicyConfiguration.Descriptor()
	if err != nil {
		return nil, err
	}
	return &policyReplica{store: st, signal: signal, row: store.PolicyReplica{
		Process:             uuid.NewString(),
		Serves:              cfg.PublicURL,
		ProfileGeneration:   profiles.Generation(),
		ProfileFileDigest:   profiles.FileDigest(),
		ConfigurationDigest: digest,
		LiveFor:             replicaLiveFor,
	}}, nil
}

// Announce beats the row once, so the commit after it counts this process at its address, and
// starts the beat on ctx, the first load's: the serving context, so the row counts while the
// process serves and drains, and is deleted once that context ends.
func (r *policyReplica) Announce(ctx context.Context) error {
	if err := r.beat(ctx); err != nil {
		return fmt.Errorf("broker: record this process's profile generation in policy_replicas: %w", err)
	}
	r.beating.Do(func() { go r.run(ctx) })
	return nil
}

// Wait asks every replicaBeat at which addresses a commit of this process's generation would wait
// (store.ActivationWaiting), logging activationWaitMessage whenever they change, and answers nil
// once there are none, or once the head is no longer of a lower generation than this process's:
// another process activated it, or a later one, and the load that follows adopts that head or
// refuses it. A read that fails refuses the start, and so does a signal.
func (r *policyReplica) Wait(ctx context.Context, _ error) error {
	var logged []string
	for {
		head, err := r.store.PolicyIdentity(ctx)
		if err != nil {
			return fmt.Errorf("broker: read the policy head while the first policy load waited to activate profile generation %d: %w", r.row.ProfileGeneration, err)
		}
		if head.ProfileGeneration >= r.row.ProfileGeneration {
			return nil
		}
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
		case <-r.signal.Done():
			next.Stop()
			return fmt.Errorf("broker: signalled while the first policy load waited to activate profile generation %d", r.row.ProfileGeneration)
		case <-ctx.Done():
			next.Stop()
			return ctx.Err()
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
			err := r.beat(ctx)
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

// beat writes the row once, bounded by replicaBeat.
func (r *policyReplica) beat(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, replicaBeat)
	defer cancel()
	return r.store.BeatPolicyReplica(ctx, r.row)
}

// end deletes the row once ctx, the serving context, has ended, bounded by replicaBeat.
func (r *policyReplica) end(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), replicaBeat)
	defer cancel()
	if err := r.store.EndPolicyReplica(ctx, r.row.Process); err != nil {
		slog.Warn("broker: this process's policy_replicas row was not deleted at its stop, and counts at its address until it ages out", "live_for", replicaLiveFor, "error", err)
	}
}
