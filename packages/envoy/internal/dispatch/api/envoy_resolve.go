package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/listenerwire"
)

// Dispatch's Envoy listener client is a cross-service HTTP call bounded only by its five
// second timeout (internal/dispatch/envoy/client.go), and each Dispatch process serves every
// request it takes from its own pool of store.sharedPoolSize connections. A listener call made
// while a transaction is open therefore holds one of them - and the rows that transaction
// locked, which the other processes' requests wait on too - for as long as the listener takes
// to answer, so that many concurrent ones empty the pool and stall every unrelated Dispatch
// request until the listener replies. A listener restart, which happens on every listener
// deploy, is enough to trigger it.
//
// So no listener call runs with a transaction or a pooled connection held, and this file is
// the one place the shape is spelled, for that call and for any other slow read a write
// decides on:
//
//  1. resolve - the slow read (the listener call, or the results write's read of the live
//               Verification document), with nothing held;
//  2. lock    - open the transaction and take the locks the write needs;
//  3. verify  - re-read under those locks whatever the resolution depended on, and decide
//               with the resolution only while the locked rows still agree with it;
//  4. redo    - a resolution the lock contradicts is taken once more, bounded, before the
//               write answers with its own conflict.
//
// The results write (recordResultWithFreshWords, results.go) takes this shape for its read of
// the check's words: a cold read bounded by a minute, which held under the two issues' owner
// locks would make every writer of either issue wait it out.
//
// An outbound listener call (Envoy.Send) never runs inside a transaction at all, and this file
// spells that half too:
//
//  1. claim  - one short transaction commits the attempt as pending and takes it;
//  2. send   - the listener call, with nothing held;
//  3. settle - a second short transaction records the outcome and appends the receipt.
//
// A sender that never reaches its settle - its process killed, the database refusing the write -
// leaves the attempt pending under its claim. Whichever process runs the delivery sweep next
// sends it once the claim lease (model.DeliveryClaimFreeSQL) has passed, under the attempt's own
// number and idempotency key (delivery_sweep.go); only an attempt past the duplicate window
// waits for a Retry.
//
// Between its first send and its settle a sender may try again (takeoverRetry.retry): a listener
// being replaced refuses connections, answers 503, or does not hold the session yet for a few
// seconds, and a send that met one of those waits it out under the attempt and the idempotency key
// it already holds, renewing its claim before each try, rather than settling the attempt failed. A
// comment's mention resolution that decides which sessions the comment's other routes skip waits
// one out too, before the comment's transaction opens and with nothing held
// (resolveThroughTakeover), and the sender of that mention carries on in the same window rather
// than opening a second one, unless it waits on a held lane first (mentionSend.takeover). That
// attempt keeps the resolution those routes were decided on, for whichever sender finishes it
// (deliverResolvedCommentMention).

// errStaleResolution is how a locked write reports that a row the resolution it was handed
// depended on had changed by the time it held the lock. That resolution is the pre-transaction
// listener call for a delivery, and the check's words read out of the live document for the
// results write (recordResultWithFreshWords). It never reaches a client: resolveThenLock
// either redoes the pair or answers with the caller's conflict.
var errStaleResolution = errors.New("listener resolution is stale")

// resolutionAttempts is how many times resolveThenLock resolves before it gives up: the
// first, and one redo for a row that moved underneath it.
const resolutionAttempts = 2

// resolveThenLock runs resolve with no transaction or pooled connection held, hands what it
// resolved to write, and runs the pair again when write reports errStaleResolution - at most
// resolutionAttempts times, after which stale is the answer.
//
// write owns its own transaction, and owes two things beyond opening it. It MUST re-read,
// under the locks it takes, every row the resolution depended on, and compare: a write that
// merely uses R without checking it against what the lock found is the bug this shape exists
// to prevent, because the interesting case is precisely the row that moved while the resolve
// ran. And it MUST have rolled back before it reports errStaleResolution, since
// resolveThenLock calls it again.
func resolveThenLock[R, T any](
	ctx context.Context,
	resolve func(context.Context) (R, error),
	write func(context.Context, R) (T, error),
	stale error,
) (T, error) {
	var zero T
	for range resolutionAttempts {
		resolved, err := resolve(ctx)
		if err != nil {
			return zero, err
		}
		result, err := write(ctx, resolved)
		if !errors.Is(err, errStaleResolution) {
			return result, err
		}
	}
	return zero, stale
}

