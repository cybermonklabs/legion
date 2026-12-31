package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/store"
)

const (
	privateWakesUnsentMetric = "envoy_listener_private_wakes_unsent_total"
	privateWakesUnsentLine   = "listener sends no wake now: the rule of private projects gives it no subject"
	unsentUnnamedLine        = "listener names no further projects of unsent wakes until the next five-minute interval"
	heldWakesGivenUpLine     = "listener gave up wakes that it held"

	unsentListUnread         = "list_unread"
	unsentSessionUnread      = "session_unread"
	unsentEventUnread        = "event_unread"
	unsentProjectsDiffer     = "projects_differ"
	unsentRoleProjectsDiffer = "role_projects_differ"
	unsentHostListener       = "host_listener"
	unsentGivenUp            = "given_up"
)

const heldWakeMax = time.Hour

const wakeListAge = 10 * time.Second

const (
	unsentWakesKept = 10_000
	unsentLinesKept = 256
)

func newPrivateWakesUnsentCounter(met *metrics.Registry) *metrics.FixedCounter {
	return met.NewFixedCounter(privateWakesUnsentMetric,
		fmt.Sprintf("Wakes this listener did not send when they were due, by reason: list_unread, it had no list of the private projects that it read in the last %d seconds, and holds the wake; session_unread, a project is private and it could not read whose session the wake names, and holds the wake; event_unread, a project is private, the event does not say readably which project it is of, and the session's two records do not name every private project; projects_differ, the event is a private project's, and the session's Legion agent entry or its last registration does not name that project; role_projects_differ, the wake is for a role whose name names a private project other than its claim's own; host_listener, the wake is a private project's and a host's listener may not publish it; given_up, it gave up a wake it held: at the twentieth delivery of the stored message that raised it, one hour after the first try of a report raised over HTTP, or where it had no room to hold it. It counts a wake at most once for each reason and five-minute interval, for the first %d of them in the interval, and past that number again at each try", int(wakeListAge.Seconds()), unsentWakesKept),
		metrics.Label{Name: "reason", Values: []string{unsentListUnread, unsentSessionUnread, unsentEventUnread, unsentProjectsDiffer, unsentRoleProjectsDiffer, unsentHostListener, unsentGivenUp}})
}

type wakeEvent struct {
	projects []string
	others   []string
	lane     bool
	unread   bool
}

func wakeEventOf(item contracts.Envelope, origin string, frame copyrules.StoredFrame) wakeEvent {
	subject := frame.Subject()
	projects := contracts.SubjectProjects(item.Topic)
	if subject != item.Topic {
		projects = append(projects, contracts.SubjectProjects(subject)...)
	}
	if item.Role != "" {
		projects = append(projects, roleWakeEvent(item.Role).projects...)
	}
	scope := checkedCopyScope(sessionNamedBy(subject), origin, frame)
	if scope.refusal != "" {
		return wakeEvent{projects: projects, unread: true}
	}
	named, text, err := privateFrameProjects(scope)
	undelivered := undeliveredProjects(text)
	return wakeEvent{projects: slices.Concat(projects, named, undelivered), unread: err != nil || slices.Contains(undelivered, "")}
}

func (message deliveryMessage) origin() string {
	if message.msg == nil {
		return message.frame.Subject()
	}
	return bus.KeepOf(message.frame.Subject(), message.msg.Header).Origin
}

func (message deliveryMessage) wakeEvent(item contracts.Envelope) wakeEvent {
	return wakeEventOf(item, message.origin(), message.frame)
}

func sentWakeEvent(subject string, item contracts.Envelope) wakeEvent {
	data, err := json.Marshal(item)
	if err != nil {
		return wakeEvent{unread: true}
	}
	frame, _ := copyrules.ReadStoredFrame(subject, data)
	return wakeEventOf(item, subject, frame)
}

func roleWakeEvent(role string) wakeEvent {
	claim, _ := contracts.RoleClaimOf(role)
	others := slices.DeleteFunc(legionclaim.RoleProjects(role), func(project string) bool { return project == claim.Project })
	return wakeEvent{projects: contracts.SubjectProjects(contracts.RoleTopicPrefix + role), others: others}
}

type wakeSession struct {
	named  bool
	owner  string
	unread bool
	scopes []sessionScope
}

