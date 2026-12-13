// Wake reports for Legion's released issue pods: the wakes only this listener sees, and the
// liveness signal that says its silence means "nothing to report" rather than "nothing reporting".
// Every report goes on the shared wake subject, and a report of a known project on
// that project's wake subject too. Both stored subjects take the private form when
// the report's project is private; envelope topics keep their public forms.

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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The kinds of wake report, as the daemon's decoder reads them
// (packages/daemon/internal/intake/decode.go, decodeListenerWake).
const (
	// wakeKindRole is a message published to a role topic with no live holder that no daemon took
	// (handOffToLegion). The Legion daemon resumes the released claim of that role token, if one of
	// its own is released. The publish route raises it once, beside the 202 kept or the 404 it
	// answers, and never beside a hand-off (reportRoleWake): a kept copy reaches the session the
	// wake brings back before the copy's keep window ends, and a message sent with keep: false
	// keeps nothing and reaches that session on its sender's next attempt. The sweep raises it
	// again while a copy the listener kept on the role's lane has at least twenty minutes of its
	// keep window left and no live session holds the role, at most once for each role in each
	// roleWakeInterval across every listener (publishSweptRoleWake).
	wakeKindRole = "role_message"
	// wakeKindAgent is a message sent to the agent subject of a session that has no record, which
	// no daemon took (handOffToLegion): an Envoy direct message, or a person's answer, comment or
	// message a Dispatch claim routes to that session.
	wakeKindAgent = "agent_message"
	// wakeKindFollowed is a message on a topic a gone session follows. The report names the
	// session and subject, so the daemon can resume its released claim. Its own consumer
	// delivers the message after it registers again.
	wakeKindFollowed = "followed_topic"
	// wakeKindReady is this listener saying it is alive and reporting, published at its start and
	// every listenerReadyInterval after it. The daemon releases no pod unless it has read one
	// within its own window, because without a positive signal "the listener sends no reports"
	// and "the listener has nothing to report" are the same silence.
	wakeKindReady = "listener_ready"
)

// listenerReadyInterval is how often a running listener republishes its liveness report. The
// daemon's window is three times this, so one report lost to a reconnect costs nothing.
const listenerReadyInterval = 5 * time.Minute

// A wake report the send routes raise is retried until the bus acknowledges it. Losing one is not
// "one wake late": a released architect gets no backstop at all (the daemon arms one for a phase
// worker only), a phase worker whose phase is closed gets none either, and the daemon's stranded
// report passes over a released claim no wake ever touched — so a report dropped during a NATS
// reconnect leaves a tree stalled with nothing saying so. R3 asks for the report to reach the
// daemon across a daemon restart too, which the stream's own retention gives once the publish is
// stored, and a publish that never happened defeats in the same way.
//
// wakeReportAttempt bounds one publish in every build but a test's that sets publishAckWaitBuild
// (wakeReportAttemptBound), wakeReportRetry is the first wait between two attempts, doubling to
// wakeReportRetryCap, and wakeReportBudget bounds the whole report: past it the listener has been
// unable to reach the stream for minutes, which its own liveness report then says, and holding the
// goroutine longer buys nothing. No caller waits any of it out — a role report is published off the
// path of the 404 or the 202 kept answer it is raised beside, and an agent report off its send's
// answer (reportRoleWake, reportAgentWake). The agent delivery's own report and each followed-topic
// report make one attempt, each of its publishes bounded by wakeReportAttemptBound, and the
// stream's redelivery of the message is their retry (storeAgentWake, reportFollowedWakes). Each of
// them runs on the clock its caller passes, the real one in every deployment, so a test moves a
// clocktest.Fake past one rather than waiting it out.
//
// The sweep's repeated role report is not retried either: it is one attempt, bounded by
// wakeReportAttemptBound, because the next sweep raises it again (publishSweptRoleWake), and it
// holds none of wakeReporter's slots, which the reports raised beside a keep need during a bus
// outage.
//
// Each of those rules is a rule for the pair of copies a report of a known project is stored as
// (storeWakeCopies): an attempt stores the report only once both its copies are stored, so the
// route's report is retried, the delivery's message sent back and the sweep's report raised again
// until both are.
//
// Every report is stored under a key, which is its dedupe key and its shared copy's stream message
// id, its project copy's being that key with the project's subject appended (bus.ForwardMsgID), and
// its event id is made of that key (keyedEventID), so the stream, which keeps a message id for 72
// hours, stores one copy of a report on each subject however often it is sent and whoever sends
// it: a retry, a redelivery's report, or another listener's. An agent wake's key names its message
// by the message's dedupe key (agentWakeID), so the send route, at each of its exits, and every
// durable that decides that message, or the copy Dispatch queues for a send the route answered
// 404, store one report; the sweep's names its role's interval (sweptRoleWakeID) and a
// followed-topic report its session, topic and interval (followedWakeID). The route's role wake
// and listener_ready take a key of their own for each report (freshWakeID).
const (
	wakeReportAttempt  = 2 * time.Second
	wakeReportRetry    = 250 * time.Millisecond
	wakeReportRetryCap = 15 * time.Second
	wakeReportBudget   = 5 * time.Minute
)

