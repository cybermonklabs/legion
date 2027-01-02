package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	wakeKindRole     = listenerwire.WakeKindRole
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

type wakeReport = listenerwire.LegionWakeReport

const roleWakeInterval = 5 * time.Minute

// wakeReportEnvelope gives the stored wake a hash of its key as event id and dedupe key. The key itself
// names what raised the wake, such as an issue, a role or a repository, and that can be a private
// project's, while the daemons of other projects read the wake.
func wakeReportEnvelope(logger *logging.Logger, report wakeReport, key string) (contracts.Envelope, bool) {
	eventID := id.Keyed(key)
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
		DedupeKey:      eventID,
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
		"Wake decisions for which this listener knew no project, by kind and cause: not_a_legion_role, no_entry, or unread (a registry read that failed or ran past its bound, a registry not open, an entry that does not decode); reports go on notifications.legion.wake, or on the own wake subject of a private project that the role names, alone")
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
	private    *privateProjects
}

func (cfg listenerDeliveryHandlerConfig) wakeStore() wakeStore {
	return wakeStore{sharedOnly: cfg.wakesSharedOnly, private: cfg.private}
}

func (s wakeStore) projectSubject(project wakeProject) string {
	if project.token == "" || s.sharedOnly {
		return ""
	}
	return contracts.LegionWakeSubject(project.token)
}

// subjects answers where a wake is stored. The daemon of every project reads the shared subject, so a
// private project's wake goes on the project's own subject alone. While the listener holds
// no list of private projects, it answers the own subject with the error, and the caller's next try
// stores the rest.
func (s wakeStore) subjects(project wakeProject, role string) ([]string, error) {
	var own []string
	if subject := s.projectSubject(project); subject != "" {
		own = []string{subject}
	}
	token, err := s.privateToken(project, role)
	switch {
	case err != nil:
		return own, err
	case token != "":
		return []string{contracts.LegionWakeSubject(token)}, nil
	}
	return append([]string{bus.LegionWakeTopic}, own...), nil
}

// privateToken is the token of the private project that the wake is of, by its session's entry or by
// its role, and empty for a wake of no private project.
func (s wakeStore) privateToken(project wakeProject, role string) (string, error) {
	ofRole, _, _ := contracts.CanonicalRole(role)
	if s.private == nil || project.token == "" && ofRole == contracts.NoProject {
		return "", nil
	}
	private, known := s.private.current()
	if !known {
		return "", errPrivateProjectsUnknown
	}
	for _, key := range private {
		if token, _ := listenerwire.LegionProjectToken(key); token == project.token || key == ofRole {
			return cmp.Or(project.token, token), nil
		}
	}
	return "", nil
}

// shownTopic is the topic that a wake names, and empty where the topic may be a private project's that
// is not the wake's own. A session can follow an issue of another project, and a topic such as a GitHub
// repository's tells no project. A daemon wakes the session without the topic too.
func (s wakeStore) shownTopic(project wakeProject, topic string) string {
	if topic == "" || s.private == nil {
		return topic
	}
	private, known := s.private.current()
	if known && len(private) == 0 {
		return topic
	}
	of, _, _ := contracts.SubjectProject(topic)
	token, err := listenerwire.LegionProjectToken(of)
	if err != nil || token != project.token && (!known || slices.Contains(private, of)) {
		return ""
	}
	return topic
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
	subjects, undecided := s.subjects(project, report.Role)
	projectCopy := item
	for _, subject := range subjects {
		if subject == bus.LegionWakeTopic {
			projectCopy, held, err = storeSharedWake(ctx, clk, client, item, report, len(subjects) > 1)
			if err != nil {
				return nil, false, err
			}
			continue
		}
		projectCopy.Topic = subject
		own, ownErr := publishWithinBudget(ctx, clk, client, subject, projectCopy, bus.ForwardMsgID(item.DedupeKey, subject))
		if ownErr != nil {
			return nil, false, fmt.Errorf("store the copy on %s: %w", subject, ownErr)
		}
		held = own.Duplicate
	}
	return subjects, held, undecided
}

