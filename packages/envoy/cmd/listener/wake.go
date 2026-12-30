package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
)

const (
	wakeKindRole     = "role_message"
	wakeKindAgent    = "agent_message"
	wakeKindFollowed = "followed_topic"
	wakeKindReady    = "listener_ready"
)

const listenerReadyInterval = 5 * time.Minute

const wakeReportAttempt = 2 * time.Second

var publishAckWaitBuild string

func publishAckWait() time.Duration {
	if publishAckWaitBuild == "" {
		return 0
	}
	wait, err := time.ParseDuration(publishAckWaitBuild)
	if err != nil || wait <= 0 {
		panic("main.publishAckWaitBuild is " + strconv.Quote(publishAckWaitBuild) + ", which is no positive duration")
	}
	return wait
}

func wakeReportAttemptBound() time.Duration {
	if wait := publishAckWait(); wait > 0 {
		return wait
	}
	return wakeReportAttempt
}

type publishAckWaitClock struct{ wait time.Duration }

func (c publishAckWaitClock) WithTimeout(parent context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, c.wait)
}

func publishAckWaitOptions() []bus.ConnectOption {
	wait := publishAckWait()
	if wait == 0 {
		return nil
	}
	return []bus.ConnectOption{bus.WithPublishAcknowledgementClock(publishAckWaitClock{wait: wait})}
}

type wakeReport struct {
	Kind    string `json:"kind"`
	Role    string `json:"role,omitempty"`
	Session string `json:"session,omitempty"`
	Topic   string `json:"topic,omitempty"`
	At      int64  `json:"at"`
	Kept    bool   `json:"kept,omitempty"`
}

const roleWakeInterval = 5 * time.Minute

func wakeReportEnvelope(logger *logging.Logger, report wakeReport, eventID, dedupeKey string) (contracts.Envelope, bool) {
	payload, err := json.Marshal(report)
	if err != nil {
		logger.Warn("legion wake report not encoded", slog.String("kind", report.Kind),
			slog.String("topic", report.Topic), slog.String("error", err.Error()))
		return contracts.Envelope{}, false
	}
	summary := "legion wake: " + report.Kind
	if report.Role != "" {
		summary += " " + report.Role
	}
	if report.Session != "" {
		summary += " " + report.Session
	}
	item := contracts.Envelope{
		EventID:        eventID,
		Source:         "envoy",
		SourceEventID:  eventID,
		Topic:          bus.LegionWakeTopic,
		DedupeKey:      dedupeKey,
		IssuedAt:       report.At,
		PayloadSummary: summary,
		Payload:        string(payload),
		TraceID:        id.New(),
	}
	if err := item.Validate(); err != nil {
		logger.Warn("legion wake report not valid", slog.String("kind", report.Kind),
			slog.String("topic", report.Topic), slog.String("error", err.Error()))
		return contracts.Envelope{}, false
	}
	return item, true
}

const (
	wakeCauseNotALegionRole = "not_a_legion_role"
	wakeCauseNoEntry        = "no_entry"
	wakeCauseUnread         = "unread"
)

const wakesWithoutProjectMetric = "envoy_listener_wakes_without_project_total"

var wakesWithoutProjectSeries = []struct{ kind, cause string }{
	{wakeKindRole, wakeCauseNotALegionRole},
	{wakeKindAgent, wakeCauseNoEntry},
	{wakeKindAgent, wakeCauseUnread},
	{wakeKindFollowed, wakeCauseNoEntry},
	{wakeKindFollowed, wakeCauseUnread},
}

func newWakesWithoutProjectCounter(met *metrics.Registry) *metrics.Counter {
	counter := met.NewCounter(wakesWithoutProjectMetric,
		"Wake decisions for which this listener knew no project, by kind and cause: not_a_legion_role, no_entry, or unread (a registry read that failed or ran past its bound, a registry not open, an entry that does not decode); reports go on notifications.legion.wake alone")
	for _, series := range wakesWithoutProjectSeries {
		counter.Declare([2]string{"kind", series.kind}, [2]string{"cause", series.cause})
	}
	return counter
}

