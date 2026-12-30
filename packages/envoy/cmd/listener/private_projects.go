package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// dropRefusedStored holds sessionID's stored interests and role claims to hold's private rule for
// a registration refused for the topics it requested, as a registration that is stored holds them
// (edgeTopicHold.releaseRefusedRoles, holdPlan): every claim of a role of a private project the
// token does not name is released, and every stored topic the rule refuses is removed from the
// session's interest row (store.Registry.Remove), its known-session record and its consumer's
// filter, as the unsubscribe route removes one. So a client that drops the refused topics and
// never registers again holds none of them.
//
// What to remove is decided on the row as the interest bucket's stream leader holds it
// (store.Registry.FromLeader), never on this listener's copy, which can lag a write that added a
// topic. The consumer's filter and the known-session record are reconciled with the row at every
// such refusal, a row already clean included: a refusal before this one may have cleaned the row
// and then failed to reach either, and this one repairs them. The filter is repaired strictly
// (sessionDelivery.refollowStrict): a lock that was not free and an update the server refused or
// denied are failures here, where the unsubscribe route's repair leaves them to the session's next
// heartbeat. It answers nil once done, and otherwise the answer of the step that failed, which the
// route writes in place of the 403, counted under its cause (registrationRefusals), and which the
// client retries: the retryable 503 of a release that failed (writeEdgeReleaseRefusal,
// edge_release_failed or edge_bus_unavailable), private_projects_unknown where the rule could not
// judge the stored topics for want of a list it may act on (refusedTopics' one error), and, for a
// read, a removal, a filter repair or a known-session record write that failed, whatever its cause
// - a consumer update the listener's grant denied included, which the store's answer would make a
// 403 the client never retries - registration_repair_failed, 503 with Retry-After: 1
// (registrationRepairRefusal), the cause logged apart.
//
// A row missing while the session is not gone is no failure of the refusal, whatever the session's
// delivery. A missing answer from the refusal's leader read is judged before either write. The
// delivery of the entry that establishes the session is not gone chooses the consumer hold,
// including when only the leader knows that entry; a cache probe before that read cannot choose
// its consequences. A held judgement keeps the filter and known-session topics unchanged,
// since a direct get could still return the row the leader lost. If the row returned meanwhile,
// its topics go through the same private rule and repairs as a row the first read found.
//
// A filter repair that confirms a hold (errFilterHeld) also skips the record write: a stale
// direct get must not overwrite the record or overrule that judgement. The record write returns
// its judgement's delivery and cause: a hold first found there must record its consumer
// consequences here, not decide them from another read of the session. Only an admitted
// registration stores the row again, so answering 503 for a hold would answer every retry alike.
// What the row or the held filter still matches of the refused project is no leak: the route
// narrowed the session's recorded projects first (narrowRecorded), and each listener's relay
// withholds by those.
func dropRefusedStored(ctx context.Context, d *listenerDeps, hold *edgeTopicHold, sessionID string, logger *logging.Logger) func(http.ResponseWriter, *http.Request, *registrationRefusals) {
	unavailable := func(what string, err error) func(http.ResponseWriter, *http.Request, *registrationRefusals) {
		logger.Warn("listener could not hold the stored interests of a session whose registration it refused for a private project's topic; the registration is answered 503 registration_repair_failed",
			slog.String("session_id", sessionID), slog.String("step", what), slog.String("error", err.Error()))
		return func(w http.ResponseWriter, r *http.Request, refusals *registrationRefusals) {
			registrationRepairRefusal().writeRegistration(w, r, refusals, refusedRegistrationRepairFailed)
		}
	}
	if _, err := hold.releaseRefusedRoles(ctx, d.registry); err != nil {
		logger.Warn("listener could not release a role claim of a private project the session's token does not name from a registration it refused; the registration is answered 503",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return func(w http.ResponseWriter, r *http.Request, refusals *registrationRefusals) {
			writeEdgeReleaseRefusal(ctx, w, r, refusals, err)
		}
	}
	filterHeld := false
	stored, _, err := d.registry.FromLeader(ctx, sessionID)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound), errors.Is(err, store.ErrMalformedInterest):
		topics, _, read, cause, delivery, err := d.consumers.judgeMissingRow(ctx, d.registry, d.sessions, sessionID)
		if err != nil {
			return unavailable("judge the missing interest row", err)
		}
		switch read {
		case rebuildSessionGone:
			return nil
		case rebuildHeld:
			if delivery == session.DeliveryConsumer {
				d.consumers.recordInterestRowHold(sessionID, filterAfterUnsubscribe, cause)
			}
			filterHeld = true
		case rebuildStored:
			stored.Topics = topics
		}
	case err != nil:
		return unavailable("read the stored interests", err)
	}
	if !filterHeld {
		refused, _, err := hold.private.refusedTopics(sessionID, stored.Topics)
		if err != nil {
			return func(w http.ResponseWriter, r *http.Request, refusals *registrationRefusals) {
				privateProjectsUnknownRefusal().writeRegistration(w, r, refusals, refusedPrivateProjectsUnknown)
			}
		}
		if len(refused) > 0 {
			removal, err := d.registry.Remove(ctx, sessionID, refused, store.RoleReleaseAuthority{}, sentSeries(d.checkCounters.RecordWrites, "term", "registration_refused"))
			if err != nil {
				return unavailable("remove the stored topics of a private project", err)
			}
			logger.Warn("listener removed the stored topics of a private project the session's token does not name from a session whose registration it refused",
				slog.String("session_id", sessionID), slog.Any("topics", removal.Removed))
		}
		err = d.consumers.refollowStrict(ctx, d, sessionID)
		filterHeld = errors.Is(err, errFilterHeld)
		if err != nil && !filterHeld {
			return unavailable("set the consumer filter", err)
		}
	}
	if !filterHeld {
		err = writeFollowedTopics(ctx, d, sessionID, sentSeries(d.checkCounters.RecordWrites, "term", "registration_refused"), true)
		if err != nil && !errors.Is(err, errInterestRowMissing) {
			return unavailable("write the known-session record's topics", err)
		}
		var held *interestRowHeldError
		if errors.As(err, &held) && held.delivery == session.DeliveryConsumer {
			d.consumers.recordInterestRowHold(sessionID, filterAfterUnsubscribe, held.cause)
		}
	}
	return nil
}