// resolveDeliveryTarget is the listener read behind every delivery: which session a route
// names right now, what the listener calls it, and why it cannot receive this mode. It is the
// resolve half above, so it runs with nothing held. writer is the post the delivery is of, by its
// author as Dispatch records it (model.Comment.Author, model.Message.Author) and where it is,
// whoever asked for this attempt: a role route reads what that author may reach
// (unheldRoleTarget, writerSeesProject).
//
// Both kinds of route resolve by asking the listener about the one thing the route names - the
// holder of a role, or a session id - and neither reads the whole live-session list. That list
// is answered out of the listener's in-memory session cache alone, so a session missing from it
// is either ended or merely not refilled into that cache yet, and an absent row cannot tell the
// two apart: while the cache refills, a working session reads as gone and a person's mention of
// it is refused "no live session". The per-session read goes through to the session store, so it
// answers that question, and a read the message bus did not answer arrives here as an error
// instead of as an absence.
//
// What the record then says is the session's state, and only a session the registry calls gone
// is no target. An unresponsive one - past the live window, inside the gone horizon - is
// resolved like any other, for a role route as much as a session route: the listener stores the
// frame and hands it over when the session answers again, so a message to a session that missed
// its heartbeats waits for it rather than being dropped (dispatch://INFRA-392).
//
// A session id resolves through SessionIncludingStopped, so a session the listener knows only by
// its record, one that is not running, is a target like any other too: the listener takes a
// message for it, stores it and hands it over when it runs again, and the attempt that send
// settles records `queued` (deliveryOutcome). A role resolves through Role alone, because a
// stopped session holds no role.
//
// Only ErrNotFound - no entry and no record under that id - a record the registry calls gone, and
// a session the writer may not reach (sessionReach) are "no live session <id>"
// (contracts.NoLiveSession, then the id), the text comment_delivery.go tests the prefix of,
// Dispatch's own queueing reads (mayQueueForUnknownSession) and the dashboard prints verbatim,
// unless the 404 says a Legion daemon takes the send, or the route is a Legion role (below). Every
// other failure, a read of the Legion agent registry that failed among them, takes the error path,
// so an unreachable listener never reads as an ended session.
//
// A session the listener holds no record of, and a role it holds no live holder for, may still be
// answered by a Legion daemon: the listener hands a send to a stopped agent's session to that
// agent's daemon, and a publish for a role no live session holds to the daemon of the role's
// newest stopped agent, and answers either as delivered (cmd/listener/legion_handoff.go). The
// listener says so on the very 404 this read gets, by the test its send applies, so the read alone
// decides, and Dispatch chooses no stopped session itself:
//
//   - a session read whose 404 says a send to the session would now be handed off
//     (dispatchenvoy.HandsOff, listenerwire.NoLiveSessionRefusal.Handoff) makes that session the
//     target (unknownSessionTarget). It skips the capability check, because its daemon answers
//     every mode by reply, and the attempt records that session, so the reply its daemon posts as
//     it is the attempt's own;
//   - a role read whose no-holder 404 says the role token's project answers
//     (dispatchenvoy.RoleAnswers, listenerwire.RoleRefusal.Answering) makes the role itself the
//     target, kept for its holder (handoffRedirect.keepForRole, unheldRoleTarget): the delivery
//     publishes on the role's topic, and the listener hands it to the daemon of the role's newest
//     stopped agent, keeps it on the role's kept lane for the role's first holder and raises the
//     role's wake, or delivers it to a live holder that took the role meanwhile, and its answer
//     names the session the publish reached, which the attempt records (publishForRole).
//
// Every other Legion role no live session holds is a target that names no session too: a workflow
// role whose no-holder 404 does not say that its project answers, one whose read names a holder
// the listener calls gone, and a project controller's role. Its target is the role itself, kept
// for its next holder (handoffRedirect.keepForRole, keptForRole): the delivery publishes on the
// role's topic and the listener keeps the message on the role's kept lane and hands it to Legion
// as the role's wake, which no send to a session does for it. Before that keep Dispatch checks the
// token against what it holds: a token that is no role of Legion's that Dispatch holds keeps the
// listener's no-holder answer, and nothing is published.
//
// Before any of that, before the listener is asked anything of the role, a Legion role of a
// project the writer may not reach (roleReach, writerSeesProject) gets the listener's no-holder
// text (listenerwire.NoRoleHolderError), with no session and no title, and nothing of the role is
// read, sent or published: whether the listener names a live, unresponsive, lapsed or gone holder,
// or none, would tell the writer whether the project's issue exists and whether its agent is held,
// and a held role would take the writer's text. A session route is held to the same rule by the
// roles its record says it holds (sessionReach): a session that holds a Legion role of a project
// the writer may not reach gets "no live session <id>", the text of a session the listener holds
// no record of, with no session, so Dispatch's own queueing for an unknown session, which takes an
// attempt that names the session alone, publishes nothing to it either, and no title.
//
// A session 404 that does not say the send is handed off - a project whose daemon runs without
// `answers` or that never stated anything, an edge listener, which hands nothing off, a listener
// that predates the field - keeps the listener's own answer, and nothing is sent: "no live
// session", which a targeted message then takes to Dispatch's own queueing
// (mayQueueForUnknownSession).
//
// The listener answers the read before the send and decides again at the send, so it may still
// hand the send to no daemon: it refuses it, or, for a project that said it stopped answering in
// between, only stores it for the stopped session. The target therefore keeps the listener's own
// answer beside it (handoffRedirect.listenerAnswer), and an attempt whose send the listener
// refuses or only stores records that answer (sendResolvedDelivery). The other way round, a role
// kept for its next holder whose project said it answers in between may be handed at the publish
// to the daemon of the role's newest stopped agent, and the attempt records the session the
// listener names for it (publishForRole).
func (s *server) resolveDeliveryTarget(ctx context.Context, writer postWriter, route model.Route, delivery string) deliveryTarget {
	if s.deps.Envoy == nil {
		return deliveryTarget{resolveError: listenerNotConfiguredText}
	}
	var target dispatchenvoy.Session
	var err error
	var role legionRole
	var known bool
	if route.Kind == "role" {
		var reached bool
		role, known, reached = s.roleReach(ctx, writer, route.ID)
		if !reached {
			return deliveryTarget{resolveError: listenerwire.NoRoleHolderError(route.ID)}
		}
		target, err = s.deps.Envoy.Role(ctx, route.ID)
		if errors.Is(err, dispatchenvoy.ErrNoRoleHolder) {
			return s.unheldRoleTarget(ctx, role, known, deliveryTarget{resolveError: deliveryErrorText(err)}, dispatchenvoy.RoleAnswers(err))
		}
	} else {
		target, err = s.deps.Envoy.SessionIncludingStopped(ctx, route.ID)
		var roles []string
		if err == nil {
			roles = target.Roles
		}
		if err == nil || errors.Is(err, dispatchenvoy.ErrNotFound) {
			reached, reachErr := s.sessionReach(ctx, writer, route.ID, roles)
			if reachErr != nil {
				// The registry could not say whose agent the session is: the listener's outage,
				// naming no session, which a later try may outlast (retryableDeliveryFailure), never
				// "no live session", since the session may well exist.
				return deliveryTarget{resolveError: deliveryErrorText(reachErr)}
			}
			if !reached {
				return deliveryTarget{resolveError: contracts.NoLiveSession + " " + route.ID}
			}
		}
		if errors.Is(err, dispatchenvoy.ErrNotFound) {
			return unknownSessionTarget(route.ID, err)
		}
	}
	if err != nil {
		return deliveryTarget{resolveError: deliveryErrorText(err)}
	}
	if target.State == dispatchenvoy.StateGone {
		answer := deliveryTarget{
			sessionID: target.SessionID, title: target.Title, resolveError: contracts.NoLiveSession + " " + target.SessionID,
		}
		if route.Kind == "role" {
			return s.unheldRoleTarget(ctx, role, known, answer, false)
		}
		return answer
	}
	if !advertisesDelivery(target, delivery) {
		return deliveryTarget{sessionID: target.SessionID, title: target.Title,
			resolveError: fmt.Sprintf("session %s (%s) does not advertise %s", target.SessionID, target.Title, delivery)}
	}
	return deliveryTarget{sessionID: target.SessionID, title: target.Title}
}

// postWriter is the post a delivery is of, as a role route judges who may reach the role
// (writerSeesProject): its author as Dispatch records it, and where the post is - the issue or the
// document it is written on, each nil where the post is not on one. A message to a session names
// neither.
type postWriter struct {
	author               model.Actor
	issueKey, artifactID *string
}

// deliveryTarget is what resolveDeliveryTarget found for a route: the session a delivery goes to,
// what the listener calls it, and why it cannot receive this mode. redirect is set only on a
// target named in place of the listener's own answer (handoffRedirect) - a stopped agent's session
// the listener said a Legion daemon takes a send to, or a Legion role kept for its holder, which
// then names no session.
type deliveryTarget struct {
	sessionID, title, resolveError string
	redirect                       *handoffRedirect[deliveryTarget]
}

// handoffRedirect is a route's target in place of the listener's refusal of the route: a stopped
// agent's session whose 404 said a Legion daemon takes a send to it (unknownSessionTarget), or a
// Legion role no live session holds, kept for its holder whether or not its 404 said that its
// project answers (unheldRoleTarget, keptForRole). listenerAnswer is the refusal, which an attempt
// records when the listener refuses the send or only stores it. keepForRole names the role token
// of such a role: the delivery is published on that role's topic, which the listener hands to the
// role's stopped agent where its project answers, or keeps for the role's next holder. It is empty
// for a stopped agent's session, which the target carrying the redirect names. The two are one
// value so that no target names a role to keep for without the answer a refusal records: redirect
// != nil is the one check a reader of either makes. A is the answer's own shape: deliveryTarget
// where the listener is read, ResolvedMention once a mention carries it (resolvedMention).
type handoffRedirect[A any] struct {
	keepForRole    string
	listenerAnswer A
}

