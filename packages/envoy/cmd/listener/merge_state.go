package main

import (
	"context"
	"errors"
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
	lists   atomic.Pointer[followLists]
	renames ghrename.Renames
	aliases map[[2]string][2]string
}

type followLists struct {
	registry *store.Registry
	log      *store.ListFollowers
	logger   *slog.Logger
}

var errFollowListsNotOpen = errors.New("the lists of who follows a pull request are not open yet")

func (s *mergeStateSubscribers) set(registry *store.Registry, log *store.ListFollowers, logger *slog.Logger) {
	for _, pair := range s.renames.Pairs() {
		formerOwner, formerRepo, _ := strings.Cut(pair.Former, "/")
		currentOwner, currentRepo, _ := strings.Cut(pair.Current, "/")
		if s.aliases == nil {
			s.aliases = make(map[[2]string][2]string)
		}
		s.aliases[[2]string{contracts.SanitizeSubjectSegment(formerOwner), contracts.SanitizeSubjectSegment(formerRepo)}] =
			[2]string{contracts.SanitizeSubjectSegment(strings.ToLower(currentOwner)), contracts.SanitizeSubjectSegment(strings.ToLower(currentRepo))}
	}
	s.lists.Store(&followLists{registry: registry, log: log, logger: logger})
}

func (s *mergeStateSubscribers) names(p mergestate.PullRequest) []mergestate.PullRequest {
	names := []mergestate.PullRequest{{Owner: contracts.SanitizeSubjectSegment(p.Owner), Repo: contracts.SanitizeSubjectSegment(p.Repo), Number: p.Number}}
	for former, current := range s.aliases {
		if strings.EqualFold(current[0], names[0].Owner) && strings.EqualFold(current[1], names[0].Repo) {
			names = append(names, mergestate.PullRequest{Owner: former[0], Repo: former[1], Number: p.Number})
		}
	}
	return names
}

func (s *mergeStateSubscribers) Read(ctx context.Context, pulls ...mergestate.PullRequest) (mergestate.Followers, error) {
	lists := s.lists.Load()
	if lists == nil {
		return nil, errFollowListsNotOpen
	}
	listed, err := s.inLog(ctx, lists.log, pulls)
	if err != nil {
		lists.logger.Warn("merge state goes by the interest registry alone: the lists in the log cannot be read at the moment",
			slog.Int("pull_requests", len(pulls)), slog.String("error", err.Error()))
	}
	followers := &mergeStateFollowers{subscribers: s, registry: lists.registry, whole: err == nil, listed: listed, byPull: map[mergestate.PullRequest][]string{}}
	for _, interest := range listed {
		for _, topic := range interest.Topics {
			if p, ok := mergestate.NamesPullRequest(topic); ok {
				followers.byPull[p] = append(followers.byPull[p], interest.SessionID)
			}
		}
	}
	return followers, nil
}

func (s *mergeStateSubscribers) inLog(ctx context.Context, log *store.ListFollowers, pulls []mergestate.PullRequest) ([]store.Interest, error) {
	if log == nil {
		return nil, nil
	}
	if len(pulls) == 0 {
		return log.List(ctx)
	}
	var subjects []string
	for _, p := range pulls {
		for _, name := range s.names(p) {
			subjects = append(subjects, mergestate.Topic(name))
		}
	}
	return log.Following(ctx, subjects...)
}

// mergeStateFollowers joins the two places that say what a session follows: the interest registry, for a
// session that the listener delivers to, and the lists in the log, for every other one. A session can be in
// both while it moves.
type mergeStateFollowers struct {
	subscribers *mergeStateSubscribers
	registry    *store.Registry
	whole       bool
	listed      []store.Interest
	byPull      map[mergestate.PullRequest][]string
}

func (f *mergeStateFollowers) Whole() bool { return f.whole }

func (f *mergeStateFollowers) Sessions(p mergestate.PullRequest) []string {
	var sessions []string
	for _, want := range f.subscribers.names(p) {
		for _, interest := range f.registry.MatchAllMachines(mergestate.Topic(want)) {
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
		sessions = append(sessions, f.byPull[want]...)
	}
	slices.Sort(sessions)
	return slices.Compact(sessions)
}

func (f *mergeStateFollowers) Subscriptions() ([]mergestate.Subscription, error) {
	interests, err := f.registry.List()
	if err != nil {
		return nil, err
	}
	index := map[mergestate.PullRequest]int{}
	var out []mergestate.Subscription
	for _, interest := range slices.Concat(interests, f.listed) {
		if interest.Stopped {
			continue
		}
		for _, topic := range interest.Topics {
			p, ok := mergestate.NamesPullRequest(topic)
			if !ok {
				continue
			}
			if current, ok := f.subscribers.aliases[[2]string{p.Owner, p.Repo}]; ok {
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
