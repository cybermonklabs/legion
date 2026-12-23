package main

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/store"
)

// mergeStateSubscribers answers mergestate's question, which sessions are subscribed to a pull
// request's topics, from the interest registry of every machine. The webhook routes open
// before the registry (main), so until set gives it one no pull request has a subscriber: a delivery
// then owes no read, and the listener's scan finds each subscribed pull request with no record once
// the registry is up. A stopped row's session is gone, so its kept topics owe no read until the
// session registers again.
type mergeStateSubscribers struct {
	registry atomic.Pointer[store.Registry]
	renames  ghrename.Renames
	// aliases maps each configured former name, spelled as its subjects are, to the current name
	// lowercased: a subject is case-sensitive and a GitHub name is not. set fills it before it
	// publishes the registry, which every reader loads first.
	aliases map[[2]string][2]string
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

// Sessions lists the sessions whose interest names p by its number and matches its merge-state
// topic (mergestate.NamesPullRequest), sorted.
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

// Subscriptions lists every pull request a session's interest names by its number, with its
// sessions, in the order of the first interest that names each.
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

// MovedRepository maps a persisted canonical former name, not a case-sensitive NATS subject.
func (s *mergeStateSubscribers) MovedRepository(p mergestate.PullRequest) (mergestate.PullRequest, bool) {
	for _, pair := range s.renames.Pairs() {
		if strings.EqualFold(pair.Former, p.Owner+"/"+p.Repo) {
			owner, repo, _ := strings.Cut(pair.Current, "/")
			return mergestate.PullRequest{Owner: owner, Repo: repo, Number: p.Number}, true
		}
	}
	return mergestate.PullRequest{}, false
}

// A standby serves webhooks. Its observer must record triggers even though only
// the pod holding the delivery term scans and publishes pending records.
type mergeStateReadiness struct {
	listener atomic.Pointer[mergestate.Listener]
	opened   chan struct{}
}

func newMergeStateReadiness() *mergeStateReadiness {
	return &mergeStateReadiness{opened: make(chan struct{})}
}

func (s *mergeStateReadiness) Observe(ctx context.Context, event string, body map[string]any) error {
	if listener := s.listener.Load(); listener != nil {
		return listener.Observe(ctx, event, body)
	}
	return nil
}

func (s *mergeStateReadiness) open(ctx context.Context, listener *mergestate.Listener, open func(context.Context) error, logger *slog.Logger) {
	defer close(s.opened)
	if retryMergeState(ctx, open, logger) {
		s.listener.Store(listener)
	}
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
	// Re-read subscriptions to cover webhooks that arrived before any pod could record them.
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