// publishAckWaitBuild is a test build's wait for the stream's acknowledgement of a stored publish,
// as time.ParseDuration reads it, which the tests that run the listener's binary and count its wake
// reports set with -ldflags "-X main.publishAckWaitBuild=1h0m0s" (agent_subject_wake_test.go's
// aloneListenerBinary, which new_durable_replay_test.go's rig builds too). The agent delivery's
// report makes one attempt (storeAgentWake), and a report the stream stored but acknowledged after
// wakeReportAttempt sends its message back, and the next delivery's report finds it stored under
// the same key, so on a loaded machine the deliveries those rows read, and the listener's
// acknowledgement of the delivery that reported one, would turn on how soon an acknowledgement
// came. In such a build it bounds each wake report attempt (wakeReportAttemptBound), lifts a
// reported wake's budget to at least that wait (wakeReportBudgetBound), and bounds every stored
// publish of the main client (publishAckWaitOptions, connectListenerBus) in place of the bus's own
// bound. It is empty in every other build, whose attempts take wakeReportAttempt, whose budgets
// take wakeReportBudget and whose stored publishes the bus bounds.
var publishAckWaitBuild string

// publishAckWait is publishAckWaitBuild when a build set it, and 0 otherwise. A build that set it
// to anything but a positive duration is a broken build, and stops.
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

// wakeReportAttemptBound bounds one wake report attempt: publishAckWait in a build that set
// publishAckWaitBuild, and wakeReportAttempt in every other build.
func wakeReportAttemptBound() time.Duration {
	if wait := publishAckWait(); wait > 0 {
		return wait
	}
	return wakeReportAttempt
}

// wakeReportBudgetBound bounds a retried wake report as a whole: at least publishAckWait in a build
// that set publishAckWaitBuild, and wakeReportBudget in every other build.
func wakeReportBudgetBound() time.Duration {
	return max(wakeReportBudget, publishAckWait())
}

// publishAckWaitClock is the main client's acknowledgement clock in a build that set
// publishAckWaitBuild (bus.WithPublishAcknowledgementClock): each stored publish waits up to wait
// for its acknowledgement in place of the bound the bus asks for, so the bus's own bound ends no
// wake report attempt before wakeReportAttemptBound does. It is the wall clock, as the bus's own
// is, and it keeps the parent's deadline when that is the earlier one.
type publishAckWaitClock struct{ wait time.Duration }

func (c publishAckWaitClock) WithTimeout(parent context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, c.wait)
}

// publishAckWaitOptions is the main client's acknowledgement clock (publishAckWaitClock) in a build
// that set publishAckWaitBuild, and no option in every other build, whose client the bus bounds.
func publishAckWaitOptions() []bus.ConnectOption {
	wait := publishAckWait()
	if wait == 0 {
		return nil
	}
	return []bus.ConnectOption{bus.WithPublishAcknowledgementClock(publishAckWaitClock{wait: wait})}
}

// wakeReport is the wire shape of a report on the wake subjects. At is this listener's own
// clock in epoch milliseconds, matching contracts.Envelope's KeptAt, because the stream's store
// time is the NATS server's clock and the daemon measures a wake against its own.
type wakeReport struct {
	Kind    string `json:"kind"`
	Role    string `json:"role,omitempty"`
	Session string `json:"session,omitempty"`
	Topic   string `json:"topic,omitempty"`
	At      int64  `json:"at"`
}

// roleWakeInterval is the interval the sweep's repeated wake report of a role is named by
// (sweptRoleWakeID): every listener that sweeps a role's lane inside one interval publishes the
// same report, and the stream, which keeps a message id for 72 hours, stores the first of them,
// so a role is woken at most once an interval however many listeners sweep it. It is the sweep's
// own cadence (main.go), so each pass of one listener's sweep falls in an interval of its own.
const roleWakeInterval = 5 * time.Minute