type recordedAccess struct {
	entry     session.EntryCredential
	admission *edgeAdmission
	err       error
}

func readRecorded(ctx context.Context, d *listenerDeps, sessionID string) (held recordedAccess) {
	if d.consumers != nil {
		held.admission = d.consumers.admissions.held(sessionID)
	}
	held.entry, held.err = d.sessions.ReadCredential(ctx, sessionID)
	return held
}

func (d *listenerDeps) storedUnderWay(entry session.EntryCredential, unnamedSince time.Time) bool {
	return entry.StoredAt.After(unnamedSince) &&
		d.clk().Now().Before(unnamedSince.Add(d.registrationBudgetOr()+knownRecordWriteBound()))
}

func narrowRecorded(ctx context.Context, d *listenerDeps, sessionID string, held recordedAccess, token session.TokenProjects) (kept []string, superseded bool, err error) {
	if d.consumers != nil && !d.consumers.admissions.stands(sessionID, held.admission) {
		return nil, true, nil
	}
	var left *session.TokenProjects
	if err = held.err; err == nil {
		var narrows bool
		if left, narrows, err = d.sessions.NarrowTokenProjectsWithin(ctx, sessionID, held.entry, token); narrows {
			kept = left.Named
		}
	}
	if errors.Is(err, session.ErrCredentialReplaced) {
		return nil, true, nil
	}
	if d.consumers != nil {
		superseded = !d.consumers.admissions.narrow(sessionID, held.admission, func(admitted []string) []string {
			if left != nil {
				return sessionScope{projects: left.Named, refused: left.Refused}.mail().receives
			}
			return session.KeptProjects(admitted, sessionScope{projects: token.Named, refused: token.Refused}.mail().receives)
		})
	}
	return kept, superseded, err
}

func recordsBeyond(ctx context.Context, d *listenerDeps, sessionID string, named []string) bool {
	leavesOut := func(recorded []string) bool { return len(session.KeptProjects(recorded, named)) < len(recorded) }
	entry, err := d.sessions.Get(sessionID)
	if err != nil {
		entry, _, err = d.sessions.StoredByWriter(ctx, sessionID)
	}
	if err != nil || leavesOut(entry.Projects) {
		return true
	}
	if d.consumers == nil {
		return false
	}
	admitted, _ := d.consumers.admissions.of(sessionID)
	return leavesOut(admitted)
}