// storeSharedWake answers the envelope that the shared subject holds under the wake's key, which is
// another listener's where that one stored it first. It reads that one only where a copy of it is next.
func storeSharedWake(ctx context.Context, clk clock.Clock, client *bus.Client, item contracts.Envelope, report wakeReport, copied bool) (stored contracts.Envelope, held bool, err error) {
	shared, err := publishWithinBudget(ctx, clk, client, bus.LegionWakeTopic, item, item.DedupeKey)
	if err != nil {
		return contracts.Envelope{}, false, fmt.Errorf("store the copy on %s: %w", bus.LegionWakeTopic, err)
	}
	stored = item
	if shared.Duplicate && copied {
		readCtx, cancel := clk.WithTimeout(ctx, wakeReportAttemptBound())
		if report.Role != "" {
			readCtx = bus.WithStoredReadOwner(readCtx, bus.RoleWakeReadOwner, report.Role)
		} else if report.Session != "" {
			readCtx = bus.WithStoredReadOwner(readCtx, bus.SessionWakeReadOwner, report.Session)
		}
		stored, _, err = storedCopy(readCtx, client, bus.LegionWakeTopic, item, shared.Sequence)
		cancel()
		if err != nil {
			return contracts.Envelope{}, false, fmt.Errorf("read the copy %s holds: %w", bus.LegionWakeTopic, err)
		}
	}
	return stored, shared.Duplicate, nil
}

const wakeReportLostLine = "legion wake report not published"