// wakeReportEnvelope builds the envelope report crosses the bus in, under eventID and dedupeKey,
// with the shared wake subject as its topic, and reports false, having logged why, for a report
// that cannot be encoded or whose envelope contracts.Envelope.Validate refuses. Every field
// Validate requires is set, SourceEventID included, because a report that fails it is never
// published, and a dropped listener_ready leaves every Legion daemon's release gate shut. It is the
// one envelope every wake report is published as: the retried ones (publishWakeReport) and the
// ones made once (storeKeyedWake: the agent delivery's, the sweep's and the followed-topic ones).
// A report's project copy is this envelope, or the one the stream held under its key, with its
// topic set to the project's wake subject (storeWakeCopies).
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

// The causes a wake report of no known project is counted under (wakesWithoutProjectMetric),
// each the reason the listener knows no project for it (wakeProject).
const (
	// wakeCauseNotALegionRole is a role wake whose role is no Legion role token,
	// legion-<project token>-… (roleWakeProject), so it names no project.
	wakeCauseNotALegionRole = "not_a_legion_role"
	// wakeCauseNoEntry is an agent or followed-topic wake of a session the Legion agent registry
	// holds no entry for.
	wakeCauseNoEntry = "no_entry"
	// wakeCauseUnread is an agent or followed-topic wake of a session whose registry entry the
	// listener could not read: a read that failed or ran past legionRegistryReadBound, a registry
	// whose bucket is not open, and an entry that does not decode (legionagents.ErrMalformedRecord)
	// or names no project token. It is kept apart from wakeCauseNoEntry, so a reader can tell a
	// session that is no Legion agent's from one whose entry the listener did not read.
	wakeCauseUnread = "unread"
)

// wakesWithoutProjectMetric counts wake decisions for which this listener knew no project, by kind
// and cause (wakeProject). These reports go on the shared wake subject alone. Each listener counts
// each wake it decides, whether its publish succeeds or not, so one message the send route and two
// durables judge can count three times.
const wakesWithoutProjectMetric = "envoy_listener_wakes_without_project_total"

// wakesWithoutProjectSeries are the series of wakesWithoutProjectMetric: each kind of wake a
// project is read for, with each cause a wake of that kind can be counted under, five of the nine
// pairs of three kinds and three causes. The other four cannot occur: a role wake reads its project
// from its role token alone and no registry (roleWakeProject), so it is never no_entry or unread,
// and an agent or followed-topic wake names a session and no role, and reads its project from the
// session's registry entry alone (legionEntryRead.project), so it is never not_a_legion_role. A
// series declared for such a pair would read 0 for good and name a count no listener makes.
// listener_ready names no project, and is counted under none.
var wakesWithoutProjectSeries = []struct{ kind, cause string }{
	{wakeKindRole, wakeCauseNotALegionRole},
	{wakeKindAgent, wakeCauseNoEntry},
	{wakeKindAgent, wakeCauseUnread},
	{wakeKindFollowed, wakeCauseNoEntry},
	{wakeKindFollowed, wakeCauseUnread},
}

// newWakesWithoutProjectCounter registers wakesWithoutProjectMetric on met and declares each of its
// series (wakesWithoutProjectSeries) at 0, so each reads 0 from the listener's start rather than
// appearing at its first wake (metrics.Counter.Declare).
func newWakesWithoutProjectCounter(met *metrics.Registry) *metrics.Counter {
	counter := met.NewCounter(wakesWithoutProjectMetric,
		"Wake decisions for which this listener knew no project, by kind and cause: not_a_legion_role, no_entry, or unread (a registry read that failed or ran past its bound, a registry not open, an entry that does not decode); reports go on notifications.legion.wake alone")
	for _, series := range wakesWithoutProjectSeries {
		counter.Declare([2]string{"kind", series.kind}, [2]string{"cause", series.cause})
	}
	return counter
}

// wakeProject is the project a wake report is stored for beside the shared wake subject: token,
// the Legion project token whose wake subject (contracts.LegionWakeSubject) takes the report's
// project copy, or, where the listener knows no project for the report, cause, the reason it knows
// none (wakeCauseNotALegionRole, wakeCauseNoEntry, wakeCauseUnread), under which the report is
// counted (count). The zero wakeProject is listener_ready's, which names no project: stored on
// the shared subject alone and counted under no cause. private names the project whose
// private prefix both stored copies take; unknown holds publication until the view answers.
type wakeProject struct {
	token   string
	cause   string
	private string
	unknown string
	view    *privateProjects
}

