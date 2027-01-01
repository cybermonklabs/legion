package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
)

const (
	brokerStartupProbeCap = 10
	brokerRecoverySpacing = 2 * time.Minute
	brokerHourlyRecovery  = 24 * time.Hour
)

var errBrokerProbeCap = errors.New("the start exhausted its unanswered secrets broker probes")

type mergeBrokerProbes struct {
	broker  *brokertokens.Client
	apiBase string
	clock   clock.Clock
	log     *slog.Logger

	unanswered int
	capCause   error
	parkedAt   time.Time

	mu             sync.Mutex
	parked         map[string]*parkedBrokerRepository
	joint          map[string]bool
	nextTry        time.Time
	trying         bool
	lastUnanswered bool
	wake           chan struct{}
}

type parkedBrokerRepository struct {
	repo     string
	profiles []string
	cause    error
	lastTry  time.Time
	pending  bool
}

func newMergeBrokerProbes(broker *brokertokens.Client, apiBase string, clk clock.Clock, log *slog.Logger) *mergeBrokerProbes {
	return &mergeBrokerProbes{
		broker: broker, apiBase: apiBase, clock: clk, log: log,
		parked: make(map[string]*parkedBrokerRepository), joint: make(map[string]bool), wake: make(chan struct{}, 1),
	}
}

func (p *mergeBrokerProbes) probe(ctx context.Context, repos []string, profile string) error {
	return p.broker.Probe(ctx, p.apiBase, repos, []string{profile})[profile]
}

func (p *mergeBrokerProbes) park(repo, profile string) {
	key := strings.ToLower(repo)
	state := p.parked[key]
	if state == nil {
		state = &parkedBrokerRepository{repo: repo, cause: p.capCause}
		p.parked[key] = state
	}
	if !slices.Contains(state.profiles, profile) {
		state.profiles = append(state.profiles, profile)
	}
}

func (p *mergeBrokerProbes) parkJointly(repos []string, profile string) {
	for _, repo := range repos {
		p.park(repo, profile)
	}
	p.joint[profile] = true
}

func (p *mergeBrokerProbes) askedWith(key string, state *parkedBrokerRepository, profile string) []string {
	repos := []string{state.repo}
	if !p.joint[profile] {
		return repos
	}
	others := slices.Sorted(maps.Keys(p.parked))
	for _, other := range others {
		if other != key && slices.Contains(p.parked[other].profiles, profile) {
			repos = append(repos, p.parked[other].repo)
		}
	}
	return repos
}

func (p *mergeBrokerProbes) servedTogether(repos []string, profile string) (resumed []string) {
	for _, repo := range repos {
		key := strings.ToLower(repo)
		state := p.parked[key]
		if state == nil {
			continue
		}
		state.profiles = slices.DeleteFunc(state.profiles, func(held string) bool { return held == profile })
		if len(state.profiles) == 0 {
			delete(p.parked, key)
			resumed = append(resumed, state.repo)
		}
	}
	return resumed
}

func (p *mergeBrokerProbes) startRecovery(ctx context.Context) {
	for _, state := range p.parked {
		p.log.WarnContext(ctx, "dispatch: merge bot and label writes parked", "repository", state.repo, "profiles", state.profiles,
			"error", state.cause, "next", "write demand, hourly try, broker recovery or restart")
	}
	if len(p.parked) > 0 {
		go p.recoverInBackground(ctx)
	}
}

