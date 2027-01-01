package main

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ghrename"
	"github.com/cybermonklabs/legion/packages/envoy/internal/mergestate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
)

type mergeStateSubscribers struct {
	registry atomic.Pointer[store.Registry]
	renames  ghrename.Renames
	aliases  map[[2]string][2]string
}

func (s *mergeStateSubscribers) set(registry *store.Registry) {
	for _, pair := range s.renames.Pairs() {
		formerOwner, formerRepo, _ := strings.Cut(pair.Former, "/")
		currentOwner, currentRepo, _ := strings.Cut(pair.Current, "/")
		if s.aliases == nil {
			s.aliases = make(map[[2]string][2]string)
		}
		s.aliases[[2]string{contracts.SanitizeSubjectSegment(formerOwner), contracts.SanitizeSubjectSegment(formerRepo)}] =
			[2]string{contracts.SanitizeSubjectSegment(strings.ToLower(currentOwner)), contracts.SanitizeSubjectSegment(strings.ToLower(currentRepo))}
	}
	s.registry.Store(registry)
}

func (s *mergeStateSubscribers) Sessions(p mergestate.PullRequest) []string {
	registry := s.registry.Load()
	if registry == nil {
		return nil
	}
	want := mergestate.PullRequest{Owner: contracts.SanitizeSubjectSegment(p.Owner), Repo: contracts.SanitizeSubjectSegment(p.Repo), Number: p.Number}
	var sessions []string
	collect := func(want mergestate.PullRequest) {
		for _, interest := range registry.MatchAllMachines(mergestate.Topic(want)) {
			if interest.Stopped {
				continue
			}
			if slices.ContainsFunc(interest.Topics, func(topic string) bool {
				named, ok := mergestate.NamesPullRequest(topic)
				return ok && named == want
			}) {
				sessions = append(sessions, interest.SessionID)
			}
		}
	}
	collect(want)
	for former, current := range s.aliases {
		if strings.EqualFold(current[0], want.Owner) && strings.EqualFold(current[1], want.Repo) {
			collect(mergestate.PullRequest{Owner: former[0], Repo: former[1], Number: p.Number})
		}
	}
	slices.Sort(sessions)
	return slices.Compact(sessions)
}

func (s *mergeStateSubscribers) Subscriptions() ([]mergestate.Subscription, error) {
	registry := s.registry.Load()
	if registry == nil {
		return nil, nil
	}
	interests, err := registry.List()
	if err != nil {
		return nil, err
	}
	index := map[mergestate.PullRequest]int{}
	var out []mergestate.Subscription
	for _, interest := range interests {
		if interest.Stopped {
			continue
		}
		for _, topic := range interest.Topics {
			p, ok := mergestate.NamesPullRequest(topic)
			if !ok {
				continue
			}
			if current, ok := s.aliases[[2]string{p.Owner, p.Repo}]; ok {
				p.Owner, p.Repo = current[0], current[1]
			}
			p.TopicOnly = true
			k, seen := index[p]
			if !seen {
				k = len(out)
				index[p] = k
				out = append(out, mergestate.Subscription{PullRequest: p})
			}
			if !slices.Contains(out[k].Sessions, interest.SessionID) {
				out[k].Sessions = append(out[k].Sessions, interest.SessionID)
			}
		}
	}
	for k := range out {
		slices.Sort(out[k].Sessions)
	}
	return out, nil
}

func (s *mergeStateSubscribers) MovedRepository(p mergestate.PullRequest) (mergestate.PullRequest, bool) {
	for _, pair := range s.renames.Pairs() {
		if strings.EqualFold(pair.Former, p.Owner+"/"+p.Repo) {
			owner, repo, _ := strings.Cut(pair.Current, "/")
			return mergestate.PullRequest{Owner: owner, Repo: repo, Number: p.Number}, true
		}
	}
	return mergestate.PullRequest{}, false
}

type mergeStateReadiness struct {
	listener       atomic.Pointer[mergestate.Listener]
	missed         atomic.Bool
	opened         chan struct{}
	requireDurable bool
}

func newMergeStateReadiness(requireDurable bool) *mergeStateReadiness {
	return &mergeStateReadiness{opened: make(chan struct{}), requireDurable: requireDurable}
}

func (s *mergeStateReadiness) Observe(ctx context.Context, event string, body map[string]any) error {
	s.missed.Store(true)
	if listener := s.listener.Load(); listener != nil {
		return listener.Observe(ctx, event, body)
	}
	if s.requireDurable && (event == "push" || event == "pull_request") {
		return errors.New("merge-state store is not open")
	}
	return nil
}

func (s *mergeStateReadiness) open(ctx context.Context, listener *mergestate.Listener, open func(context.Context) error, logger *slog.Logger) {
	defer close(s.opened)
	if retryMergeState(ctx, open, logger) {
		s.listener.Store(listener)
		if s.missed.Load() {
			retryMergeState(ctx, listener.RefreshSubscribed, logger)
		}
	}
}

func (s *mergeStateReadiness) startPushes(ctx context.Context, client mergestate.Watched) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-s.opened
		listener := s.listener.Load()
		if listener == nil {
			return
		}
		watching, stopWatching := context.WithCancel(context.WithoutCancel(ctx))
		watched := make(chan struct{})
		go func() {
			defer close(watched)
			listener.WatchPushes(watching, client)
		}()
		listener.RunPushes(ctx)
		stopWatching()
		<-watched
	}()
	return done
}

func (s *mergeStateReadiness) run(ctx context.Context, logger *slog.Logger) {
	select {
	case <-ctx.Done():
		return
	case <-s.opened:
	}
	listener := s.listener.Load()
	if listener == nil {
		return
	}
	if retryMergeState(ctx, listener.RefreshSubscribed, logger) {
		logger.Info("listener merge state ready")
		listener.Run(ctx)
	}
}

func retryMergeState(ctx context.Context, attempt func(context.Context) error, logger *slog.Logger) bool {
	delay := time.Second
	for ctx.Err() == nil {
		err := attempt(ctx)
		if err == nil {
			return true
		}
		if ctx.Err() == nil {
			logger.Warn("merge-state store unavailable; existing webhooks remain open", "error", err, "retry_after", delay)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
		delay = min(2*delay, time.Minute)
	}
	return false
}
