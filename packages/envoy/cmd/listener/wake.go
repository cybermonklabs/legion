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
		"Wake decisions for which this listener knew no project, by kind and cause: not_a_legion_role, no_entry, no_registry_key (a session id the Legion agent registry cannot key, so no entry ever names its project), or unread (a registry read that failed or ran past its bound, a registry not open, an entry that does not decode); each report goes on notifications.legion.wake, and one of cause no_entry, no_registry_key or unread is also kept as an owed wake (envoy_listener_owed_wakes_total) until its project resolves or the stream's maximum age passes")
	for _, series := range wakesWithoutProjectSeries {
		counter.Declare([2]string{"kind", series.kind}, [2]string{"cause", series.cause})
	}
	return counter
}

type wakeProject struct {
	token   string
	lane    string
	private bool
	cause   string
	handoff *legionHandoff
}

func projectWake(token string) wakeProject {
	return wakeProject{token: token, lane: contracts.LegionWakeSubject(token)}
}

func (p wakeProject) subject() string { return p.lane }

func (p wakeProject) subjects() []string {
	switch {
	case p.private:
		return []string{p.lane}
	case p.lane != "":
		return []string{bus.LegionWakeTopic, p.lane}
	}
	return []string{bus.LegionWakeTopic}
}

// pending reports a wake no record proves to be of no Legion agent, so it is kept owed: a session
// id the registry cannot key among them, since only a record could prove its session no agent's.
func (p wakeProject) pending() bool {
	return p.lane == "" && (p.cause == wakeCauseNoEntry || p.cause == wakeCauseUnread || p.cause == wakeCauseNoRegistryKey)
}