func sameProjects(a, b []string) bool {
	return slices.Equal(a, b) || slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

const registrationRepairFailed = "registration_repair_failed"

// registrationRepairRefusal is that 503, with Retry-After: 1: the client's next registration
// repairs what this one could not. It names no cause, which the listener logs.
func registrationRepairRefusal() *edgeRefusal {
	refusal := refuseEdge(http.StatusServiceUnavailable, registrationRepairFailed,
		"this listener could not hold the session to the projects the access token names; register again")
	refusal.retryAfter = 1
	return refusal
}

const privateProjectsRefresh = 2 * time.Second

const privateProjectsStale = 30 * time.Second

const privateProjectsRefusalBackoff = bus.PrivateProjectsNoGrantBackoff

const privateProjectsUnknown = "private_projects_unknown"

const privateProjectsUnknownLogEvery = 30 * time.Second

const privateProjectsUnknownLine = "listener holds no list of private projects it may act on"

const privateProjectsAbsentLine = "listener finds no synced list of private projects: it reads no project as private until Dispatch writes one"

const privateProjectsFoundLine = "listener found the bucket of private projects: it holds each broker token to the private projects it names"

var errPrivateProjectsUnknown = errors.New("the listener cannot read which projects are private")

type privateProjectsView struct {
	projects []string
	readAt   time.Time
	known    bool
	absent   bool
}

type privateProjects struct {
	conn         func() *nats.Conn
	logger       *logging.Logger
	now          func() time.Time
	stale        time.Duration
	static       bool
	operatorMade bool
	view         atomic.Pointer[privateProjectsView]

	mu            sync.Mutex
	kv            bus.KeyValue
	kvConn        *nats.Conn
	listed        bus.StreamState
	fullAt        time.Time
	copies        bus.CopyNote
	seenSynced    bool
	leftAbsent    bool
	refusedOn     *nats.Conn
	refusedUntil  time.Time
	failing       bool
	failedLogged  time.Time
	none          string
	lastErr       error
	unknownLogged time.Time
}

func newPrivateProjects(conn func() *nats.Conn, logger *logging.Logger) *privateProjects {
	return &privateProjects{conn: conn, logger: logger, now: time.Now, stale: privateProjectsStale}
}

func privateProjectsFor(cfg config.Service, client *bus.Client, logger *logging.Logger, lookup func(string) (string, bool)) *privateProjects {
	if len(cfg.EdgeProjects) != 0 || cfg.NoSessionConsumerGrant {
		return nil
	}
	private := newPrivateProjects(client.Connection, logger)
	private.static = bus.ConnectsAsStaticUser(lookup)
	private.operatorMade = client.StreamsOperatorMade()
	return private
}

func validateNoSessionConsumerGrant(cfg config.Service, broker listenerBrokerConfig) error {
	if cfg.NoSessionConsumerGrant && broker.configured() {
		return fmt.Errorf("%s=true with %s set: the listener reads no list of private projects, so it may take no broker token",
			bus.NoSessionConsumerGrantEnvVar, EnvBrokerURL)
	}
	return nil
}

func (p *privateProjects) age(at time.Time) time.Duration {
	if at.IsZero() {
		return time.Duration(1<<63 - 1)
	}
	now := p.now()
	return max(now.Sub(at), now.Round(0).Sub(at.Round(0)))
}

func (p *privateProjects) fresh() *privateProjectsView {
	view := p.view.Load()
	if view == nil || !view.known || p.age(view.readAt) >= p.stale {
		return nil
	}
	return view
}

func (p *privateProjects) current() ([]string, bool) {
	view := p.fresh()
	if view == nil {
		return nil, false
	}
	return view.projects, true
}

func (p *privateProjects) nonePrivate() bool {
	if p == nil {
		return false
	}
	private, readable := p.current()
	return readable && len(private) == 0
}

func (p *privateProjects) anyPrivate(projects []string) (bool, error) {
	named := slices.DeleteFunc(slices.Clone(projects), func(project string) bool { return project == contracts.NoProject })
	if p == nil || len(named) == 0 {
		return len(named) > 0, nil
	}
	private, readable := p.current()
	if !readable {
		return false, errPrivateProjectsUnknown
	}
	return slices.ContainsFunc(named, func(project string) bool { return slices.Contains(private, project) }), nil
}

func (p *privateProjects) othersPrivate(project string) (bool, error) {
	if p == nil {
		return true, nil
	}
	private, readable := p.current()
	if !readable {
		return false, errPrivateProjectsUnknown
	}
	return slices.ContainsFunc(private, func(other string) bool { return other != project }), nil
}

func (p *privateProjects) unknown() int64 {
	if _, ok := p.current(); ok {
		return 0
	}
	return 1
}

func (p *privateProjects) absent() int64 {
	if view := p.fresh(); view != nil && view.absent {
		return 1
	}
	return 0
}

func (p *privateProjects) run(ctx context.Context, ticks <-chan time.Time) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			p.refresh(ctx)
		}
	}
}