// unknownSessionTarget is the target of a session route whose read the listener answered with no
// record of sessionID (err, dispatchenvoy.ErrNotFound): that session, carrying the listener's
// "no live session <id>" beside it, where the refusal said a send to it would now be handed to
// its Legion daemon (dispatchenvoy.HandsOff), and that answer alone otherwise.
func unknownSessionTarget(sessionID string, err error) deliveryTarget {
	answer := deliveryTarget{sessionID: sessionID, resolveError: contracts.NoLiveSession + " " + sessionID}
	if !dispatchenvoy.HandsOff(err) {
		return answer
	}
	return deliveryTarget{sessionID: sessionID, redirect: &handoffRedirect[deliveryTarget]{listenerAnswer: answer}}
}

// unheldRoleTarget is the target of a role route no live session holds - the listener answered it
// with no live holder, or named a holder it calls gone (answer) - by its token cut once and known,
// both as roleReach answered them, and by answers, whether the listener's no-holder 404 said that
// the role token's project answers (dispatchenvoy.RoleAnswers), false for a gone holder. The
// writer's reach is judged before this (roleReach), so every role here is one the writer may reach:
//
//   - a token of no Legion role's shape keeps the listener's own answer, and so does a project
//     controller's token of no project Dispatch holds whose daemon reports the token's project
//     part (projectOfRole);
//   - a role whose 404 said its project answers is the role itself, kept for its holder, with no
//     further check: the listener hands the publish to the daemon of the role's newest stopped
//     agent, which answers it from the agent's own conversation or wakes the agent for it, and no
//     pod starts for it, or keeps it for the role's first holder;
//   - every other role - a workflow role whose 404 does not say that its project answers, or whose
//     holder the listener calls gone, and a project controller's role - is whatever keptForRole
//     makes of it: the role itself, kept for its next holder, unless the token is no role of
//     Legion's that Dispatch holds, which keeps the listener's own answer.
//
// A role kept for its holder pins no session, since none holds the role now: the delivery
// publishes on the role's topic (publishForRole), and the listener's answer names the session the
// publish reached, if any - the role's stopped agent whose daemon it handed the message to, or a
// live holder that took the role meanwhile - which the attempt then records. The listener's
// no-holder answer stays beside the target, for a delivery no keep may take (publishForRole).
func (s *server) unheldRoleTarget(ctx context.Context, role legionRole, known bool, answer deliveryTarget, answers bool) deliveryTarget {
	if !known {
		return answer
	}
	if answers {
		return deliveryTarget{redirect: &handoffRedirect[deliveryTarget]{keepForRole: role.token, listenerAnswer: answer}}
	}
	return s.keptForRole(ctx, role, answer)
}

// roleReach cuts token (cutLegionRole) and judges whether writer, the post a delivery is of, may
// reach it, before anything of the role is read. role is the token cut, and known whether it is a
// Legion role the later checks read (unheldRoleTarget): a workflow role, or a project controller's
// role of a project Dispatch holds whose daemon reports its token (projectOfRole). A token of no
// Legion role's shape, and a Legion role of a project Dispatch does not hold, name no project of
// Dispatch's, so nothing private stands behind them: writer reaches them, and the listener answers
// them. A Legion role of a project Dispatch holds is reached only where writerSeesProject says so.
// A read that fails reaches nothing, so a failure never lets a send through to a role the writer
// may not reach.
func (s *server) roleReach(ctx context.Context, writer postWriter, token string) (role legionRole, known, reached bool) {
	role, ok := cutLegionRole(token)
	if !ok {
		return legionRole{}, false, true
	}
	project, held, err := s.projectOfRole(ctx, role)
	if err != nil {
		slog.Warn("dispatch: read the project of a Legion role a delivery names", "role", token, "error", err)
		return role, false, false
	}
	known = held || role.issue != ""
	if !held {
		return role, known, true
	}
	return role, known, s.writerSeesProject(ctx, writer, token, project)
}

// sessionReach reports whether writer may reach sessionID, a session that holds roles, the roles
// the listener's record of the session names, and that the listener's Legion agent registry may
// name as an agent (dispatchenvoy.Client.LegionAgentRole): every one of roles, and the role token
// of its registry entry, must be a Legion role writer may reach (roleReach). The roles are judged
// first, then the registry is read. Its entry outlives the session, and the first entry written for
// a session stands, so it names the agent a stopped session was, whose record names no roles; a
// send to that session by its id would otherwise reach the agent a send to its role may not. The
// entry is only as true as its first writer: the listener refuses a registry write only from a
// secrets-broker token (cmd/listener's refuseRegistryWrite), so any caller of an open listener's
// /v1 and every holder of the daemon's Envoy bearer, which every launched agent holds, can write
// one before the daemon does. A registry read that fails is err, reaching nothing, except for a
// writer that sees every project Dispatch holds (seesEveryHeldProject), who reaches the role of any
// of them, so the registry's answer could not refuse it: only the registry's own `unknown legion
// agent` answer says the session is no agent.
func (s *server) sessionReach(ctx context.Context, writer postWriter, sessionID string, roles []string) (bool, error) {
	for _, token := range roles {
		if _, _, reached := s.roleReach(ctx, writer, token); !reached {
			return false, nil
		}
	}
	token, err := s.deps.Envoy.LegionAgentRole(ctx, sessionID)
	switch {
	case errors.Is(err, dispatchenvoy.ErrNotFound):
		return true, nil
	case err != nil:
		viewer, viewerErr := access.RecordedViewer(ctx, s.deps.Store.Pool, writer.author)
		if viewerErr == nil {
			if every, everyErr := s.seesEveryHeldProject(ctx, viewer); everyErr == nil && every {
				return true, nil
			}
		}
		return false, err
	}
	_, _, reached := s.roleReach(ctx, writer, token)
	return reached, nil
}

// routeReached reports whether writer may reach route, a route a write stores rather than sends
// to - an issue's route, or a party an answer names - by the rule a send is held to: a Legion
// role it may reach (roleReach), and a session whose roles and Legion agent registry entry it may
// reach (sessionReach). A writer that sees every project (seesEveryProject) reaches every route,
// and no read is made for it. A session the listener holds no record of names no role, and is
// judged by its registry entry alone; a listener read that fails, the registry's among them, is
// err, which the caller refuses.
func (s *server) routeReached(ctx context.Context, writer postWriter, route model.Route) (bool, error) {
	if route.Kind == "role" {
		_, _, reached := s.roleReach(ctx, writer, route.ID)
		return reached, nil
	}
	if route.Kind != "session" || s.deps.Envoy == nil {
		return true, nil
	}
	viewer, err := access.RecordedViewer(ctx, s.deps.Store.Pool, writer.author)
	if err != nil {
		return false, err
	}
	if seesEveryProject(viewer) {
		return true, nil
	}
	session, err := s.deps.Envoy.SessionIncludingStopped(ctx, route.ID)
	if err != nil && !errors.Is(err, dispatchenvoy.ErrNotFound) {
		return false, err
	}
	return s.sessionReach(ctx, writer, route.ID, session.Roles)
}