// subject is the wake subject of p's project, and "" where p names none.
func (p wakeProject) subject() string {
	if p.token == "" {
		return ""
	}
	return p.form(contracts.LegionWakeSubject(p.token))
}

func (p wakeProject) form(subject string) string {
	if p.private != "" {
		return contracts.PrivateSubject(p.private, subject)
	}
	return subject
}

// inView decides the registry project's form without changing its cached registry read.
func (p wakeProject) inView(view *privateProjects) wakeProject {
	if p.token == "" {
		return p
	}
	p.view = view
	answer := answerOf(view, strings.ToUpper(p.token))
	if answer.unknown() {
		p.unknown = answer.project
	} else if !answer.public() {
		p.private = answer.project
	}
	return p
}

// roleWakeAnswer keeps the same private-project decision for both copies.
func roleWakeAnswer(view *privateProjects, role string) projectAnswer {
	return answerOf(view, roleProject(role))
}

// subjects are the subjects a report of p is stored on: the shared wake subject, and p's project's.
func (p wakeProject) subjects() []string {
	if subject := p.subject(); subject != "" {
		return []string{p.form(bus.LegionWakeTopic), subject}
	}
	return []string{p.form(bus.LegionWakeTopic)}
}

// count counts on counter one wake of kind whose project the listener does not know, under p's
// cause. A wake of a known project counts nothing, and neither does listener_ready's, which has no
// cause.
func (p wakeProject) count(counter *metrics.Counter, kind string) {
	if p.token == "" && p.cause != "" {
		counter.Inc([2]string{"kind", kind}, [2]string{"cause", p.cause})
	}
}

// roleWakeProject is the project of a role wake of role, read from the role token as the daemon
// reads it (roleOfProject in packages/daemon/internal/intake/decode.go): role in either form of a
// role's name, the token alone or a project and then the token (contracts.CanonicalRole), whose
// token is legion-<project token>-…, an issue's role token and the controller's
// legion-<project token>-controller alike. A project token is lower-case letters and digits and
// holds no hyphen (claim.ProjectToken), so it is the token's part up to its next hyphen. Any other
// role names no project (wakeCauseNotALegionRole).
func roleWakeProject(role string) wakeProject {
	_, name, _ := contracts.CanonicalRole(role)
	rest, legion := strings.CutPrefix(name, "legion-")
	token, after, cut := strings.Cut(rest, "-")
	if !legion || !cut || token == "" || after == "" || strings.Trim(token, "abcdefghijklmnopqrstuvwxyz0123456789") != "" {
		return wakeProject{cause: wakeCauseNotALegionRole}
	}
	return wakeProject{token: token}
}

// legionEntryRead is one read of a session's entry in the Legion agent registry: the entry it
// found, or the error it answered, legionagents.ErrNotFound for a session the registry holds no
// entry for. made is false for a read nobody made. The hand-off records the read it makes of the
// session a message is for (legionHandoffTarget.read, answeringAgent), so the wake of a message it
// handed nothing off for takes its project from that read and makes none of its own
// (agentWakeProject).
type legionEntryRead struct {
	made  bool
	entry *legionagents.Entry
	err   error
}

// errLegionRegistryNotOpen is a read of the Legion agent registry while its bucket is not open
// (legionAgentRegistry.store): its open logged the ERROR that names why.
var errLegionRegistryNotOpen = errors.New("the legion agent registry is not open")

// entryRead is the legionEntryRead of a read of the registry that answered agent and err.
func entryRead(agent legionagents.Agent, err error) legionEntryRead {
	if err != nil {
		return legionEntryRead{made: true, err: err}
	}
	return legionEntryRead{made: true, entry: &agent.LegionAgentEntry}
}

