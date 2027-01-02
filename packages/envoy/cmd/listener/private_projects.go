package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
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
	"github.com/sjawhar/envoy/internal/refusal"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/rolelease"
)

// dropRefusedStored holds sessionID's stored interests and role claims to hold's private rule for
// a registration refused for the topics it requested, as a registration that is stored holds them
// (edgeTopicHold.releaseRefusedRoles, holdPlan): every claim of a role of a private project the
// token does not name is released (releaseJudgedRoles), and every stored topic the rule refuses is
// removed from the session's interest row (store.Registry.RemoveTopics), its known-session record and
// its consumer's filter. So a client that drops the refused topics and never registers again holds
// none of them.
//
// The row's revision cannot fence the removal against a registration that lands meanwhile, since
// that one leaves the row unwritten where it holds the topics already. So the topics that the removal
// took out of the row, and no others, are stored again where the entry, read after the removal, is a
// newer registration's (keepNewerTopics), also where another writer has changed the row since. A topic
// that an unsubscribe through this listener has named since stays out (store.TopicRemoval). And a
// registration reads the row again after it wrote its entry (listenerDeps.rowKeeps). Each side writes
// before it reads what the other wrote, so one of them sees the other. Where other writers change the
// row under every attempt to restore, the topic stays out until a registration or a subscribe names it.
//
// A role claim's revision can: a newer registration renews the claims of the session after it wrote
// its entry, and a newer role claim writes the role's. So only a claim that still stands as it did
// when this registration was judged is released (readRecorded, store.Registry.
// ReleaseUnrenewedRoleClaims), and none that a newer registration may hold by the entry as it stands
// before the release. One released between a newer registration's entry and its renewal is given back
// by a read of the entry after the release. That step alone decides about a claim: the removal of the
// topics writes none, since a claim it marked as handed back would not be renewed, and the newer
// registration would lose the role to the reaper. A role claim writes the role's claim before the row
// and its entry last, so the lane of a role that the session holds after the removal is stored again,
// whatever the entry says.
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
// judge the session's role claims or its stored topics for want of a list it may act on, and, for a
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
//
// topic_not_in_project (edgeTopicHold.refusal): an edge listener gets a topic of no project the
// token lists, answered 403. So does any caller except Dispatch on a listener that is not an edge
// for an explicit topic of a private project its own broker token does not name
// (privateHold.refusedTopics). Where no known-session record holds a session's key and entryRule
// refuses a caller with a broker token, the answer is 503 known_record_unreadable with
// Retry-After: 1, whatever the topic.
// Registration continuity is checked before dropRefusedStored holds the session's stored
// interests and role claims to that rule. Where the listener found a newer registration, or has
// no known-session store open, a registration with a broker token is refused without that.
// With no store open, or over a record that does not decode, one without a broker token is answered
// known_record_unreadable, or 403 where the session's entry names a key or says that the last
// registration came without a token. Wildcard interests stay accepted and their messages are judged
// at delivery.
//
// registration_repair_failed (narrowRecorded, dropRefusedStored): a listener could not narrow the
// session's recorded projects to those the token of its registration names
// (session.SessionRegistry.NarrowTokenProjectsWithin), or a listener that is not an edge refused a
// caller other than Dispatch for a topic of a private project its own broker token does not name and
// could not hold the session's stored interests to that rule. Its narrowing, its read of the interest
// row from the bucket's leader, its judgement of a row missing there, its removal of the refused
// topics, its storing again of the topics of a newer registration (keepNewerTopics), its strict
// repair of the consumer's filter (sessionDelivery.refollowStrict) or its write of the known-session
// record failed, answered 503 with Retry-After: 1.
func dropRefusedStored(ctx context.Context, d *listenerDeps, hold *edgeTopicHold, held recordedAccess, sessionID string, logger *logging.Logger) func(http.ResponseWriter, *http.Request, *registrationRefusals) {
	unavailable := func(what string, err error) func(http.ResponseWriter, *http.Request, *registrationRefusals) {
		logger.Warn("listener could not hold the stored interests of a session whose registration it refused for a private project's topic; the registration is answered 503 registration_repair_failed",
			slog.String("session_id", sessionID), slog.String("step", what), slog.String("error", err.Error()))
		return func(w http.ResponseWriter, r *http.Request, refusals *registrationRefusals) {
			registrationRepairRefusal().writeRegistration(w, r, refusals, refusal.RegistrationRepairFailed)
		}
	}
	if err := releaseJudgedRoles(ctx, d, hold, held); err != nil {
		logger.Warn("listener could not release a role claim of a private project the session's token does not name from a registration it refused; the registration is answered 503",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return func(w http.ResponseWriter, r *http.Request, refusals *registrationRefusals) {
			writeEdgeReleaseRefusal(ctx, w, r, refusals, err)
		}
	}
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
			return nil
		case rebuildStored:
			stored.Topics = topics
		}
	case err != nil:
		return unavailable("read the stored interests", err)
	}
	refused, _, err := hold.private.refusedTopics(sessionID, stored.Topics)
	if err != nil {
		return func(w http.ResponseWriter, r *http.Request, refusals *registrationRefusals) {
			privateProjectsUnknownRefusal().writeRegistration(w, r, refusals, refusal.PrivateProjectsUnknown)
		}
	}
	sent := sentSeries(d.checkCounters.RecordWrites, "term", "registration_refused")
	var failedStep string
	var failure error
	var rowChanged bool
	var restored *session.RestoredTopics
	if len(refused) > 0 {
		mutation := &interestMutation{sent: sent}
		before, unread := d.followedBeforeRemoval(ctx, sessionID)
		removal, err := d.registry.RemoveTopics(ctx, sessionID, refused, mutation)
		if err != nil {
			failedStep, failure = "remove the stored topics of a private project", err
			rowChanged = mutation.mayHaveWritten.Load() && !storeAnswer(err)
		} else {
			if len(removal.Taken) > 0 {
				logger.Warn("listener removed the stored topics of a private project the session's token does not name from a session whose registration it refused",
					slog.String("session_id", sessionID), slog.Any("topics", removal.Taken))
			}
			var kept []string
			kept, failure = keepNewerTopics(ctx, d, hold, held, removal, mutation)
			failedStep, rowChanged = "keep the topics of a newer registration", true
			restored = d.restoredTopics(sessionID, kept, before, unread, logger)
		}
	}
	if failure == nil {
		failedStep, failure = "set the consumer filter", d.consumers.refollowStrict(ctx, d, sessionID)
		if errors.Is(failure, errFilterHeld) {
			return nil
		}
	}
	if failure == nil || rowChanged {
		err := reconcileFollowedTopics(ctx, d, sessionID, sent, rowChanged, restored)
		if failure != nil {
			warnTopicsUnrecorded(logger, sessionID, err)
		}
		var missing *interestRowHeldError
		if errors.As(err, &missing) && missing.delivery == session.DeliveryConsumer {
			d.consumers.recordInterestRowHold(sessionID, filterAfterUnsubscribe, missing.cause)
		}
		if failure == nil && !errors.Is(err, errInterestRowMissing) {
			failedStep, failure = "write the known-session record's topics", err
		}
	}
	if failure != nil {
		return unavailable(failedStep, failure)
	}
	return nil
}

