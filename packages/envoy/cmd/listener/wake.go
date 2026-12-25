package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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
	wakeKindRole      = "role_message"
	wakeKindRoleGrant = "role_granted"
	wakeKindAgent     = "agent_message"
	wakeKindFollowed  = "followed_topic"
	wakeKindReady     = "listener_ready"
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
	Epoch   uint64 `json:"holder_epoch,omitempty"`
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
	token string
	cause string
}

type wakeStore struct {
	sharedOnly bool
}

func (s wakeStore) projectSubject(project wakeProject) string {
	if project.token == "" || s.sharedOnly {
		return ""
	}
	return contracts.LegionWakeSubject(project.token)
}

func (s wakeStore) subjects(project wakeProject) []string {
	if subject := s.projectSubject(project); subject != "" {
		return []string{bus.LegionWakeTopic, subject}
	}
	return []string{bus.LegionWakeTopic}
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
	return wakeProject{token: token}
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
		return wakeProject{token: r.entry.LegionProject}
	case r.entry == nil && (errors.Is(r.err, legionagents.ErrNotFound) || errors.Is(r.err, legionagents.ErrInvalid)):
		return wakeProject{cause: wakeCauseNoEntry}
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

func (s wakeStore) storeWakeCopies(ctx context.Context, clk clock.Clock, client *bus.Client, item contracts.Envelope, project wakeProject) (held bool, err error) {
	shared, err := publishWithinBudget(ctx, clk, client, bus.LegionWakeTopic, item, item.DedupeKey)
	if err != nil {
		return false, fmt.Errorf("store the copy on %s: %w", bus.LegionWakeTopic, err)
	}
	subject := s.projectSubject(project)
	if subject == "" {
		return shared.Duplicate, nil
	}
	projectCopy := item
	if shared.Duplicate {
		readCtx, cancel := clk.WithTimeout(ctx, wakeReportAttemptBound())
		projectCopy, _, err = storedCopy(readCtx, client, bus.LegionWakeTopic, item, shared.Sequence)
		cancel()
		if err != nil {
			return false, fmt.Errorf("read the copy %s holds: %w", bus.LegionWakeTopic, err)
		}
	}
	projectCopy.Topic = subject
	stored, err := publishWithinBudget(ctx, clk, client, subject, projectCopy, bus.ForwardMsgID(item.DedupeKey, subject))
	if err != nil {
		return false, fmt.Errorf("store the copy on %s: %w", subject, err)
	}
	return stored.Duplicate, nil
}

func (s wakeStore) publishWakeReport(lifetime context.Context, clk clock.Clock, client *bus.Client, logger *logging.Logger, report wakeReport, key string, project wakeProject) {
	if client == nil {
		return
	}
	report.At = contracts.NowMillis()
	item, ok := wakeReportEnvelope(logger, report, keyedEventID(key), key)
	if !ok {
		return
	}
	ctx, cancel := clk.WithTimeout(lifetime, wakeReportBudgetBound())
	defer cancel()
	for attempt, wait := 1, wakeReportRetry; ; attempt++ {
		if held, err := s.storeWakeCopies(ctx, clk, client, item, project); err == nil {
			s.logStoredWake(logger, report, key, project, attempt, held)
			return
		} else if ctx.Err() != nil || errors.Is(err, bus.ErrPublishDenied) {
			logger.Warn("legion wake report not published", slog.String("kind", report.Kind),
				slog.String("role", report.Role), slog.String("session", report.Session),
				slog.String("topic", report.Topic), slog.String("dedupe_key", key),
				slog.Int("attempts", attempt), slog.String("error", err.Error()))
			return
		} else {
			logger.Warn("legion wake report not published; retrying until the bus takes it",
				slog.String("kind", report.Kind), slog.String("role", report.Role),
				slog.String("topic", report.Topic), slog.String("dedupe_key", key),
				slog.String("session", report.Session), slog.Int("attempts", attempt), slog.String("error", err.Error()))
		}
		if clk.Sleep(ctx, wait) != nil {
			return
		}
		if wait *= 2; wait > wakeReportRetryCap {
			wait = wakeReportRetryCap
		}
	}
}

func (s wakeStore) storeAgentWake(clk clock.Clock, client *bus.Client, logger *logging.Logger, sessionID, dedupeKey string, project wakeProject) error {
	report := wakeReport{Kind: wakeKindAgent, Session: sessionID, At: contracts.NowMillis()}
	return s.storeKeyedWake(context.Background(), clk, client, logger, report, agentWakeID(sessionID, dedupeKey), project)
}

func publishWithinBudget(budget context.Context, clk clock.Clock, client *bus.Client, subject string, item contracts.Envelope, msgID string) (bus.StoredAck, error) {
	ctx, cancel := clk.WithTimeout(budget, wakeReportAttemptBound())
	defer cancel()
	return client.PublishStoredAck(ctx, subject, item, msgID)
}

func (s wakeStore) logStoredWake(logger *logging.Logger, report wakeReport, key string, project wakeProject, attempt int, held bool) {
	msg := "legion wake report published"
	if held {
		msg = "legion wake report was already stored"
	}
	logger.Info(msg, slog.String("kind", report.Kind),
		slog.String("role", report.Role), slog.String("session", report.Session), slog.String("topic", report.Topic),
		slog.Int("attempts", attempt), slog.String("dedupe_key", key), slog.Any("subjects", s.subjects(project)))
}

func agentWakeID(sessionID, dedupeKey string) string {
	return "legion.wake.agent." + sessionID + "." + dedupeKey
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
	if err := s.storeKeyedWake(lifetime, clk, client, logger, report, key, project); err != nil && !errors.Is(err, errWakeReportNotBuilt) {
		logger.Warn("legion wake report not published", slog.String("kind", report.Kind),
			slog.String("role", role), slog.String("session", report.Session), slog.String("topic", report.Topic),
			slog.Int("attempts", 1), slog.String("dedupe_key", key), slog.String("error", err.Error()))
	}
}

var errWakeReportNotBuilt = errors.New("the wake report could not be built")

func (s wakeStore) storeKeyedWake(lifetime context.Context, clk clock.Clock, client *bus.Client, logger *logging.Logger, report wakeReport, key string, project wakeProject) error {
	item, ok := wakeReportEnvelope(logger, report, keyedEventID(key), key)
	if !ok {
		return errWakeReportNotBuilt
	}
	held, err := s.storeWakeCopies(lifetime, clk, client, item, project)
	if err != nil {
		return err
	}
	s.logStoredWake(logger, report, key, project, 1, held)
	return nil
}

const wakeReportsInFlight = 64

type wakeReporter struct {
	lifetime context.Context
	client   *bus.Client
	slots    chan struct{}
	store    wakeStore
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

func (r *wakeReporter) report(logger *logging.Logger, report wakeReport, key string, project func(context.Context, clock.Clock) wakeProject, withoutProject *metrics.Counter) {
	if r == nil || r.client == nil {
		return
	}
	select {
	case r.slots <- struct{}{}:
	default:
		logger.Warn("legion wake report dropped: too many are already retrying",
			slog.String("kind", report.Kind), slog.String("role", report.Role),
			slog.String("session", report.Session), slog.String("topic", report.Topic),
			slog.String("dedupe_key", key), slog.Int("inFlight", wakeReportsInFlight))
		return
	}
	go func() {
		defer func() { <-r.slots }()
		decided := project(r.lifetime, r.clk())
		decided.count(withoutProject, report.Kind)
		r.store.publishWakeReport(r.lifetime, r.clk(), r.client, logger, report, key, decided)
	}()
}

func reportRoleWake(d *listenerDeps, logger *logging.Logger, role string, kept bool) {
	if d == nil || role == "" {
		return
	}
	project := roleWakeProject(role)
	d.wakes.report(logger, wakeReport{Kind: wakeKindRole, Role: role, Kept: kept}, freshWakeID(),
		func(context.Context, clock.Clock) wakeProject { return project }, d.wakesWithoutProject)
}

func reportRoleGrant(d *listenerDeps, logger *logging.Logger, role, session string, epoch uint64) {
	project := roleWakeProject(role)
	if project.token == "" || epoch == 0 {
		return
	}
	key := "legion.wake.grant." + role + "." + strconv.FormatUint(epoch, 10)
	d.wakes.report(logger, wakeReport{Kind: wakeKindRoleGrant, Role: role, Session: session, Epoch: epoch}, key,
		func(context.Context, clock.Clock) wakeProject { return project }, d.wakesWithoutProject)
}

func reportAgentWake(d *listenerDeps, logger *logging.Logger, sessionID, dedupeKey string, read legionEntryRead) {
	if d == nil || sessionID == "" {
		return
	}
	d.wakes.report(logger, wakeReport{Kind: wakeKindAgent, Session: sessionID}, agentWakeID(sessionID, dedupeKey),
		func(ctx context.Context, clk clock.Clock) wakeProject {
			return agentWakeProject(ctx, clk, d.handoff, sessionID, read)
		},
		d.wakesWithoutProject)
}

func startListenerReadyReports(ctx context.Context, client *bus.Client, logger *logging.Logger, interval time.Duration) {
	if interval <= 0 {
		interval = listenerReadyInterval
	}
	go func() {
		wakeStore{}.publishWakeReport(ctx, clock.Real(), client, logger, wakeReport{Kind: wakeKindReady}, freshWakeID(), wakeProject{})
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				wakeStore{}.publishWakeReport(ctx, clock.Real(), client, logger, wakeReport{Kind: wakeKindReady}, freshWakeID(), wakeProject{})
			}
		}
	}()
}