type wakeProject struct {
	token   string
	cause   string
	event   wakeEvent
	session wakeSession
}

type wakeStore struct {
	sharedOnly bool
	private    *privateProjects
	sessions   *session.SessionRegistry
	known      *session.KnownSessions
	unsent     *unsentWakes
}

func (s wakeStore) countWithoutProject(counter *metrics.Counter, kind string, project wakeProject) {
	if project.token != "" || project.cause == "" {
		return
	}
	if subjects, _ := wakeSubjects(project, s.privateList(kind), s.sharedOnly); len(subjects) > 0 && subjects[0] == bus.LegionWakeTopic {
		counter.Inc([2]string{"kind", kind}, [2]string{"cause", project.cause})
	}
}

func roleWakeProject(role string) wakeProject {
	_, name, _ := contracts.CanonicalRole(role)
	rest, legion := strings.CutPrefix(name, "legion-")
	token, after, cut := strings.Cut(rest, "-")
	if !legion || !cut || token == "" || after == "" || strings.Trim(token, "abcdefghijklmnopqrstuvwxyz0123456789") != "" {
		return wakeProject{cause: wakeCauseNotALegionRole, event: roleWakeEvent(role)}
	}
	return wakeProject{token: token, event: roleWakeEvent(role)}
}

type legionEntryRead struct {
	made   bool
	entry  *legionagents.Entry
	err    error
	unseen error
}

var errLegionRegistryNotOpen = errors.New("the legion agent registry is not open")

func entryRead(entry legionagents.Entry, err error) legionEntryRead {
	if err != nil {
		return legionEntryRead{made: true, err: err}
	}
	return legionEntryRead{made: true, entry: &entry}
}

func (r legionEntryRead) project() wakeProject {
	switch {
	case r.entry != nil:
		owner := wakeSession{named: true, owner: agentProject(*r.entry)}
		if legionagents.ValidateProject(r.entry.LegionProject) == nil {
			if owner.owner == "" {
				owner.owner = strings.ToUpper(r.entry.LegionProject)
			}
			return wakeProject{token: r.entry.LegionProject, session: owner}
		}
		owner.unread = owner.owner == ""
		return wakeProject{cause: wakeCauseUnread, session: owner}
	case errors.Is(r.err, legionagents.ErrNotFound) || errors.Is(r.err, legionagents.ErrInvalid):
		return wakeProject{cause: wakeCauseNoEntry, session: wakeSession{named: true, unread: true}}
	}
	return wakeProject{cause: wakeCauseUnread, session: wakeSession{named: true, unread: true}}
}

func readLegionEntry(ctx context.Context, clk clock.Timeouts, agents *legionAgentRegistry, sessionID string) legionEntryRead {
	var store *legionagents.Store
	if agents != nil {
		store = agents.store()
	}
	if store == nil {
		return legionEntryRead{made: true, err: errLegionRegistryNotOpen}
	}
	ctx, cancel := clock.WithShownTimeout(clk, ctx, legionRegistryReadBound())
	defer cancel()
	entry, _, err := bus.Bounded(ctx, nil, func() (legionagents.Entry, error) { return store.Entry(ctx, sessionID) })
	return entryRead(entry, err)
}

func agentWakeProject(ctx context.Context, clk clock.Timeouts, h *legionHandoff, sessionID string, read legionEntryRead) wakeProject {
	if !read.made {
		var agents *legionAgentRegistry
		if h != nil {
			agents = h.agents
		}
		read = readLegionEntry(ctx, clk, agents, sessionID)
	}
	return read.project()
}