func releaseJudgedRoles(ctx context.Context, d *listenerDeps, hold *edgeTopicHold, held recordedAccess) error {
	leaving, err := rolesNoNewerHolds(ctx, d, hold, held)
	if err != nil {
		return errors.Join(held.rolesErr, err)
	}
	released, err := d.registry.ReleaseUnrenewedRoleClaims(ctx, leaving)
	err = errors.Join(held.rolesErr, err)
	for len(released) > 0 {
		hold.logReleased(released)
		entry, _, newer, readErr := newerEntry(ctx, d, hold, held)
		if !newer {
			return err
		}
		err = errors.Join(err, readErr)
		restored := map[string]store.RoleClaim{}
		for _, role := range released {
			if readErr == nil && leavesRoleOut(entry, role) {
				continue
			}
			claim, restoreErr := d.registry.RestoreRoleClaim(ctx, role, held.roles[role])
			if claim.Revision != 0 {
				restored[role] = claim
				hold.logger.Info("listener gave a session's role claim back, which it released as a newer registration of the session was stored",
					slog.String("session_id", hold.sessionID), slog.String("role", role))
			}
			err = errors.Join(err, restoreErr)
		}
		if len(restored) == 0 {
			return err
		}
		entry, found, readErr := d.sessions.StoredByWriter(ctx, hold.sessionID)
		err = errors.Join(err, readErr)
		maps.DeleteFunc(restored, func(role string, _ store.RoleClaim) bool {
			return !found || readErr != nil || !leavesRoleOut(entry, role)
		})
		var releaseErr error
		released, releaseErr = d.registry.ReleaseUnrenewedRoleClaims(ctx, restored)
		err = errors.Join(err, releaseErr)
	}
	return err
}

