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
	joint          map[string][]string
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
		parked: make(map[string]*parkedBrokerRepository), joint: make(map[string][]string), wake: make(chan struct{}, 1),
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
	p.joint[profile] = slices.Clone(repos)
}

func (p *mergeBrokerProbes) askedWith(key string, state *parkedBrokerRepository, profile string, now time.Time) []string {
	order, joint := p.joint[profile]
	if !joint {
		return []string{state.repo}
	}
	var repos []string
	for _, repo := range order {
		other := strings.ToLower(repo)
		held := p.parked[other]
		switch {
		case other == key:
			repos = append(repos, state.repo)
		case held != nil && slices.Contains(held.profiles, profile) && !now.Before(p.tryAt(now, held)):
			repos = append(repos, held.repo)
		}
	}
	if !slices.Contains(repos, state.repo) {
		repos = append([]string{state.repo}, repos...)
	}
	return repos
}

func (p *mergeBrokerProbes) claimDemand(repo string, profiles []string, asked [][]string) map[string][]string {
	covered := map[string][]string{}
	for i, profile := range profiles {
		for _, other := range asked[i] {
			if other != repo {
				covered[other] = append(covered[other], profile)
			}
		}
	}
	claimed := map[string][]string{}
	for other, with := range covered {
		state := p.parked[strings.ToLower(other)]
		if state != nil && state.pending && allIn(state.profiles, with) {
			state.pending = false
			claimed[other] = with
		}
	}
	return claimed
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
		held := p.holding()
		if held == nil {
			p.mu.Unlock()
			return nil
		}
		if ctx.Err() == nil {
			p.queueParked("", nil)
		}
		p.mu.Unlock()
		p.signal()
		return heldBrokerWrite(repo, held)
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
		asked[i] = p.askedWith(key, state, profile, now)
	}
	claimed := p.claimDemand(state.repo, profiles, asked)
	p.mu.Unlock()

	var missing []string
	var cause error
	served := map[string][]string{}
	together := map[string]*jointTry{}
	answeredAfterOutage := false
	for i, profile := range profiles {
		read, err := p.broker.ProbeEach(ctx, p.apiBase, asked[i], profile)
		answers := []error{err}
		if err == nil {
			answers = nil
			for _, other := range asked[i] {
				if result, wasRead := read[other]; wasRead {
					answers = append(answers, result)
				}
			}
			var wasRead bool
			if err, wasRead = read[state.repo]; !wasRead {
				err = answers[len(answers)-1]
			}
		}
		for _, other := range asked[i] {
			if other == state.repo {
				continue
			}
			result, wasRead := read[other]
			if read != nil && !wasRead {
				continue
			}
			try := together[other]
			if try == nil {
				try = &jointTry{}
				together[other] = try
			}
			try.profiles = append(try.profiles, profile)
			switch {
			case wasRead && result == nil:
				served[profile] = append(served[profile], other)
			case wasRead && !brokertokens.Unanswered(result):
				try.refusal = result
			}
		}
		if ctx.Err() != nil {
			cause = ctx.Err()
			missing = append(missing, profiles[i:]...)
			break
		}
		for _, answer := range answers {
			unanswered := brokertokens.Unanswered(answer)
			answeredAfterOutage = answeredAfterOutage || lastUnanswered && !unanswered
			lastUnanswered = unanswered
		}
		if brokertokens.Unanswered(err) {
			cause = err
			missing = append(missing, profiles[i:]...)
			break
		}
		if err != nil {
			cause = err
			missing = append(missing, profile)
			p.log.WarnContext(ctx, "dispatch: secrets broker refused a recovery profile", "repository", state.repo, "profile", profile, "error", err)
		}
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
	for _, profile := range profiles {
		resumed = append(resumed, p.servedTogether(served[profile], profile)...)
	}
	if answeredAfterOutage {
		p.queueParked(key, together)
	}
	for other, try := range together {
		p.triedTogether(other, try, state.lastTry)
	}
	for other, with := range claimed {
		if held := p.parked[strings.ToLower(other)]; held != nil && (together[other] == nil || len(together[other].profiles) < len(with)) {
			held.pending = true
		}
	}
	held := p.holding()
	p.mu.Unlock()
	p.signal()
	for _, other := range resumed {
		p.logConfirmed(ctx, other, held)
	}
	if len(missing) > 0 {
		return parkedBrokerWrite(repo, cause)
	}
	p.logConfirmed(ctx, state.repo, held)
	if held != nil {
		return heldBrokerWrite(repo, held)
	}
	return nil
}

type jointTry struct {
	profiles []string
	refusal  error
}

func (p *mergeBrokerProbes) triedTogether(repo string, try *jointTry, at time.Time) {
	state := p.parked[strings.ToLower(repo)]
	if state == nil {
		return
	}
	state.lastTry = at
	if try.refusal != nil {
		state.cause = try.refusal
	}
}

type heldRepository struct {
	repo  string
	cause error
}

func (p *mergeBrokerProbes) holding() *heldRepository {
	if len(p.parked) == 0 {
		return nil
	}
	state := p.parked[slices.Min(slices.Collect(maps.Keys(p.parked)))]
	return &heldRepository{repo: state.repo, cause: state.cause}
}

func (p *mergeBrokerProbes) logConfirmed(ctx context.Context, repo string, held *heldRepository) {
	if held == nil {
		p.log.InfoContext(ctx, "dispatch: merge bot and label writes resumed", "repository", repo)
		return
	}
	p.log.InfoContext(ctx, "dispatch: merge bot and label profiles confirmed; writes wait for every parked repository", "repository", repo, "parked", held.repo)
}

func parkedBrokerWrite(repo string, cause error) error {
	return fmt.Errorf("writes to %s are parked until the secrets broker serves its required profiles: %w", repo, cause)
}

func heldBrokerWrite(repo string, held *heldRepository) error {
	return fmt.Errorf("writes to %s wait, as the start before its cap waits, until the secrets broker serves every repository's profiles; %s is still parked: %w",
		repo, held.repo, held.cause)
}

func (p *mergeBrokerProbes) tryAt(now time.Time, state *parkedBrokerRepository) time.Time {
	if !now.Before(p.parkedAt.Add(brokerHourlyRecovery)) {
		if nextHour := state.lastTry.Add(time.Hour); nextHour.After(p.nextTry) {
			return nextHour
		}
	}
	return p.nextTry
}

func (p *mergeBrokerProbes) queueParked(except string, tried map[string]*jointTry) {
	for key, state := range p.parked {
		if try := tried[state.repo]; key != except && (try == nil || !allIn(state.profiles, try.profiles)) {
			state.pending = true
		}
	}
}

func allIn(profiles, with []string) bool {
	return !slices.ContainsFunc(profiles, func(profile string) bool { return !slices.Contains(with, profile) })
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
			p.queueParked("", nil)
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