// project is the project of a wake of the session r read: its entry's legion_project
// (legionagents.Agent.LegionProject, the project token its role token carries), wakeCauseNoEntry
// for a session the registry holds no entry for (a session id it would hold none for included), and
// wakeCauseUnread for every other answer: a read that failed or ran past its bound, a registry not
// open, an entry that does not decode, and an entry that names no project token, which only a raw
// write of the bucket stores (legionagents.Validate).
func (r legionEntryRead) project() wakeProject {
	switch {
	case r.entry != nil && legionagents.ValidateProject(r.entry.LegionProject) == nil:
		return wakeProject{token: r.entry.LegionProject}
	case r.entry == nil && (errors.Is(r.err, legionagents.ErrNotFound) || errors.Is(r.err, legionagents.ErrInvalid)):
		return wakeProject{cause: wakeCauseNoEntry}
	}
	return wakeProject{cause: wakeCauseUnread}
}

// readLegionEntry reads sessionID's entry in agents for the wake of a message no hand-off read it
// for: one read, bounded by legionRegistryReadBound on clk, and waited for no longer whatever the
// bucket's own wait is (bus.Bounded), so a read that does not answer within the bound is unread. A
// registry that is not open, or none at all, answers errLegionRegistryNotOpen.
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

// agentWakeProject is the project of an agent or followed-topic wake of sessionID, read from the
// session's registry entry: read's, where the hand-off read that entry, and otherwise one read of
// the registry h reads, on clk (readLegionEntry). A listener with no hand-off reads no registry,
// and its wakes are unread.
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

// storeWakeCopies stores item, a wake report's envelope, on the shared wake subject under its key
// (its dedupe key, as the shared copy's stream message id), and, where project names one, on that
// project's wake subject: the one pair publish every report is stored through (publishWakeReport,
// storeKeyedWake). The shared copy goes first, and the project copy after it, under the key with
// its subject appended (bus.ForwardMsgID) and with its topic set to that subject, the one field the
// two copies differ in. Where the stream answers that it already held the shared copy, the project
// copy is the copy it holds, read by the sequence its answer names (storedCopy, a STREAM.MSG.GET,
// which the listener's grant holds), and not item: two listeners build one keyed report each at a
// time of its own clock, and the project copy carries the envelope that won the shared subject, so
// the two copies carry one payload and one event id whichever listener stored each. Each publish,
// and the read, is bounded by wakeReportAttemptBound on clk and by ctx (publishWithinBudget).
//
// A report is stored only once both copies are: the error is the first copy that was not, naming
// its subject, so the caller tries the pair again by its own rule, and an answer that names a
// duplicate on either subject counts as stored, so a pair tried again stores no second copy of
// either. held is whether the stream held the report's last copy, its project copy or, for a
// report of no project, its shared one, before this attempt: the attempt that stores that copy is
// the one that stored the report (logStoredWake).
func storeWakeCopies(ctx context.Context, clk clock.Clock, client *bus.Client, item contracts.Envelope, project wakeProject) (held bool, err error) {
	if project.unknown != "" {
		return false, errProjectUnconfirmed
	}
	sharedSubject := project.form(bus.LegionWakeTopic)
	shared, err := publishWithinBudget(ctx, clk, client, sharedSubject, item, item.DedupeKey)
	if err != nil {
		return false, fmt.Errorf("store the copy on %s: %w", sharedSubject, err)
	}
	subject := project.subject()
	if subject == "" {
		return shared.Duplicate, nil
	}
	projectCopy := item
	if shared.Duplicate {
		readCtx, cancel := clk.WithTimeout(ctx, wakeReportAttemptBound())
		projectCopy, _, err = storedCopy(readCtx, client, sharedSubject, item, shared.Sequence)
		cancel()
		if err != nil {
			return false, fmt.Errorf("read the copy %s holds: %w", sharedSubject, err)
		}
	}
	projectCopy.Topic = contracts.PublicForm(subject)
	stored, err := publishWithinBudget(ctx, clk, client, subject, projectCopy, bus.ForwardMsgID(item.DedupeKey, subject))
	if err != nil {
		return false, fmt.Errorf("store the copy on %s: %w", subject, err)
	}
	return stored.Duplicate, nil
}