func (s wakeStore) storeWakeCopies(ctx context.Context, clk clock.Clock, client *bus.Client, item contracts.Envelope, project wakeProject, report wakeReport) (subjects []string, held bool, err error) {
	subjects, unsent := wakeSubjects(project, s.privateList(report.Kind), s.sharedOnly)
	if unsent != nil {
		return nil, false, unsent
	}
	if subjects[0] != bus.LegionWakeTopic {
		if held, err = storePrivateWake(ctx, clk, client, item, subjects); err != nil {
			return nil, false, err
		}
		return subjects, held, nil
	}
	shared, err := publishWithinBudget(ctx, clk, client, bus.LegionWakeTopic, item, item.DedupeKey)
	if err != nil {
		return nil, false, fmt.Errorf("store the copy on %s: %w", bus.LegionWakeTopic, err)
	}
	if len(subjects) == 1 {
		return subjects, shared.Duplicate, nil
	}
	subject, projectCopy := subjects[1], item
	if shared.Duplicate {
		readCtx, cancel := clk.WithTimeout(ctx, wakeReportAttemptBound())
		if report.Role != "" {
			readCtx = bus.WithStoredReadOwner(readCtx, bus.RoleWakeReadOwner, report.Role)
		} else if report.Session != "" {
			readCtx = bus.WithStoredReadOwner(readCtx, bus.SessionWakeReadOwner, report.Session)
		}
		projectCopy, _, err = storedCopy(readCtx, client, bus.LegionWakeTopic, item, shared.Sequence)
		cancel()
		if err != nil {
			return nil, false, fmt.Errorf("read the copy %s holds: %w", bus.LegionWakeTopic, err)
		}
	}
	projectCopy.Topic = subject
	stored, err := publishWithinBudget(ctx, clk, client, subject, projectCopy, bus.ForwardMsgID(item.DedupeKey, subject))
	if err != nil {
		return nil, false, fmt.Errorf("store the copy on %s: %w", subject, err)
	}
	return subjects, stored.Duplicate, nil
}

const wakeReportLostLine = "legion wake report not published"

func (s wakeStore) newWakeReport(keeper *reportKeeper, client *bus.Client, logger *logging.Logger, report wakeReport, key string, decide func(context.Context) wakeProject) (*listenerReport, bool) {
	report.At = contracts.NowMillis()
	item, ok := wakeReportEnvelope(logger, report, id.Keyed(key), key)
	if !ok {
		return nil, false
	}
	var project *wakeProject
	var subjects []string
	held := false
	hold := &wakeHold{unsent: s.unsent, logger: logger, key: key}
	return &listenerReport{
		kind:      report.Kind,
		topic:     item.Topic,
		key:       s.loggedKey(report.Kind, key),
		attrs:     []slog.Attr{slog.String("role", s.loggedRole(report.Role)), slog.String("session", report.Session), slog.String("topic", report.Topic)},
		logger:    logger,
		lostLine:  wakeReportLostLine,
		lostLevel: slog.LevelWarn,
		bytes:     reportBytes(item, report.Role, report.Session, report.Topic),
		send: func(ctx context.Context) (err error) {
			if project == nil {
				if !s.privateList(report.Kind).readable {
					return hold.settle(keeper.clock.Now(), &unsentWake{reason: unsentListUnread, waits: true})
				}
				decided := decide(ctx)
				project = &decided
			}
			subjects, held, err = s.storeWakeCopies(ctx, keeper.clock, client, item, *project, report)
			if unsent := asUnsentWake(err); unsent != nil && unsent.reason == unsentSessionUnread {
				project = nil
			}
			return hold.settle(keeper.clock.Now(), err)
		},
		sent: func(tries int) {
			if subjects != nil {
				logStoredWake(logger, report, key, subjects, tries, held)
			}
		},
		lost: hold.lost,
	}, true
}

