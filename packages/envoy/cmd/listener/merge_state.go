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
	// The subject index and NamesPullRequest keep a topic's own spelling, but GitHub matches names
	// without letter case: a session subscribed to cybermonklabs/legion#6058, or to a former name in
	// another case than the configured rename, subscribes to GitHub's CyberMonkLabs/Legion#6058 too.
	// A registry that cannot list keeps the index's answer.
	if interests, err := registry.List(); err == nil {
		for _, interest := range interests {
			if interest.Stopped {
				continue
			}
			if slices.ContainsFunc(interest.Topics, func(topic string) bool {
				named, ok := mergestate.NamesPullRequest(topic)
				if !ok || named.Number != want.Number {
					return false
				}
				if current, ok := s.current(named.Owner, named.Repo); ok {
					named.Owner, named.Repo = current[0], current[1]
				}
				return strings.EqualFold(named.Owner, want.Owner) && strings.EqualFold(named.Repo, want.Repo)
			}) {
				sessions = append(sessions, interest.SessionID)
			}
		}
	}
	slices.Sort(sessions)
	return slices.Compact(sessions)
}

// current is the current name of a repository a rename configures under the former owner and
// repo, matched without letter case (the alias keys keep the rename's spelling).
func (s *mergeStateSubscribers) current(owner, repo string) ([2]string, bool) {
	for former, current := range s.aliases {
		if strings.EqualFold(former[0], owner) && strings.EqualFold(former[1], repo) {
			return current, true
		}
	}
	return [2]string{}, false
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
			if current, ok := s.current(p.Owner, p.Repo); ok {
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
	listener atomic.Pointer[mergestate.Listener]
}

func (s *mergeStateReadiness) Observe(ctx context.Context, event string, body map[string]any) error {
	if listener := s.listener.Load(); listener != nil {
		return listener.Observe(ctx, event, body)
	}
	return nil
}

func (s *mergeStateReadiness) run(ctx context.Context, listener *mergestate.Listener, open func(context.Context) error, logger *slog.Logger) {
	delay := time.Second
	for {
		err := open(ctx)
		if err == nil {
			s.listener.Store(listener)
			err = listener.RefreshSubscribed(ctx)
		}
		if err == nil {
			logger.Info("listener merge state ready")
			listener.Run(ctx)
			return
		}
		if ctx.Err() == nil {
			logger.Warn("merge-state store unavailable; existing webhooks remain open", "error", err, "retry_after", delay)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		delay = min(2*delay, time.Minute)
	}
}