func (p *mergeBrokerProbes) beforeWrite(ctx context.Context, repo string) error {
	if p == nil {
		return nil
	}
	key := strings.ToLower(repo)
	p.mu.Lock()
	state := p.parked[key]
	if state == nil {
		p.mu.Unlock()
		return nil
	}
	now := p.clock.Now()
	canTry := !p.trying && !now.Before(p.tryAt(now, state)) && ctx.Err() == nil
	if canTry {
		pending, _ := p.nextPending(now)
		canTry = pending == "" || pending == key
	}
	if !canTry {
		cause := state.cause
		if ctx.Err() == nil {
			state.pending = true
		}
		p.mu.Unlock()
		p.signal()
		return parkedBrokerWrite(repo, cause)
	}
	p.trying = true
	state.pending = false
	lastUnanswered := p.lastUnanswered
	profiles := slices.Clone(state.profiles)
	asked := make([][]string, len(profiles))
	for i, profile := range profiles {
		asked[i] = p.askedWith(key, state, profile)
	}
	p.mu.Unlock()

	var missing []string
	var cause error
	var served []int
	answeredAfterOutage := false
	for i, profile := range profiles {
		err := p.probe(ctx, asked[i], profile)
		if ctx.Err() != nil {
			cause = ctx.Err()
			missing = append(missing, profiles[i:]...)
			break
		}
		unanswered := brokertokens.Unanswered(err)
		answeredAfterOutage = answeredAfterOutage || lastUnanswered && !unanswered
		lastUnanswered = unanswered
		if unanswered {
			cause = err
			missing = append(missing, profiles[i:]...)
			break
		}
		if err != nil {
			cause = err
			missing = append(missing, profile)
			p.log.WarnContext(ctx, "dispatch: secrets broker refused a recovery profile", "repository", state.repo, "profile", profile, "error", err)
			continue
		}
		served = append(served, i)
	}

	p.mu.Lock()
	state.lastTry = p.clock.Now()
	p.nextTry = state.lastTry.Add(brokerRecoverySpacing)
	p.trying = false
	p.lastUnanswered = lastUnanswered
	if len(missing) == 0 {
		delete(p.parked, key)
	} else {
		state.profiles, state.cause = missing, cause
	}
	var resumed []string
	for _, i := range served {
		resumed = append(resumed, p.servedTogether(asked[i][1:], profiles[i])...)
	}
	if answeredAfterOutage {
		p.queueParked(key)
	}
	p.mu.Unlock()
	p.signal()
	for _, other := range resumed {
		p.log.InfoContext(ctx, "dispatch: merge bot and label writes resumed", "repository", other)
	}
	if len(missing) == 0 {
		p.log.InfoContext(ctx, "dispatch: merge bot and label writes resumed", "repository", state.repo)
		return nil
	}
	return parkedBrokerWrite(repo, cause)
}

func parkedBrokerWrite(repo string, cause error) error {
	return fmt.Errorf("writes to %s are parked until the secrets broker serves its required profiles: %w", repo, cause)
}

func (p *mergeBrokerProbes) tryAt(now time.Time, state *parkedBrokerRepository) time.Time {
	if !now.Before(p.parkedAt.Add(brokerHourlyRecovery)) {
		if nextHour := state.lastTry.Add(time.Hour); nextHour.After(p.nextTry) {
			return nextHour
		}
	}
	return p.nextTry
}

func (p *mergeBrokerProbes) queueParked(except string) {
	for key, state := range p.parked {
		if key != except {
			state.pending = true
		}
	}
}

func (p *mergeBrokerProbes) signal() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *mergeBrokerProbes) nextPending(now time.Time) (string, time.Time) {
	if p.trying {
		return "", time.Time{}
	}
	var selected string
	var earliest, lastTried time.Time
	for key, state := range p.parked {
		if !state.pending {
			continue
		}
		due := p.tryAt(now, state)
		older := state.lastTry.Before(lastTried) || state.lastTry.Equal(lastTried) && key < selected
		if earliest.IsZero() || due.Before(earliest) || due.Equal(earliest) && older {
			selected, earliest, lastTried = key, due, state.lastTry
		}
	}
	if now.Before(earliest) {
		return "", earliest
	}
	return selected, earliest
}

func (p *mergeBrokerProbes) recoverInBackground(ctx context.Context) {
	nextHour := p.parkedAt.Add(time.Hour)
	lastHour := p.parkedAt.Add(brokerHourlyRecovery)
	for ctx.Err() == nil {
		p.mu.Lock()
		if len(p.parked) == 0 {
			p.mu.Unlock()
			return
		}
		now := p.clock.Now()
		if !nextHour.IsZero() && !now.Before(nextHour) {
			p.queueParked("")
			elapsedHours := now.Sub(p.parkedAt) / time.Hour
			nextHour = p.parkedAt.Add((elapsedHours + 1) * time.Hour)
			if nextHour.After(lastHour) {
				nextHour = time.Time{}
			}
		}
		repo, due := p.nextPending(now)
		p.mu.Unlock()
		if repo != "" {
			_ = p.beforeWrite(ctx, repo)
			continue
		}
		if !nextHour.IsZero() && (due.IsZero() || nextHour.Before(due)) {
			due = nextHour
		}
		var tick <-chan time.Time
		var timer clock.Timer
		if !due.IsZero() {
			timer = p.clock.NewTimerAt(due)
			tick = timer.C()
		}
		select {
		case <-ctx.Done():
		case <-p.wake:
		case <-tick:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}