// seesEveryProject is whether viewer reads every project Dispatch holds: the server's own read, and
// a viewer that is no restricted member's while the deployment holds no private project.
func seesEveryProject(viewer model.Viewer) bool {
	return viewer.All || (viewer.Open && !viewer.AnyPrivate)
}

// seesEveryHeldProject is whether viewer reads every project Dispatch holds, private ones included:
// seesEveryProject, or every project's key in its Sees (viewerReads), as a full member listed on
// every private project reads them. Such a viewer reaches a Legion role of any project
// (writerSeesProject) and is hidden no session (hiddenSessions), so no answer of the listener's
// Legion agent registry can refuse or hide anything from it, and a registry read that failed costs
// it nothing. One read of the projects where seesEveryProject does not answer.
func (s *server) seesEveryHeldProject(ctx context.Context, viewer model.Viewer) (bool, error) {
	if seesEveryProject(viewer) {
		return true, nil
	}
	// A viewer that sees no project carries a nil Sees, which reaches the statement as null:
	// coalesce reads it as no project seen, so `key = any(null)` never makes every project read.
	var unseen bool
	if err := s.deps.Store.Pool.QueryRow(ctx,
		`select exists (select 1 from projects where not (key = any(coalesce($1::text[], '{}'))))`, viewer.Sees,
	).Scan(&unseen); err != nil {
		return false, fmt.Errorf("read whether a project is hidden from the viewer: %w", err)
	}
	return !unseen, nil
}

// holdALegionRole is whether some session of listed holds a role token of a Legion role's shape
// (cutLegionRole): the only sessions hiddenSessions can name, so a read that lists none of them
// reads nothing of its caller's projects.
func holdALegionRole(listed []dispatchenvoy.Session) bool {
	for _, session := range listed {
		for _, token := range session.Roles {
			if _, ok := cutLegionRole(token); ok {
				return true
			}
		}
	}
	return false
}

// legionAgents is what the listener's Legion agent registry answered for the sessions of a read
// (readLegionAgents): the role token of each session it names as an agent (roles), and each
// session whose read failed (unread). A session it answered `unknown legion agent` is in neither.
type legionAgents struct {
	roles  map[string]string
	unread map[string]bool
}

// readLegionAgents reads the Legion agent registry's entry of each of listed that holds no Legion
// role (holdALegionRole), one listener call each: the listener has no read of several entries at
// once. A session that holds a Legion role is judged by it, as a live agent's record names its
// own role. The reads run broadcastResolveConcurrency at a time under one budget of
// broadcastResolveTimeout on the server's clock, as a broadcast's resolution does
// (resolveBroadcastSessions), so a list naming many sessions costs the read that budget at worst,
// whatever the listener does; a session whose read the budget ended is unread.
func (s *server) readLegionAgents(ctx context.Context, listed []dispatchenvoy.Session) legionAgents {
	agents := legionAgents{roles: map[string]string{}, unread: map[string]bool{}}
	ctx, cancel := s.clock().WithTimeout(ctx, broadcastResolveTimeout)
	defer cancel()
	var mu sync.Mutex
	var group errgroup.Group
	group.SetLimit(broadcastResolveConcurrency)
	for _, session := range listed {
		if holdALegionRole([]dispatchenvoy.Session{session}) {
			continue
		}
		group.Go(func() error {
			token, err := s.deps.Envoy.LegionAgentRole(ctx, session.SessionID)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case errors.Is(err, dispatchenvoy.ErrNotFound):
			case err != nil:
				slog.Warn("dispatch: read the Legion agent a listed session is", "session", session.SessionID, "error", err)
				agents.unread[session.SessionID] = true
			default:
				agents.roles[session.SessionID] = token
			}
			return nil
		})
	}
	_ = group.Wait()
	return agents
}