func (s wakeStore) storeAgentWake(clk clock.Clock, client *bus.Client, logger *logging.Logger, sessionID string, key bus.MsgKey, project wakeProject) error {
	report := wakeReport{Kind: wakeKindAgent, Session: sessionID, At: contracts.NowMillis()}
	return s.storeKeyedWake(context.Background(), clk, client, logger, report, agentWakeID(sessionID, key), project)
}

func publishWithinBudget(budget context.Context, clk clock.Clock, client *bus.Client, subject string, item contracts.Envelope, msgID string) (bus.StoredAck, error) {
	ctx, cancel := clk.WithTimeout(budget, wakeReportAttemptBound())
	defer cancel()
	return client.PublishStoredAck(ctx, subject, item, msgID)
}

func logStoredWake(logger *logging.Logger, report wakeReport, key string, subjects []string, attempt int, held bool) {
	msg := "legion wake report published"
	if held {
		msg = "legion wake report was already stored"
	}
	if subjects[0] != bus.LegionWakeTopic {
		logger.Info(msg, slog.String("kind", report.Kind), slog.String("session", report.Session),
			slog.Int("attempts", attempt), slog.String("event_id", id.Keyed(key)), slog.Any("subjects", subjects))
		return
	}
	logger.Info(msg, slog.String("kind", report.Kind),
		slog.String("role", report.Role), slog.String("session", report.Session), slog.String("topic", report.Topic),
		slog.Int("attempts", attempt), slog.String("dedupe_key", key), slog.Any("subjects", subjects))
}

func agentWakeID(sessionID string, key bus.MsgKey) string {
	return "legion.wake.agent." + sessionID + "." + key.String()
}

func freshWakeID() string {
	return "legion.wake." + id.New()
}

func sweptRoleWakeID(role string, now time.Time) string {
	return "legion.wake.role." + role + "." + strconv.FormatInt(now.Truncate(roleWakeInterval).Unix(), 10)
}

func (s wakeStore) publishSweptRoleWake(lifetime context.Context, clk clock.Clock, client *bus.Client, logger *logging.Logger, withoutProject *metrics.Counter, role string, now time.Time) {
	if client == nil {
		return
	}
	key := sweptRoleWakeID(role, now)
	report := wakeReport{Kind: wakeKindRole, Role: role, At: now.UnixMilli(), Kept: true}
	project := roleWakeProject(role)
	s.countWithoutProject(withoutProject, wakeKindRole, project)
	err := s.storeKeyedWake(lifetime, clk, client, logger, report, key, project)
	if err == nil || errors.Is(err, errWakeReportNotBuilt) || asUnsentWake(err) != nil {
		return
	}
	logged := s.loggedRole(role)
	if logged != role {
		key = id.Keyed(key)
	}
	logger.Warn(wakeReportLostLine, slog.String("kind", report.Kind),
		slog.String("role", logged), slog.String("session", report.Session), slog.String("topic", report.Topic),
		slog.Int("attempts", 1), slog.String("dedupe_key", key), slog.String("error", err.Error()))
}

var errWakeReportNotBuilt = errors.New("the wake report could not be built")

func (s wakeStore) storeKeyedWake(lifetime context.Context, clk clock.Clock, client *bus.Client, logger *logging.Logger, report wakeReport, key string, project wakeProject) error {
	item, ok := wakeReportEnvelope(logger, report, id.Keyed(key), key)
	if !ok {
		return errWakeReportNotBuilt
	}
	subjects, held, err := s.storeWakeCopies(lifetime, clk, client, item, project, report)
	if unsent := asUnsentWake(err); unsent != nil {
		s.unsent.withheld(logger, unsent, key, time.UnixMilli(report.At))
	}
	if err != nil {
		return err
	}
	logStoredWake(logger, report, key, subjects, 1, held)
	return nil
}

const wakeReportsInFlight = 64

var errFirstTriesFull = fmt.Errorf("%d first tries of wake reports already run", wakeReportsInFlight)

