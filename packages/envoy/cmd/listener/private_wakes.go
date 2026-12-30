package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

const (
	privateWakesUnsentMetric = "envoy_listener_private_wakes_unsent_total"
	privateWakesUnsentLine   = "listener sends no wake now: the rule of private projects gives it no subject"
	heldWakesGivenUpLine     = "listener gave up wakes that it held"

	unsentListUnread     = "list_unread"
	unsentSessionUnread  = "session_unread"
	unsentProjectsDiffer = "projects_differ"
	unsentHostListener   = "host_listener"
	unsentGivenUp        = "given_up"
)

const heldWakeMax = time.Hour

func newPrivateWakesUnsentCounter(met *metrics.Registry) *metrics.FixedCounter {
	return met.NewFixedCounter(privateWakesUnsentMetric,
		"Wakes this listener did not send when they were due, at most one for each wake, reason and five-minute interval, by reason: list_unread, it could not read which projects are private, and holds the wake; session_unread, a project is private and it could not read whose session the wake names, and holds the wake; projects_differ, the event is a private project's, which only some of the session's records name; host_listener, the wake is a private project's and a host's listener may not publish it; given_up, a wake it held reached the bound of its hold",
		metrics.Label{Name: "reason", Values: []string{unsentListUnread, unsentSessionUnread, unsentProjectsDiffer, unsentHostListener, unsentGivenUp}})
}

type wakeEvent struct {
	projects []string
	lane     bool
}

func wakeEventOf(item contracts.Envelope, subject string) wakeEvent {
	projects := contracts.SubjectProjects(item.Topic)
	if subject != "" && subject != item.Topic {
		projects = append(projects, contracts.SubjectProjects(subject)...)
	}
	if item.Role != "" {
		projects = append(projects, roleWakeEvent(item.Role).projects...)
	}
	return wakeEvent{projects: projects}
}

func roleWakeEvent(role string) wakeEvent {
	return wakeEvent{projects: contracts.SubjectProjects(contracts.RoleTopicPrefix + role)}
}

type wakeSession struct {
	owner  string
	unread bool
	scopes []sessionScope
}

func (s wakeSession) differs(project string) bool {
	named, unnamed := s.owner == project, s.owner != "" && s.owner != project
	for _, scope := range s.scopes {
		if scope.known && len(scope.projects) > 0 {
			holds := slices.Contains(scope.projects, project)
			named, unnamed = named || holds, unnamed || !holds
		}
	}
	return named && unnamed
}

func (s wakeSession) owners(private []string) (owners []string, judged bool) {
	if slices.Contains(private, s.owner) {
		return []string{s.owner}, true
	}
	var named []string
	for _, scope := range s.scopes {
		if scope.known {
			named = append(named, scope.projects...)
		}
	}
	if s.owner != "" && (len(named) == 0 || slices.Contains(named, s.owner)) {
		return nil, true
	}
	return privateAmong(named, private), len(named) > 0 || !s.unread
}

func privateAmong(projects, private []string) []string {
	var found []string
	for _, project := range projects {
		if slices.Contains(private, project) && !slices.Contains(found, project) {
			found = append(found, project)
		}
	}
	return found
}

type privateAnswer struct {
	projects []string
	readable bool
}

type unsentWake struct {
	reason   string
	projects []string
	waits    bool
}

func (e *unsentWake) Error() string {
	return "the rule of private projects gives the wake no subject: " + e.reason
}

func asUnsentWake(err error) *unsentWake {
	var unsent *unsentWake
	errors.As(err, &unsent)
	return unsent
}

func privateWakeSubject(project string) string {
	return contracts.PrivateSubject(project, bus.LegionWakeTopic)
}

func wakeSubjects(project wakeProject, list privateAnswer, host bool) ([]string, *unsentWake) {
	if !list.readable {
		return nil, &unsentWake{reason: unsentListUnread, waits: true}
	}
	owners := project.event.projects
	if !project.event.lane {
		owners = privateAmong(owners, list.projects)
	}
	if len(owners) > 0 {
		if slices.ContainsFunc(owners, project.session.differs) {
			return nil, &unsentWake{reason: unsentProjectsDiffer, projects: owners}
		}
	} else {
		var judged bool
		owners, judged = project.session.owners(list.projects)
		if !judged && len(list.projects) > 0 {
			return nil, &unsentWake{reason: unsentSessionUnread, waits: true}
		}
	}
	switch {
	case len(owners) > 0 && host:
		return nil, &unsentWake{reason: unsentHostListener, projects: owners}
	case len(owners) > 0:
		subjects := make([]string, len(owners))
		for i, owner := range owners {
			subjects[i] = privateWakeSubject(owner)
		}
		return subjects, nil
	case project.token == "" || host:
		return []string{bus.LegionWakeTopic}, nil
	}
	return []string{bus.LegionWakeTopic, contracts.LegionWakeSubject(project.token)}, nil
}

func (s wakeStore) privateList(kind string) privateAnswer {
	if s.private == nil || kind == wakeKindReady {
		return privateAnswer{readable: true}
	}
	projects, readable := s.private.current()
	return privateAnswer{projects: projects, readable: readable}
}

func (s wakeStore) judgedSession(project wakeProject, sessionID string) wakeProject {
	if s.private == nil || s.known == nil {
		return project
	}
	var entry session.SessionEntry
	if s.sessions != nil {
		if held, err := s.sessions.Get(sessionID); err == nil {
			entry = held
		}
	}
	record, recorded := s.known.Get(sessionID)
	scopes, _, err := stoppedScopes(s.known, entry, record, recorded)
	project.session.scopes = scopes
	project.session.unread = project.session.unread || err != nil
	return project
}