// hiddenSessions is the ids of the sessions of listed that hold a Legion role of a project
// Dispatch holds and viewer does not read, or that agents, the Legion agent registry's answer for
// them (readLegionAgents), names an agent of such a project or could not be read for, which no
// read answers viewer with: a list of agents, a page of their states, an issue's route reach, a
// route_status listing, the titles of the sessions a page references and the subscribers of an
// issue or a document each leave such a session out, so viewer learns nothing of the project's
// agents. A role's project is its issue's, or for a project controller the project whose daemon
// reports its token (legion.ControllerProject). A read of the roster's sessions passes no agents:
// the roster lists no stopped session, and a live agent's record holds its role. Nil where viewer
// sees every project, with no read made; otherwise one read of the held projects, and one for
// each controller's token named. A read that fails is err.
func (s *server) hiddenSessions(ctx context.Context, viewer model.Viewer, listed []dispatchenvoy.Session, agents legionAgents) (map[string]bool, error) {
	if seesEveryProject(viewer) {
		return nil, nil
	}
	hidden := map[string]bool{}
	for session := range agents.unread {
		hidden[session] = true
	}
	byProject := map[string][]string{}
	controllers := map[string]string{}
	for _, session := range listed {
		tokens := session.Roles
		if token, ok := agents.roles[session.SessionID]; ok {
			tokens = append(slices.Clone(tokens), token)
		}
		for _, token := range tokens {
			role, ok := cutLegionRole(token)
			if !ok {
				continue
			}
			if role.issue == "" {
				project, read := controllers[role.project]
				if !read {
					found, held, err := legion.ControllerProject(ctx, s.deps.Store.Pool, role.project)
					if err != nil {
						return nil, err
					}
					if held {
						project = found
					}
					controllers[role.project] = project
				}
				if project != "" && !viewerReads(viewer, project) {
					byProject[project] = append(byProject[project], session.SessionID)
				}
				continue
			}
			if project, ok := contracts.IssueProject(role.issue); ok && !viewerReads(viewer, project) {
				byProject[project] = append(byProject[project], session.SessionID)
			}
		}
	}
	if len(byProject) == 0 {
		return hidden, nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `select key from projects where key = any($1)`, slices.Collect(maps.Keys(byProject)))
	if err != nil {
		return nil, fmt.Errorf("read the projects of the sessions' Legion roles: %w", err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the projects of the sessions' Legion roles: %w", err)
	}
	for _, project := range held {
		for _, id := range byProject[project] {
			hidden[id] = true
		}
	}
	return hidden, nil
}

// legionRole is a role token of a Legion role's shape, as cutLegionRole cut it: the Legion project
// token it names (project), and for a workflow role's token the issue key it names (issue, upper
// case) and its role, both empty for a project controller's token.
type legionRole struct {
	token, project, issue, role string
}

// cutLegionRole cuts token, the one place a role route's token is parsed: a project controller's
// token (legionclaim.CutControllerToken), or a workflow role's token, the claim token of an agent
// of an issue (legionclaim.CutClaimToken). ok is false for every token of another shape.
func cutLegionRole(token string) (legionRole, bool) {
	if project, ok := legionclaim.CutControllerToken(token); ok {
		return legionRole{token: token, project: project}, true
	}
	project, issue, role, ok := legionclaim.CutClaimToken(token)
	if !ok {
		return legionRole{}, false
	}
	return legionRole{token: token, project: project, issue: issue, role: role}, true
}

// projectOfRole is the Dispatch project role works for, and whether Dispatch holds one: a workflow
// role's issue's project (contracts.IssueProject) where Dispatch holds a project of that key, or
// the project whose daemon reports the project token a controller's token names
// (legion.ControllerProject). A token of a project Dispatch does not hold names none, and so does
// a controller's token of a project that names no daemon or whose daemon reports another token or
// none. Each is one statement on the pool. A read that fails is err, apart from "none".
func (s *server) projectOfRole(ctx context.Context, role legionRole) (string, bool, error) {
	if role.issue == "" {
		return legion.ControllerProject(ctx, s.deps.Store.Pool, role.project)
	}
	project, ok := contracts.IssueProject(role.issue)
	if !ok {
		return "", false, nil
	}
	var held bool
	if err := s.deps.Store.Pool.QueryRow(ctx, `select exists (select 1 from projects where key = $1)`, project).Scan(&held); err != nil {
		return "", false, fmt.Errorf("read whether Dispatch holds project %s: %w", project, err)
	}
	return project, held, nil
}

// writerSeesProject reports whether writer, the post a delivery is of, may reach a Legion role of
// project (projectOfRole): its author sees the project, or the post is in it. The author sees what
// access.RecordedViewer answers for a stored text's author, every project in its Sees, so a
// restricted member reaches a public project only where the project lists it, as for every other
// read of a project, and a comment's creation and every later resolve of its delivery, a Retry
// another caller asks for among them, answer alike. The post's own project is reached whoever the
// author is, since the write's own check let the author write there: an author that records no
// person, such as a job's session, sees only the public projects, and still reaches the roles of the
// private project it writes in (postProject). A read that fails is logged and reads as not
// reached, so nothing is read or published for the role.
//
// It is part of the resolve half and runs with nothing held: each read is one statement on the
// pool, in no transaction of the caller's.
func (s *server) writerSeesProject(ctx context.Context, writer postWriter, roleToken, project string) bool {
	viewer, err := access.RecordedViewer(ctx, s.deps.Store.Pool, writer.author)
	if err != nil {
		slog.Warn("dispatch: read what the writer of a post to a Legion role sees",
			"role", roleToken, "writer", writer.author.ID, "error", err)
		return false
	}
	if viewer.All || slices.Contains(viewer.Sees, project) {
		return true
	}
	posted, err := s.postProject(ctx, writer)
	if err != nil {
		slog.Warn("dispatch: read the project of a post to a Legion role",
			"role", roleToken, "writer", writer.author.ID, "error", err)
		return false
	}
	return posted == project
}

// postProject is the project writer's post is in: its issue's (contracts.IssueProject) or its
// document's (artifacts.project_key, one read), and "" for a post in none, a message to a session
// among them, or a document of no project.
func (s *server) postProject(ctx context.Context, writer postWriter) (string, error) {
	switch {
	case writer.issueKey != nil:
		project, _ := contracts.IssueProject(*writer.issueKey)
		return project, nil
	case writer.artifactID != nil:
		var project *string
		if err := s.deps.Store.Pool.QueryRow(ctx, `select project_key from artifacts where id = $1`,
			*writer.artifactID).Scan(&project); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return "", err
		}
		return deref(project), nil
	}
	return "", nil
}

// keptForRole is the target of a role route with no live holder whose 404 did not say that its
// project answers: a project controller's role, or a workflow role (unheldRoleTarget). A token that
// is no role of Legion's that Dispatch holds (roleKnown) keeps answer, the listener's own no-holder
// failure, and nothing is published. That is, in every project, a token that names an issue
// Dispatch does not hold or a role that is neither one of Legion's six nor one the daemon recorded
// a claim of on the issue, and, where the issue's project names a Legion daemon, a token whose
// project part is not the project token that daemon reports, which is every project part while it
// has reported none. Every other role is kept for its next holder (keepForRole), with answer beside
// it.
func (s *server) keptForRole(ctx context.Context, role legionRole, answer deliveryTarget) deliveryTarget {
	if !s.roleKnown(ctx, role) {
		return answer
	}
	return deliveryTarget{redirect: &handoffRedirect[deliveryTarget]{keepForRole: role.token, listenerAnswer: answer}}
}

// roleKnown reads whether a Legion role is a role of Legion's that Dispatch holds.
//
// A project controller's role is one: its project is one Dispatch holds whose daemon reports the
// token's project part (projectOfRole), and the daemon writes no claim of it on the state lane. A
// workflow role is one only where Dispatch holds its issue, its role is one of Legion's six
// (legionclaim.Roles) or one the daemon's state lane recorded a claim of on the issue, and, where
// the issue's project names a Legion daemon, its token's project part is the Legion project token
// that daemon reports (legion.ClaimRecord.DaemonToken), the one rule legion.ControllerProject reads
// a controller's token by. That daemon spells each of its claims' role tokens with its own token,
// so a token whose project part is another - a misspelt one, or any one while the daemon has
// reported no token - names no claim Dispatch holds. A project that names no daemon gets no
// project-part check, as Dispatch reads no Legion state of it: the issue and the role are checked
// in every project. The issue, the daemon, the claim and the project's token come from one read
// (legion.ReadClaimRecord).
//
// A read that fails is logged and reads as known, so the send is kept: its worst case is the
// keep's own end, the failure the listener's notice settles when no session took the copy within
// its hour.
//
// It is part of the resolve half and runs after the listener calls, with nothing held: each read
// is one statement on the pool, in no transaction of the caller's.
func (s *server) roleKnown(ctx context.Context, role legionRole) bool {
	if role.issue == "" {
		return true
	}
	record, err := legion.ReadClaimRecord(ctx, s.deps.Store.Pool, role.issue, role.role)
	if err != nil {
		slog.Warn("dispatch: read the claim of a role with no live holder", "role", role.token, "error", err)
		return true
	}
	return record.IssueHeld && (!record.DaemonNamed || record.DaemonToken == role.project) &&
		(record.Claimed || slices.Contains(legionclaim.Roles, role.role))
}

// advertisesDelivery reports whether target takes this delivery mode, by the rule the listener
// applies to the same send (cmd/listener/api.go, stoppedDeliveryModeVerdict): its advertised
// capabilities, except that a stopped session whose record carries none at all is accepted. Such
// a record is one whose plugin declared no capabilities - the listener's record has stored them
// since its first write, so none predates the field - and the same plugin is refused this mode
// while it runs. It is accepted here because the message is stored and the mode is judged where
// it can be: by the resumed session, whose next registration declares what it takes. Refusing it
// here would refuse exactly the sends a queued delivery exists for, on the strength of a field
// nobody filled in.
func advertisesDelivery(target dispatchenvoy.Session, delivery string) bool {
	if target.State == dispatchenvoy.StateStopped && len(target.Capabilities) == 0 {
		return true
	}
	return hasCapability(target.Capabilities, delivery)
}

