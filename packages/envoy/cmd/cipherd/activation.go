package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// The two times are variables for the tests of a rollout alone (test_time_unit.go).
var (
	replicaBeat    = 5 * time.Second
	replicaLiveFor = 3 * replicaBeat
)

const activationWaitMessage = "broker: waiting to activate this process's profile generation until every serving address has a process of it"

var errHeadBeyond = errors.New("the committed policy head is of a profile generation, profile file or configuration this process cannot reach, and a process of it serves at this address")

type replicaStore interface {
	BeatPolicyReplica(ctx context.Context, r store.PolicyReplica) error
	WithdrawPolicyCandidacy(ctx context.Context, process string) error
	EndPolicyReplica(ctx context.Context, process string) error
	PolicyIdentity(ctx context.Context) (policyrev.Head, error)
	ActivationWaiting(ctx context.Context, candidate policyrev.Candidate) ([]string, error)
	PolicyAddresses(ctx context.Context) ([]store.PolicyAddress, error)
	ServingSuccessor(ctx context.Context, serves string, head policyrev.Head) (bool, error)
}

type policyReplica struct {
	store   replicaStore
	serving context.Context
	held    func() bool
	writes  sync.Mutex
	row     store.PolicyReplica
	live    bool
	ended   bool
	beating sync.Once
	beats   sync.WaitGroup
	beyond  atomic.Bool
}

func newPolicyReplica(st replicaStore, serves string) *policyReplica {
	return &policyReplica{store: st, row: store.PolicyReplica{Process: uuid.NewString(), Serves: serves, LiveFor: replicaLiveFor}}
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

func (r *policyReplica) write(ctx context.Context, announce bool, change func(*store.PolicyReplica)) (store.PolicyReplica, error) {
	r.writes.Lock()
	defer r.writes.Unlock()
	change(&r.row)
	if announce && !r.ended {
		r.live = true
	}
	if !r.live {
		return r.row, nil
	}
	ctx, cancel := context.WithTimeout(ctx, replicaBeat)
	defer cancel()
	return r.row, r.store.BeatPolicyReplica(ctx, r.row)
}

func (r *policyReplica) offers() bool {
	r.writes.Lock()
	defer r.writes.Unlock()
	return r.row.SnapshotDigest != ""
}

func (r *policyReplica) Announce(ctx context.Context, candidacy policy.Candidacy) error {
	for r.held != nil && r.held() {
		if r.offers() {
			return policy.ErrPrepareAgain
		}
		if err := clock.Real().Sleep(ctx, time.Second); err != nil {
			return err
		}
	}
	if _, err := r.write(ctx, true, func(row *store.PolicyReplica) {
		row.ProfileGeneration, row.ProfileFileDigest, row.ConfigurationDigest, row.SnapshotDigest =
			candidacy.Generation, candidacy.ProfileFile, candidacy.Configuration, candidacy.Snapshot
	}); err != nil {
		return fmt.Errorf("broker: record this process's candidacy in policy_replicas: %w", err)
	}
	r.beating.Do(func() { r.beats.Go(func() { r.run(r.serving) }) })
	return nil
}

func (r *policyReplica) Withdraw(ctx context.Context) error {
	r.writes.Lock()
	defer r.writes.Unlock()
	r.row.SnapshotDigest = ""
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

func (r *policyReplica) Ended() { r.beats.Wait() }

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
		if r.held != nil && r.held() {
			return policy.ErrPrepareAgain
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

func waitingAt(waiting []string, addresses []store.PolicyAddress, candidacy policy.Candidacy) (running []string, apart bool) {
	for _, serves := range waiting {
		at := slices.IndexFunc(addresses, func(a store.PolicyAddress) bool { return a.Serves == serves })
		var processes []string
		ours := false
		if at >= 0 {
			for _, p := range addresses[at].Processes {
				processes = append(processes, fmt.Sprintf("generation=%d profile_file=%s configuration=%s snapshot=%s", p.ProfileGeneration, p.ProfileFileDigest, p.ConfigurationDigest, p.SnapshotDigest))
				ours = ours || p.SnapshotDigest != "" && p.ProfileGeneration == candidacy.Generation && p.ProfileFileDigest == candidacy.ProfileFile && p.ConfigurationDigest == candidacy.Configuration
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

func (r *policyReplica) HandOver(ctx context.Context, addr string) {
	client := &http.Client{Timeout: time.Second}
	for {
		if healthy(ctx, client, "http://"+addr+"/healthz") {
			if _, err := r.write(ctx, false, func(row *store.PolicyReplica) { row.Serving = row.Serving || ctx.Err() == nil }); err != nil {
				slog.Warn("broker: this process's policy_replicas row was not marked serving; its next beat marks it", "error", err)
			}
			return
		}
		next := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			next.Stop()
			return
		case <-next.C:
		}
	}
}

func (r *policyReplica) Draining(ctx context.Context) {
	if _, err := r.write(context.WithoutCancel(ctx), false, func(row *store.PolicyReplica) { row.Serving = false }); err != nil {
		slog.Warn("broker: this process's policy_replicas row was not unmarked serving at its drain; it counts until its row is deleted", "error", err)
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

// anotherServes says whether a process of the profile generation in force serves at this address. After a greater one
// is made current, the processes of the one before still say that they serve, and answer POLICY_STALE.
func (r *policyReplica) anotherServes(ctx context.Context) (bool, error) {
	head, err := r.store.PolicyIdentity(ctx)
	if err != nil || head.Revision == 0 {
		return false, err
	}
	return r.store.ServingSuccessor(ctx, r.row.Serves, head)
}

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
			row, err := r.write(ctx, false, func(*store.PolicyReplica) {})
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

func (r *policyReplica) headBeyond(ctx context.Context, row store.PolicyReplica) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, replicaBeat)
	defer cancel()
	head, err := r.store.PolicyIdentity(ctx)
	if err != nil || head.Revision == 0 || head.Admits(row.ProfileGeneration, row.ProfileFileDigest, row.ConfigurationDigest) {
		return false, err
	}
	return r.store.ServingSuccessor(ctx, row.Serves, head)
}

func (r *policyReplica) end(ctx context.Context) {
	r.writes.Lock()
	defer r.writes.Unlock()
	r.live, r.ended = false, true
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), replicaBeat)
	defer cancel()
	if err := r.store.EndPolicyReplica(ctx, r.row.Process); err != nil {
		slog.Warn("broker: this process's policy_replicas row was not deleted at its stop, and counts at its address until it ages out", "live_for", replicaLiveFor, "error", err)
	}
}