func (p *privateProjects) refresh(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	defer p.reportUnknown()
	asked := p.now()
	if p.static {
		p.recordRead(nil, "the listener connects as a static NATS user, whose grant does not read the bucket", asked)
		return
	}
	conn := p.conn()
	if conn != nil && conn == p.refusedOn && p.now().Before(p.refusedUntil) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	projects, held, err := p.read(ctx, conn, asked)
	switch {
	case err == nil:
		p.seenSynced = true
		if held != nil {
			p.recordRead(projects, "", asked)
			p.copies.Listed(p.logger.Slog(), bus.PrivateProjectsBucket, *held)
		}
	case !p.seenSynced && !p.operatorMade && (bus.BucketMissing(err) || errors.Is(err, errPrivateProjectsUnsynced)):
		if bus.BucketMissing(err) {
			p.kv, p.kvConn, p.listed = bus.KeyValue{}, nil, bus.StreamState{}
		}
		p.recordAbsent(err, asked)
	case bus.BucketMissing(err):
		p.kv, p.kvConn, p.listed = bus.KeyValue{}, nil, bus.StreamState{}
		p.view.Store(nil)
		p.failed(err)
	case errors.Is(err, errPrivateProjectsUnsynced):
		p.view.Store(nil)
		p.failed(err)
	case errors.Is(err, bus.ErrPublishDenied):
		p.kv, p.kvConn, p.listed = bus.KeyValue{}, nil, bus.StreamState{}
		p.refusedOn, p.refusedUntil = conn, p.now().Add(privateProjectsRefusalBackoff)
		if view := p.view.Swap(nil); view != nil && view.absent {
			p.leftAbsent = true
		}
		p.failed(fmt.Errorf("the listener's NATS grant does not read the bucket: %w", err))
	case ctx.Err() != nil && errors.Is(err, context.Canceled):
	default:
		p.failed(err)
	}
}

func (p *privateProjects) failed(err error) {
	p.lastErr = err
	if view := p.view.Load(); view != nil && view.absent {
		p.view.Store(nil)
		p.leftAbsent = true
	}
	if !p.failing || p.now().Sub(p.failedLogged) >= privateProjectsUnknownLogEvery {
		p.failedLogged = p.now()
		p.logger.Warn("listener could not read the private projects",
			slog.String("bucket", bus.PrivateProjectsBucket), slog.Duration("stale_after", p.stale), slog.String("error", err.Error()))
	}
	p.failing = true
}

func (p *privateProjects) recordAbsent(err error, asked time.Time) {
	last := p.view.Load()
	p.view.Store(&privateProjectsView{readAt: asked, known: true, absent: true})
	p.lastErr, p.failing = err, false
	if last == nil || !last.absent {
		p.logger.Warn(privateProjectsAbsentLine,
			slog.String("bucket", bus.PrivateProjectsBucket),
			slog.String("effect", "no project is private on this listener until Dispatch writes a synced list; envoy_private_projects_absent reads 1"),
			slog.String("error", err.Error()))
	}
}

func (p *privateProjects) reportUnknown() {
	view := p.view.Load()
	if _, ok := p.current(); ok {
		p.unknownLogged = time.Time{}
		return
	}
	if !p.unknownLogged.IsZero() && p.now().Sub(p.unknownLogged) < privateProjectsUnknownLogEvery {
		return
	}
	p.unknownLogged = p.now()
	cause := "no read has answered yet"
	if p.lastErr != nil {
		cause = p.lastErr.Error()
	}
	p.logger.Warn(privateProjectsUnknownLine,
		slog.String("bucket", bus.PrivateProjectsBucket), slog.Bool("read_yet", view != nil && view.known),
		slog.String("effect", "requests that would act for a project the caller's broker token does not name are answered 503 private_projects_unknown, and frames that need the list wait"),
		slog.String("error", cause))
}

func (p *privateProjects) recordRead(projects []string, none string, asked time.Time) {
	last := p.view.Load()
	p.view.Store(&privateProjectsView{projects: projects, readAt: asked, known: true})
	if (p.leftAbsent || (last != nil && last.absent)) && none == "" {
		p.logger.Warn(privateProjectsFoundLine, slog.String("bucket", bus.PrivateProjectsBucket), slog.Int("private", len(projects)))
	}
	if none == "" {
		p.leftAbsent = false
	}
	if p.failing {
		p.logger.Info("listener reads the private projects again", slog.String("bucket", bus.PrivateProjectsBucket))
		p.failing = false
	}
	if none != p.none && none != "" {
		p.logger.Info("listener reads no project as private: "+none, slog.String("bucket", bus.PrivateProjectsBucket))
	}
	p.none = none
}