// publishWakeReport publishes one report under key, on the shared wake subject and, where project
// names one, on its project's (storeWakeCopies), retrying until the stream stores both copies, the
// server refuses one under the listener's grant (bus.ErrPublishDenied, which the server gives again
// however often it is sent, so a retry would only hold one of wakeReportsInFlight's slots until the
// budget ran out), the whole report's budget runs out, or ctx ends with the listener. Nothing waits
// for it: the 404 or the 202 kept answer it was raised beside is answered whatever the bus does,
// and is answered without waiting for it (reportRoleWake). The budget, each publish's bound and the
// wait between two attempts run on clk.
//
// Every attempt publishes the one envelope built below (wakeReportEnvelope), under key as its
// dedupe key and its shared copy's stream message id and an event id made of key (keyedEventID):
// an attempt the stream stored and failed to acknowledge is answered as a duplicate at the next,
// which stores no second copy, and so is a report whose key another report of the same message
// stored first, the durable's agent wake of that message (agentWakeID). Either is logged as already
// stored (logStoredWake). A wake the daemon has taken already is taken no second time: its mark's
// key is the report's event id, which both copies carry.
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
	for attempt, wait := 1, wakeReportRetry; ; attempt++ {
		if held, err := storeWakeCopies(ctx, clk, client, item, project); err == nil {
			logStoredWake(logger, report, key, project, attempt, held)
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

// storeAgentWake stores one agent wake report for sessionID, on the shared wake subject and, where
// project names one, on its project's, and waits for the stream to store both copies, each publish
// for at most wakeReportAttemptBound on clk. It is the agent delivery's report (reportNoRecordWake,
// reached through decideNoRecordAgentMessage from noRecordAgentDelivery and from
// unreadAgentDelivery once no daemon took the message), made inside the delivery and under no
// lifetime but its own bound: the delivery acknowledges its message only once this answers nil,
// and a report the stream did not store both copies of sends the message back, so the next
// delivery tries the pair again. It makes one attempt, under the key made of dedupeKey, the dedupe
// key of the message it reports (agentWakeID), which is the key the send route's report of that
// message takes (reportAgentWake): so the stream stores one report of the message on each subject,
// whichever listeners decide it and at whichever delivery, and the daemon takes the first wake of a
// released role and no second one (TakePodWake). A copy the stream already held under that key
// counts as stored, as one it stores does (storeKeyedWake). A report wakeReportEnvelope cannot
// build answers an error, as one the stream did not store does.
func storeAgentWake(clk clock.Clock, client *bus.Client, logger *logging.Logger, sessionID, dedupeKey string, project wakeProject) error {
	report := wakeReport{Kind: wakeKindAgent, Session: sessionID, At: contracts.NowMillis()}
	return storeKeyedWake(context.Background(), clk, client, logger, report, agentWakeID(sessionID, dedupeKey), project)
}

// publishWithinBudget makes one stored publish of item on subject under msgID, bounded by
// wakeReportAttemptBound on clk and by what is left of the report's whole budget, and answers the
// stream's acknowledgement.
func publishWithinBudget(budget context.Context, clk clock.Clock, client *bus.Client, subject string, item contracts.Envelope, msgID string) (contracts.StoredAck, error) {
	ctx, cancel := clk.WithTimeout(budget, wakeReportAttemptBound())
	defer cancel()
	return client.PublishStoredAck(ctx, subject, item, msgID)
}

// logStoredWake logs a report the stream took at attempt under key, naming each subject that
// stores it (wakeProject.subjects): as published where this attempt stored its last copy
// (storeWakeCopies), and as already stored where the stream held that copy under its key, an
// earlier attempt's or another report's of the same key. So a report can be stored with no
// published line: an attempt that stores its last copy and loses that copy's acknowledgement
// fails, the next attempt meets the copy as a duplicate (held) and logs the report as already
// stored, and where no attempt follows, this function never logs the report.
func logStoredWake(logger *logging.Logger, report wakeReport, key string, project wakeProject, attempt int, held bool) {
	msg := "legion wake report published"
	if held {
		msg = "legion wake report was already stored"
	}
	logger.Info(msg, slog.String("kind", report.Kind),
		slog.String("role", report.Role), slog.String("session", report.Session), slog.String("topic", report.Topic),
		slog.Int("attempts", attempt), slog.String("dedupe_key", key), slog.Any("subjects", project.subjects()))
}

// agentWakeID is the message id and the dedupe key of the agent wake report of sessionID for the
// message whose dedupe key is dedupeKey: legion.wake.agent.<session>.<dedupe key>. The copy the send
// route stores, each repeat of its send under the same idempotency key and the copy Dispatch queues
// for a send the route answered 404 all carry that dedupe key (contracts.AgentSendEnvelope), so the
// send route (reportAgentWake), at each of its exits, and the durable of every listener that
// decides the message (storeAgentWake) name its report the same way. It is never the message's own
// stream message id (bus.ForwardMsgID): the wake subjects and the agent subjects are one stream
// (streamSubjects), which drops a second message under one id whatever its subject, so a wake under
// the message's own id would be dropped as a duplicate of the message.
func agentWakeID(sessionID, dedupeKey string) string {
	return "legion.wake.agent." + sessionID + "." + dedupeKey
}

// freshWakeID is the message id and the dedupe key of a report no other report repeats:
// legion.wake.<a new id>. The route's role wake takes one for each publish (reportRoleWake), and
// each listener_ready report one of its own (startListenerReadyReports), so only a retry of that
// one report finds it stored.
func freshWakeID() string {
	return "legion.wake." + id.New()
}

// sweptRoleWakeID is the message id and the dedupe key of the sweep's wake report of role at now:
// legion.wake.role.<role>.<the start of the roleWakeInterval now falls in, in Unix seconds>. Every
// listener names one role's report in one interval the same way, whichever of them sweeps.
func sweptRoleWakeID(role string, now time.Time) string {
	return "legion.wake.role." + role + "." + strconv.FormatInt(now.Truncate(roleWakeInterval).Unix(), 10)
}

// publishSweptRoleWake publishes role's wake report from the sweep (raiseKeptRoleWake), dated now,
// the listener's clock, on the shared wake subject and on the wake subject of the project role's
// token names (roleWakeProject): one attempt, each publish bounded by wakeReportAttemptBound on clk
// and by lifetime, under the message id and the dedupe key of the interval now falls in
// (sweptRoleWakeID), and an event id made from that key (keyedEventID), so the stream stores one
// report for a role in each interval on each subject across every listener. A role of no project
// is counted on withoutProject. A listener whose report the stream already held logs it as already
// stored and not as published (logStoredWake). A report the stream did not store both copies of is
// logged and not retried: the next sweep raises it again while no live session holds the role and
// its kept lane still holds a copy that wakes it (raiseKeptRoleWake, keptLaneWakesItsRole), and
// meets its shared copy, if that was stored, as a duplicate. A report the bus refuses before it
// sends anything, because the deployed stream does not capture a subject of it, as a read of its
// subjects made for the publish confirms (bus.ErrSubjectNotDeployed, bus.Client.PublishStoredAck),
// is such a report.
func publishSweptRoleWake(lifetime context.Context, clk clock.Clock, client *bus.Client, logger *logging.Logger, withoutProject *metrics.Counter, role string, now time.Time, answer projectAnswer) {
	if client == nil {
		return
	}
	key := sweptRoleWakeID(role, now)
	report := wakeReport{Kind: wakeKindRole, Role: role, At: now.UnixMilli()}
	project := roleWakeProject(role)
	project.private = privateProjectOf(answer.form(bus.LegionWakeTopic))
	project.count(withoutProject, wakeKindRole)
	if err := storeKeyedWake(lifetime, clk, client, logger, report, key, project); err != nil && !errors.Is(err, errWakeReportNotBuilt) {
		logger.Warn("legion wake report not published", slog.String("kind", report.Kind),
			slog.String("role", role), slog.String("session", report.Session), slog.String("topic", report.Topic),
			slog.Int("attempts", 1), slog.String("dedupe_key", key), slog.String("error", err.Error()))
	}
}

var errWakeReportNotBuilt = errors.New("the wake report could not be built")

// storeKeyedWake attempts once to store report under key on the shared wake subject and, where
// project names one, on its project's (storeWakeCopies), each publish bounded by
// wakeReportAttemptBound on clk and by lifetime. It uses key as both the shared copy's message ID
// and the envelope's dedupe key, and an event id made of key (keyedEventID). The two success lines
// distinguish a new report from one JetStream already holds (logStoredWake).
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

// wakeReportsInFlight is how many wake reports may be retrying at once. One report holds its
// goroutine for as long as wakeReportBudget, and during a bus outage every role send with no
// holder and every send to a session with no record raises one, so an unbounded reporter turns a
// minutes-long outage into a goroutine and a report's worth of memory per such request. Past
// the cap a report is dropped and said so in the listener's log. The wake it carried is lost
// until its sender tries again or, for a phase worker whose phase is open, the daemon's
// backstop runs out: a pod the daemon released before the outage stays released.
const wakeReportsInFlight = 64

// wakeReporter publishes wake reports off the paths that raise them: under the listener's own
// lifetime, so the shutdown ends every retry still running, and no more than
// wakeReportsInFlight at a time.
type wakeReporter struct {
	lifetime context.Context
	client   *bus.Client
	slots    chan struct{}
	// clock is what each report's budget, its attempts' bounds and the waits between them run on
	// (publishWakeReport), and the bound of the registry read an agent report makes for its
	// project where no hand-off read the session's entry (reportAgentWake). It is nil in
	// production and in every test that does not drive those timers, and clk reads it as
	// clock.Real then; a test that does sets a clocktest.Fake here once newWakeReporter has
	// returned, and moves it past the wait it reads armed on it.
	clock clock.Clock
}

func newWakeReporter(lifetime context.Context, client *bus.Client) *wakeReporter {
	return &wakeReporter{lifetime: lifetime, client: client, slots: make(chan struct{}, wakeReportsInFlight)}
}

// clk is the clock r's reports run on, or clock.Real if none was set.
func (r *wakeReporter) clk() clock.Clock {
	if r.clock == nil {
		return clock.Real()
	}
	return r.clock
}

// report publishes one report under key off the caller's path (publishWakeReport), stored for the
// project project answers, which it asks on the report's own goroutine, under the reporter's
// lifetime and on its clock, so a registry read it makes delays no answer of its caller's: a
// report of no known project is counted on withoutProject. The caller is writing a 404 the report
// owes nothing, and every role send that no holder and no daemon took raises one — including the
// common case where no daemon holds a released claim of that role at all — so publishing it
// inline would put the report's retries in front of each of those 404s.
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
		if decided.unknown != "" {
			decided.view.whenAnswered(decided.unknown, "wake."+key, func() {
				r.report(logger, report, key, project, withoutProject)
			})
			return
		}
		decided.count(withoutProject, report.Kind)
		publishWakeReport(r.lifetime, r.clk(), r.client, logger, report, key, decided)
	}()
}