func rolesNoNewerHolds(ctx context.Context, d *listenerDeps, hold *edgeTopicHold, held recordedAccess) (map[string]store.RoleClaim, error) {
	if len(held.roles) == 0 {
		return nil, nil
	}
	entry, _, newer, err := newerEntry(ctx, d, hold, held)
	if err != nil {
		return nil, fmt.Errorf("read the entry of %s before its roles are released: %w", hold.sessionID, err)
	}
	leaving := maps.Clone(held.roles)
	maps.DeleteFunc(leaving, func(role string, _ store.RoleClaim) bool { return newer && !leavesRoleOut(entry, role) })
	return leaving, nil
}

func leavesRoleOut(entry session.SessionEntry, role string) bool {
	return entry.BrokerToken && !roleOfProjects(role, entry.TokenProjects().Received())
}

func newerEntry(ctx context.Context, d *listenerDeps, hold *edgeTopicHold, held recordedAccess) (entry session.SessionEntry, found, newer bool, err error) {
	entry, found, err = d.sessions.ReadEntry(ctx, hold.sessionID)
	return entry, found, err != nil || found && !(held.entry.SameRegistration(entry) && !leavesOut(entry.TokenProjects().Received(), hold.projects)), err
}

func keepNewerTopics(ctx context.Context, d *listenerDeps, hold *edgeTopicHold, held recordedAccess, removal *store.TopicRemoval, sent *interestMutation) (restored []string, err error) {
	defer func() { removal.End() }()
	for len(removal.Taken) > 0 {
		kept, _, err := newerTopics(ctx, d, hold, held, removal.Taken)
		if len(kept) == 0 {
			return restored, err
		}
		stored, restoreErr := removal.Restore(ctx, kept, sent)
		restored = append(restored, stored...)
		if err != nil || restoreErr != nil || len(stored) == 0 {
			return restored, errors.Join(err, restoreErr)
		}
		still, found, err := newerTopics(ctx, d, hold, held, stored)
		leaving := topicsBeside(stored, still)
		if err != nil || !found || len(leaving) == 0 {
			return restored, err
		}
		again, err := d.registry.RemoveTopics(ctx, hold.sessionID, leaving, sent)
		if err != nil {
			return restored, err
		}
		removal.End()
		removal, restored = again, topicsBeside(restored, leaving)
	}
	return restored, nil
}

func topicsBeside(topics, without []string) []string {
	return slices.DeleteFunc(slices.Clone(topics), func(topic string) bool { return slices.Contains(without, topic) })
}

func newerTopics(ctx context.Context, d *listenerDeps, hold *edgeTopicHold, held recordedAccess, topics []string) (kept []string, found bool, err error) {
	entry, found, newer, err := newerEntry(ctx, d, hold, held)
	if err != nil || newer && !entry.BrokerToken {
		return topics, found, err
	}
	refused := topics
	if newer {
		if refused, _, err = (&privateHold{allowed: entry.TokenProjects().Received(), issued: entry.Projects, source: hold.private.source}).refusedTopics(hold.sessionID, topics); err != nil {
			return topics, found, err
		}
	}
	lanes, err := d.registry.HeldLanes(ctx, hold.sessionID, refused)
	return append(topicsBeside(topics, refused), lanes...), found, err
}

type recordedAccess struct {
	entry     session.EntryCredential
	admission uint64
	err       error
	roles     map[string]store.RoleClaim
	rolesErr  error
}

func readRecorded(ctx context.Context, d *listenerDeps, hold *edgeTopicHold, sessionID string) (held recordedAccess) {
	if d.consumers != nil {
		held.admission = d.consumers.admissions.held(sessionID)
	}
	held.entry, held.err = d.sessions.ReadCredential(ctx, sessionID)
	held.roles, held.rolesErr = hold.refusedRoles(ctx, d.registry)
	return held
}

func (d *listenerDeps) registrationLasts() time.Duration {
	return d.registrationBudgetOr() + knownRecordWriteBound()
}

func (d *listenerDeps) storedUnderWay(entry session.EntryCredential, unnamed session.UnnamedRecord) bool {
	return unnamed.Precedes(entry) && d.clk().Now().Before(unnamed.Since.Add(d.registrationLasts()))
}

func (d *listenerDeps) entryOf(sessionID string, logger *logging.Logger) session.StandingEntry {
	return func(ctx context.Context) session.EntryCredential {
		entry, err := d.sessions.ReadCredential(ctx, sessionID)
		if err != nil {
			logger.Warn("listener could not read the entry that a registration of another principal replaces, so until that registration has ended, a registration refused under the session's earlier key may leave the session a project",
				slog.String("session_id", sessionID), slog.String("error", err.Error()))
		}
		return entry
	}
}