func hasCapability(capabilities []string, value string) bool {
	for _, capability := range capabilities {
		if capability == value {
			return true
		}
	}
	return false
}

// listenerNotConfiguredText is what every delivery records when no listener is configured. It
// is the one failure under listenerUnreachablePrefix that no take-over ends.
const listenerNotConfiguredText = "envoy listener: ENVOY_URL is not configured"

// listenerUnreachablePrefix begins the failure deliveryErrorText records for a listener nothing
// answered (dispatchenvoy.ErrUnreachable): a connection refused, reset or timed out, or an outage
// status (a 408, a 429, a 502, 503 or 504, any other 5xx but the listener's own 500).
const listenerUnreachablePrefix = "envoy listener: "

// listenerAnsweredPrefix begins the failure deliveryErrorText records for every other
// dispatchenvoy.ErrUnavailable: a status the listener chose, such as the 401 it gives a token it
// refuses, or an answer that does not decode.
const listenerAnsweredPrefix = "envoy listener answered: "

// listenerAccountTokenPrefix begins the failure deliveryErrorText records for a call Dispatch did
// not make because its own identity token could not be presented (dispatchenvoy.ErrAccountToken):
// the client read its token file twice and found no live token either time, or the metadata
// server minted no Google identity token for it on either try. The listener said nothing, and
// the kubelet rewrites the file in place and the metadata server answers again, so
// retryableDeliveryFailure tries again.
const listenerAccountTokenPrefix = "envoy listener account token: "

// deliveryErrorText is the failure a delivery records for a listener error. Its prefix keeps a
// take-over's failures (listenerUnreachablePrefix) and an account token Dispatch could not present
// (listenerAccountTokenPrefix), which a later try can outlast, apart from the listener's own
// answers (listenerAnsweredPrefix), because retryableDeliveryFailure reads the recorded text. The
// account token's failure names its file, never the token.
func deliveryErrorText(err error) string {
	reason := strings.TrimPrefix(err.Error(), "envoy listener unavailable: ")
	switch {
	case errors.Is(err, dispatchenvoy.ErrAccountToken):
		return listenerAccountTokenPrefix + err.Error()
	case errors.Is(err, dispatchenvoy.ErrUnreachable):
		return listenerUnreachablePrefix + reason
	case errors.Is(err, dispatchenvoy.ErrUnavailable):
		return listenerAnsweredPrefix + reason
	}
	return err.Error()
}

// listenerTakeoverWindow is how long, from its first try, a sender keeps trying a listener that
// is being replaced. The listener's take-over is meant to end within 10 seconds (INFRA-557), so a
// send made at its start still reaches the session once the successor answers; the two seconds
// past that target leave room for the last backoff. A session that is really gone settles
// "no live session" that much later than its first try. It is the window every deployment runs:
// Deps.ListenerTakeoverWindow replaces it only when set, which routes.BuildAppContext does only
// for a cmd/dispatch process under the test hooks (DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW).
const listenerTakeoverWindow = 12 * time.Second

// takeoverFirstBackoff is the wait before a sender's first retry; each later wait doubles it,
// up to takeoverMaxBackoff (takeoverBackoff), so a short blip costs a quarter second and a full
// take-over a try every two seconds.
const (
	takeoverFirstBackoff = 250 * time.Millisecond
	takeoverMaxBackoff   = 2 * time.Second
)

// takeoverBackoff is the schedule of a sender's waits between its tries at a listener being
// replaced, read by the wait it last used (Next): takeoverFirstBackoff doubling up to
// takeoverMaxBackoff.
var takeoverBackoff = retry.Backoff{Base: takeoverFirstBackoff, Cap: takeoverMaxBackoff}

// retryableDeliveryFailure reports whether a failure a try recorded is one a later try can
// outlast: a listener take-over's or outage's - the listener unreachable
// (listenerUnreachablePrefix: a connection refused, reset or timed out, or an outage status, a
// 408, a 429 or a 5xx but 500, but never listenerNotConfiguredText), a receipt timeout, a send
// whose store the listener could not confirm (storeUnconfirmedText), or the listener holding no
// record of the session yet - "no live session" (contracts.NoLiveSession), as the registry read is
// recorded and as the send's own 404 words it - and an account token Dispatch could not present
// (listenerAccountTokenPrefix), which the next try reads again. A receipt timeout and an
// unconfirmed store are safe to repeat because the retry carries the same idempotency key, which
// the listener recognises as a repeat (DELIVERY_DUPLICATE_WINDOW_MS in packages/contracts).
// Anything else is the listener's answer - a session that does not take this mode, a send it
// refused, a status it chose such as a 401 for a token it refuses or a 500 for a record it cannot
// decode (listenerAnsweredPrefix) - which no successor answers differently, and the attempt
// settles with it at once.
//
// It reads the recorded text rather than the error behind it because a resumed mention's first
// try sends with the resolve error its row already holds (mentionResolutionFor), which survives
// only as that text.
func retryableDeliveryFailure(failure string) bool {
	switch {
	case failure == listenerNotConfiguredText:
		return false
	case failure == receiptTimeoutText,
		failure == storeUnconfirmedText,
		strings.HasPrefix(failure, listenerUnreachablePrefix),
		strings.HasPrefix(failure, listenerAccountTokenPrefix),
		strings.HasPrefix(failure, contracts.NoLiveSession):
		return true
	}
	return false
}

// takeoverRetry paces one sender's tries at a listener that is being replaced, from the moment of
// its first try. A comment mention's first try is its resolution before the comment's transaction
// (resolveThroughTakeover), so its window spans that resolution and the sender's tries after the
// commit together, unless the send waits on a held lane first, which starts a window of its own at
// its delivery (mentionSend.takeover).
type takeoverRetry struct {
	// clock is the server's: the moment the first try was made, the span since it and the wait
	// between two tries are all read from it, so a test that drives a fake decides when the
	// window runs out rather than racing the wall clock (again).
	clock   clock.Clock
	first   time.Time
	backoff time.Duration
	// window is how long after first a try may still start: listenerTakeoverWindow, or the
	// server's Deps.ListenerTakeoverWindow when set.
	window time.Duration
}

// newTakeoverRetry starts the pacing of a sender about to make its first try, in this server's
// take-over window and on this server's clock.
func (s *server) newTakeoverRetry() takeoverRetry {
	return takeoverRetry{
		clock:   s.clock(),
		first:   s.clock().Now(),
		backoff: takeoverBackoff.Next(0),
		window:  cmp.Or(s.deps.ListenerTakeoverWindow, listenerTakeoverWindow),
	}
}

