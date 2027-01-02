package main

import (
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
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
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
	// mayRead is set where the read of the session's entry failed and a later read may name the project.
	// A registry that is not open can stay so for good, so it sets nothing.
	mayRead bool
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
// stores the rest. It answers no subject where the role names another project than the own subject's.
func (s wakeStore) subjects(project wakeProject, role string) ([]string, error) {
	var own []string
	if subject := s.projectSubject(project); subject != "" {
		own = []string{subject}
	}
	token, err := s.privateToken(project, role)
	switch {
	case err != nil:
		of, _, _ := contracts.CanonicalRole(role)
		if ofRole, _ := listenerwire.LegionProjectToken(of); of != contracts.NoProject && ofRole != project.token {
			return nil, err
		}
		return own, err
	case token != "":
		return []string{contracts.LegionWakeSubject(token)}, nil
	}
	return append([]string{bus.LegionWakeTopic}, own...), nil
}

// privateToken is the token of the private project that the wake is of, by its role or else by its
// session's entry, and empty for a wake of no private project.
func (s wakeStore) privateToken(project wakeProject, role string) (string, error) {
	ofRole, _, _ := contracts.CanonicalRole(role)
	if s.private == nil || project.token == "" && ofRole == contracts.NoProject {
		return "", nil
	}
	private, known := s.private.current()
	if !known {
		return "", errPrivateProjectsUnknown
	}
	if slices.Contains(private, ofRole) {
		token, _ := listenerwire.LegionProjectToken(ofRole)
		return token, nil
	}
	for _, key := range private {
		if token, _ := listenerwire.LegionProjectToken(key); token == project.token {
			return token, nil
		}
	}
	return "", nil
}

var errWakeProjectUnread = errors.New("the listener cannot read which project the wake's session is of")

// waitsForEntry tells whether the wake's session can be a private project's while a later read may still
// give its entry. The caller then stores nothing and tries again. At its last try it stores the wake all
// the same, and the wake goes on the shared subject.
func (s wakeStore) waitsForEntry(project wakeProject) bool {
	if !project.mayRead || s.private == nil {
		return false
	}
	private, known := s.private.current()
	return !known || len(private) != 0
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
	failed := r.err != nil && !errors.Is(r.err, legionagents.ErrMalformedRecord) && !errors.Is(r.err, errLegionRegistryNotOpen)
	return wakeProject{cause: wakeCauseUnread, mayRead: failed}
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

// unreadEntryStands is how long one failed read answers for the entry of every wake's session, where a
// wake waits for its entry. A registry that does not answer takes 2 s of each read, and the durable's
// handler and the keeper's pass take one wake after another.
const unreadEntryStands = 5 * time.Second

var unreadWakeProject = wakeProject{cause: wakeCauseUnread, mayRead: true}

func (h *legionHandoff) entriesUnread(clk clock.Clock) bool {
	if h == nil || h.agents == nil {
		return false
	}
	until := h.agents.unreadUntil.Load()
	return until != nil && clk.Now().Before(*until)
}

func (s wakeStore) agentWakeProject(ctx context.Context, clk clock.Clock, h *legionHandoff, sessionID string, read legionEntryRead) wakeProject {
	waits := s.waitsForEntry(unreadWakeProject)
	stands := waits && h.entriesUnread(clk)
	if !read.made {
		if stands {
			return unreadWakeProject
		}
		var agents *legionAgentRegistry
		if h != nil {
			agents = h.agents
		}
		read = readLegionEntry(ctx, clk, agents, sessionID)
	}
	project := read.project()
	if project.mayRead && waits && !stands && h != nil && h.agents != nil {
		until := clk.Now().Add(unreadEntryStands)
		h.agents.unreadUntil.Store(&until)
	}
	return project
}

// unnamedSubjectError keeps the wake subject of a project that may be private out of the error's text,
// which goes to the log.
type unnamedSubjectError struct {
	err     error
	subject string
}

func (e unnamedSubjectError) Error() string {
	return strings.ReplaceAll(e.err.Error(), e.subject, "the project's own wake subject")
}

func (e unnamedSubjectError) Unwrap() error { return e.err }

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
			err = fmt.Errorf("store the copy on %s: %w", subject, ownErr)
			// A public project's wake goes on the shared subject too.
			if len(subjects) == 1 {
				err = unnamedSubjectError{err: err, subject: subject}
			}
			return nil, false, err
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

// wakeEntryWait bounds how long a kept wake waits for its session's entry, since a registry that the
// listener may not read stays unread for good.
const wakeEntryWait = 30 * time.Second

func (s wakeStore) newWakeReport(keeper *reportKeeper, client *bus.Client, logger *logging.Logger, report wakeReport, key string, decide func(context.Context) wakeProject, withoutProject *metrics.Counter) (*listenerReport, bool) {
	report.At = contracts.NowMillis()
	item, ok := wakeReportEnvelope(logger, report, key)
	if !ok {
		return nil, false
	}
	var project *wakeProject
	var subjects []string
	held, read := false, false
	readUntil := keeper.clock.Now().Add(wakeEntryWait)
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
				decided := wakeProject{cause: wakeCauseUnread}
				leaving := keeper.leaving()
				if !leaving || !read {
					decided, read = decide(ctx), true
				}
				if !leaving && keeper.clock.Now().Before(readUntil) && s.waitsForEntry(decided) {
					return errWakeProjectUnread
				}
				project = &decided
				project.count(withoutProject, report.Kind)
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
	project.count(withoutProject, wakeKindRole)
	if err := s.storeKeyedWake(lifetime, clk, client, logger, report, key, project); err != nil && !errors.Is(err, errWakeReportNotBuilt) {
		logger.Warn(wakeReportLostLine, slog.String("kind", report.Kind),
			slog.String("role", role), slog.String("session", report.Session), slog.String("topic", report.Topic),
			slog.Int("attempts", 1), slog.String("dedupe_key", id.Keyed(key)), slog.String("error", err.Error()))
	}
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

func newWakeReporter(keeper *reportKeeper, client *bus.Client, store wakeStore) *wakeReporter {
	return &wakeReporter{keeper: keeper, client: client, slots: make(chan struct{}, wakeReportsInFlight), store: store}
}

func (r *wakeReporter) report(logger *logging.Logger, report wakeReport, key string, project func(context.Context, clock.Clock) wakeProject, withoutProject *metrics.Counter) *listenerReport {
	if r == nil || r.client == nil {
		return nil
	}
	wake, ok := r.store.newWakeReport(r.keeper, r.client, logger, report, key,
		func(ctx context.Context) wakeProject { return project(ctx, r.keeper.clock) }, withoutProject)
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

func reportAgentWake(d *listenerDeps, logger *logging.Logger, sessionID string, key bus.MsgKey, read legionEntryRead) {
	if d == nil || sessionID == "" {
		return
	}
	sessionID = strings.Clone(sessionID)
	project := func(ctx context.Context, clk clock.Clock) wakeProject {
		return d.wakes.store.agentWakeProject(ctx, clk, d.handoff, sessionID, legionEntryRead{})
	}
	if made := read.project(); read.made && !made.mayRead {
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