func narrowRecorded(ctx context.Context, d *listenerDeps, sessionID string, held recordedAccess, token session.TokenProjects) (kept []string, mark int64, superseded bool, err error) {
	marks := false
	if d.consumers != nil {
		if !d.consumers.admissions.stands(sessionID, held.admission) {
			return nil, 0, true, nil
		}
		admitted, _ := d.consumers.admissions.of(sessionID)
		marks = leavesOut(admitted, token.Received())
	}
	var narrowed session.Narrowed
	if err = held.err; err == nil {
		narrowed, err = d.sessions.NarrowTokenProjectsWithin(ctx, sessionID, held.entry, token, d.registrationLasts(), marks)
	}
	if errors.Is(err, session.ErrCredentialReplaced) {
		return nil, 0, true, nil
	}
	if d.consumers != nil {
		superseded = !d.consumers.admissions.narrow(sessionID, held.admission, token.Received(), narrowed.Revision)
	}
	return narrowed.Projects, narrowed.Mark, superseded, err
}

func leavesOut(recorded, named []string) bool {
	return len(session.KeptProjects(recorded, named)) < len(recorded)
}

func recordsBeyond(ctx context.Context, d *listenerDeps, sessionID string, named []string) bool {
	entry, err := d.sessions.Get(sessionID)
	if err != nil {
		entry, _, err = d.sessions.StoredByWriter(ctx, sessionID)
	}
	if err != nil || leavesOut(entry.Projects, named) {
		return true
	}
	if d.consumers == nil {
		return false
	}
	admitted, _ := d.consumers.admissions.of(sessionID)
	return leavesOut(admitted, named)
}