// retry is the one take-over loop every sender runs: it makes a try, and while again allows
// another after a take-over's failure, renews and tries again. try makes one try and returns its
// failure, "" for one that succeeded, leaving whatever else the try produced - the outcome the
// sender settles with - in its caller's variables. renew prepares the next try of an attempt - it
// resolves again what the attempt names and renews the claim - and reports whether this sender
// still holds the attempt; a sender that no longer does makes no further try and settles with the
// last one, and an error from renew ends the tries with that error, which retry returns. renew is
// nil for tries that hold no attempt (resolveThroughTakeover).
func (r *takeoverRetry) retry(ctx context.Context, try func() string, renew func() (bool, error)) error {
	failure := try()
	for r.again(ctx, failure) {
		if renew != nil {
			held, err := renew()
			if err != nil {
				return err
			}
			if !held {
				break
			}
		}
		failure = try()
	}
	return nil
}

// resolveThroughTakeover resolves one target as resolveMentionTarget does for writer, the comment
// by its author and where it is, with nothing held, and, when wait is set, waits out a listener
// take-over the way a sender does: a resolution whose outcome is a take-over's
// (retryableDeliveryFailure) is taken again after takeoverRetry's backoff until the listener
// answers otherwise or the window closes. A comment resolves this way the mentions and the route
// its transaction decides suppress_route and the payload's mentions from, which the outbox's
// session routes skip, so those are decided on what the listener answered rather than on its
// silence.
//
// It returns the pacing with the resolution, and the mention's sender after the commit carries on
// in it (deliverResolvedCommentMention) rather than opening a window of its own: a resolution that
// already waited the window out settles with its outcome on that sender's first try, so a comment's
// request waits about one window for a take-over, however long it spent resolving. A send that
// waits on a held lane starts a window of its own at its delivery, as that wait has no bound
// (mentionSend.takeover).
func (s *server) resolveThroughTakeover(
	ctx context.Context, writer postWriter, target, delivery string, wait bool,
) (ResolvedMention, takeoverRetry) {
	takeover := s.newTakeoverRetry()
	var resolved ResolvedMention
	resolve := func() string {
		resolved = s.resolveMentionTarget(ctx, writer, target, delivery, s.commentLookupBound(target))
		return resolved.ResolveError
	}
	if !wait {
		resolve()
		return resolved, takeover
	}
	// A try that holds nothing has nothing to renew, so retry answers no error.
	_ = takeover.retry(ctx, resolve, nil)
	return resolved, takeover
}

// commentLookupBound is the bound on one try of a comment's listener lookup of target, read as
// that try starts: mentionLookupTimeout on every server the deployment builds, which sets no
// mentionLookupBound, and whatever a test set for that target otherwise.
func (s *server) commentLookupBound(target string) time.Duration {
	if s.mentionLookupBound != nil {
		return s.mentionLookupBound(target)
	}
	return mentionLookupTimeout
}

// again reports whether the sender tries once more after a try that recorded failure, having
// waited out the backoff first: only for a take-over's failure, and only while that next try still
// starts inside the window (listenerTakeoverWindow unless the server sets another). Otherwise, or
// when ctx ends during the wait, the sender settles its attempt with failure.
//
// A sender that tries again renews its claim before the try and settles on the claim it renewed
// last, so a claim never ages toward the lease model.DeliveryClaimFreeSQL judges while its sender
// is still trying: the delivery sweep finds nothing to take, and a person's Retry finds the
// attempt held.
func (r *takeoverRetry) again(ctx context.Context, failure string) bool {
	if !retryableDeliveryFailure(failure) || r.clock.Now().Sub(r.first)+r.backoff > r.window {
		return false
	}
	if r.clock.Sleep(ctx, r.backoff) != nil {
		return false
	}
	r.backoff = takeoverBackoff.Next(r.backoff)
	return true
}

// attemptClaim is the attempt one sender owns and the claim it holds on it. The two travel
// together because every statement of that sender's settle transaction is scoped to the pair.
//
// A claim transaction takes a pending attempt only while no sender holds it
// (model.DeliveryClaimFreeSQL, selected beside the row it locks): nobody claimed it, or whoever
// did never came back within model.DeliveryClaimLapse. A sender renews its claim before every
// try (takeoverRetry), and a try is bounded by the listener client's own window (five seconds on
// the server's clock, DepsInput.EnvoyTimeout in a test) and the short transaction that records
// its outcome, so a claim older than the lease was left by a process that died before its settle.
// Postgres judges it, against the claimed_at Postgres itself wrote: a Dispatch task whose clock ran
// ahead of the database would otherwise read every live claim as lapsed, and one that ran behind
// could never resume a stranded attempt.
//
// A retry beside a live claim takes an attempt of its own rather than two senders driving one. A
// retry beside a lapsed claim resumes that attempt under its original number, and so its
// original idempotency key, whose repeat of a send that did land is recognised and dropped
// (DELIVERY_DUPLICATE_WINDOW_MS in packages/contracts), and in the mode that attempt's row
// pinned rather than the one asked for. For a comment mention that is the whole of it: its key
// names the mention's own mode, not the attempt's (model.CommentMentionIdempotencyKey), so a
// resumed attempt's frame goes under the key its earlier frame went under whichever mode either
// was sent in (claimCommentDeliveryAttempt). A targeted message's key is mode-scoped, so a retry
// there in another mode may not ride that row at all: it settles the stranded attempt and opens
// an attempt of its own (deliverMessageResuming).
type attemptClaim struct {
	attempt   int
	claimedAt time.Time
}

// deliveryOutcome maps what a send reported to the state and error an attempt row records.
// queued is the listener's own word that it stored the message for a recipient that will take it
// later rather than handing it to one now: a session it knows and that is not running
// (dispatchenvoy.SendStateStopped on the send's answer), or a role no live session holds, whose
// message it keeps for the role's next holder (dispatchenvoy.RolePublishResult.Kept). The send's
// answer decides it, not the registry read before it, so a session whose read showed it live and
// whose process had gone by the send - one that crashed with its registry entry still in place -
// is recorded queued too, and a role a live session claimed by the publish, or whose publish the
// listener handed to the daemon of the role's stopped newest agent, is recorded sent.
func deliveryOutcome(deliveryError string, queued bool) (string, *string) {
	switch {
	case deliveryError != "":
		return model.DeliveryStateFailed, &deliveryError
	case queued:
		return model.DeliveryStateQueued, nil
	}
	return model.DeliveryStateSent, nil
}

// receiptError renders an attempt row's nullable error as the string a receipt payload carries.
func receiptError(failure *string) string {
	if failure == nil {
		return ""
	}
	return *failure
}