// reportRoleWake reports that a message was published to role, no live session held it, and no
// daemon took it. The role is the claim token a Legion role topic is named by, which is what the
// daemon matches its own released claims on. The view decides both copies' private form;
// an unknown project holds the report until the view answers. Each send takes a fresh key.
func reportRoleWake(d *listenerDeps, logger *logging.Logger, role string) {
	if d == nil || role == "" {
		return
	}
	answer := roleWakeAnswer(d.view(), role)
	if answer.unknown() {
		d.view().whenAnswered(answer.project, "wake."+role, func() { reportRoleWake(d, logger, role) })
		return
	}
	project := roleWakeProject(role)
	project.private = privateProjectOf(answer.form(bus.LegionWakeTopic))
	d.wakes.report(logger, wakeReport{Kind: wakeKindRole, Role: role}, freshWakeID(),
		func(context.Context, clock.Clock) wakeProject { return project }, d.wakesWithoutProject)
}

// reportAgentWake reports, off the send route's answer, that a message was sent to the agent
// subject of sessionID while the session had no record, and no daemon took it. dedupeKey is the
// request envelope's dedupe key, which the copy the stream holds for the send, an earlier send's
// copy under the same idempotency key and the copy Dispatch queues for a send answered 404 all
// carry, and the report's key is made of it (agentWakeID): the durable of each listener that later
// decides that message reports under the same key (storeAgentWake), and the stream keeps the first
// of those reports alone. Its project is the session's registry entry's: read's, where the route's
// hand-off read it, and otherwise one read the report makes off the route's answer
// (agentWakeProject), so the read delays no answer.
func reportAgentWake(d *listenerDeps, logger *logging.Logger, sessionID, dedupeKey string, read legionEntryRead) {
	if d == nil || sessionID == "" {
		return
	}
	d.wakes.report(logger, wakeReport{Kind: wakeKindAgent, Session: sessionID}, agentWakeID(sessionID, dedupeKey),
		func(ctx context.Context, clk clock.Clock) wakeProject {
			project := agentWakeProject(ctx, clk, d.handoff, sessionID, read)
			if project.token != "" {
				project = project.inView(d.view())
			}
			return project
		},
		d.wakesWithoutProject)
}

// startListenerReadyReports publishes this listener's liveness report at once and every
// listenerReadyInterval until ctx ends, each report under a key of its own (freshWakeID), on the
// shared wake subject alone: the report names no project, and every daemon reads it there. It is
// the whole of the daemon's R7 gate: a daemon that has read no report within its window releases
// nothing, so a listener that is down, partitioned from the stream, or denied the publish by its
// own grant holds release off rather than letting pods be released into a silence nothing would
// wake them out of. Its reports run on the real clock, as its interval does.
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
