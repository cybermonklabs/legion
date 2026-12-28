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
	// formers maps a configured former name's owner and repository, in lower case, to the current
	// name aliases maps it to.
	formers map[[2]string][2]string
	// folded maps each pull request a live row's topic names, after the alias map and without
	// letter case (foldedPullRequest), to the rows' sessions. Subscriptions, which the listener's
	// scan calls first, rebuilds it from the one registry listing a scan makes; Sessions lists the
	// registry itself when the index is foldedIndexAge old.
	folded atomic.Pointer[foldedMatches]
	// now is the clock of the folded index's age; nil is time.Now.
	now func() time.Time
	// list lists the registry's rows; nil is the registry's List. A test pauses a build with it.
	list func(*store.Registry) ([]store.Interest, error)
}

// foldedMatches is a folded index and the time it was built.
type foldedMatches struct {
	built    time.Time
	sessions map[mergestate.PullRequest][]string
}

// foldedIndexAge is the age at which Sessions lists the registry itself in place of the folded
// index the scans build. So a session that subscribes in another letter case is a session of the
// pull request at the latest this long after its row reaches the registry's cache, also when a
// scan runs late (Listener.Run runs scans and publication passes on one goroutine) or fails,
// whenever the registry can list.
const foldedIndexAge = 2 * mergestate.ScanInterval

func (s *mergeStateSubscribers) set(registry *store.Registry) {
	for _, pair := range s.renames.Pairs() {
		formerOwner, formerRepo, _ := strings.Cut(pair.Former, "/")
		currentOwner, currentRepo, _ := strings.Cut(pair.Current, "/")
		if s.aliases == nil {
			s.aliases = make(map[[2]string][2]string)
			s.formers = make(map[[2]string][2]string)
		}
		former := [2]string{contracts.SanitizeSubjectSegment(formerOwner), contracts.SanitizeSubjectSegment(formerRepo)}
		current := [2]string{contracts.SanitizeSubjectSegment(strings.ToLower(currentOwner)), contracts.SanitizeSubjectSegment(strings.ToLower(currentRepo))}
		s.aliases[former] = current
		s.formers[[2]string{strings.ToLower(former[0]), strings.ToLower(former[1])}] = current
	}
	s.registry.Store(registry)
	s.folded.Store(nil)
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
	// The folded index names the candidates; the cached row confirms each one is live and still
	// names the pull request, so a row that stopped or changed since the index was built is not one.
	for _, session := range s.foldedIndex(registry)[foldedPullRequest(want)] {
		if row, ok := registry.Cached(session); ok && !row.Stopped && slices.ContainsFunc(row.Topics, func(topic string) bool {
			named, ok := s.namedCurrent(topic)
			return ok && foldedPullRequest(named) == foldedPullRequest(want)
		}) {
			sessions = append(sessions, session)
		}
	}
	slices.Sort(sessions)
	return slices.Compact(sessions)
}

// current is the current name of a repository a rename configures under the former owner and
// repo, matched without letter case (the alias keys keep the rename's spelling).
func (s *mergeStateSubscribers) current(owner, repo string) ([2]string, bool) {
	current, ok := s.formers[[2]string{strings.ToLower(owner), strings.ToLower(repo)}]
	return current, ok
}

// namedCurrent is the pull request topic names, under the current name where a rename configures
// the topic's repository as a former name.
func (s *mergeStateSubscribers) namedCurrent(topic string) (mergestate.PullRequest, bool) {
	p, ok := mergestate.NamesPullRequest(topic)
	if !ok {
		return mergestate.PullRequest{}, false
	}
	if current, ok := s.current(p.Owner, p.Repo); ok {
		p.Owner, p.Repo = current[0], current[1]
	}
	return p, true
}

// foldedPullRequest is p's owner, repository and number without letter case: the key of the folded
// index.
func foldedPullRequest(p mergestate.PullRequest) mergestate.PullRequest {
	return mergestate.PullRequest{Owner: strings.ToLower(p.Owner), Repo: strings.ToLower(p.Repo), Number: p.Number}
}

