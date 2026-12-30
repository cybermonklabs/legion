package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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
)

const (
	wakeKindRole     = "role_message"
	wakeKindAgent    = "agent_message"
	wakeKindFollowed = "followed_topic"
	wakeKindReady    = "listener_ready"
)

const listenerReadyInterval = 5 * time.Minute

const (
	wakeReportAttempt  = 2 * time.Second
	wakeReportRetry    = 250 * time.Millisecond
	wakeReportRetryCap = 15 * time.Second
	wakeReportBudget   = 5 * time.Minute
)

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

func wakeReportBudgetBound() time.Duration {
	return max(wakeReportBudget, publishAckWait())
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
	wakeCauseNoRegistryKey  = "no_registry_key"
	wakeCauseUnread         = "unread"
)

const wakesWithoutProjectMetric = "envoy_listener_wakes_without_project_total"

var wakesWithoutProjectSeries = []struct{ kind, cause string }{
	{wakeKindRole, wakeCauseNotALegionRole},
	{wakeKindAgent, wakeCauseNoEntry},
	{wakeKindAgent, wakeCauseNoRegistryKey},
	{wakeKindAgent, wakeCauseUnread},
	{wakeKindFollowed, wakeCauseNoEntry},
	{wakeKindFollowed, wakeCauseNoRegistryKey},
	{wakeKindFollowed, wakeCauseUnread},
}

func newWakesWithoutProjectCounter(met *metrics.Registry) *metrics.Counter {
	counter := met.NewCounter(wakesWithoutProjectMetric,
		"Wake decisions for which this listener knew no project, by kind and cause")
	for _, series := range wakesWithoutProjectSeries {
		counter.Declare([2]string{"kind", series.kind}, [2]string{"cause", series.cause})
	}
	return counter
}

type wakeProject struct {
	token string
	cause string
}

func projectWake(token string) wakeProject {
	return wakeProject{token: token}
}

type wakeStore struct {
	sharedOnly bool
	handoff    *legionHandoff
}

type wakeRoute struct {
	subjects [2]string
	n        int
	final    bool
	canOwe   bool
}

// route names the subjects a wake of p is stored on. A project that the private-projects bucket
// names private and ENVOY_PRIVATE_WAKE_PROJECTS leaves out (legionHandoff.unlistedPrivate) gets
// none: the shared subject and its public lane would carry the followed topic to every daemon, and
// its daemon may not read its private lane yet, so the wake stays owed until the setting names
// the project or the bucket stops naming it. A wake whose project is not known yet is held the
// same way while any project is private on either list, since it may be one of them.
func (s wakeStore) route(p wakeProject) wakeRoute {
	shared := wakeRoute{subjects: [2]string{bus.LegionWakeTopic}, n: 1, final: true}
	if s.sharedOnly || p.cause == wakeCauseNotALegionRole {
		return shared
	}
	unlisted := s.handoff.unlistedPrivate()
	if p.token != "" {
		if s.handoff != nil {
			if lane := s.handoff.privateWakes[p.token]; lane != "" {
				return wakeRoute{subjects: [2]string{lane}, n: 1, final: true, canOwe: true}
			}
			if _, held := unlisted[p.token]; held {
				return wakeRoute{canOwe: true}
			}
		}
		return wakeRoute{subjects: [2]string{bus.LegionWakeTopic, contracts.LegionWakeSubject(p.token)}, n: 2, final: true, canOwe: s.handoff != nil}
	}
	if s.handoff != nil && p.cause != "" {
		if len(s.handoff.privateWakes) != 0 || len(unlisted) != 0 {
			return wakeRoute{canOwe: true}
		}
		shared.final, shared.canOwe = false, true
	}
	return shared
}

func (s wakeStore) unrecorded(kind string) {
	s.countWakeLoss(kind, wakeLostUnrecorded)
}

func (s wakeStore) countWakeLoss(kind, reason string) {
	if s.handoff != nil && kind != wakeKindReady {
		s.handoff.wakesLost.Inc([2]string{"reason", reason})
	}
}

func (p wakeProject) count(counter *metrics.Counter, kind string) {
	if p.token == "" && p.cause != "" {
		counter.Inc([2]string{"kind", kind}, [2]string{"cause", p.cause})
	}
}

func roleWakeProject(role string) wakeProject {
	_, name, _ := contracts.CanonicalRole(role)
	rest, legion := strings.CutPrefix(name, "legion-")
	token, after, cut := strings.Cut(rest, "-")
	if !legion || !cut || token == "" || after == "" || strings.Trim(token, "abcdefghijklmnopqrstuvwxyz0123456789") != "" {
		return wakeProject{cause: wakeCauseNotALegionRole}
	}
	return projectWake(token)
}

type legionEntryRead struct {
	made  bool
	entry *legionagents.Entry
	err   error
}