func (p *privateProjects) read(ctx context.Context, conn *nats.Conn, asked time.Time) ([]string, *bus.Held, error) {
	if conn == nil {
		return nil, nil, errors.New("the listener has no NATS connection")
	}
	if !p.kv.Opened() || p.kvConn != conn {
		js, err := bus.JetStreamOn(conn, nats.MaxWait(bus.RequestTimeout))
		if err != nil {
			return nil, nil, fmt.Errorf("open the private projects' JetStream: %w", err)
		}
		kv, err := bus.OpenKeyValue(ctx, conn, js, bus.PrivateProjectsBucket)
		if err != nil {
			return nil, nil, err
		}
		p.kv, p.kvConn, p.fullAt = kv, conn, time.Time{}
	}
	state, err := p.kv.ReadLeadersState(ctx)
	if err != nil {
		return nil, nil, err
	}
	if view := p.view.Load(); view != nil && !view.absent && state.Unchanged(p.listed) {
		p.view.Store(&privateProjectsView{projects: view.projects, readAt: asked, known: true})
		if p.age(p.fullAt) < bus.PrivateProjectsListedFor {
			return view.projects, nil, nil
		}
	}
	p.fullAt = time.Time{}
	held, err := p.kv.HeldEntriesFrom(ctx, ">", state)
	if err != nil {
		return nil, nil, err
	}
	projects := make([]string, 0, len(held.Entries))
	synced := false
	for _, entry := range held.Entries {
		if entry.Key() == bus.PrivateProjectsSyncedKey {
			synced = true
			continue
		}
		projects = append(projects, entry.Key())
	}
	if !synced {
		return nil, nil, errPrivateProjectsUnsynced
	}
	slices.Sort(projects)
	p.listed, p.fullAt = state, asked
	return slices.Compact(projects), &held, nil
}

var errPrivateProjectsUnsynced = fmt.Errorf("the bucket holds no %q completion marker", bus.PrivateProjectsSyncedKey)

type privateHold struct {
	allowed []string
	issued  []string
	session string
	source  *privateProjects
}

func (p *privateProjects) holdOf(r *http.Request) *privateHold {
	if p == nil {
		return nil
	}
	if _, edge := heldProjects(r); edge {
		return nil
	}
	if dispatchPrivateRequest(r) {
		return nil
	}
	caller, _ := brokerCaller(r)
	return &privateHold{allowed: caller.Projects, issued: caller.NamedProjects(), session: caller.Session, source: p}
}

func (h *privateHold) asIssued() *privateHold {
	if h == nil {
		return nil
	}
	return &privateHold{allowed: h.issued, issued: h.issued, session: h.session, source: h.source}
}

func (h *privateHold) over(sessionID string) *privateHold {
	if h == nil || sessionID == "" || h.session != sessionID {
		return h
	}
	return h.asIssued()
}

func (h *privateHold) refuses(project string) (bool, error) {
	if h == nil || project == "" || project == contracts.NoProject || slices.Contains(h.allowed, project) {
		return false, nil
	}
	private, readable := h.source.current()
	if !readable {
		return false, errPrivateProjectsUnknown
	}
	return slices.Contains(private, project), nil
}

func (h *privateHold) unnamed() ([]string, error) {
	private, readable := h.source.current()
	if !readable {
		return nil, errPrivateProjectsUnknown
	}
	return slices.DeleteFunc(slices.Clone(private), func(project string) bool { return slices.Contains(h.allowed, project) }), nil
}

var errHidden = errors.New("the session or Legion agent belongs to a private project the access token does not name")

func (h *privateHold) agentRefusal(agent legionagents.Entry) error {
	project, ok := contracts.IssueProject(agent.Issue)
	if !ok {
		claim, _ := contracts.RoleClaimOf(agent.RoleToken)
		project = claim.Project
	}
	var scope sessionScope
	if project != "" && project != contracts.NoProject {
		scope = sessionScope{projects: []string{project}, token: tokenNames}
	}
	return h.unseen(scope)
}

func (h *privateHold) unseen(scope sessionScope) error {
	hidden, err := h.hidesScope(scope)
	if err == nil && hidden {
		return errHidden
	}
	return err
}

func (h *privateHold) holds(key string) (bool, error) {
	project, _ := contracts.ParseRoleClaimKey(key)
	refused, err := h.refuses(project)
	return !refused, err
}

func (h *privateHold) roleRefusal(role string) *edgeRefusal {
	if h == nil {
		return nil
	}
	claim, _ := contracts.RoleClaimOf(role)
	refused, err := h.refuses(claim.Project)
	if err != nil {
		return privateProjectsUnknownRefusal()
	}
	if !refused {
		return nil
	}
	return refuseEdge(http.StatusForbidden, edgeRoleNotInProject,
		fmt.Sprintf("role %s is not claimed or read here: it works for project %s, which is private, and the access token does not name it", role, claim.Project), "role")
}

func (h *privateHold) publishRefusal(topic string) *edgeRefusal {
	if h == nil {
		return nil
	}
	refused, err := h.topicRefused("", topic)
	if err != nil {
		return privateProjectsUnknownRefusal()
	}
	if !refused {
		return nil
	}
	return refuseEdge(http.StatusForbidden, edgeTopicNotInProject,
		fmt.Sprintf("%s is not published here: it is a subject of a private project the access token does not name", topic), "topic")
}

