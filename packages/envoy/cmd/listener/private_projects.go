package main

// private_projects.go holds a session to the private projects its broker token names on a listener
// that is not an edge: a role it claims or reads, a subject it publishes, a topic it follows, a
// session it reads or sends to, an interest record, a Legion agent and a successor it reads may be
// of a private project only where its token names that project. A public project, a role or a
// topic of no project, a GitHub topic and the token's own projects are served to it; a decision
// about a project the token does not name needs a list the listener may act on, and is the 503
// privateProjectsUnknown without one.
//
// It reads which projects are private from Dispatch's list, bus.PrivateProjectsBucket, which holds
// one key per private project beside the writer's completion marker (bus.PrivateProjectsSyncedKey),
// which no project can be. The rules hold only a request that presented a broker token: the
// shared bearer, an identity token and open loopback are service credentials and act for any
// project. An edge listener holds every request to its token's projects already (project_scope.go),
// so nothing here reads a request it admitted.
//
// A token sees no private project unless it names it, whatever its project scope: a person's token
// that lists none reaches every public project and no private one, as Dispatch's own rule for a
// credential reads it. A session whose scope nothing recorded - a session entry or a known-session
// record an earlier build wrote naming no project, or a session neither store holds - may be such
// a project's alone, so the rules hold it as one while any private project is one the token does
// not name, and as before once none is (sessionScope); a Legion agent whose registry entry cannot
// be read is held the same way (legionHandoff.handOffToLegion).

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
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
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
// heartbeat. It answers the narrowing it made (refusedNarrowing) and nil once done, and otherwise
// the answer of the step that failed, which the route writes in place of the 403, and which the
// client retries: the retryable 503 of a release that failed (writeEdgeReleaseRefusal),
// private_projects_unknown or the bus-unavailable 503 of a decision the rule could not make
// (writePrivateHoldError), and, for a read, a removal, a filter repair, a known-session record
// write or a narrowing that failed, whatever its cause - a consumer update the listener's grant
// denied included, which the store's answer would make a 403 the client never retries -
// registration_repair_failed, 503 with Retry-After: 1 (registrationRepairRefusal), the cause logged
// apart.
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
// direct get must not overwrite the record or overrule that judgement. Either hold, or a record
// write whose leader read confirms the row missing, narrows the projects the session's entry
// records to those the refused token names (session.SessionRegistry.NarrowCredentialWithin).
// The record write returns that judgement's delivery and cause: a hold first found there must
// record its consumer consequences here, not decide them from another read of the session.
// Only an admitted registration stores the row again, so answering 503 for a hold would answer
// every retry alike. Each listener's relay reads that entry through its session cache
// (privateWithholds), so the refused project's frames are withheld once the cache holds the write,
// although the held filter still matches them. A service entry names no projects to narrow and
// keeps receiving every frame. A stored row instead has its refused topics removed from the
// filter; its entry's projects wait for the session's next admitted registration.
//
// The narrowing ends before the answer, so a registration the session sends after that answer
// writes its own scope after it. Its credential fence protects a registration admitted meanwhile
// and a role claim that recorded different projects; a claim naming the same projects is narrowed
// with them. No field used by the hold's state judgement or the relay's ownership read changes.
func dropRefusedStored(ctx context.Context, d *listenerDeps, hold *edgeTopicHold, sessionID string, logger *logging.Logger) (refusedNarrowing, func(http.ResponseWriter)) {
	unavailable := func(what string, err error) (refusedNarrowing, func(http.ResponseWriter)) {
		logger.Warn("listener could not hold the stored interests of a session whose registration it refused for a private project's topic; the registration is answered 503 registration_repair_failed",
			slog.String("session_id", sessionID), slog.String("step", what), slog.String("error", err.Error()))
		return refusedNarrowing{}, func(w http.ResponseWriter) { registrationRepairRefusal().write(w) }
	}
	if _, err := hold.releaseRefusedRoles(ctx, d.registry); err != nil {
		logger.Warn("listener could not release a role claim of a private project the session's token does not name from a registration it refused; the registration is answered 503",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return refusedNarrowing{}, func(w http.ResponseWriter) { writeEdgeReleaseRefusal(ctx, w, err) }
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
			return refusedNarrowing{}, nil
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
			return refusedNarrowing{}, func(w http.ResponseWriter) { writePrivateHoldError(w, err) }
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
		if err == nil {
			return refusedNarrowing{}, nil
		}
		if !errors.Is(err, errInterestRowMissing) {
			return unavailable("write the known-session record's topics", err)
		}
		var held *interestRowHeldError
		if errors.As(err, &held) && held.delivery == session.DeliveryConsumer {
			d.consumers.recordInterestRowHold(sessionID, filterAfterUnsubscribe, held.cause)
		}
	}
	projects, made, err := d.sessions.NarrowCredentialWithin(ctx, sessionID, hold.private.named)
	if err != nil {
		return unavailable("narrow the session's recorded projects", err)
	}
	return refusedNarrowing{made: made, projects: projects}, nil
}

// refusedNarrowing is what a refusal narrowed the session's recorded projects to
// (dropRefusedStored), which the refusal's line names: made is false where it wrote no narrowing.
type refusedNarrowing struct {
	made     bool
	projects []string
}

// registrationRepairFailed is the reason of the 503 a registration refused for a private project's
// topic answers where the listener could not hold the session's stored interests to the rule
// (dropRefusedStored).
const registrationRepairFailed = "registration_repair_failed"

// registrationRepairRefusal is that 503, with Retry-After: 1: the client's next registration
// repairs what this one could not. It names no cause, which the listener logs.
func registrationRepairRefusal() *edgeRefusal {
	refusal := refuseEdge(http.StatusServiceUnavailable, registrationRepairFailed,
		"this listener could not hold the session's stored topics and its consumer to the private projects the access token names; register again")
	refusal.retryAfter = 1
	return refusal
}

// privateProjectsRefresh is how often the listener reads the private projects again. A read whose
// bucket did not move since the last listing is one STREAM.INFO.
const privateProjectsRefresh = 2 * time.Second

// privateProjectsStale is how long the listener goes on acting on the last list it read while it
// cannot read the bucket again: a few missed reads ride out a leader change, and past it the
// listener acts for no project a token does not name.
const privateProjectsStale = 30 * time.Second

// privateProjectsRefusalBackoff is how long the listener waits after the server refused its read of
// the bucket before it asks again on the same connection: the server logs each refusal, and a grant
// changes only when the auth service answers a connection again. Dispatch's writer waits the same.
const privateProjectsRefusalBackoff = bus.PrivateProjectsNoGrantBackoff

// privateProjectsUnknown is the reason of the 503 a request gets while the listener cannot tell
// whether the project it would act for is private (privateProjectsUnknownRefusal).
const privateProjectsUnknown = "private_projects_unknown"

// privateProjectsUnknownLogEvery is how often the copy logs, at WARN, that it holds no list it may
// act on while that lasts (privateProjects.reportUnknown): the line stands in every log window the
// state lasts, beside the envoy_private_projects_unknown gauge, which is the signal to alert on. It
// is a WARN, not an ERROR: a listener on a hub that runs no auth service, a test's hub among them,
// holds no list as long as it runs, and that state is a degraded service, not a fault of the
// listener's own.
const privateProjectsUnknownLogEvery = 30 * time.Second

// privateProjectsUnknownLine is the WARN the copy logs while it holds no list it may act on.
const privateProjectsUnknownLine = "listener holds no list of private projects it may act on"

// privateProjectsAbsentLine is logged once on each change into the absent state.
const privateProjectsAbsentLine = "listener finds no synced list of private projects: it reads no project as private until Dispatch writes one"

// privateProjectsFoundLine is the WARN the copy logs when a read lists the bucket holding the
// writer's completion marker where the copy last found the bucket absent: from then on it holds
// each broker token to the private projects it names.
const privateProjectsFoundLine = "listener found the bucket of private projects: it holds each broker token to the private projects it names"

// errPrivateProjectsUnknown is a rule's answer while the listener has no list it may act on: none
// read yet, or the last one older than privateProjectsStale.
var errPrivateProjectsUnknown = errors.New("the listener cannot read which projects are private")

// privateProjectsView is one reading of the private projects and when it was confirmed.
// absent marks a missing or unsynced bucket before the listener's first synced listing.
type privateProjectsView struct {
	projects []string
	readAt   time.Time
	known    bool
	absent   bool
}

// privateProjects reads the private-project list on each tick. Before its first synced listing,
// a missing or unsynced bucket is absent and no project is private. A refused read is unknown
// even before that first listing. After a synced listing, a missing, unsynced or refused bucket
// is unknown until another synced listing. Other failed reads keep the last list until stale.
// While it holds no list it may act on, it logs privateProjectsUnknownLine at WARN every
// privateProjectsUnknownLogEvery (reportUnknown), and envoy_private_projects_unknown reads 1
// (unknown). A listener that connects as a static user (static) asks nothing and reads no project
// as private: its grant reads no bucket and no auth service answers it. One whose read was refused
// asks again only on another connection or once privateProjectsRefusalBackoff has passed, since the
// server logs every refusal; the wait refreshes no list. It reads the whole bucket rather than
// watching it, so a recreated, missing or refused bucket needs no watcher state of its own, and a
// pass whose bucket did not move costs one read of the stream's state.
type privateProjects struct {
	conn   func() *nats.Conn
	logger *logging.Logger
	now    func() time.Time
	stale  time.Duration
	// static is set for a listener that connects as a static NATS user (bus.ConnectsAsStaticUser),
	// whose grant does not read the bucket.
	static bool
	view   atomic.Pointer[privateProjectsView]

	// mu serializes the passes and guards what they keep between them.
	mu     sync.Mutex
	kv     bus.KeyValue
	kvConn *nats.Conn
	// listed is the stream state the last listing read, and whether a listing stands on kv.
	listed     bus.StreamState
	haveListed bool
	// seenSynced is set only by a listing that holds the completion marker.
	seenSynced bool
	// leftAbsent records a transition through a failed read until a synced listing arrives.
	leftAbsent bool
	// refusedOn is the connection the server last refused the read on, and refusedUntil when the
	// copy asks on it again.
	refusedOn    *nats.Conn
	refusedUntil time.Time
	// failing and none are what the last pass logged, so a run of the same outcome logs once;
	// lastErr is the last failed read's error, and unknownLogged when the copy last logged that it
	// holds no list (reportUnknown).
	failing       bool
	none          string
	lastErr       error
	unknownLogged time.Time
}

// newPrivateProjects returns a copy that reads the bucket on the connection conn answers at each
// pass, and knows nothing until its first pass.
func newPrivateProjects(conn func() *nats.Conn, logger *logging.Logger) *privateProjects {
	return &privateProjects{conn: conn, logger: logger, now: time.Now, stale: privateProjectsStale}
}

// fresh is the view the rules may act on, nil while there is none: before the first read that
// answered, and once the last one is older than the copy's stale bound.
func (p *privateProjects) fresh() *privateProjectsView {
	view := p.view.Load()
	if view == nil || !view.known || p.now().Sub(view.readAt) > p.stale {
		return nil
	}
	return view
}

// current is the list the rules may act on, and false while there is none (fresh).
func (p *privateProjects) current() ([]string, bool) {
	view := p.fresh()
	if view == nil {
		return nil, false
	}
	return view.projects, true
}

// unknown is envoy_private_projects_unknown's reading: 1 while the copy holds no list the rules may
// act on (current), and 0 while it holds one.
func (p *privateProjects) unknown() int64 {
	if _, ok := p.current(); ok {
		return 0
	}
	return 1
}

// absent is envoy_private_projects_absent's reading: 1 while the rules act on a reading that found
// the bucket absent (recordAbsent), and 0 otherwise.
func (p *privateProjects) absent() int64 {
	if view := p.fresh(); view != nil && view.absent {
		return 1
	}
	return 0
}

// run reads the bucket again on each tick until ctx ends. main makes the first read before /v1
// serves and starts run right after it, so the list a serving listener acts on is never older than
// a tick while the bucket answers, the minute a rolling deploy can wait for the durable binding
// included.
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

// refresh is one read of the bucket, bounded by bus.RequestTimeout so a server that answers
// nothing costs one tick, not the bus's hang guard.
func (p *privateProjects) refresh(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	defer p.reportUnknown()
	if p.static {
		p.recordRead(nil, "the listener connects as a static NATS user, whose grant does not read the bucket")
		return
	}
	conn := p.conn()
	if conn != nil && conn == p.refusedOn && p.now().Before(p.refusedUntil) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	projects, err := p.read(ctx, conn)
	switch {
	case err == nil:
		p.seenSynced = true
		p.recordRead(projects, "")
	case !p.seenSynced && (bus.BucketMissing(err) || errors.Is(err, errPrivateProjectsUnsynced)):
		if bus.BucketMissing(err) {
			p.kv, p.kvConn, p.haveListed = bus.KeyValue{}, nil, false
		}
		p.recordAbsent(err)
	case bus.BucketMissing(err):
		p.kv, p.kvConn, p.haveListed = bus.KeyValue{}, nil, false
		p.view.Store(nil)
		p.failed(fmt.Errorf("the bucket is missing after a synced listing: %w", err))
	case errors.Is(err, errPrivateProjectsUnsynced):
		p.view.Store(nil)
		p.failed(err)
	case errors.Is(err, bus.ErrPublishDenied):
		p.kv, p.kvConn, p.haveListed = bus.KeyValue{}, nil, false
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

// failed records a read failure and logs it once per run. An absent reading does not survive it.
func (p *privateProjects) failed(err error) {
	p.lastErr = err
	if view := p.view.Load(); view != nil && view.absent {
		p.view.Store(nil)
		p.leftAbsent = true
	}
	if !p.failing {
		p.logger.Warn("listener could not read the private projects",
			slog.String("bucket", bus.PrivateProjectsBucket), slog.Duration("stale_after", p.stale), slog.String("error", err.Error()))
	}
	p.failing = true
}

// recordAbsent stores a missing or unsynced reading before the first synced listing and logs each
// change into that state.
func (p *privateProjects) recordAbsent(err error) {
	last := p.view.Load()
	p.view.Store(&privateProjectsView{readAt: p.now(), known: true, absent: true})
	p.lastErr, p.failing = err, false
	if last == nil || !last.absent {
		p.logger.Warn(privateProjectsAbsentLine,
			slog.String("bucket", bus.PrivateProjectsBucket),
			slog.String("effect", "no project is private on this listener until Dispatch writes a synced list; envoy_private_projects_absent reads 1"),
			slog.String("error", err.Error()))
	}
}

// reportUnknown logs privateProjectsUnknownLine at WARN while the copy holds no list it may act
// on, at most every privateProjectsUnknownLogEvery, saying whether it has read one yet and the last
// failed read's error, and nothing once it holds one.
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

// recordRead stores projects as read now. none is why the read stands for no project being
// private without a list, "" for a list read from the bucket; a change of it is logged once.
func (p *privateProjects) recordRead(projects []string, none string) {
	last := p.view.Load()
	p.view.Store(&privateProjectsView{projects: projects, readAt: p.now(), known: true})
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

// read lists the bucket's keys on conn, reopening it as needed and listing it again only when the
// stream moved. A listing without the completion marker is errPrivateProjectsUnsynced.
func (p *privateProjects) read(ctx context.Context, conn *nats.Conn) ([]string, error) {
	if conn == nil {
		return nil, errors.New("the listener has no NATS connection")
	}
	if !p.kv.Opened() || p.kvConn != conn {
		js, err := bus.JetStreamOn(conn, nats.MaxWait(bus.RequestTimeout))
		if err != nil {
			return nil, fmt.Errorf("open the private projects' JetStream: %w", err)
		}
		kv, err := bus.OpenKeyValue(ctx, conn, js, bus.PrivateProjectsBucket)
		if err != nil {
			return nil, err
		}
		p.kv, p.kvConn, p.haveListed = kv, conn, false
	}
	state, err := p.kv.ReadStreamState(ctx)
	if err != nil {
		return nil, err
	}
	if view := p.view.Load(); p.haveListed && view != nil && state.Unchanged(p.listed) {
		return view.projects, nil
	}
	listed, entries, err := p.kv.HeldEntries(ctx, ">")
	if err != nil {
		return nil, err
	}
	projects := make([]string, 0, len(entries))
	synced := false
	for _, entry := range entries {
		if entry.Key() == bus.PrivateProjectsSyncedKey {
			synced = true
			continue
		}
		projects = append(projects, entry.Key())
	}
	if !synced {
		p.haveListed = false
		return nil, errPrivateProjectsUnsynced
	}
	slices.Sort(projects)
	p.listed, p.haveListed = listed, true
	return slices.Compact(projects), nil
}

// errPrivateProjectsUnsynced is a listing that holds no completion marker.
var errPrivateProjectsUnsynced = fmt.Errorf("the bucket holds no %q completion marker", bus.PrivateProjectsSyncedKey)

// privateHold is the rule for one request a listener that is not an edge took with a broker token:
// the projects its token names, and the listener's copy, which each decision reads again, so a
// list that changes or expires while a request runs holds the rest of that request.
type privateHold struct {
	named  []string
	source *privateProjects
}

// holdOf is r's hold, or nil for a request this rule does not hold: one an edge listener admitted,
// one that presented no broker token, and any request where p is nil, a test's deps built without
// the copy.
func (p *privateProjects) holdOf(r *http.Request) *privateHold {
	if p == nil {
		return nil
	}
	if _, edge := heldProjects(r); edge {
		return nil
	}
	caller, ok := brokerCaller(r)
	if !ok {
		return nil
	}
	return &privateHold{named: caller.Projects, source: p}
}

// refuses reports whether the hold refuses project: a private project the token does not name. No
// project, a project the token names, and a public one are not refused, and the first two need no
// list. Without a list the listener may act on, a project the token does not name is
// errPrivateProjectsUnknown.
func (h *privateHold) refuses(project string) (bool, error) {
	if h == nil || project == "" || project == contracts.NoProject || slices.Contains(h.named, project) {
		return false, nil
	}
	private, readable := h.source.current()
	if !readable {
		return false, errPrivateProjectsUnknown
	}
	return slices.Contains(private, project), nil
}

// unnamed is the private projects the token does not name, or errPrivateProjectsUnknown.
func (h *privateHold) unnamed() ([]string, error) {
	private, readable := h.source.current()
	if !readable {
		return nil, errPrivateProjectsUnknown
	}
	return slices.DeleteFunc(slices.Clone(private), func(project string) bool { return slices.Contains(h.named, project) }), nil
}

// errHiddenAgent is a hand-off's refusal of a stopped Legion agent the private rule hides from the
// request's broker token (privateHold.agentRefusal): the send route answers it as a session no
// listener has heard of, handing nothing off and waking nothing.
var errHiddenAgent = errors.New("the Legion agent works for a private project the access token does not name")

// agentRefusal is the hold's rule for agent, the Legion agent registry's entry for a session: nil
// where the token may reach it, errHiddenAgent where it works for a private project the token does
// not name, and errPrivateProjectsUnknown while the listener cannot tell. The project is its
// issue's (contracts.IssueProject), else the one its role token's claim works for
// (contracts.RoleClaimOf). An entry that names neither may be any project's, so it is held as a
// session whose scope nothing recorded (hidesScope). A nil hold refuses nothing.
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
	hidden, err := h.hidesScope(scope)
	switch {
	case err != nil:
		return err
	case hidden:
		return errHiddenAgent
	}
	return nil
}

// shownAgents is agents, in their order, less each entry the hold refuses (agentRefusal), as a
// read of the Legion agent registry answers them; errPrivateProjectsUnknown ends the listing, so
// no list is answered short of an entry because the listener could not tell. A nil hold returns
// agents.
func (h *privateHold) shownAgents(agents []legionagents.Agent) ([]legionagents.Agent, error) {
	if h == nil {
		return agents, nil
	}
	shown := agents[:0]
	for _, agent := range agents {
		err := h.agentRefusal(agent.LegionAgentEntry)
		switch {
		case errors.Is(err, errHiddenAgent):
		case err != nil:
			return nil, err
		default:
			shown = append(shown, agent)
		}
	}
	return shown, nil
}

// holdsRole reports whether the hold's session may keep the claim keyed key: a role of no project,
// of a project the token names or of a public project. A claim is kept while the list cannot be
// read, so an outage releases no session's role; a new claim of an unnamed project is refused
// meanwhile (roleRefusal).
func (h *privateHold) holdsRole(key string) bool {
	project, _ := contracts.ParseRoleClaimKey(key)
	refused, err := h.refuses(project)
	return err != nil || !refused
}

// roleRefusal is the hold's rule for a claim or a read of role, named in either form, or nil: the
// project its claim works for (contracts.RoleClaimOf, whose project stands beside its error too) is
// no private project the token does not name.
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

// publishRefusal is the hold's rule for a publish to topic, or nil: the topic reaches no subject of
// a private project the token does not name (topicRefused).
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

// topicRefused reports whether sessionID may not follow or publish topic: it names a private
// project the token does not name, or it is a wildcard that reaches the subjects of one. The
// session's own agent subject and every other agent subject are left to the rule that keeps
// another session's inbox out of every row (bus.ReachesPrivateStreamSubject), as are the
// listener's kept, resume and takeover lanes and the failed-delivery reports of agent and team
// subjects, which that rule refuses to every session. A failed-delivery report of any other
// subject (bus.ExceptionTopicPrefix) is that subject's project's, and is held here as the subject
// it reports on is.
func (h *privateHold) topicRefused(sessionID, topic string) (bool, error) {
	if strings.HasPrefix(topic, contracts.AgentTopicPrefix) {
		return false, nil
	}
	if named := topicNamedProjects(topic); len(named) > 0 {
		for _, project := range named {
			if refused, err := h.refuses(project); err != nil || refused {
				return refused, err
			}
		}
		return false, nil
	}
	if !hasWildcardToken(topic) || !reachesProject(topic, "*") {
		return false, nil
	}
	unnamed, err := h.unnamed()
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(unnamed, func(project string) bool { return reachesProject(topic, project) }), nil
}

// refusedTopics is the topics among topics the hold refuses (topicRefused), each once, in their
// order, with the reason a refusal naming them carries. A list it may not act on, where a topic
// needs one, is errPrivateProjectsUnknown, and no topic is judged.
func (h *privateHold) refusedTopics(sessionID string, topics []string) ([]string, string, error) {
	var refused []string
	for _, topic := range topics {
		if slices.Contains(refused, topic) {
			continue
		}
		out, err := h.topicRefused(sessionID, topic)
		if err != nil {
			return nil, "", err
		}
		if out {
			refused = append(refused, topic)
		}
	}
	return refused, edgeTopicNotInProject, nil
}

// topicNamedProjects is the projects topic names: the one contracts.SubjectProject reads from it;
// for an issue topic whose project token is a wildcard, the project of the issue key after it,
// since an issue's subject names its key's own project there; and, for a role lane naming one
// role, the project that role's claim works for (contracts.RoleClaimOf), which differs from the
// lane's where a lane names a Legion role under another project's key. A topic whose project token
// is a wildcard, and that names no issue key after it, names none.
func topicNamedProjects(topic string) []string {
	var named []string
	add := func(project string) {
		if project != "" && project != contracts.NoProject && !slices.Contains(named, project) {
			named = append(named, project)
		}
	}
	if project, _, ok := contracts.SubjectProject(topic); ok {
		add(project)
	}
	if rest, isIssue := strings.CutPrefix(topic, contracts.DispatchIssueTopicPrefix); isIssue {
		if first, after, found := strings.Cut(rest, "."); found && first == "*" {
			key, _, _ := strings.Cut(after, ".")
			if project, isKey := contracts.IssueProject(key); isKey {
				add(project)
			}
		}
	}
	if lane, isRole := strings.CutPrefix(topic, contracts.RoleTopicPrefix); isRole && !strings.ContainsAny(lane, "*>") {
		claim, _ := contracts.RoleClaimOf(lane)
		add(claim.Project)
	}
	return named
}

// reachesProject reports whether topic overlaps a subject of project's under NATS wildcard rules:
// the families contracts.SubjectProject reads a project from, with project where their project
// token is - Dispatch's issue, document and project events, the role lanes and the Legion daemon's
// lanes, whose token is the key in lower case - the old form of a role lane, which names its role
// alone, so any single token there may be one of project's roles, and the failed-delivery report
// of each (bus.ExceptionTopicPrefix before the subject), which carries the undelivered message.
// project "*" asks whether topic reaches a subject of any project.
func reachesProject(topic, project string) bool {
	legion := strings.ToLower(project)
	subjects := []string{
		contracts.DispatchIssueTopicPrefix + project + ".>",
		"notifications.dispatch.document." + project + ".>",
		"notifications.dispatch.project." + project + ".>",
		contracts.RoleTopicPrefix + project + ".>",
		contracts.RoleTopicPrefix + "*",
		contracts.LegionNoticeTopicPrefix + legion + ".>",
	}
	return slices.ContainsFunc(subjects, func(subject string) bool {
		return bus.SubjectsOverlap(topic, subject) || bus.SubjectsOverlap(topic, bus.ExceptionTopicPrefix+subject)
	})
}

// hides reports whether the hold hides from its token a session whose registering token is known
// to have listed projects: it listed projects, and each is a private project the hold's token does
// not name, so the session is those projects' alone. A session whose token listed none - a
// service's, a token of no project's - and one listing a project the hold's token names or a
// public one, is shown. Without a list it may act on, a session listing only projects the token
// does not name is errPrivateProjectsUnknown. A nil hold hides nothing. A scope nothing recorded is
// hidesScope's to judge.
func (h *privateHold) hides(projects []string) (bool, error) {
	if h == nil || len(projects) == 0 || slices.ContainsFunc(projects, func(project string) bool { return slices.Contains(h.named, project) }) {
		return false, nil
	}
	private, readable := h.source.current()
	if !readable {
		return false, errPrivateProjectsUnknown
	}
	return !slices.ContainsFunc(projects, func(project string) bool { return !slices.Contains(private, project) }), nil
}

// sessionScope is what the hold reads of one registration of a session: the projects the token
// that made it listed, and known false where nothing recorded them (entryScope, recordScope), and
// for a session no store holds.
type sessionScope struct {
	projects []string
	known    bool
}

// entryScope is the scope a session entry records: its projects where it names any, since only a
// broker token lists projects and every build writes them at each registration; none, a
// service's or a token's of no project, where the write that stamped it recorded its credential
// (session.SessionEntry.CredentialRecorded); and unknown otherwise, an entry an earlier build
// wrote naming no project, which may be a broker token's of no project or a service's.
func entryScope(entry session.SessionEntry) sessionScope {
	return sessionScope{projects: entry.Projects, known: len(entry.Projects) > 0 || entry.CredentialRecorded()}
}

// recordScope is the scope a known-session record records (session.KnownSession.ScopeRecorded):
// unknown for a record no registration of this build wrote, and for one whose principal a
// registration recorded since without its projects.
func recordScope(record session.KnownSession) sessionScope {
	return sessionScope{projects: record.ScopeProjects(), known: record.ScopeRecorded()}
}

// same reports whether s and other are one scope: both unknown, or both known with one list.
func (s sessionScope) same(other sessionScope) bool {
	return s.known == other.known && (!s.known || slices.Equal(s.projects, other.projects))
}

// stoppedScopes is the scopes the hold judges a session by that has no live entry: entry, the
// session entry the registry still holds of it where it holds one (a gone one names a machine, the
// zero entry none), and record, its known-session record where recorded. One registration's scope
// decides, never the union of two: the one store's that holds the session; the entry's where the two
// agree, or where the entry was written after the record last was (SessionEntry.UpdatedAt past
// KnownSession.LastSeen), since every registration writes its entry before its record; and both
// where they disagree and the record was written since, since every write of the record moves
// LastSeen, its touches and interest changes too, so LastSeen cannot tell whether a registration
// wrote its scope after the entry's: the session is then hidden where either scope hides it
// (hidesScope). held is false for a session neither store holds, which each caller judges by its
// own rule. A known-session store that does not answer, where it holds no record of the session -
// not open with its bucket there, or no store at all - is the error, wrapping
// session.ErrKnownSessionsUnavailable: its silence says nothing of the session's scope.
func stoppedScopes(known *session.KnownSessions, sessionID string, entry session.SessionEntry, record session.KnownSession, recorded bool) (scopes []sessionScope, held bool, err error) {
	hasEntry := entry.MachineID != ""
	if !recorded && !known.Opened() && !known.BucketMissing() {
		return nil, false, fmt.Errorf("read the known-session record of session %s: %w", sessionID, session.ErrKnownSessionsUnavailable)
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

// mayHide reports whether the hold can hide anything: some private project is one its token does
// not name, or the listener cannot read which are. A caller reads nothing more for a hold that
// cannot. A nil hold hides nothing.
func (h *privateHold) mayHide() bool {
	if h == nil {
		return false
	}
	unnamed, err := h.unnamed()
	return err != nil || len(unnamed) > 0
}

// hidesScope reports whether the hold hides a session whose registration had one of scopes: one
// whose projects it hides (hides), or one nothing recorded while some private project is one the
// token does not name, since that session may be such a project's alone; with no such project it
// is shown, as every session was before the rule. Without a list it may act on, a scope the token's
// projects do not decide is errPrivateProjectsUnknown. A nil hold hides nothing.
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

// hidesStopped is hidesScope for sessionID, which has no live entry (stoppedScopes): entry is what
// the registry still holds of it, the zero entry for nothing. It reads the session's known-session
// record only for a hold that may hide anything (mayHide). A session neither store holds is hidden
// as one whose scope nothing recorded where unheld says so, and shown otherwise, for a route whose
// own rule judges such a session: a send and a registry lookup of a stopped Legion agent, which the
// Legion hand-off holds to the project its registry entry works for (agentRefusal). A
// known-session store that does not answer is stoppedScopes's error. A nil hold hides nothing and
// reads nothing.
func (h *privateHold) hidesStopped(known *session.KnownSessions, sessionID string, entry session.SessionEntry, unheld bool) (bool, error) {
	if !h.mayHide() {
		return false, nil
	}
	record, recorded := known.Get(sessionID)
	scopes, held, err := stoppedScopes(known, sessionID, entry, record, recorded)
	switch {
	case err != nil:
		return false, err
	case !held && !unheld:
		return false, nil
	case !held:
		scopes = []sessionScope{{}}
	}
	return h.hidesScope(scopes...)
}

// hidesSession reports whether h hides sessionID by the scope of its last registration: its entry's
// alone where the registry's cache holds one that is not gone (entryScope), and otherwise the scope
// hidesStopped reads from a gone entry and the session's known-session record, a session neither
// store holds being one whose scope nothing recorded. It reads nothing for a hold that cannot hide
// anything (mayHide). A nil hold hides nothing.
func (h *privateHold) hidesSession(sessions *session.SessionRegistry, known *session.KnownSessions, sessionID string) (bool, error) {
	if !h.mayHide() {
		return false, nil
	}
	entry, err := sessions.Get(sessionID)
	if err != nil {
		entry = session.SessionEntry{}
	}
	return h.hidesHolder(sessions, known, sessionID, entry)
}

// hidesHolder is hidesSession for a session whose entry its caller already read, as a role's
// resolution reads its holder's: entry, the zero entry for none.
func (h *privateHold) hidesHolder(sessions *session.SessionRegistry, known *session.KnownSessions, sessionID string, entry session.SessionEntry) (bool, error) {
	if !h.mayHide() {
		return false, nil
	}
	if entry.MachineID != "" && notGone(sessions.EntryState(entry)) {
		return h.hidesScope(entryScope(entry))
	}
	return h.hidesStopped(known, sessionID, entry, true)
}

// shownSessions is ids, in their order, less each session the hold hides (hidesSession); a
// decision it could not make ends the listing with its error, so no list is answered short of a
// session because a read was unavailable. A nil hold returns ids.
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

// roles is the roles among roles, each named by its claim's key, that the hold shows its token, in
// their order: each but a role of a private project the token does not name. Without a list it may
// act on, a role of a project the token does not name is errPrivateProjectsUnknown, which the caller
// answers 503 rather than show the row without the role: no read answers a row or a list short of
// what it holds because a read was unavailable. A nil hold returns roles.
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

// topics is roles for the topics of sessionID's interest record: each but one topicRefused refuses.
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

// privateProjectsUnknownRefusal is the 503 a request gets while the listener cannot tell whether
// the project it would act for is private - it has not read the list of private projects yet, or
// its last read is too old: retried a second later, by which time a read may have answered.
func privateProjectsUnknownRefusal() *edgeRefusal {
	refusal := refuseEdge(http.StatusServiceUnavailable, privateProjectsUnknown,
		"this listener has not read the list of private projects yet, or its last read is too old, so it acts for no project the access token does not name; try again shortly")
	refusal.retryAfter = 1
	return refusal
}
