package main

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

const recipientLaneReadTimeout = 500 * time.Millisecond

func recipientCounts(ctx context.Context, d *listenerDeps, topic, sender string, jetStream bool) (recipients, connected *int) {
	if !jetStream || !d.known.Opened() || d.registry.Servable() != nil {
		return nil, nil
	}
	if d.sessions.Servable() == nil {
		connected = new(int)
	}
	var holders store.LaneHolders
	if _, lane := bus.ControllerNoticeRole(topic); lane {
		readCtx, cancel := clock.WithShownTimeout(d.clk(), ctx, sendRequestBound(recipientLaneReadTimeout))
		read, err := d.registry.ReadLaneHolders(readCtx, []string{topic})
		cancel()
		if err != nil {
			return nil, nil
		}
		holders = read
	}
	judged := judgmentOf(topic, holders)
	visited, _ := ctx.Value(countVisitsKey{}).(func(from countStore, sessionID string))
	counted := map[string]struct{}{}
	var unregistered []string
	count := func(from countStore, sessionID string, topics []string) {
		if visited != nil {
			visited(from, sessionID)
		}
		if sessionID == sender {
			return
		}
		if from == knownSessionRecords {
			if row, followed := d.registry.Cached(sessionID); followed && len(row.Topics) != 0 {
				return
			}
		}
		if _, dup := counted[sessionID]; dup || !judged.keeps(sessionID, topics) {
			return
		}
		counted[sessionID] = struct{}{}
		if connected == nil {
			return
		}
		switch entry, state := d.sessions.Lookup(sessionID); {
		case registrationCounts(entry, state, session.Live), d.signs == nil && state == session.Live:
			*connected++
		default:
			unregistered = append(unregistered, sessionID)
		}
	}
	d.known.MatchEach(topic, func(record session.KnownSession) { count(knownSessionRecords, record.SessionID, record.Topics) })
	for _, interest := range d.registry.MatchAllMachines(topic) {
		count(interestRows, interest.SessionID, interest.Topics)
	}
	total := len(counted)
	if connected != nil {
		running, known := d.signs.running(ctx, unregistered)
		if !known {
			return &total, nil
		}
		*connected += running
	}
	return &total, connected
}

type countVisitsKey struct{}

type countStore uint8

const (
	knownSessionRecords countStore = iota
	interestRows
)

type recipientJudgment struct {
	holders store.LaneHolders
	subject string
	literal bool
	facts   map[string]topicFact
}

type topicFact struct {
	matches  bool
	wildcard bool
	weighed  bool
	private  bool
	takes    bool
}

func judgmentOf(subject string, holders store.LaneHolders) recipientJudgment {
	return recipientJudgment{
		holders: holders,
		subject: subject,
		literal: !bus.OverlapsPrivateStreamSubject(subject) && filterTakes(subject),
		facts:   map[string]topicFact{},
	}
}

func (j recipientJudgment) fact(topic string) topicFact {
	fact, read := j.facts[topic]
	if !read {
		fact = topicFact{
			matches:  slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return bus.SubjectContains(form, j.subject) }),
			wildcard: hasWildcardToken(topic),
		}
		j.facts[topic] = fact
	}
	return fact
}

func (j recipientJudgment) filtered(sessionID, topic string) bool {
	fact := j.fact(topic)
	if !fact.weighed {
		fact.weighed, fact.private, fact.takes = true, bus.OverlapsPrivateStreamSubject(topic), filterTakes(topic)
		j.facts[topic] = fact
	}
	return fact.takes && (!fact.private || j.holders.Keeps(sessionID, topic))
}

func (j recipientJudgment) keeps(sessionID string, topics []string) bool {
	if j.literal && slices.Contains(topics, j.subject) {
		return true
	}
	matched, wildcards := false, 0
	for _, topic := range topics {
		fact := j.fact(topic)
		if fact.wildcard {
			wildcards++
		}
		matched = matched || (fact.matches && j.filtered(sessionID, topic))
	}
	if !matched || wildcards < 2 {
		return matched
	}
	held := slices.DeleteFunc(slices.Clone(topics), func(topic string) bool { return !j.filtered(sessionID, topic) })
	return carriedFor(sessionID, held, j.subject)
}

// carriedFor reports whether a publish on subject, which some topic of topics matches, is one a
// session following topics is a recipient of: a topic of topics that matches subject, in one of
// its forms (contracts.TopicForms, as the stores' matchers read it), is not one the session's
// consumer filter leaves out by its fourth or fifth kind (sessionFilter). A registration of this
// build keeps such a topic out of the row and the record it writes (planWithoutLeftOut), but a row
// or a record an earlier build stored can hold one until the session's next registration, and its
// consumer delivers nothing on it. recipientJudgment.keeps asks it of the topics
// recipientJudgment.filtered holds, which hold no topic of the fourth kind (filterTakes), so the
// fifth is what it judges there.
//
// A set that can hold no such topic is judged without building the filter (mayLeaveOut), so a
// publish pays for the reduction only for a session whose topics could have fed one.
func carriedFor(sessionID string, topics []string, subject string) bool {
	return !mayLeaveOut(topics) || filterCarries(sessionID, topics, subject)
}

func mayLeaveOut(topics []string) bool {
	wildcards := 0
	for _, topic := range topics {
		if hasWildcardToken(topic) {
			wildcards++
		}
		if !strings.HasPrefix(topic, bus.NotificationTopicPrefix) || wildcards >= 2 {
			return true
		}
	}
	return false
}

func filterCarries(sessionID string, topics []string, subject string) bool {
	leftOut := filterLeftOuts.of(sessionID, topics)
	for _, topic := range topics {
		if slices.ContainsFunc(leftOut, func(left filterLeftOut) bool { return left.topic == topic }) {
			continue
		}
		if slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return bus.SubjectContains(form, subject) }) {
			return true
		}
	}
	return false
}

const leftOutCacheSize = 4096

type leftOutCache struct {
	mu      sync.Mutex
	entries map[string][]filterLeftOut
	reduced int
}

func (c *leftOutCache) of(sessionID string, topics []string) []filterLeftOut {
	key := sessionID + "\x00" + strings.Join(topics, "\x00")
	c.mu.Lock()
	leftOut, ok := c.entries[key]
	c.mu.Unlock()
	if ok {
		return leftOut
	}
	leftOut = sessionFilterLeftOut(sessionID, topics)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reduced++
	if c.entries == nil {
		c.entries = make(map[string][]filterLeftOut)
	}
	if len(c.entries) >= leftOutCacheSize {
		for dropped := range c.entries {
			delete(c.entries, dropped)
			if len(c.entries) <= leftOutCacheSize/2 {
				break
			}
		}
	}
	c.entries[key] = leftOut
	return leftOut
}

func (c *leftOutCache) isolate() (restore func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entries, reduced := c.entries, c.reduced
	c.entries, c.reduced = nil, 0
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.entries, c.reduced = entries, reduced
	}
}

func (c *leftOutCache) reductions() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reduced
}

var filterLeftOuts leftOutCache