// settleDeliveryAttempt runs the settle transaction of a delivery, for comment mentions and
// targeted messages alike: it records what the send did on the claimed attempt row and appends
// that attempt's receipt, holding no listener call.
//
// The receipt's owner is locked before the attempt row, the order every other delivery
// transaction takes them in. Locking the attempt first and the owner second - which appending
// the event alone would do - inverts that order against the claim transaction and deadlocks two
// concurrent retries of the same comment or message.
//
// Both statements this transaction makes are scoped to the claim this sender took, because two
// senders can hold one attempt: a claim outlives its sender by model.DeliveryClaimLapse, and a
// sender that comes back after that lease lapsed finds the attempt resumed by someone else.
// Only the sender the row's claim still names settles it or pays anything on it; the other
// leaves the row as it found it.
//
// settle updates the pending row this sender claimed and returns it. When settle is nil or
// returns pgx.ErrNoRows, answered reads the row, whether its claim is still this sender's, and
// the reply that settled it. In that case reported supplies only the owner to lock.
// Whether the attempt's receipt is still owed is a property of the row: both reply handlers append
// the attempt's own delivery receipt on their error branch and only *.answered on their body
// branch, and only the body branch records a reply. So this transaction owes the receipt when
// settle wrote the row, or when the row whose claim it still holds carries a reply_id.
//
// The receipt appended is receiptOf of the row the transaction leaves: the row settle wrote, or,
// on the answered branch, the row whose claim this sender still holds, with its reply. It states
// what that row records rather than what this send reported, so every attempt carries exactly one
// receipt and that receipt agrees with its row. reported is the attempt row the caller means to
// write, built before the transaction - what the send reported, or a supersede's failure - and the
// owner of its receipt (receiptOf(reported)), the comment's or the message's, is the one locked
// first. Every row the transaction can leave is of the same attempt, so its receipt has that owner
// too. A delivery's settle (completeCommentDelivery, completeMessageDelivery) first reads, under
// the owner lock, whether the outbox already read the listener's notice that the copy it kept for
// a role ended or reached the role's session (keptDeliveryEnded), and finding it writes the attempt
// failed, or sent to that session, in place of queued, in its one guarded update, so the receipt
// states that outcome.
//
// stated queues what the attempt states in the node and tuple store in the batch that appends the
// receipt, right after the receipt: the node of the session a sent attempt reached
// (graphstore.QueueReached), caused by the receipt as the id sequence left it
// (graphstore.LatestEvent), as a comment's node is caused by the event that stored it. The
// receipt and the facts are one statement batch, so the store costs the settle no statement of
// its own. It runs only where settle itself wrote the row; an owed receipt the answered branch
// appends states nothing, the reply that answered the attempt having written its own facts. A
// settle that states nothing passes nil.
func settleDeliveryAttempt[T any](
	ctx context.Context,
	s *server,
	reported T,
	settle func(context.Context, pgx.Tx) (T, error),
	answered func(context.Context, pgx.Tx) (row T, mine bool, replyID *string, err error),
	receiptOf func(T) model.Event,
	stated func(b *store.WriteBatch, attempt T) error,
) (T, error) {
	var zero T
	tx, err := s.begin(ctx)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback(ctx)
	if err := s.deps.Events.LockOwners(ctx, tx, receiptOf(reported)); err != nil {
		return zero, err
	}
	var attempt T
	wrote := false
	if settle != nil {
		attempt, err = settle(ctx, tx)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return zero, err
		}
		wrote = err == nil
	}
	if !wrote {
		settled, mine, replyID, err := answered(ctx, tx)
		if err != nil {
			return zero, err
		}
		if !mine || replyID == nil {
			if err := tx.Commit(ctx); err != nil {
				return zero, err
			}
			return settled, nil
		}
		// The owed receipt reports the same attempt of the same message or comment, so its
		// owner is the one locked above.
		attempt = settled
	}
	var event model.Event
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		if err := s.deps.Events.QueueAppend(b, receiptOf(attempt), func(written model.Event) { event = written }); err != nil {
			return err
		}
		if stated == nil || !wrote {
			return nil
		}
		return stated(b, attempt)
	}); err != nil {
		return zero, err
	}
	if err := tx.Commit(ctx); err != nil {
		return zero, err
	}
	s.publish(ctx, event)
	return attempt, nil
}

// keptDeliveryEnd is what an attempt of a post records once keptDeliveryEnded has read whether the
// copy the listener kept for its role ended or reached the role's session: its state, its error
// and its envelope; expiryEnvelopeID, the envelope of the copy whose expiry failed it, which
// kept_expiry_envelope_id holds in place of its envelope (model.KeptExpiryMoveSQL), nil for any
// other end; and session, the session the copy reached, empty where the attempt names the one its
// send reported.
type keptDeliveryEnd struct {
	state            string
	failure          *string
	envelopeID       *string
	expiryEnvelopeID *string
	session          string
}

// keptDeliveryEnded is what an attempt of post records, given the state, error and envelope its
// send reported: those as they are, or, when the send reported the copy the listener kept for a
// role (target, "role:" and the role, routeRole) as queued under envelopeID and the outbox has
// already read the listener's notice of that copy, what the outbox's own settle would have left had
// it found the attempt queued:
//
//   - the copy reached the role's session (store.ReadKeptDeliveryForward, kept_delivery_forwards):
//     sent, naming that session, with the envelope kept (settleKeptForward in
//     internal/dispatch/outbox). A copy recorded as forwarded is answered so even where its end was
//     recorded too, since the session has the message;
//   - the copy ended with no session taking it (store.ReadKeptDeliveryExpiry,
//     kept_delivery_expiries): failed, with the failure that says why (model.KeptDeliveryFailure:
//     whether the copy's forward may have reached the role's holder, and the cause the outbox
//     recorded, with delivery, the attempt's own delivery mode, where a delivery mode drop
//     recorded none), and no public envelope, so Retry remains available. Its private expiry
//     envelope preserves the exact copy if the outbox later reads a confirmed forward.
//
// It reads, in tx, under the post's owner lock, which is what orders it against the outbox's record
// of either notice, and answers any other attempt as reported without a read: one that is not
// queued, names no envelope, or is not to a role. Each record names the role the attempt targets,
// so a notice stored for another role's copy is never found for it.
func keptDeliveryEnded(
	ctx context.Context, tx pgx.Tx, post listenerwire.DispatchPost, target, delivery, state string, failure, envelopeID *string,
) (keptDeliveryEnd, error) {
	reported := keptDeliveryEnd{state: state, failure: failure, envelopeID: envelopeID}
	role := routeRole(target)
	if role == "" || state != model.DeliveryStateQueued || envelopeID == nil {
		return reported, nil
	}
	kept := store.KeptDeliveryCopy{EnvelopeID: *envelopeID, Role: role, PostKind: post.Kind, PostID: post.ID}
	session, forwarded, err := store.ReadKeptDeliveryForward(ctx, tx, kept)
	if err != nil {
		return keptDeliveryEnd{}, err
	}
	if forwarded {
		return keptDeliveryEnd{state: model.DeliveryStateSent, envelopeID: envelopeID, session: session}, nil
	}
	end, expired, err := store.ReadKeptDeliveryExpiry(ctx, tx, kept)
	if err != nil {
		return keptDeliveryEnd{}, err
	}
	if !expired {
		return reported, nil
	}
	mode := end.Mode
	if mode == "" {
		mode = delivery
	}
	failed := model.KeptDeliveryFailure(role, end.ForwardUnconfirmed, end.Cause, mode)
	return keptDeliveryEnd{state: model.DeliveryStateFailed, failure: &failed, expiryEnvelopeID: envelopeID}, nil
}