// foldedIndex is the folded index Subscriptions last built, or one built now from a registry
// listing when none was built since the registry was set or the last one is foldedIndexAge old. A
// registry that cannot list keeps the last index, or gives none, and Sessions keeps the subject
// index's answer.
func (s *mergeStateSubscribers) foldedIndex(registry *store.Registry) map[mergestate.PullRequest][]string {
	index := s.folded.Load()
	if index != nil && s.clock().Sub(index.built) < foldedIndexAge {
		return index.sessions
	}
	_, sessions, err := s.buildIndex(registry)
	if err != nil {
		if index != nil {
			return index.sessions
		}
		return nil
	}
	return sessions
}

// buildIndex lists the registry and keeps the folded index of the listing, stamped with the clock
// read before the listing, so an index is no younger than the registry state it holds. A build
// keeps its index only when the stored one is not from a later listing (stamped later), so a slow
// build does not replace a newer index. It returns the rows it listed and the index to read.
func (s *mergeStateSubscribers) buildIndex(registry *store.Registry) ([]store.Interest, map[mergestate.PullRequest][]string, error) {
	built := s.clock()
	interests, err := s.rows(registry)
	if err != nil {
		return nil, nil, err
	}
	next := &foldedMatches{built: built, sessions: s.indexRows(interests)}
	for {
		stored := s.folded.Load()
		if stored != nil && stored.built.After(built) {
			return interests, stored.sessions, nil
		}
		if s.folded.CompareAndSwap(stored, next) {
			return interests, next.sessions, nil
		}
	}
}

func (s *mergeStateSubscribers) clock() time.Time {
	if s.now == nil {
		return time.Now()
	}
	return s.now()
}

func (s *mergeStateSubscribers) rows(registry *store.Registry) ([]store.Interest, error) {
	if s.list != nil {
		return s.list(registry)
	}
	return registry.List()
}

// indexRows is the folded index of the live rows' merge-state topics: one pass over the rows and
// their topics. A row is one session, so a set of the pull requests each row names keeps a session
// once under each.
func (s *mergeStateSubscribers) indexRows(interests []store.Interest) map[mergestate.PullRequest][]string {
	index := map[mergestate.PullRequest][]string{}
	for _, interest := range interests {
		if interest.Stopped {
			continue
		}
		var named map[mergestate.PullRequest]bool
		for _, topic := range interest.Topics {
			p, ok := s.namedCurrent(topic)
			if !ok || named[foldedPullRequest(p)] {
				continue
			}
			if named == nil {
				named = map[mergestate.PullRequest]bool{}
			}
			named[foldedPullRequest(p)] = true
			index[foldedPullRequest(p)] = append(index[foldedPullRequest(p)], interest.SessionID)
		}
	}
	return index
}

func (s *mergeStateSubscribers) Subscriptions() ([]mergestate.Subscription, error) {
	registry := s.registry.Load()
	if registry == nil {
		return nil, nil
	}
	interests, _, err := s.buildIndex(registry)
	if err != nil {
		return nil, err
	}
	index := map[mergestate.PullRequest]int{}
	var out []mergestate.Subscription
	for _, interest := range interests {
		if interest.Stopped {
			continue
		}
		var named map[mergestate.PullRequest]bool
		for _, topic := range interest.Topics {
			p, ok := s.namedCurrent(topic)
			if !ok || named[p] {
				continue
			}
			if named == nil {
				named = map[mergestate.PullRequest]bool{}
			}
			named[p] = true
			p.TopicOnly = true
			k, seen := index[p]
			if !seen {
				k = len(out)
				index[p] = k
				out = append(out, mergestate.Subscription{PullRequest: p})
			}
			out[k].Sessions = append(out[k].Sessions, interest.SessionID)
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
