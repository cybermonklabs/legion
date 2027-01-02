package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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

	mu      sync.Mutex
	parked  []*parkedBrokerProbe
	lastTry time.Time
	trying  bool
	demand  bool
	running bool
	tried   chan struct{}
	wake    chan struct{}
}

type parkedBrokerProbe struct {
	repos   []string
	profile string
	cause   error
	refused bool
}

func newMergeBrokerProbes(broker *brokertokens.Client, apiBase string, clk clock.Clock, log *slog.Logger) *mergeBrokerProbes {
	return &mergeBrokerProbes{broker: broker, apiBase: apiBase, clock: clk, log: log, wake: make(chan struct{}, 1)}
}

func (p *mergeBrokerProbes) probe(ctx context.Context, repos []string, profile string) error {
	return p.broker.Probe(ctx, p.apiBase, repos, []string{profile})[profile]
}

func (p *mergeBrokerProbes) park(repo, profile string) {
	p.parkJointly([]string{repo}, profile)
}

func (p *mergeBrokerProbes) parkJointly(repos []string, profile string) {
	p.parked = append(p.parked, &parkedBrokerProbe{repos: slices.Clone(repos), profile: profile, cause: p.capCause})
}

func (p *mergeBrokerProbes) startRecovery(ctx context.Context) {
	for _, parked := range p.parked {
		p.log.WarnContext(ctx, "dispatch: merge bot and label writes parked", "repositories", parked.repos, "profile", parked.profile,
			"error", parked.cause, "next", "write demand, hourly try, broker recovery or restart")
	}
	if len(p.parked) > 0 {
		p.mu.Lock()
		p.running = true
		p.mu.Unlock()
		go p.recoverInBackground(ctx)
	}
}

func (p *mergeBrokerProbes) beforeWrite(ctx context.Context, repo string) error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	if len(p.parked) == 0 {
		p.mu.Unlock()
		return nil
	}
	if ctx.Err() != nil || !p.running {
		err := p.heldWrite(repo)
		p.mu.Unlock()
		return err
	}
	p.demand = true
	now := p.clock.Now()
	if p.trying || now.Before(p.tryAt(now)) {
		err := p.heldWrite(repo)
		p.mu.Unlock()
		p.signal()
		return err
	}
	if p.tried == nil {
		p.tried = make(chan struct{})
	}
	tried := p.tried
	p.mu.Unlock()
	p.signal()
	select {
	case <-tried:
	case <-ctx.Done():
	}
	p.mu.Lock()
	err := p.heldWrite(repo)
	p.mu.Unlock()
	return err
}

func (p *mergeBrokerProbes) try(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for len(p.parked) > 0 && ctx.Err() == nil {
		next := p.parked[0]
		p.mu.Unlock()
		err := p.probe(ctx, next.repos, next.profile)
		p.mu.Lock()
		if ctx.Err() != nil {
			break
		}
		if err != nil {
			next.cause, next.refused = err, !brokertokens.Unanswered(err)
			if next.refused {
				p.log.WarnContext(ctx, "dispatch: secrets broker refused a recovery profile", "repositories", next.repos, "profile", next.profile,
					"error", err, "next", "write demand or hourly try, at most once an hour")
			}
			break
		}
		p.parked = p.parked[1:]
		p.logConfirmed(ctx, next.repos)
	}
	p.lastTry = p.clock.Now()
	p.trying = false
}

func (p *mergeBrokerProbes) logConfirmed(ctx context.Context, repos []string) {
	if len(p.parked) == 0 {
		p.log.InfoContext(ctx, "dispatch: merge bot and label writes resumed")
		return
	}
	for _, repo := range repos {
		if p.parkedFor(repo) == nil {
			p.log.InfoContext(ctx, "dispatch: merge bot and label profiles confirmed; writes wait for every parked repository",
				"repository", repo, "parked", p.parked[0].repos[0])
		}
	}
}

func (p *mergeBrokerProbes) parkedFor(repo string) *parkedBrokerProbe {
	for _, parked := range p.parked {
		if slices.ContainsFunc(parked.repos, func(held string) bool { return strings.EqualFold(held, repo) }) {
			return parked
		}
	}
	return nil
}

func (p *mergeBrokerProbes) heldWrite(repo string) error {
	if len(p.parked) == 0 {
		return nil
	}
	if own := p.parkedFor(repo); own != nil {
		return parkedBrokerWrite(repo, own.cause)
	}
	first := p.parked[0]
	return heldBrokerWrite(repo, first.repos[0], first.cause)
}

func parkedBrokerWrite(repo string, cause error) error {
	return fmt.Errorf("writes to %s are parked until the secrets broker serves its required profiles: %w", repo, cause)
}

func heldBrokerWrite(repo, held string, cause error) error {
	return fmt.Errorf("writes to %s wait, as the start before its cap waits, until the secrets broker serves every repository's profiles; %s is still parked: %w",
		repo, held, cause)
}

func (p *mergeBrokerProbes) tryAt(now time.Time) time.Time {
	if p.parked[0].refused || !now.Before(p.parkedAt.Add(brokerHourlyRecovery)) {
		return p.lastTry.Add(time.Hour)
	}
	return p.lastTry.Add(brokerRecoverySpacing)
}

func (p *mergeBrokerProbes) signal() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *mergeBrokerProbes) recoverInBackground(ctx context.Context) {
	defer p.stopRecovery()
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
			p.demand = true
			elapsedHours := now.Sub(p.parkedAt) / time.Hour
			nextHour = p.parkedAt.Add((elapsedHours + 1) * time.Hour)
			if nextHour.After(lastHour) {
				nextHour = time.Time{}
			}
		}
		if p.demand && !now.Before(p.tryAt(now)) {
			p.demand, p.trying = false, true
			tried := p.tried
			p.tried = nil
			p.mu.Unlock()
			p.try(ctx)
			if tried != nil {
				close(tried)
			}
			continue
		}
		var due time.Time
		if p.demand {
			due = p.tryAt(now)
		}
		p.mu.Unlock()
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

func (p *mergeBrokerProbes) stopRecovery() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.running = false
	if p.tried != nil {
		close(p.tried)
		p.tried = nil
	}
}