func (s wakeStore) newWakeReport(keeper *reportKeeper, client *bus.Client, logger *logging.Logger, report wakeReport, key string, decide func(context.Context) wakeProject) (*listenerReport, bool) {
	report.At = contracts.NowMillis()
	item, ok := wakeReportEnvelope(logger, report, key)
	if !ok {
		return nil, false
	}
	var project *wakeProject
	var subjects []string
	held := false
	return &listenerReport{
		kind:      report.Kind,
		topic:     item.Topic,
		key:       item.DedupeKey,
		attrs:     []slog.Attr{slog.String("role", report.Role), slog.String("session", report.Session), slog.String("topic", report.Topic)},
		logger:    logger,
		lostLine:  wakeReportLostLine,
		lostLevel: slog.LevelWarn,
		bytes:     reportBytes(item, report.Role, report.Session, report.Topic),
		send: func(ctx context.Context) (err error) {
			if project == nil {
				decided := decide(ctx)
				project = &decided
			}
			subjects, held, err = s.storeWakeCopies(ctx, keeper.clock, client, item, *project, report)
			return err
		},
		sent: func(tries int) { logStoredWake(logger, report, item.DedupeKey, subjects, tries, held) },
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
	fields := []slog.Attr{slog.String("kind", report.Kind),
		slog.String("role", report.Role), slog.String("session", report.Session), slog.String("topic", report.Topic),
		slog.Int("attempts", attempt), slog.String("dedupe_key", key), slog.Any("subjects", subjects)}
	if len(report.Messages) > 0 {
		fields = append(fields, slog.Any("messages", report.Messages))
	}
	logger.Info(msg, fields...)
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

func (s wakeStore) publishSweptRoleWake(lifetime context.Context, clk clock.Clock, client *bus.Client, logger *logging.Logger, withoutProject *metrics.Counter, role string, now time.Time, messages []string) {
	if client == nil {
		return
	}
	project := roleWakeProject(role)
	for _, named := range sweptWakeMessages(messages) {
		key := listenerwire.WakeDeliveryKey(sweptRoleWakeID(role, now), named)
		report := wakeReport{Kind: wakeKindRole, Role: role, At: now.UnixMilli(), Kept: true, Messages: named}
		project.count(withoutProject, wakeKindRole)
		if err := s.storeKeyedWake(lifetime, clk, client, logger, report, key, project); err != nil && !errors.Is(err, errWakeReportNotBuilt) {
			logger.Warn(wakeReportLostLine, slog.String("kind", report.Kind),
				slog.String("role", role), slog.String("session", report.Session), slog.String("topic", report.Topic),
				slog.Int("attempts", 1), slog.String("dedupe_key", id.Keyed(key)), slog.Any("messages", named), slog.String("error", err.Error()))
		}
	}
}

func sweptWakeMessages(messages []string) [][]string {
	var distinct []string
	for _, message := range messages {
		if message != "" && !slices.Contains(distinct, message) {
			distinct = append(distinct, message)
		}
	}
	if len(distinct) == 0 {
		return [][]string{nil}
	}
	var reports [][]string
	for chunk := range slices.Chunk(distinct, listenerwire.MaxLegionWakeMessages) {
		reports = append(reports, listenerwire.WakeMessages(chunk...))
	}
	return reports
}

var errWakeReportNotBuilt = errors.New("the wake report could not be built")

func (s wakeStore) storeKeyedWake(lifetime context.Context, clk clock.Clock, client *bus.Client, logger *logging.Logger, report wakeReport, key string, project wakeProject) error {
	report.Topic = s.shownTopic(project, report.Topic)
	item, ok := wakeReportEnvelope(logger, report, key)
	if !ok {
		return errWakeReportNotBuilt
	}
	subjects, held, err := s.storeWakeCopies(lifetime, clk, client, item, project, report)
	if err != nil {
		return err
	}
	logStoredWake(logger, report, item.DedupeKey, subjects, 1, held)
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
		decided.count(withoutProject, report.Kind)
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

func reportRoleWake(d *listenerDeps, logger *logging.Logger, role string, kept bool, messages ...string) {
	if d == nil || role == "" {
		return
	}
	role = strings.Clone(role)
	project := roleWakeProject(role)
	report := wakeReport{Kind: wakeKindRole, Role: role, Kept: kept, Messages: listenerwire.WakeMessages(messages...)}
	d.wakes.report(logger, report, freshWakeID(),
		func(context.Context, clock.Clock) wakeProject { return project }, d.wakesWithoutProject)
}

func (s wakeStore) keptMessages(role string, kept keptRoleCopy, err error) []string {
	if err != nil {
		return nil
	}
	if delivery := s.keptDelivery(role, kept.item); delivery != "" {
		return []string{delivery}
	}
	return nil
}

// keptDelivery projects a stored copy onto the readers of the role's wake subjects.
func (s wakeStore) keptDelivery(role string, item contracts.Envelope) string {
	var reader rolelease.Caller
	public := func(string) rolelease.Answer { return rolelease.Yes }
	if s.private != nil {
		private, known := s.private.current()
		if !known {
			return ""
		}
		token, err := s.privateToken(roleWakeProject(role), role)
		if err != nil {
			return ""
		}
		for _, project := range private {
			if name, _ := listenerwire.LegionProjectToken(project); token != "" && name == token {
				reader.Projects = []string{project}
				break
			}
		}
		public = func(project string) rolelease.Answer {
			if slices.Contains(private, project) {
				return rolelease.No
			}
			return rolelease.Yes
		}
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return ""
	}
	frame := frameprojects.Read(raw)
	projects, err := frame.Projects()
	if rolelease.MaySee(rolelease.Mentions{Projects: projects, Placed: err == nil, Login: frame.Login}, reader, public) != rolelease.Yes {
		return ""
	}
	return listenerwire.DeliveryID(item, "")
}

func reportAgentWake(d *listenerDeps, logger *logging.Logger, sessionID string, key bus.MsgKey, read legionEntryRead) {
	if d == nil || sessionID == "" {
		return
	}
	sessionID = strings.Clone(sessionID)
	project := func(ctx context.Context, clk clock.Clock) wakeProject {
		return agentWakeProject(ctx, clk, d.handoff, sessionID, legionEntryRead{})
	}
	if read.made {
		made := read.project()
		made.token = strings.Clone(made.token)
		project = func(context.Context, clock.Clock) wakeProject { return made }
	}
	d.wakes.report(logger, wakeReport{Kind: wakeKindAgent, Session: sessionID}, agentWakeID(sessionID, key), project, d.wakesWithoutProject)
}

var errListenerStopping = errors.New("the listener is stopping")

func beginReports(d *listenerDeps) (ended func(), err error) {
	if d.delivery == nil || d.delivery.reports == nil {
		return func() {}, nil
	}
	raising := &d.delivery.reports.raising
	if !raising.TryAdd() {
		return nil, errListenerStopping
	}
	return raising.Done, nil
}

func admitReports(w http.ResponseWriter, d *listenerDeps, record *requestRecord) (ended func(), admitted bool) {
	ended, err := beginReports(d)
	if err != nil {
		record.refuseBusUnavailable(w, err)
		return nil, false
	}
	return ended, true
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