var errLegionRegistryNotOpen = errors.New("the legion agent registry is not open")

func entryRead(agent legionagents.Agent, err error) legionEntryRead {
	if err != nil {
		return legionEntryRead{made: true, err: err}
	}
	return legionEntryRead{made: true, entry: &agent.LegionAgentEntry}
}

func (r legionEntryRead) project() wakeProject {
	switch {
	case r.entry != nil && legionagents.ValidateProject(r.entry.LegionProject) == nil:
		return projectWake(r.entry.LegionProject)
	case r.entry == nil && errors.Is(r.err, legionagents.ErrNotFound):
		return wakeProject{cause: wakeCauseNoEntry}
	case r.entry == nil && errors.Is(r.err, legionagents.ErrInvalid):
		return wakeProject{cause: wakeCauseNoRegistryKey}
	}
	return wakeProject{cause: wakeCauseUnread}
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
	agent, _, err := bus.Bounded(ctx, nil, func() (legionagents.Agent, error) { return store.Get(ctx, sessionID) })
	return entryRead(agent, err)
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

func storeWakeCopies(ctx context.Context, clk clock.Clock, client *bus.Client, item *contracts.Envelope, route wakeRoute, report wakeReport, stored *[]string, deadline time.Time) (held bool, err error) {
	for _, subject := range route.subjects[:route.n] {
		if slices.Contains(*stored, subject) {
			continue
		}
		copy := *item
		copy.Topic = subject
		msgID := item.DedupeKey
		if subject != bus.LegionWakeTopic {
			msgID = bus.ForwardMsgID(msgID, subject)
		}
		ack, err := publishBeforeDeadline(ctx, clk, client, subject, copy, msgID, deadline)
		if errors.Is(err, errOwedWakeExpired) {
			return false, err
		}
		if err != nil {
			return false, fmt.Errorf("store the copy on %s: %w", subject, err)
		}
		if ack.Duplicate && subject == bus.LegionWakeTopic && (!route.final || route.n > 1) {
			readCtx, cancel := clk.WithTimeout(ctx, wakeReportAttemptBound())
			if report.Role != "" {
				readCtx = bus.WithStoredReadOwner(readCtx, bus.RoleWakeReadOwner, report.Role)
			} else if report.Session != "" {
				readCtx = bus.WithStoredReadOwner(readCtx, bus.SessionWakeReadOwner, report.Session)
			}
			twin, _, err := storedCopy(readCtx, client, subject, copy, ack.Sequence)
			cancel()
			if err != nil {
				return false, fmt.Errorf("read the copy %s holds: %w", subject, err)
			}
			*item = twin
		}
		*stored = append(*stored, subject)
		held = ack.Duplicate
	}
	return held, nil
}

func publishBeforeDeadline(ctx context.Context, clk clock.Clock, client *bus.Client, subject string, item contracts.Envelope, msgID string, deadline time.Time) (bus.StoredAck, error) {
	if deadline.IsZero() {
		return publishWithinBudget(ctx, clk, client, subject, item, msgID)
	}
	if !clk.Now().Before(deadline) {
		return bus.StoredAck{}, errOwedWakeExpired
	}
	bounded, cancel := clk.WithDeadlineCause(ctx, deadline, errOwedWakeExpired)
	defer cancel()
	ack, err := publishWithinBudget(bounded, clk, client, subject, item, msgID)
	if errors.Is(context.Cause(bounded), errOwedWakeExpired) || !clk.Now().Before(deadline) {
		return bus.StoredAck{}, errOwedWakeExpired
	}
	return ack, err
}

func (s wakeStore) tryWake(ctx context.Context, clk clock.Clock, client *bus.Client, logger *logging.Logger, report wakeReport, item *contracts.Envelope, project wakeProject, stored *[]string, attempt int, revisit bool) error {
	route := s.route(project)
	var held bool
	publishErr := s.revisitCovered(ctx, client, revisit)
	if publishErr == nil {
		held, publishErr = storeWakeCopies(ctx, clk, client, item, route, report, stored, time.Time{})
	}
	if publishErr == nil && route.final {
		logStoredWake(logger, report, item.DedupeKey, route, attempt, held)
		return nil
	}
	if !route.canOwe {
		return publishErr
	}
	report.At = item.IssuedAt
	if err := s.handoff.owe(ctx, owedWake{Key: item.DedupeKey, Report: report, TraceID: item.TraceID, Stored: *stored, Resolved: project.token != ""}); err != nil {
		return errors.Join(publishErr, fmt.Errorf("keep the wake owed: %w", err))
	}
	logger.Info("legion wake report kept owed", owedWakeAttrs(owedWake{Key: item.DedupeKey, Report: report})...)
	return nil
}

// A revisited source may already have stored its wake under the same message ID, and publishing it
// again stores one copy only while the duplicate window still covers the source's age.
func (s wakeStore) revisitCovered(ctx context.Context, client *bus.Client, revisit bool) error {
	if !revisit {
		return nil
	}
	var bound time.Duration
	if s.handoff != nil {
		bound = s.handoff.bound()
	}
	if err := duplicateWindowCovers(ctx, client, bound); err != nil {
		return fmt.Errorf("publish no revisited wake: %w", err)
	}
	return nil
}

func (s wakeStore) publishWakeReport(lifetime context.Context, clk clock.Clock, client *bus.Client, logger *logging.Logger, report wakeReport, key string, resolve func(context.Context, clock.Clock) wakeProject, withoutProject *metrics.Counter) {
	if client == nil {
		return
	}
	report.At = contracts.NowMillis()
	item, ok := wakeReportEnvelope(logger, report, keyedEventID(key), key)
	if !ok {
		s.unrecorded(report.Kind)
		return
	}
	ctx, cancel := clk.WithTimeout(lifetime, wakeReportBudgetBound())
	defer cancel()
	var subjects [2]string
	stored := subjects[:0]
	for attempt, wait := 1, wakeReportRetry; ; attempt++ {
		project := resolve(ctx, clk)
		if attempt == 1 {
			project.count(withoutProject, report.Kind)
		}
		err := s.tryWake(ctx, clk, client, logger, report, &item, project, &stored, attempt, false)
		if err == nil {
			return
		}
		if ctx.Err() != nil || (errors.Is(err, bus.ErrPublishDenied) && !s.route(project).canOwe) {
			s.unrecorded(report.Kind)
			logger.Warn("legion wake report not published", slog.String("kind", report.Kind),
				slog.String("role", report.Role), slog.String("session", report.Session),
				slog.String("topic", report.Topic), slog.String("dedupe_key", key),
				slog.Int("attempts", attempt), slog.String("error", err.Error()))
			return
		}
		logger.Warn("legion wake report not published; retrying until the bus takes it",
			slog.String("kind", report.Kind), slog.String("role", report.Role),
			slog.String("topic", report.Topic), slog.String("dedupe_key", key),
			slog.String("session", report.Session), slog.Int("attempts", attempt), slog.String("error", err.Error()))
		if clk.Sleep(ctx, wait) != nil {
			s.unrecorded(report.Kind)
			logger.Warn("legion wake report not published or recorded before its retry budget ended",
				slog.String("kind", report.Kind), slog.String("role", report.Role), slog.String("session", report.Session),
				slog.String("topic", report.Topic), slog.String("dedupe_key", key), slog.String("error", err.Error()))
			return
		}
		if wait *= 2; wait > wakeReportRetryCap {
			wait = wakeReportRetryCap
		}
	}
}

func (s wakeStore) storeAgentWake(clk clock.Clock, client *bus.Client, logger *logging.Logger, sessionID string, key bus.MsgKey, project wakeProject, revisit bool) error {
	report := wakeReport{Kind: wakeKindAgent, Session: sessionID, At: contracts.NowMillis()}
	return s.storeKeyedWake(context.Background(), clk, client, logger, report, agentWakeID(sessionID, key), project, revisit)
}

func publishWithinBudget(budget context.Context, clk clock.Clock, client *bus.Client, subject string, item contracts.Envelope, msgID string) (bus.StoredAck, error) {
	ctx, cancel := clk.WithTimeout(budget, wakeReportAttemptBound())
	defer cancel()
	return client.PublishStoredAck(ctx, subject, item, msgID)
}

func logStoredWake(logger *logging.Logger, report wakeReport, key string, route wakeRoute, attempt int, held bool) {
	msg := "legion wake report published"
	if held {
		msg = "legion wake report was already stored"
	}
	logger.Info(msg, slog.String("kind", report.Kind),
		slog.String("role", report.Role), slog.String("session", report.Session), slog.String("topic", report.Topic),
		slog.Int("attempts", attempt), slog.String("dedupe_key", key), slog.Any("subjects", route.subjects[:route.n]))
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
	project.count(withoutProject, wakeKindRole)
	if err := s.storeKeyedWake(lifetime, clk, client, logger, report, key, project, false); err != nil {
		logger.Warn("legion wake report not published", slog.String("kind", report.Kind),
			slog.String("role", role), slog.String("session", report.Session), slog.String("topic", report.Topic),
			slog.Int("attempts", 1), slog.String("dedupe_key", key), slog.String("error", err.Error()))
	}
}

var errWakeReportNotBuilt = errors.New("the wake report could not be built")

func (s wakeStore) storeKeyedWake(lifetime context.Context, clk clock.Clock, client *bus.Client, logger *logging.Logger, report wakeReport, key string, project wakeProject, revisit bool) error {
	item, ok := wakeReportEnvelope(logger, report, keyedEventID(key), key)
	if !ok {
		return errWakeReportNotBuilt
	}
	var subjects [2]string
	stored := subjects[:0]
	return s.tryWake(lifetime, clk, client, logger, report, &item, project, &stored, 1, revisit)
}

const wakeReportsInFlight = 64

type wakeReporter struct {
	lifetime context.Context
	client   *bus.Client
	slots    chan struct{}
	clock    clock.Clock
}

func newWakeReporter(lifetime context.Context, client *bus.Client) *wakeReporter {
	return &wakeReporter{lifetime: lifetime, client: client, slots: make(chan struct{}, wakeReportsInFlight)}
}

func (r *wakeReporter) clk() clock.Clock {
	if r.clock == nil {
		return clock.Real()
	}
	return r.clock
}

func (r *wakeReporter) report(owed *legionHandoff, logger *logging.Logger, report wakeReport, key string, project func(context.Context, clock.Clock) wakeProject, withoutProject *metrics.Counter) {
	if r == nil || r.client == nil {
		return
	}
	store := owed.wakeStore()
	select {
	case r.slots <- struct{}{}:
	default:
		if err := r.keepOwed(store, logger, report, key, project); err != nil {
			store.unrecorded(report.Kind)
			logger.Warn("legion wake report dropped: too many are already retrying",
				slog.String("kind", report.Kind), slog.String("role", report.Role),
				slog.String("session", report.Session), slog.String("topic", report.Topic),
				slog.String("dedupe_key", key), slog.Int("inFlight", wakeReportsInFlight), slog.String("error", err.Error()))
		}
		return
	}
	go func() {
		defer func() { <-r.slots }()
		store.publishWakeReport(r.lifetime, r.clk(), r.client, logger, report, key, project, withoutProject)
	}()
}

func (r *wakeReporter) keepOwed(store wakeStore, logger *logging.Logger, report wakeReport, key string, resolve func(context.Context, clock.Clock) wakeProject) error {
	report.At = contracts.NowMillis()
	ctx, cancel := r.clk().WithTimeout(r.lifetime, wakeReportAttemptBound())
	defer cancel()
	project := resolve(ctx, r.clk())
	if !store.route(project).canOwe {
		if store.handoff == nil {
			return errOwedStoreClosed
		}
		return store.storeKeyedWake(ctx, r.clk(), r.client, logger, report, key, project, false)
	}
	item, ok := wakeReportEnvelope(logger, report, keyedEventID(key), key)
	if !ok {
		return errWakeReportNotBuilt
	}
	if err := store.handoff.owe(ctx, owedWake{Key: key, Report: report, TraceID: item.TraceID, Resolved: project.token != ""}); err != nil {
		return err
	}
	logger.Info("legion wake report kept owed: too many are already retrying",
		slog.String("kind", report.Kind), slog.String("role", report.Role),
		slog.String("session", report.Session), slog.String("topic", report.Topic),
		slog.String("dedupe_key", key), slog.Int("inFlight", wakeReportsInFlight))
	return nil
}

func reportRoleWake(d *listenerDeps, logger *logging.Logger, role string, kept bool) {
	if d == nil || role == "" {
		return
	}
	project := roleWakeProject(role)
	d.wakes.report(d.handoff, logger, wakeReport{Kind: wakeKindRole, Role: role, Kept: kept}, freshWakeID(),
		func(context.Context, clock.Clock) wakeProject { return project }, d.wakesWithoutProject)
}

func reportAgentWake(d *listenerDeps, logger *logging.Logger, sessionID string, key bus.MsgKey, read legionEntryRead) {
	if d == nil || sessionID == "" {
		return
	}
	d.wakes.report(d.handoff, logger, wakeReport{Kind: wakeKindAgent, Session: sessionID}, agentWakeID(sessionID, key),
		func(ctx context.Context, clk clock.Clock) wakeProject {
			project := agentWakeProject(ctx, clk, d.handoff, sessionID, read)
			read = legionEntryRead{}
			return project
		},
		d.wakesWithoutProject)
}

func (s wakeStore) startListenerReadyReports(ctx context.Context, client *bus.Client, logger *logging.Logger, interval time.Duration) {
	if interval <= 0 {
		interval = listenerReadyInterval
	}
	resolve := func(context.Context, clock.Clock) wakeProject { return wakeProject{} }
	go func() {
		s.publishWakeReport(ctx, clock.Real(), client, logger, wakeReport{Kind: wakeKindReady}, freshWakeID(), resolve, nil)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.publishWakeReport(ctx, clock.Real(), client, logger, wakeReport{Kind: wakeKindReady}, freshWakeID(), resolve, nil)
			}
		}
	}()
}