type wakeReporter struct {
	keeper *reportKeeper
	client *bus.Client
	slots  chan struct{}
	store  wakeStore
}

func newWakeReporter(keeper *reportKeeper, client *bus.Client) *wakeReporter {
	return &wakeReporter{keeper: keeper, client: client, slots: make(chan struct{}, wakeReportsInFlight)}
}

func (r *wakeReporter) report(logger *logging.Logger, report wakeReport, key string, project func(context.Context, clock.Clock) wakeProject, withoutProject *metrics.Counter) *listenerReport {
	if r == nil || r.client == nil {
		return nil
	}
	wake, ok := r.store.newWakeReport(r.keeper, r.client, logger, report, key, func(ctx context.Context) wakeProject {
		decided := project(ctx, r.keeper.clock)
		r.store.countWithoutProject(withoutProject, report.Kind, decided)
		return decided
	})
	if !ok {
		return nil
	}
	select {
	case r.slots <- struct{}{}:
		r.keeper.start(r.keeper.lifetime, wake, func() { <-r.slots })
	default:
		r.keeper.keep(wake, errFirstTriesFull)
	}
	return wake
}

func reportRoleWake(d *listenerDeps, logger *logging.Logger, role string, kept bool) {
	if d == nil || role == "" {
		return
	}
	role = strings.Clone(role)
	project := roleWakeProject(role)
	d.wakes.report(logger, wakeReport{Kind: wakeKindRole, Role: role, Kept: kept}, freshWakeID(),
		func(context.Context, clock.Clock) wakeProject { return project }, d.wakesWithoutProject)
}

func reportAgentWake(d *listenerDeps, logger *logging.Logger, sessionID string, key bus.MsgKey, read legionEntryRead, events ...wakeEvent) {
	if d == nil || d.wakes == nil || sessionID == "" {
		return
	}
	sessionID = strings.Clone(sessionID)
	var made *wakeProject
	if read.made {
		project := read.project()
		project.token, project.session.owner = strings.Clone(project.token), strings.Clone(project.session.owner)
		made = &project
	}
	var event wakeEvent
	for _, named := range events {
		event.projects, event.unread = append(event.projects, named.projects...), event.unread || named.unread
	}
	store := d.wakes.store
	project := func(ctx context.Context, clk clock.Clock) wakeProject {
		var decided wakeProject
		if made != nil {
			decided, made = *made, nil
		} else {
			decided = agentWakeProject(ctx, clk, d.handoff, sessionID, legionEntryRead{})
		}
		decided.event = event
		return store.judgedSession(decided, sessionID)
	}
	d.wakes.report(logger, wakeReport{Kind: wakeKindAgent, Session: sessionID}, agentWakeID(sessionID, key), project, d.wakesWithoutProject)
}

var errListenerStopping = errors.New("the listener is stopping")

func admitReports(w http.ResponseWriter, d *listenerDeps, record *requestRecord) (ended func(), admitted bool) {
	if d.delivery == nil || d.delivery.reports == nil {
		return func() {}, true
	}
	raising := &d.delivery.reports.raising
	if !raising.TryAdd() {
		record.refuseBusUnavailable(w, errListenerStopping)
		return nil, false
	}
	return raising.Done, true
}

func startListenerReadyReports(ctx context.Context, wakes *wakeReporter, logger *logging.Logger, interval time.Duration) {
	if interval <= 0 {
		interval = listenerReadyInterval
	}
	keeper, noProject := wakes.keeper, func(context.Context, clock.Clock) wakeProject { return wakeProject{} }
	go func() {
		var last *listenerReport
		for keeper.raising.TryAdd() {
			if last == nil || !keeper.waits(last) {
				last = wakes.report(logger, wakeReport{Kind: wakeKindReady}, freshWakeID(), noProject, nil)
			}
			keeper.raising.Done()
			if keeper.clock.Sleep(ctx, interval) != nil {
				return
			}
		}
	}()
}