func (h *privateHold) topicRefused(sessionID, topic string) (bool, error) {
	if strings.HasPrefix(topic, contracts.AgentTopicPrefix) {
		return false, nil
	}
	if named := contracts.SubjectProjects(topic); len(named) > 0 {
		for _, project := range named {
			if refused, err := h.refuses(project); err != nil || refused {
				return refused, err
			}
		}
	}
	return false, nil
}

func (h *privateHold) refusedTopics(sessionID string, topics []string) ([]string, string, error) {
	var refused []string
	for _, topic := range topics {
		if slices.Contains(refused, topic) {
			continue
		}
		out, err := h.topicRefused(sessionID, topic)
		if err != nil {
			return nil, "", fmt.Errorf("judge topic %s: %w", store.DiagnosticName(topic), err)
		}
		if out {
			refused = append(refused, topic)
		}
	}
	return refused, edgeTopicNotInProject, nil
}

func (h *privateHold) hides(projects []string) (bool, error) {
	if h == nil || len(projects) == 0 || slices.ContainsFunc(projects, func(project string) bool { return slices.Contains(h.allowed, project) }) {
		return false, nil
	}
	private, readable := h.source.current()
	if !readable {
		return false, errPrivateProjectsUnknown
	}
	return !slices.ContainsFunc(projects, func(project string) bool { return !slices.Contains(private, project) }), nil
}

type tokenState int

const (
	tokenUnrecorded tokenState = iota
	tokenUnmarked
	tokenAbsent
	tokenOld
	tokenNames
)

type sessionScope struct {
	projects []string
	refused  []string
	token    tokenState
}

func (s sessionScope) known() bool {
	return s.token == tokenAbsent || s.token == tokenNames || len(s.projects) > 0
}

type mailAccess struct {
	receives []string
	named    []string
	token    tokenState
}

func (a mailAccess) known() bool { return a.token == tokenAbsent || a.token == tokenNames }

func (a mailAccess) seesPublic(project string) bool {
	return a.token == tokenAbsent || a.token == tokenUnmarked || slices.Contains(a.named, project)
}

func (s sessionScope) mail() mailAccess {
	receives := slices.DeleteFunc(slices.Clone(s.projects), func(project string) bool { return slices.Contains(s.refused, project) })
	return mailAccess{receives: receives, named: s.projects, token: s.token}
}

func entryScope(entry session.SessionEntry) sessionScope {
	scope := sessionScope{projects: entry.Projects, refused: entry.RefusedProjects}
	switch {
	case entry.BrokerToken && (entry.CredentialRecorded() || len(entry.Projects) > 0):
		scope.token = tokenNames
	case entry.BrokerToken:
		scope.token = tokenUnrecorded
	case entry.CredentialRecorded():
		scope.token = tokenAbsent
	default:
		scope.token = tokenUnmarked
	}
	return scope
}

func recordScope(record session.KnownSession) sessionScope {
	if !record.ScopeRecorded() {
		return sessionScope{}
	}
	brokerToken, marked := record.ScopeCredential()
	if !marked {
		brokerToken = !ciphertoken.TokenlessPrincipal(record.Principal)
	}
	scope := sessionScope{projects: record.ScopeProjects(), refused: record.ScopeRefusedProjects(), token: tokenAbsent}
	if brokerToken {
		scope.token = tokenNames
	}
	return scope
}

func (s sessionScope) same(other sessionScope) bool {
	return s.token == other.token && slices.Equal(s.projects, other.projects) && slices.Equal(s.refused, other.refused)
}

var errSessionUnjudged = fmt.Errorf("read a session's known-session record, which says whose session it is: %w", session.ErrKnownSessionsUnavailable)

func knownUnread(known *session.KnownSessions) bool { return !known.Opened() && !known.BucketMissing() }

func (h *privateHold) unjudged(sessionID string) error {
	h.source.logger.Warn("listener could not judge whether a broker token's caller may see a session; the answer does not name it",
		slog.String("session_id", sessionID), slog.String("error", errSessionUnjudged.Error()))
	return errSessionUnjudged
}

func sessionScopes(sessions *session.SessionRegistry, known *session.KnownSessions, sessionID string, entry session.SessionEntry, read func(sessionID string) (session.KnownSession, bool, error)) (scopes []sessionScope, held bool, err error) {
	if entry.MachineID != "" && notGone(sessions.EntryState(entry)) {
		return []sessionScope{entryScope(entry)}, true, nil
	}
	record, recorded, err := read(sessionID)
	if err != nil {
		return nil, false, err
	}
	return stoppedScopes(known, sessionID, entry, record, recorded)
}