func (p wakeProject) count(counter *metrics.Counter, kind string) {
	if p.lane == "" && p.cause != "" {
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
	return h.routed(read.project())
}

func storeWakeCopies(ctx context.Context, clk clock.Clock, client *bus.Client, item contracts.Envelope, project wakeProject) (held bool, err error) {
	if project.private {
		// A private project's wake goes on no public subject, the shared one included.
		stored, err := storeProjectCopy(ctx, clk, client, item, project.lane)
		if err != nil {
			return false, err
		}
		return stored.Duplicate, nil
	}
	if project.lane == "" && (!project.pending() || project.handoff == nil) {
		shared, err := publishWithinBudget(ctx, clk, client, bus.LegionWakeTopic, item, item.DedupeKey)
		if err != nil {
			return false, fmt.Errorf("store the copy on %s: %w", bus.LegionWakeTopic, err)
		}
		return shared.Duplicate, nil
	}
	twin, held, err := storeSharedCopy(ctx, clk, client, item)
	if err != nil {
		return false, err
	}
	if project.lane == "" {
		if err := project.handoff.owe(ctx, twin, true, false); err != nil {
			return false, fmt.Errorf("keep the wake owed until its project resolves: %w", err)
		}
		return held, nil
	}
	stored, err := storeProjectCopy(ctx, clk, client, twin, project.lane)
	if err != nil {
		return false, err
	}
	return stored.Duplicate, nil
}

func storeSharedCopy(ctx context.Context, clk clock.Clock, client *bus.Client, item contracts.Envelope) (twin contracts.Envelope, held bool, err error) {
	shared, err := publishWithinBudget(ctx, clk, client, bus.LegionWakeTopic, item, item.DedupeKey)
	if err != nil {
		return contracts.Envelope{}, false, fmt.Errorf("store the copy on %s: %w", bus.LegionWakeTopic, err)
	}
	if !shared.Duplicate {
		return item, false, nil
	}
	readCtx, cancel := clk.WithTimeout(ctx, wakeReportAttemptBound())
	defer cancel()
	twin, _, err = storedCopy(readCtx, client, bus.LegionWakeTopic, item, shared.Sequence)
	if err != nil {
		return contracts.Envelope{}, false, fmt.Errorf("read the copy %s holds: %w", bus.LegionWakeTopic, err)
	}
	return twin, true, nil
}

func storeProjectCopy(ctx context.Context, clk clock.Clock, client *bus.Client, twin contracts.Envelope, lane string) (bus.StoredAck, error) {
	twin.Topic = lane
	stored, err := publishWithinBudget(ctx, clk, client, lane, twin, bus.ForwardMsgID(twin.DedupeKey, lane))
	if err != nil {
		return bus.StoredAck{}, fmt.Errorf("store the copy on %s: %w", lane, err)
	}
	return stored, nil
}

func publishWakeReport(lifetime context.Context, clk clock.Clock, client *bus.Client, logger *logging.Logger, report wakeReport, key string, project wakeProject) {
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
	owed := false
	for attempt, wait := 1, wakeReportRetry; ; attempt++ {
		held, err := storeWakeCopies(ctx, clk, client, item, project)
		if err == nil {
			logStoredWake(logger, report, key, project, attempt, held)
			return
		}
		if !owed && project.handoff != nil {
			// Owed once an attempt fails, so a stop before a later one takes leaves the wake to the
			// sweep; the attempts go on, so a short fault waits for no sweep.
			if owed = project.handoff.owe(ctx, item, false, project.private) == nil; owed {
				logger.Info("legion wake report kept owed: its publish failed; its attempts go on, and the owed-wake sweep stores what they do not",
					slog.String("kind", report.Kind), slog.String("role", report.Role),
					slog.String("topic", report.Topic), slog.String("dedupe_key", key),
					slog.String("session", report.Session), slog.Int("attempts", attempt), slog.String("error", err.Error()))
			}
		}
		if ctx.Err() != nil || errors.Is(err, bus.ErrPublishDenied) {
			logger.Warn("legion wake report not published", slog.String("kind", report.Kind),
				slog.String("role", report.Role), slog.String("session", report.Session),
				slog.String("topic", report.Topic), slog.String("dedupe_key", key),
				slog.Int("attempts", attempt), slog.Bool("owed", owed), slog.String("error", err.Error()))
			return
		}
		logger.Warn("legion wake report not published; retrying until the bus takes it",
			slog.String("kind", report.Kind), slog.String("role", report.Role),
			slog.String("topic", report.Topic), slog.String("dedupe_key", key),
			slog.String("session", report.Session), slog.Int("attempts", attempt), slog.String("error", err.Error()))
		if clk.Sleep(ctx, wait) != nil {
			return
		}
		if wait *= 2; wait > wakeReportRetryCap {
			wait = wakeReportRetryCap
		}
	}
}

func storeAgentWake(clk clock.Clock, client *bus.Client, logger *logging.Logger, sessionID, dedupeKey string, project wakeProject) error {
	report := wakeReport{Kind: wakeKindAgent, Session: sessionID, At: contracts.NowMillis()}
	return storeKeyedWake(context.Background(), clk, client, logger, report, agentWakeID(sessionID, dedupeKey), project)
}

func publishWithinBudget(budget context.Context, clk clock.Clock, client *bus.Client, subject string, item contracts.Envelope, msgID string) (bus.StoredAck, error) {
	ctx, cancel := clk.WithTimeout(budget, wakeReportAttemptBound())
	defer cancel()
	return client.PublishStoredAck(ctx, subject, item, msgID)
}

func logStoredWake(logger *logging.Logger, report wakeReport, key string, project wakeProject, attempt int, held bool) {
	msg := "legion wake report published"
	if held {
		msg = "legion wake report was already stored"
	}
	attrs := []slog.Attr{slog.String("kind", report.Kind),
		slog.String("role", report.Role), slog.String("session", report.Session), slog.String("topic", report.Topic),
		slog.Int("attempts", attempt), slog.String("dedupe_key", key), slog.Any("subjects", project.subjects())}
	if project.lane == "" && project.pending() {
		attrs = append(attrs, slog.String("lane_owed", project.cause))
	}
	logger.Info(msg, attrs...)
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

func publishSweptRoleWake(lifetime context.Context, clk clock.Clock, client *bus.Client, logger *logging.Logger, h *legionHandoff, withoutProject *metrics.Counter, role string, now time.Time) {
	if client == nil {
		return
	}
	key := sweptRoleWakeID(role, now)
	report := wakeReport{Kind: wakeKindRole, Role: role, At: now.UnixMilli(), Kept: true}
	project := h.routed(roleWakeProject(role))
	project.count(withoutProject, wakeKindRole)
	if err := storeKeyedWake(lifetime, clk, client, logger, report, key, project); err != nil && !errors.Is(err, errWakeReportNotBuilt) {
		logger.Warn("legion wake report not published", slog.String("kind", report.Kind),
			slog.String("role", role), slog.String("session", report.Session), slog.String("topic", report.Topic),
			slog.Int("attempts", 1), slog.String("dedupe_key", key), slog.String("error", err.Error()))
	}
}

var errWakeReportNotBuilt = errors.New("the wake report could not be built")

func storeKeyedWake(lifetime context.Context, clk clock.Clock, client *bus.Client, logger *logging.Logger, report wakeReport, key string, project wakeProject) error {
	item, ok := wakeReportEnvelope(logger, report, keyedEventID(key), key)
	if !ok {
		return errWakeReportNotBuilt
	}
	held, err := storeWakeCopies(lifetime, clk, client, item, project)
	if err != nil {
		return err
	}
	logStoredWake(logger, report, key, project, 1, held)
	return nil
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
	select {
	case r.slots <- struct{}{}:
	default:
		if err := r.keepOwed(owed, logger, report, key); err != nil {
			logger.Warn("legion wake report dropped: too many are already retrying",
				slog.String("kind", report.Kind), slog.String("role", report.Role),
				slog.String("session", report.Session), slog.String("topic", report.Topic),
				slog.String("dedupe_key", key), slog.Int("inFlight", wakeReportsInFlight), slog.String("error", err.Error()))
		}
		return
	}
	go func() {
		defer func() { <-r.slots }()
		decided := project(r.lifetime, r.clk())
		decided.count(withoutProject, report.Kind)
		publishWakeReport(r.lifetime, r.clk(), r.client, logger, report, key, decided)
	}()
}

func (r *wakeReporter) keepOwed(owed *legionHandoff, logger *logging.Logger, report wakeReport, key string) error {
	if owed == nil {
		return errNoOwedWakes
	}
	report.At = contracts.NowMillis()
	item, ok := wakeReportEnvelope(logger, report, keyedEventID(key), key)
	if !ok {
		return errWakeReportNotBuilt
	}
	ctx, cancel := r.clk().WithTimeout(r.lifetime, wakeReportAttemptBound())
	defer cancel()
	// A role names its project, so a role wake of a private project gets no shared copy here either.
	private := report.Kind == wakeKindRole && owed.routed(roleWakeProject(report.Role)).private
	if err := owed.owe(ctx, item, false, private); err != nil {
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
	project := d.handoff.routed(roleWakeProject(role))
	d.wakes.report(d.handoff, logger, wakeReport{Kind: wakeKindRole, Role: role, Kept: kept}, freshWakeID(),
		func(context.Context, clock.Clock) wakeProject { return project }, d.wakesWithoutProject)
}

func reportAgentWake(d *listenerDeps, logger *logging.Logger, sessionID, dedupeKey string, read legionEntryRead) {
	if d == nil || sessionID == "" {
		return
	}
	d.wakes.report(d.handoff, logger, wakeReport{Kind: wakeKindAgent, Session: sessionID}, agentWakeID(sessionID, dedupeKey),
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
		publishWakeReport(ctx, clock.Real(), client, logger, wakeReport{Kind: wakeKindReady}, freshWakeID(), wakeProject{})
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				publishWakeReport(ctx, clock.Real(), client, logger, wakeReport{Kind: wakeKindReady}, freshWakeID(), wakeProject{})
			}
		}
	}()
}