func (s wakeSession) agentOf(projects []string) (agent, unread bool) {
	for _, scope := range s.scopes {
		receives := scope.stoppedMail().receives
		if slices.ContainsFunc(projects, func(project string) bool { return !slices.Contains(receives, project) }) {
			return false, false
		}
	}
	if s.owner != "" && !slices.Contains(projects, s.owner) {
		return false, false
	}
	return !s.unread && len(s.scopes) > 0 && s.owner != "", s.unread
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
	return privateAmong(named, private), !s.unread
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

func (p wakeProject) owners(private []string) ([]string, *unsentWake) {
	if others := privateAmong(p.event.others, private); len(others) > 0 {
		return nil, &unsentWake{reason: unsentRoleProjectsDiffer, projects: others}
	}
	owners := p.event.projects
	if !p.event.lane {
		owners = privateAmong(owners, private)
	}
	if len(owners) > 0 && !p.session.named {
		return owners, nil
	}
	refused := &unsentWake{reason: unsentProjectsDiffer, projects: owners}
	if p.event.unread && len(private) > 0 {
		owners, refused = private, &unsentWake{reason: unsentEventUnread}
	}
	if len(owners) == 0 {
		own, judged := p.session.owners(private)
		if !judged && len(private) > 0 {
			return nil, &unsentWake{reason: unsentSessionUnread, waits: true}
		}
		return own, nil
	}
	switch agent, unread := p.session.agentOf(owners); {
	case agent:
		return []string{p.session.owner}, nil
	case unread:
		return nil, &unsentWake{reason: unsentSessionUnread, waits: true}
	}
	return nil, refused
}

func wakeSubjects(project wakeProject, list privateAnswer, host bool) ([]string, *unsentWake) {
	if !list.readable {
		return nil, &unsentWake{reason: unsentListUnread, waits: true}
	}
	owners, unsent := project.owners(list.projects)
	switch {
	case unsent != nil:
		return nil, unsent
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
	projects, readable := s.private.currentWithin(wakeListAge)
	return privateAnswer{projects: projects, readable: readable}
}

func (s wakeStore) judgedSession(project wakeProject, sessionID string) wakeProject {
	if s.known == nil {
		return project
	}
	scopes, _, err := lastScopes(s.sessions, s.known, sessionID)
	project.session.scopes = scopes
	project.session.unread = project.session.unread || err != nil
	return project
}

func (s wakeStore) loggedRole(role string) string {
	event, list := roleWakeEvent(role), s.privateList(wakeKindRole)
	named := slices.Concat(event.projects, event.others)
	if len(named) > 0 && (!list.readable || len(privateAmong(named, list.projects)) > 0) {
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

	mu       sync.Mutex
	interval time.Time
	counted  map[[sha256.Size]byte]struct{}
	logged   map[string]struct{}
	unnamed  bool
}

func newUnsentWakes(met *metrics.Registry) *unsentWakes {
	return &unsentWakes{counter: newPrivateWakesUnsentCounter(met)}
}

func (u *unsentWakes) withheld(logger *logging.Logger, wake *unsentWake, key string, at time.Time) {
	if u == nil {
		return
	}
	projects := strings.Join(wake.projects, ",")
	count, named, unnamed := u.first(at.Truncate(followedWakeInterval), wake.reason, key, projects)
	if count {
		u.counter.Inc(wake.reason)
	}
	if named {
		logger.Warn(privateWakesUnsentLine, slog.String("reason", wake.reason), slog.String("project", projects), slog.Bool("held", wake.waits))
	}
	if unnamed {
		logger.Warn(unsentUnnamedLine, slog.Int("lines", unsentLinesKept))
	}
}

func (u *unsentWakes) first(interval time.Time, reason, key, projects string) (count, named, unnamed bool) {
	digest, line := sha256.Sum256([]byte(reason+"\x00"+key)), reason+" "+projects
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.counted == nil || interval.After(u.interval) {
		u.interval = interval
		u.counted = make(map[[sha256.Size]byte]struct{})
		u.logged = make(map[string]struct{})
		u.unnamed = false
	}
	_, counted := u.counted[digest]
	if !counted && len(u.counted) < unsentWakesKept {
		u.counted[digest] = struct{}{}
	}
	if _, logged := u.logged[line]; !logged {
		named = len(u.logged) < unsentLinesKept
		unnamed = !named && !u.unnamed
	}
	if named {
		u.logged[line] = struct{}{}
	}
	u.unnamed = u.unnamed || unnamed
	return !counted, named, unnamed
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

func endPrivateEvent(cfg listenerDeliveryHandlerConfig, message deliveryMessage) {
	subject := message.frame.Subject()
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
	if err := decodeStoredEnvelope(message.frame.Data(), &item); err != nil {
		cfg.logger.Error("listener decode failed", slog.String("project", project), slog.String("error", err.Error()))
		message.finalize(false)
		return
	}
	item.Topic = public
	var owned []store.Interest
	for _, spelling := range contracts.PublicSpellings(subject) {
		owned = append(owned, cfg.registry.Match(cfg.machineID, spelling)...)
	}
	end := reportFollowedWakes(cfg, message, item, owned, project)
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