func copiedRecord(known *session.KnownSessions) func(sessionID string) (session.KnownSession, bool, error) {
	return func(sessionID string) (session.KnownSession, bool, error) {
		record, recorded := known.Get(sessionID)
		return record, recorded, nil
	}
}

func stoppedScopes(known *session.KnownSessions, sessionID string, entry session.SessionEntry, record session.KnownSession, recorded bool) (scopes []sessionScope, held bool, err error) {
	hasEntry := entry.MachineID != ""
	if !recorded && knownUnread(known) {
		return nil, false, errSessionUnjudged
	}
	switch {
	case hasEntry && recorded:
		fromEntry, fromRecord := entryScope(entry), recordScope(record)
		if fromEntry.same(fromRecord) || entry.UpdatedAt > record.LastSeen {
			return []sessionScope{fromEntry}, true, nil
		}
		return []sessionScope{fromEntry, fromRecord}, true, nil
	case hasEntry:
		return []sessionScope{entryScope(entry)}, true, nil
	case recorded:
		scopes = []sessionScope{recordScope(record)}
	}
	unrecorded, err := known.UnrecordedScope(sessionID)
	if err != nil {
		return nil, false, errSessionUnjudged
	}
	if unrecorded != nil {
		scopes = append(scopes, sessionScope{projects: unrecorded.Projects, refused: unrecorded.Refused, token: tokenNames})
	}
	return scopes, len(scopes) > 0, nil
}

func (h *privateHold) blind() bool {
	if h == nil {
		return false
	}
	_, readable := h.source.current()
	return !readable
}

type soughtSession struct {
	entry    session.SessionEntry
	state    session.State
	known    session.KnownSession
	recorded bool
	unseen   error
}

func unseenSession(why error) soughtSession {
	return soughtSession{state: session.Gone, unseen: why}
}

func (s soughtSession) held() bool { return s.recorded || s.entry.MachineID != "" }

func (s soughtSession) withAgent(read legionEntryRead, hold *privateHold) (sought soughtSession, needsList bool) {
	if read.unseen != nil {
		s = unseenSession(read.unseen)
	}
	return s, errors.Is(s.unseen, errPrivateProjectsUnknown) || !s.held() && read.entry == nil && hold.blind()
}

func (s soughtSession) refusal(sessions *session.SessionRegistry, sessionID string, hold *privateHold) listenerwire.NoLiveSessionRefusal {
	if s.unseen != nil || !s.held() && hold.mayHide() {
		return unknownSession(sessionID)
	}
	return noLiveSession(sessions, sessionID, s.entry, s.state)
}

func (d *listenerDeps) shownSessionEntry(ctx context.Context, r *http.Request, sessionID string, bound time.Duration, accept func(session.State) bool) (session.SessionEntry, session.State, error) {
	scope, hold := edgeScopeOf(r, nil), d.privateProjects.holdOf(r)
	if scope == nil && !hold.mayHide() {
		return liveSessionEntry(ctx, d.clk(), d.sessions, sessionID, bound, accept, d.sessions.Refresh)
	}
	entry, state := d.sessions.Lookup(sessionID)
	if accept(state) && scope.shows(entry) && hold.over(sessionID).unseen(entryScope(entry)) == nil {
		return entry, state, nil
	}
	read, readState, err := readSessionEntry(ctx, d.clk(), d.sessions, sessionID, bound, accept, d.sessions.Refresh)
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
		return session.SessionEntry{}, session.Gone, err
	}
	kept, revision, missing := d.sessions.GetRevision(sessionID)
	switch {
	case missing == nil:
		if state = d.sessions.EntryState(kept); !accept(state) {
			missing = nats.ErrKeyNotFound
		}
		return kept, state, missing
	case revision != 0:
		return session.SessionEntry{}, session.Gone, missing
	}
	return read, readState, err
}

func (d *listenerDeps) sought(hold *privateHold, sessionID string, entry session.SessionEntry, state session.State, err error) (soughtSession, error) {
	if err == nil {
		unseen := hold.over(sessionID).unseen(entryScope(entry))
		switch {
		case unseen == nil:
			return soughtSession{entry: entry, state: state}, nil
		case knownUnread(d.known):
			return soughtSession{}, hold.unjudged(sessionID)
		}
		return unseenSession(unseen), nats.ErrKeyNotFound
	}
	if !errors.Is(err, nats.ErrKeyNotFound) {
		return soughtSession{}, err
	}
	known, recorded := d.known.Get(sessionID)
	var hidden bool
	var hideErr error
	if hold.mayHide() {
		scopes, _, unjudged := stoppedScopes(d.known, sessionID, entry, known, recorded)
		hidden, hideErr = hold.hidesScopes(sessionID, scopes, unjudged)
	}
	switch {
	case hidden:
		return unseenSession(errHidden), err
	case errors.Is(hideErr, errPrivateProjectsUnknown):
		return unseenSession(hideErr), err
	case hideErr != nil:
		return soughtSession{}, hideErr
	}
	return soughtSession{entry: entry, state: state, known: known, recorded: recorded}, err
}