func sameProjects(a, b []string) bool {
	return slices.Equal(a, b) || slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

func entryNames(sessions *session.SessionRegistry, entry session.SessionEntry, projects []string) (names, narrowing bool) {
	return len(projects) > 0 && sameProjects(projects, entry.TokenProjects().Received()), sessions.Narrowing(entry)
}

// registrationRepairRefusal is that 503, with Retry-After: 1: the client's next registration
// repairs what this one could not. It names no cause, which the listener logs.
func registrationRepairRefusal() *edgeRefusal {
	answer := refuseEdge(http.StatusServiceUnavailable, refusal.RegistrationRepairFailed.String(),
		"this listener could not hold the session to the projects the access token names; register again")
	answer.retryAfter = 1
	return answer
}

const privateProjectsRefresh = 2 * time.Second

const privateProjectsStale = 30 * time.Second

const privateProjectsRefusalBackoff = bus.PrivateProjectsNoGrantBackoff

const privateProjectsUnknownLogEvery = 30 * time.Second

const privateProjectsUnknownLine = "listener holds no list of private projects it may act on"

const privateProjectsAbsentLine = "listener finds no synced list of private projects: until Dispatch writes one, it reads no project as private and holds Slack messages"

const privateProjectsFoundLine = "listener found the bucket of private projects: it holds each broker token to the private projects it names"

var errPrivateProjectsUnknown = errors.New("the listener cannot read which projects are private")

type privateProjectsView struct {
	projects []string
	switched map[string]time.Time
	readAt   time.Time
	login    rolePassLifetime
	known    bool
	absent   bool
}

type privateProjects struct {
	conn            func() *nats.Conn
	logger          *logging.Logger
	now             func() time.Time
	stale           time.Duration
	static          bool
	missingIsUnread bool
	reconnected     chan struct{}
	view            atomic.Pointer[privateProjectsView]

	mu            sync.Mutex
	kv            bus.KeyValue
	kvConn        *nats.Conn
	listed        bus.StreamState
	fullAt        time.Time
	copies        bus.CopyNote
	seenSynced    bool
	leftAbsent    bool
	refusedOn     rolePassLifetime
	refusedUntil  time.Time
	failing       bool
	failedLogged  time.Time
	none          string
	lastErr       error
	unknownLogged time.Time
}

func newPrivateProjects(conn func() *nats.Conn, logger *logging.Logger) *privateProjects {
	if conn == nil {
		conn = func() *nats.Conn { return nil }
	}
	return &privateProjects{conn: conn, logger: logger, now: time.Now, stale: privateProjectsStale, reconnected: make(chan struct{}, 1)}
}

func privateProjectsFor(cfg config.Service, endpointsOn bool, client *bus.Client, logger *logging.Logger, lookup func(string) (string, bool)) *privateProjects {
	if len(cfg.EdgeProjects) != 0 {
		return nil
	}
	static := bus.ConnectsAsStaticUser(lookup)
	if static && cfg.NoSessionConsumerGrant {
		return nil
	}
	private := newPrivateProjects(client.Connection, logger)
	private.static = static
	private.missingIsUnread = client.StreamsOperatorMade() || endpointsOn
	client.AddReconnectHook(func(context.Context, *nats.Conn) error {
		select {
		case private.reconnected <- struct{}{}:
		default:
		}
		return nil
	})
	return private
}

func (p *privateProjects) login() rolePassLifetime {
	conn := p.conn()
	if conn == nil {
		return rolePassLifetime{}
	}
	return rolePassLifetime{conn: conn, reconnects: conn.Stats().Reconnects}
}

func (p *privateProjects) cutOff() bool {
	conn := p.conn()
	return conn != nil && !conn.IsConnected()
}

func walkedPrivateProjects(cfg config.Service, private *privateProjects) func() (projects []string, readable bool) {
	switch {
	case private != nil:
		return private.current
	case cfg.NoSessionConsumerGrant:
		return func() ([]string, bool) { return nil, false }
	}
	return nil
}

func validateNoSessionConsumerGrant(cfg config.Service, broker listenerBrokerConfig) error {
	if cfg.NoSessionConsumerGrant && broker.configured() {
		return fmt.Errorf("%s=true with %s set: the listener holds no broker token to the private projects, so it may take none",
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

func (p *privateProjects) counts(view *privateProjectsView) bool {
	return view != nil && view.known && p.age(view.readAt) < p.stale
}

func (p *privateProjects) fresh() *privateProjectsView {
	if view := p.view.Load(); p.counts(view) {
		return view
	}
	return nil
}

func (p *privateProjects) current() ([]string, bool) {
	view := p.fresh()
	if view == nil {
		return nil, false
	}
	return view.projects, true
}

func (p *privateProjects) public(project string) rolelease.Answer {
	if p == nil {
		return rolelease.Yes
	}
	private, known := p.current()
	switch {
	case !known:
		return rolelease.Unknown
	case slices.Contains(private, project):
		return rolelease.No
	}
	return rolelease.Yes
}

func (p *privateProjects) visibilityList() visible.PrivateList {
	private, _, _ := p.listing()
	return private
}

func (p *privateProjects) listing() (private visible.PrivateList, switched map[string]time.Time, behind bool) {
	if p == nil {
		return visible.PrivateList{State: visible.ListWhole}, nil, false
	}
	view := p.view.Load()
	switch {
	case view == nil, p.cutOff(), view.login != p.login():
		return visible.PrivateList{State: visible.ListUnread}, nil, true
	case !p.counts(view):
		return visible.PrivateList{State: visible.ListUnread}, view.switched, false
	case view.absent:
		return visible.PrivateList{State: visible.ListAbsent}, nil, false
	}
	return visible.PrivateList{State: visible.ListWhole, Projects: view.projects}, view.switched, false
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
		case <-p.reconnected:
			p.readList(ctx, func(error) {})
		}
	}
}

func (p *privateProjects) refresh(ctx context.Context) { p.readList(ctx, p.failed) }

func (p *privateProjects) readList(ctx context.Context, unanswered func(error)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	defer p.reportUnknown()
	asked, login := p.now(), p.login()
	if p.static {
		p.recordView(&privateProjectsView{readAt: asked, login: login, known: true}, "the listener connects as a static NATS user, whose grant does not read the bucket")
		return
	}
	if login.conn != nil && login == p.refusedOn && p.now().Before(p.refusedUntil) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	view, held, err := p.read(ctx, login, asked)
	switch {
	case err == nil:
		p.seenSynced = true
		if held != nil {
			p.recordView(view, "")
			p.copies.Listed(p.logger.Slog(), bus.PrivateProjectsBucket, *held)
		}
	case !p.seenSynced && !p.missingIsUnread && (bus.BucketMissing(err) || errors.Is(err, errPrivateProjectsUnsynced)):
		if bus.BucketMissing(err) {
			p.kv, p.kvConn, p.listed = bus.KeyValue{}, nil, bus.StreamState{}
		}
		p.recordAbsent(err, asked, login)
	case bus.BucketMissing(err):
		p.kv, p.kvConn, p.listed = bus.KeyValue{}, nil, bus.StreamState{}
		p.dropView(login)
		p.failed(err)
	case errors.Is(err, errPrivateProjectsUnsynced), errors.Is(err, errPrivateProjectsMarker):
		p.dropView(login)
		p.failed(err)
	case errors.Is(err, bus.ErrPublishDenied):
		p.kv, p.kvConn, p.listed = bus.KeyValue{}, nil, bus.StreamState{}
		p.refusedOn, p.refusedUntil = login, p.now().Add(privateProjectsRefusalBackoff)
		p.dropView(login)
		p.failed(fmt.Errorf("the listener's NATS grant does not read the bucket: %w", err))
	case ctx.Err() != nil && errors.Is(err, context.Canceled):
	default:
		unanswered(err)
	}
}

func (p *privateProjects) dropView(login rolePassLifetime) {
	dropped := &privateProjectsView{login: login}
	if view := p.view.Load(); view != nil {
		p.leftAbsent = p.leftAbsent || view.absent
		dropped.switched = view.switched
	}
	p.view.Store(dropped)
}

func (p *privateProjects) failed(err error) {
	p.lastErr = err
	if view := p.view.Load(); view != nil && view.absent {
		p.dropView(view.login)
	}
	if !p.failing || p.now().Sub(p.failedLogged) >= privateProjectsUnknownLogEvery {
		p.failedLogged = p.now()
		p.logger.Warn("listener could not read the private projects",
			slog.String("bucket", bus.PrivateProjectsBucket), slog.Duration("stale_after", p.stale), slog.String("error", err.Error()))
	}
	p.failing = true
}

func (p *privateProjects) recordAbsent(err error, asked time.Time, login rolePassLifetime) {
	last := p.view.Load()
	p.view.Store(&privateProjectsView{readAt: asked, login: login, known: true, absent: true})
	p.lastErr, p.failing = err, false
	if last == nil || !last.absent {
		p.logger.Warn(privateProjectsAbsentLine,
			slog.String("bucket", bus.PrivateProjectsBucket),
			slog.String("effect", "until Dispatch writes a synced list, no project is private on this listener and Slack messages wait for every session; the stream drops one that still waits after 72 hours, and its session is not told; envoy_private_projects_absent reads 1"),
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

func (p *privateProjects) recordView(view *privateProjectsView, none string) {
	last := p.view.Swap(view)
	if (p.leftAbsent || (last != nil && last.absent)) && none == "" {
		p.logger.Warn(privateProjectsFoundLine, slog.String("bucket", bus.PrivateProjectsBucket), slog.Int("private", len(view.projects)))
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

func (p *privateProjects) read(ctx context.Context, login rolePassLifetime, asked time.Time) (*privateProjectsView, *bus.Held, error) {
	conn := login.conn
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
	if view := p.view.Load(); view != nil && view.known && !view.absent && state.Unchanged(p.listed) {
		view = &privateProjectsView{projects: view.projects, switched: view.switched, readAt: asked, login: login, known: true}
		p.view.Store(view)
		if p.age(p.fullAt) < bus.PrivateProjectsListedFor {
			return view, nil, nil
		}
	}
	p.fullAt = time.Time{}
	held, err := p.kv.HeldEntriesFrom(ctx, ">", state)
	if err != nil {
		return nil, nil, err
	}
	switch found, counts := bus.PrivateProjectsMarker(held); {
	case !found:
		return nil, nil, errPrivateProjectsUnsynced
	case !counts:
		return nil, nil, errPrivateProjectsMarker
	}
	switched := make(map[string]time.Time, len(held.Entries))
	for _, entry := range held.Entries {
		if entry.Key() != bus.PrivateProjectsSyncedKey {
			switched[entry.Key()] = bus.SwitchedToPrivateAt(entry)
		}
	}
	p.listed, p.fullAt = state, asked
	return &privateProjectsView{projects: slices.Sorted(maps.Keys(switched)), switched: switched, readAt: asked, login: login, known: true}, &held, nil
}

var errPrivateProjectsUnsynced = fmt.Errorf("the bucket holds no %q completion marker", bus.PrivateProjectsSyncedKey)

var errPrivateProjectsMarker = fmt.Errorf("the bucket's %q entry is no completion marker that Dispatch wrote", bus.PrivateProjectsSyncedKey)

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

func (p *privateProjects) holdNaming(projects []string) *privateHold {
	if p == nil {
		return nil
	}
	return &privateHold{allowed: projects, issued: projects, source: p}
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

func (h *privateHold) refusesAny(projects []string) (bool, error) {
	for _, project := range projects {
		if refused, err := h.refuses(project); err != nil || refused {
			return refused, err
		}
	}
	return false, nil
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
		scope = sessionScope{projects: []string{project}, known: true}
	}
	return h.unseen("", scope)
}

func (h *privateHold) unseen(sessionID string, scope sessionScope) error {
	hidden, err := h.hidesSessionScope(sessionID, scope)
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
	return refuseEdge(http.StatusForbidden, refusal.TopicNotInProject.String(),
		fmt.Sprintf("%s is not published here: it is a subject of a private project the access token does not name", topic), "topic")
}

func (h *privateHold) topicRefused(sessionID, topic string) (bool, error) {
	if strings.HasPrefix(topic, contracts.AgentTopicPrefix) {
		return false, nil
	}
	return h.refusesAny(contracts.SubjectProjects(topic))
}

func (h *privateHold) hidesTopic(topic string) (bool, error) {
	return h.refusesAny(contracts.SubjectProjects(topic))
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
	return refused, refusal.TopicNotInProject.String(), nil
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

type sessionScope struct {
	projects []string
	refused  []string
	known    bool
	noToken  bool
}

type mailAccess struct {
	receives []string
	named    []string
	known    bool
	stale    bool
	noToken  bool

	awaiting  []string
	checkedAt time.Time
}

func (s sessionScope) mail() mailAccess {
	receives := session.TokenProjects{Named: s.projects, Refused: s.refused}.Received()
	return mailAccess{receives: receives, named: s.projects, known: s.known}
}

func entryScope(entry session.SessionEntry) sessionScope {
	return sessionScope{
		projects: entry.Projects, refused: entry.RefusedProjects,
		known: entry.ScopeRecorded(), noToken: !entry.BrokerToken,
	}
}

func recordScope(record session.KnownSession) sessionScope {
	brokerToken, marked := record.ScopeCredential()
	if !marked {
		brokerToken = !ciphertoken.TokenlessPrincipal(record.Principal)
	}
	return sessionScope{
		projects: record.ScopeProjects(), refused: record.ScopeRefusedProjects(),
		known: record.ScopeRecorded(), noToken: record.ScopeRecorded() && !brokerToken,
	}
}

func (s sessionScope) same(other sessionScope) bool {
	return s.known == other.known && s.noToken == other.noToken && (!s.known || slices.Equal(s.projects, other.projects) && slices.Equal(s.refused, other.refused))
}

func answersFromEntry(entry session.SessionEntry) bool {
	return entry.UpdatedAt != 0
}

func weighsEntry(entry session.SessionEntry) bool {
	return entry.MachineID != "" || answersFromEntry(entry)
}

var errSessionUnjudged = fmt.Errorf("read a session's known-session record, which says whose session it is: %w", session.ErrKnownSessionsUnavailable)

var errRecordUnread = errors.New("read a session's known-session record, which says whose session it is: the stream's leader cannot read it")

func (h *privateHold) unjudged(sessionID string, err error) error {
	h.source.logger.Warn("listener could not judge whether a broker token's caller may see a session; the answer does not name it",
		slog.String("session_id", sessionID), slog.String("error", err.Error()))
	return err
}

func stoppedScopes(records session.KnownLook, entry session.SessionEntry, record session.KnownSession, recorded bool) (scopes []sessionScope, held bool, err error) {
	hasEntry := weighsEntry(entry)
	if !recorded && records.Err() != nil {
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
		return []sessionScope{recordScope(record)}, true, nil
	}
	return nil, false, nil
}

func (h *privateHold) blind() bool {
	if h == nil {
		return false
	}
	_, readable := h.source.current()
	return !readable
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
		if !scope.known {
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

func (h *privateHold) hidesSessionScope(sessionID string, scopes ...sessionScope) (bool, error) {
	return h.over(sessionID).hidesScope(scopes...)
}

func (h *privateHold) hidesRecorded(records session.KnownLook, sessionID string, entry session.SessionEntry, record session.KnownSession, recorded, unheld bool) (bool, error) {
	if !h.mayHide() {
		return false, nil
	}
	scopes, held, err := stoppedScopes(records, entry, record, recorded)
	switch {
	case err != nil:
		return false, h.unjudged(sessionID, err)
	case !held && !unheld:
		return false, nil
	case !held:
		scopes = []sessionScope{{}}
	}
	hidden, err := h.hidesSessionScope(sessionID, scopes...)
	if err == nil && !hidden && records.Unread(sessionID) && h.over(sessionID).mayHide() {
		return false, h.unjudged(sessionID, errRecordUnread)
	}
	return hidden, err
}

func (h *privateHold) shownRecord(records session.KnownLook, sessionID string, entry session.SessionEntry, record session.KnownSession, recorded bool) (held session.KnownSession, shown, hidden bool, err error) {
	if hidden, err = h.hidesRecorded(records, sessionID, entry, record, recorded, false); err != nil || hidden || !recorded {
		return session.KnownSession{}, false, hidden, err
	}
	if recordHidden, err := h.hidesSessionScope(sessionID, recordScope(record)); err != nil || recordHidden {
		return session.KnownSession{}, false, false, err
	}
	return record, true, false, nil
}

func (h *privateHold) hidesSession(sessions *session.SessionRegistry, known *session.KnownSessions, sessionID string) (bool, error) {
	return h.hidesSessionIn(known.Look(), sessions, sessionID)
}

func (h *privateHold) hidesSessionIn(records session.KnownLook, sessions *session.SessionRegistry, sessionID string) (bool, error) {
	if !h.mayHide() {
		return false, nil
	}
	entry, err := sessions.Get(sessionID)
	if err != nil {
		entry = session.SessionEntry{}
	}
	return h.hidesEntry(records, sessions, sessionID, entry)
}

func (h *privateHold) hidesNamed(sessions *session.SessionRegistry, known *session.KnownSessions, sessionID string) (bool, error) {
	records := known.Look()
	hidden, err := h.hidesSessionIn(records, sessions, sessionID)
	if (hidden || errors.Is(err, errPrivateProjectsUnknown)) && records.Err() != nil {
		return false, h.unjudged(sessionID, errSessionUnjudged)
	}
	return hidden, err
}

func (h *privateHold) hidesHolder(sessions *session.SessionRegistry, known *session.KnownSessions, sessionID string, read session.SessionEntry) (bool, error) {
	if !h.mayHide() {
		return false, nil
	}
	records := known.Look()
	hidden, err := h.hidesEntry(records, sessions, sessionID, read)
	if hidden || err != nil {
		return hidden, err
	}
	if kept, revision, readErr := sessions.GetRevision(sessionID); readErr == nil || revision != 0 {
		return h.hidesEntry(records, sessions, sessionID, kept)
	}
	return false, nil
}

func (h *privateHold) shownHolder(sessions *session.SessionRegistry, known *session.KnownSessions, result roles.Resolution) (roles.Resolution, error) {
	if result.State == roles.Unclaimed {
		return result, nil
	}
	hidden, err := h.hidesHolder(sessions, known, result.Holder, result.Entry)
	if err != nil || hidden {
		return roles.Resolution{State: roles.Unclaimed}, err
	}
	if h.over(result.Holder).mayHide() {
		result.LastSeen = h.shownHeartbeat(result.Holder, result.LastSeenEntry)
	}
	return result, nil
}

func (h *privateHold) shownHeartbeat(sessionID string, registration session.SessionEntry) int64 {
	if hidden, err := h.hidesSessionScope(sessionID, entryScope(registration)); hidden || err != nil {
		return 0
	}
	return registration.UpdatedAt
}

func (h *privateHold) shownRow(item store.Interest) store.Interest {
	if h.over(item.SessionID).mayHide() {
		item.UpdatedAt = 0
	}
	return item
}

func (h *privateHold) hidesEntry(records session.KnownLook, sessions *session.SessionRegistry, sessionID string, entry session.SessionEntry) (bool, error) {
	if entry.MachineID != "" && notGone(sessions.EntryState(entry)) {
		return h.hidesSessionScope(sessionID, entryScope(entry))
	}
	record, recorded, _ := records.Lookup(sessionID)
	return h.hidesRecorded(records, sessionID, entry, record, recorded, true)
}

func (h *privateHold) shownSessions(sessions *session.SessionRegistry, known *session.KnownSessions, ids []string) ([]string, error) {
	if !h.mayHide() {
		return ids, nil
	}
	records := known.Look()
	shown := make([]string, 0, len(ids))
	for _, id := range ids {
		hidden, err := h.hidesSessionIn(records, sessions, id)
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

func (h *privateHold) topics(topics []string) ([]string, error) {
	if h == nil {
		return topics, nil
	}
	shown := make([]string, 0, len(topics))
	for _, topic := range topics {
		hidden, err := h.hidesTopic(topic)
		if err != nil {
			return nil, err
		}
		if !hidden {
			shown = append(shown, topic)
		}
	}
	return shown, nil
}

func privateProjectsUnknownRefusal() *edgeRefusal {
	answer := refuseEdge(http.StatusServiceUnavailable, refusal.PrivateProjectsUnknown.String(),
		"this listener holds no list of private projects it may act on, so it acts for no project the access token does not name; try again shortly")
	answer.retryAfter = 1
	return answer
}