func (s wakeStore) loggedRole(role string) string {
	event, list := roleWakeEvent(role), s.privateList(wakeKindRole)
	if len(event.projects) > 0 && (!list.readable || len(privateAmong(event.projects, list.projects)) > 0) {
		return ""
	}
	return role
}

func (s wakeStore) loggedKey(kind, key string) string {
	if list := s.privateList(kind); kind == wakeKindAgent && (!list.readable || len(list.projects) > 0) {
		return id.Keyed(key)
	}
	return key
}

func storePrivateWake(ctx context.Context, clk clock.Clock, client *bus.Client, item contracts.Envelope, subjects []string) (held bool, err error) {
	for _, subject := range subjects {
		item.Topic = subject
		stored, err := publishWithinBudget(ctx, clk, client, subject, item, bus.ForwardMsgID(item.DedupeKey, subject))
		if err != nil {
			return false, fmt.Errorf("store the copy on %s: %w", subject, err)
		}
		held = stored.Duplicate
	}
	return held, nil
}

type unsentWakes struct {
	counter *metrics.FixedCounter
	counted followedWakeMemo
}

func newUnsentWakes(met *metrics.Registry) *unsentWakes {
	return &unsentWakes{counter: newPrivateWakesUnsentCounter(met)}
}

func (u *unsentWakes) withheld(logger *logging.Logger, wake *unsentWake, key string, at time.Time) {
	if u == nil {
		return
	}
	interval := at.Truncate(followedWakeInterval)
	if !u.counted.first(interval, followedWakeKey{session: wake.reason, subject: key}) {
		return
	}
	u.counter.Inc(wake.reason)
	projects := strings.Join(wake.projects, ",")
	if u.counted.first(interval, followedWakeKey{session: wake.reason, subject: contracts.PrivatePrefix + projects}) {
		logger.Warn(privateWakesUnsentLine, slog.String("reason", wake.reason), slog.String("project", projects), slog.Bool("held", wake.waits))
	}
}

func (u *unsentWakes) givenUp(logger *logging.Logger, wakes int, reason error) {
	if u == nil {
		return
	}
	for range wakes {
		u.counter.Inc(unsentGivenUp)
	}
	logger.Warn(heldWakesGivenUpLine, slog.Int("wakes", wakes), slog.String("error", reason.Error()))
}

type wakeHold struct {
	unsent *unsentWakes
	logger *logging.Logger
	key    string
	since  time.Time
	reason string
	waits  atomic.Pointer[unsentWake]
}

func (h *wakeHold) settle(now time.Time, err error) error {
	unsent := asUnsentWake(err)
	if unsent == nil {
		h.waits.Store(nil)
		return err
	}
	if h.since.IsZero() {
		h.since = now
	}
	if unsent.reason != h.reason {
		h.reason = unsent.reason
		h.unsent.withheld(h.logger, unsent, h.key, now)
	}
	if unsent.waits && now.Sub(h.since) < heldWakeMax {
		h.waits.Store(unsent)
		return err
	}
	h.waits.Store(nil)
	if unsent.waits {
		h.unsent.givenUp(h.logger, 1, unsent)
	}
	return nil
}

func (h *wakeHold) lost() {
	if unsent := h.waits.Load(); unsent != nil {
		h.unsent.givenUp(h.logger, 1, unsent)
	}
}

func (cfg listenerDeliveryHandlerConfig) holdsWake(message deliveryMessage) bool {
	return !cfg.lastTry(message) && cfg.undecided != nil && cfg.undecided.hold(message.storedSeq())
}

func heldWakeDelay(delivered uint64) time.Duration {
	return doublingDelay(privateProjectsRefresh, delivered)
}

func endPrivateEvent(cfg listenerDeliveryHandlerConfig, message deliveryMessage, subject string) {
	project, public, private := contracts.SplitPrivate(subject)
	if cfg.edge != nil || !private || bus.IsLegionWakeSubject(public) {
		message.finalize(false)
		return
	}
	if !cfg.reports.raising.TryAdd() {
		return
	}
	defer cfg.reports.raising.Done()
	if message.mode == durableDelivery && cfg.undecided.sendBack(cfg, message) {
		return
	}
	var item contracts.Envelope
	if err := decodeStoredEnvelope(message.data, &item); err != nil {
		cfg.logger.Error("listener decode failed", slog.String("project", project), slog.String("error", err.Error()))
		message.finalize(false)
		return
	}
	item.Topic = public
	var owned []store.Interest
	for _, spelling := range contracts.PublicSpellings(subject) {
		owned = append(owned, cfg.registry.Match(cfg.machineID, spelling)...)
	}
	end := reportFollowedWakes(cfg, message, item, owned, wakeEvent{projects: []string{project}, lane: true})
	if !cfg.sentBackForWakes(message, end) {
		message.answer(end.reply(), 0)
	}
}

func loggedEventTopic(subject string) string {
	if project, _, private := contracts.SplitPrivate(subject); private {
		return contracts.PrivatePrefix + project
	}
	return subject
}

func (m *followedWakeMemo) first(interval time.Time, key followedWakeKey) bool {
	pending, first := m.begin(interval, key)
	if first {
		m.finish(key, pending, nil)
	}
	return first
}