func (h *privateHold) mayHide() bool {
	if h == nil {
		return false
	}
	unnamed, err := h.unnamed()
	return err != nil || len(unnamed) > 0
}

func (h *privateHold) hidesScope(scopes ...sessionScope) (bool, error) {
	if h == nil {
		return false, nil
	}
	for _, scope := range scopes {
		hidden, err := h.hides(scope.projects)
		if !scope.known() {
			var unnamed []string
			unnamed, err = h.unnamed()
			hidden = len(unnamed) > 0
		}
		if err != nil || hidden {
			return hidden, err
		}
	}
	return false, nil
}

func (h *privateHold) hidesScopes(sessionID string, scopes []sessionScope, unjudged error) (bool, error) {
	if unjudged != nil {
		return false, h.unjudged(sessionID)
	}
	return h.over(sessionID).hidesScope(scopes...)
}

func (h *privateHold) hidesSession(sessions *session.SessionRegistry, known *session.KnownSessions, sessionID string) (bool, error) {
	if !h.mayHide() {
		return false, nil
	}
	entry, err := sessions.Get(sessionID)
	if err != nil {
		entry = session.SessionEntry{}
	}
	return h.hidesEntry(sessions, known, sessionID, entry)
}

func (h *privateHold) hidesNamed(sessions *session.SessionRegistry, known *session.KnownSessions, sessionID string) (bool, error) {
	hidden, err := h.hidesSession(sessions, known, sessionID)
	if (hidden || errors.Is(err, errPrivateProjectsUnknown)) && knownUnread(known) {
		return false, h.unjudged(sessionID)
	}
	return hidden, err
}

func (h *privateHold) hidesHolder(sessions *session.SessionRegistry, known *session.KnownSessions, sessionID string, read session.SessionEntry) (bool, error) {
	if !h.mayHide() {
		return false, nil
	}
	hidden, err := h.hidesEntry(sessions, known, sessionID, read)
	if hidden || err != nil {
		return hidden, err
	}
	if kept, revision, readErr := sessions.GetRevision(sessionID); readErr == nil || revision != 0 {
		return h.hidesEntry(sessions, known, sessionID, kept)
	}
	return false, nil
}

func (h *privateHold) hidesEntry(sessions *session.SessionRegistry, known *session.KnownSessions, sessionID string, entry session.SessionEntry) (bool, error) {
	if !h.mayHide() {
		return false, nil
	}
	scopes, held, err := sessionScopes(sessions, known, sessionID, entry, copiedRecord(known))
	if !held {
		scopes = []sessionScope{{}}
	}
	return h.hidesScopes(sessionID, scopes, err)
}

func (h *privateHold) shownSessions(sessions *session.SessionRegistry, known *session.KnownSessions, ids []string) ([]string, error) {
	if !h.mayHide() {
		return ids, nil
	}
	shown := make([]string, 0, len(ids))
	for _, id := range ids {
		hidden, err := h.hidesSession(sessions, known, id)
		if err != nil {
			return nil, err
		}
		if !hidden {
			shown = append(shown, id)
		}
	}
	return shown, nil
}

func (h *privateHold) roles(roles []string) ([]string, error) {
	if h == nil {
		return roles, nil
	}
	shown := make([]string, 0, len(roles))
	for _, role := range roles {
		project, _ := contracts.ParseRoleClaimKey(role)
		refused, err := h.refuses(project)
		if err != nil {
			return nil, err
		}
		if !refused {
			shown = append(shown, role)
		}
	}
	return shown, nil
}

func (h *privateHold) topics(sessionID string, topics []string) ([]string, error) {
	if h == nil {
		return topics, nil
	}
	shown := make([]string, 0, len(topics))
	for _, topic := range topics {
		refused, err := h.topicRefused(sessionID, topic)
		if err != nil {
			return nil, err
		}
		if !refused {
			shown = append(shown, topic)
		}
	}
	return shown, nil
}

func privateProjectsUnknownRefusal() *edgeRefusal {
	refusal := refuseEdge(http.StatusServiceUnavailable, privateProjectsUnknown,
		"this listener has not read the list of private projects yet, or its last read is too old, so it acts for no project the access token does not name; try again shortly")
	refusal.retryAfter = 1
	return refusal
}
