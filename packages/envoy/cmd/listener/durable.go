package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
)

// Canonical policy for the listener's durable consumer. DeliverSubject is
// deliberately not part of the policy: it is fixed at creation and preserved
// for the consumer's lifetime, and the lease holder subscribes to whatever
// subject the server has persisted (durableReceiver).
//
// consumerAckWait is short because the holder keeps every message it holds alive: it sends
// InProgress every inProgressEvery for each message it has received and not yet settled, queued
// or in hand, so a message waits out the ack wait only once the pod holding it has died or lost
// the lease, and then returns to the next holder within seconds.
//
// consumerInactiveThreshold lets the server delete a machine's durable
// consumer once its listener has been gone this long. The notification
// stream only retains 72h of messages, so a consumer inactive longer than
// that has already lost data and its durability protects nothing; without
// a threshold, every decommissioned machine leaves a consumer behind
// forever, silently accumulating pending state.
const (
	consumerAckWait           = 6 * time.Second
	consumerMaxAckPending     = 256
	consumerMaxDeliver        = 20
	consumerInactiveThreshold = 7 * 24 * time.Hour
)

// consumerAckWaitBuild is a test build's ack wait for the listener's durable, as
// time.ParseDuration reads it, which the tests that run the listener's binary set with
// -ldflags "-X main.consumerAckWaitBuild=2h0m0s" (agent_subject_wake_test.go's
// aloneListenerBinary, which new_durable_replay_test.go's rig builds too). Those rows hold a
// message back for an agent wait of an hour and ask the server for its next delivery themselves,
// so on a loaded machine a listener that held a delivery past consumerAckWait would have the
// server deliver it again on its own, and that delivery would end the wait before the row moved
// it. In such a build it is the durable's AckWait (listenerConsumerAckWait), which the create and
// drift-correction paths stamp (applyListenerConsumerPolicy) and a deferral slot's expiry counts
// (unplaceableDeferralExpiry). It is empty in every other build, whose durables take
// consumerAckWait.
var consumerAckWaitBuild string

// listenerConsumerAckWait is the AckWait of the listener's durable: consumerAckWaitBuild when a
// build set it, and consumerAckWait otherwise. A build that set it to anything but a positive
// duration is a broken build, and stops.
func listenerConsumerAckWait() time.Duration {
	if consumerAckWaitBuild == "" {
		return consumerAckWait
	}
	wait, err := time.ParseDuration(consumerAckWaitBuild)
	if err != nil || wait <= 0 {
		panic("main.consumerAckWaitBuild is " + strconv.Quote(consumerAckWaitBuild) + ", which is no positive duration")
	}
	return wait
}

// applyListenerConsumerPolicy stamps the canonical consumer policy onto
// config. Shared by the create and drift-correction paths so the policy has
// exactly one definition: the drift correction applies it to a copy of the
// durable's config and updates the durable when the copy differs. The policy
// filters on the full wildcard (consumerFilterAll), so the durable takes every
// message the stream stores and no build's own list of stream subjects narrows
// it: two builds whose stream subjects differ share one durable during a roll.
// The policy has no idle heartbeat: the create path sets none, so a durable the
// listener creates has none. listenerDurableRefusal refuses an existing durable
// whose heartbeat or ack policy differs, since NATS cannot change either in
// place. The policy sets no deliver policy, start sequence or start time: the
// fixed naming mode's create sets deliver-new itself (correctListenerDurable),
// the fresh mode's create the start its selection record names
// (ensureFreshDurable), and NATS refuses a change of deliver policy in place, so
// the drift correction leaves an existing durable's start as it is and the
// durable keeps its cursor.
func applyListenerConsumerPolicy(config *nats.ConsumerConfig) {
	config.FilterSubject = consumerFilterAll
	config.FilterSubjects = nil
	config.AckPolicy = nats.AckExplicitPolicy
	config.AckWait = listenerConsumerAckWait()
	config.MaxAckPending = consumerMaxAckPending
	config.MaxDeliver = consumerMaxDeliver
	config.InactiveThreshold = consumerInactiveThreshold
}

// consumerFilterAll is the durable's filter: every subject, which is every message the stream
// stores. It is a filter rather than none because nats-server 2.10 (2.10.29 measured) accepts an
// update that clears a push durable's filter and then delivers nothing published after it, and
// every durable an earlier listener created carries a filter (its build's stream subjects); an
// update to the full wildcard delivers everything. The durable keeps a filter whatever the server
// runs: the full wildcard costs nothing on a server that takes an empty one, and one durable is
// shared by pods of different builds.
const consumerFilterAll = ">"

// errListenerDurableRefused marks a durable the listener will not receive from however often it is
// asked: no retry can succeed, so the listener exits.
var errListenerDurableRefused = errors.New("listener durable refused")

// durableRefusedLine is the line a listener logs when it refuses its durable, at the check after
// the NATS connect and when the lease holder reads the durable. The deployed durable-refusal metric
// filter matches it exactly (defined in the deployment repository's listener infrastructure), so
// both sites use this constant.
const durableRefusedLine = "subscribe refused, shutting down"

// listenerDurableRefusal refuses an existing durable carrying a setting the listener's consumer
// policy fixes and NATS cannot change in place, so the drift correction could never apply it:
//   - An idle heartbeat. The bus logs nats.ErrConsumerNotActive at WARN because only KV watchers'
//     ordered consumers report it, and only while disconnected; a heartbeat here would make a
//     stalled durable report that same WARN.
//   - An ack policy other than explicit. The delivery handler acks each message or NAKs it for a
//     delayed retry, one at a time; under ack all, a later message's ack would also ack an earlier
//     one still waiting for its retry.
//
// Recreating the durable would drop its cursor, so the listener leaves it to an operator, and the
// refusal names every such setting the durable carries. It says what a delete costs, since the
// listener recreates a deleted durable at deliver policy new, and how to recreate it at its cursor.
func listenerDurableRefusal(consumer string, config nats.ConsumerConfig) error {
	var settings []string
	if config.Heartbeat != 0 {
		settings = append(settings, fmt.Sprintf("an idle heartbeat of %s", config.Heartbeat))
	}
	if config.AckPolicy != nats.AckExplicitPolicy {
		settings = append(settings, fmt.Sprintf("ack policy %s", config.AckPolicy))
	}
	if len(settings) == 0 {
		return nil
	}
	without := "that setting"
	if len(settings) > 1 {
		without = "those settings"
	}
	return fmt.Errorf("%w: durable consumer %s has %s, which the listener's consumer policy forbids and NATS cannot change in place; "+
		"deleting it lets the listener recreate it at deliver policy new, which skips every message stored before the create, "+
		"including any the old durable had not acked, so to keep its cursor recreate it from its own config without %s, "+
		"at deliver policy by_start_sequence with opt_start_seq one past its ack_floor.stream_seq (packages/envoy/deploy/README.md, Recreating a listener's durable)",
		errListenerDurableRefused, consumer, strings.Join(settings, " and "), without)
}

// listenerDurable reads the machine's durable under ctx (durableInfo: the current of its record in
// the fresh naming mode). It returns a nil info when there is none, listenerDurableRefusal's error
// when the listener's policy cannot use the one there is, and the lookup's error when NATS cannot
// say: in the fixed mode bus.ErrReconnecting while nats.go reconnects the connection, since the
// read goes through the client's JetStream context, which waits for nothing and names that refusal
// itself (bus.Client.JS), in the fresh mode a refused or missing selection state too, and ctx's
// error once ctx has ended.
func listenerDurable(ctx context.Context, client *bus.Client, consumer string) (*nats.ConsumerInfo, error) {
	info, err := durableInfo(ctx, client, consumer)
	if errors.Is(err, nats.ErrConsumerNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := listenerDurableRefusal(info.Name, info.Config); err != nil {
		return nil, err
	}
	return info, nil
}

// durableReach is how far one attempt on the listener's durable goes (attemptListenerDurable).
type durableReach int

const (
	// durableRead reads the durable, creating it when it is missing.
	durableRead durableReach = iota
	// durableReceivable also writes the durable to the consumer policy and asks the client's
	// marker gate (bus.Client.MarkerUnread), so a client whose gate is shut subscribes to no
	// durable the cutover may have replaced: what a term subscribes to.
	durableReceivable
)

// attemptListenerDurable makes one attempt on the durable as far as reach goes, in the one order
// every caller takes: the read (listenerDurable), the create or the policy correction
// (correctListenerDurable), in either naming mode, then the marker gate. It returns the durable as
// the server then holds it, or the step that failed beside its error. Every request runs under
// ctx and goes through the client's JetStream context, which waits for no connection, so one made
// while nats.go reconnects fails at once as bus.ErrReconnecting (bus.Client.JS), and the caller
// tries again. Only a receiving term makes an attempt: the lease holder's, or the term of a
// listener that runs without the lease bucket's grant. A standby neither creates nor updates the
// durable.
func attemptListenerDurable(ctx context.Context, client *bus.Client, consumer string, reach durableReach) (*nats.ConsumerInfo, string, error) {
	info, err := listenerDurable(ctx, client, consumer)
	if err != nil {
		return nil, "read", err
	}
	if reach == durableReceivable || info == nil {
		step := "correct the policy of"
		if info == nil {
			step = "create"
		}
		if info, err = correctListenerDurable(ctx, client, consumer, info); err != nil {
			return nil, step, err
		}
	}
	if reach == durableReceivable {
		if err := client.MarkerUnread(); err != nil {
			return nil, "subscribe to", err
		}
	}
	return info, "", nil
}

// ensureListenerDurable preserves the durable consumer so restarts resume from the last ACKed
// message instead of skipping pending work, and returns it as the server holds it, for a subscribe
// to its deliver subject (attemptListenerDurable's durableReceivable): a term's resubscribe makes
// it, and tries again when it fails.
func ensureListenerDurable(ctx context.Context, client *bus.Client, consumer string) (*nats.ConsumerInfo, error) {
	info, _, err := attemptListenerDurable(ctx, client, consumer, durableReceivable)
	return info, err
}

// correctListenerDurable writes the durable listenerDurable read as info to the consumer policy and
// returns it as the server then holds it. A durable that is not there (info nil) is created
// server-side; one that is there is updated in place when it has drifted, which also stamps
// consumerInactiveThreshold onto durables created before the threshold existed, and is returned
// as it is otherwise, so the receiver's probe corrects through it with no write while nothing
// drifted. Every request runs under ctx.
//
// In the fixed naming mode the create names the durable consumer, at a random deliver inbox
// (listenerDurableConfig), and the drift is from the policy (applyListenerConsumerPolicy). A client
// whose marker gate is shut (bus.Client.GateOnMarker) writes nothing: each write first answers
// bus.ErrMarkerUnread until a read of the cutover marker on its connection says the store is not
// converted, so no reconnect creates again a durable the cutover replaced.
//
// In the fresh naming mode (correctFreshDurable) the create goes through the durable's selection
// record (ensureFreshDurable), and the drift is from the whole configuration the durable's create
// gives, judged as ensureFreshDurable judges a current it selected (correctFreshCurrent).
//
// The consumer is always created server-side, never by js.Subscribe: the client library deletes
// a consumer it created itself on Unsubscribe()/Drain(), which would silently reset the cursor.
func correctListenerDurable(ctx context.Context, client *bus.Client, consumer string, info *nats.ConsumerInfo) (*nats.ConsumerInfo, error) {
	if client.ConsumerNames() == consumernames.ModeFresh {
		return correctFreshDurable(ctx, client, consumer, info)
	}
	if info == nil {
		// The durable starts at deliver policy new. A create happens only for a machine id with
		// no durable, or for one whose durable was deleted, so every message stored before it is
		// one this listener never held. Deliver-new needs no clock, where a start time would
		// compare this listener's clock with the server's, and a create during a resubscribe
		// replays nothing either. What it gives up: a message stored between this process's start
		// and the create is not seen by this new durable; the session's own consumer still
		// delivers the message, and the other listeners' durables still decide its wake. On a
		// resubscribe that recreates a deleted durable, a message stored between the deletion and
		// the create is missed too, and where this listener holds the session's interest row the
		// other listeners acknowledge it with no wake, so that wake is not reported; this is
		// accepted, since the gap is one probe interval and the event is rare. A durable that is
		// there keeps its own deliver policy and cursor: the drift correction below writes none.
		config := listenerDurableConfig(client, consumer)
		config.DeliverPolicy = nats.DeliverNewPolicy
		if err := client.MarkerUnread(); err != nil {
			return nil, err
		}
		return client.JS().AddConsumer(bus.Stream, &config, nats.Context(ctx))
	}
	// Only a field the policy writes can differ: the copy shares every other one, the server-set
	// metadata included, and listenerDurable has already refused any ack policy but explicit.
	corrected := info.Config
	applyListenerConsumerPolicy(&corrected)
	if reflect.DeepEqual(corrected, info.Config) {
		return info, nil
	}
	if err := client.MarkerUnread(); err != nil {
		return nil, err
	}
	return client.JS().UpdateConsumer(bus.Stream, &corrected, nats.Context(ctx))
}

// listenerDurableConfig is the configuration the listener creates its durable named name with, in
// either naming mode: the canonical policy (applyListenerConsumerPolicy), delivering to a random
// inbox. The deliver subject is a random inbox, not a derivable name: on a shared NATS account a
// predictable subject would let any client hold interest on it, shadow-reading deliveries. It is
// client's connection's own inbox, under the connection's inbox prefix, which an edge listener's
// grant subscribes in place of every reply inbox. Each mode's create adds its start, and the fresh
// mode its metadata (durableCreateConfig).
func listenerDurableConfig(client *bus.Client, name string) nats.ConsumerConfig {
	config := nats.ConsumerConfig{Durable: name, DeliverSubject: client.Connection().NewInbox()}
	applyListenerConsumerPolicy(&config)
	return config
}

// errDurableUnbound marks a durable consumer that exists but does not deliver to the lease
// holder's subscription: the holder's /healthz quotes it as "durable consumer unavailable: not
// bound to this listener's subscription", and the self-health monitor treats it as terminal, so
// its rebuild subscribes again (durableReceiver.resubscribe). A standby has no subscription and
// never reports it.
var errDurableUnbound = errors.New("not bound to this listener's subscription")

// durableProbeConfirm is how long the holder's durable probe waits before its confirming read.
const durableProbeConfirm = 250 * time.Millisecond

// durableVerdict is what the durable's handler does with a stored message before it decodes it
// (durableNeedsDelivery).
type durableVerdict uint8

const (
	// durableDeliver: the message goes to the delivery paths, which decide it by its envelope.
	durableDeliver durableVerdict = iota
	// durableAcknowledge: no session of this machine needs this listener's delivery, and the
	// message is acknowledged unread, counting one skipped delivery for each session that takes
	// it another way.
	durableAcknowledge
	// durableHoldForConsumer: the message is a copy on a session's agent subject that the
	// session's own consumer holds, which this listener holds in the stream until that consumer
	// takes it (consumer_hold.go, decideConsumerCopy). It is decoded, since the wake a copy the
	// consumer did not take reports is keyed on the envelope, and decided before any delivery
	// path sees it.
	durableHoldForConsumer
)

// durableNeedsDelivery reports what the durable's handler does with the stored message on
// subject, stored at stream sequence storedSeq and, where heldForConsumer, held by this listener
// for a session's consumer, read from the subject alone, and how many sessions of this machine
// take an acknowledged message another way. A record on a lane of the listener's own
// (bus.ListenerOwnLaneOf: the kept lane, the resume lane, the takeover lane) is acknowledged and
// counts nothing. A kept copy carries the role topic its sender published it on, so a listener
// that delivered it from the durable would arbitrate that role message again on every pod of
// every machine, where the copy is the role's next holder's alone and the kept lane's drain hands
// it over (role_keep.go); a drain cursor, a resume record and a takeover record are no envelope at
// all, which the decode path would log at ERROR. The durable takes every subject the stream
// stores (consumerFilterAll), so this is what keeps those lanes out of delivery, rather than a
// filter no build-independent durable can carry, and any interest row that matches one of them,
// an earlier build's wildcard among them, changes nothing. A role lane's subject is always
// delivered. A session's agent subject is decided by agentSubjectNeedsDelivery: held for the
// session's consumer, acknowledged as another listener's, or delivered. Any other subject is
// delivered when it matches
// a topic of an interest of this machine (the registry's subject index) whose session's consumer
// does not hold it (session.SessionEntry.ConsumerHoldsStored; a message stored below a consumer's
// start is in no consumer, and fanoutDelivery in cmd/listener/delivery.go decides it); with none,
// the fan-out would deliver it to nobody and report nothing. On a listener that is not an edge, a
// subject is also delivered when a stopped row (store.Registry.AnyStopped), or an interest of this
// machine
// whose session is gone, follows it and is owed a wake (followedWakeOwed). The fan-out reports
// that wake (reportFollowedWakes). A subject that reaches a private subject for that follower
// or whose wake is already stored for the interval needs no decode for that wake. An interest
// that matches subject only through a topic its session's consumer filter leaves out is no
// recipient at all, an earlier build's row,
// and is skipped with its WARN line (skipLeftOutInterest): were it read as a consumer that holds
// the message, the message would be acknowledged here, before the fan-out could see it, with no
// word.
//
// A followed topic whose every interested session's consumer holds it is acknowledged here, not
// held: one such message is left to as many consumers as follow the topic, so the read that
// decides a hold would be one consumer read per follower per message, where an agent subject's
// is one. The wake such a message owes a session whose process ended is the followed-topic wake,
// which the fan-out reports for a stopped or gone follower (reportFollowedWakes), and which this
// release leaves as it was.
func durableNeedsDelivery(cfg listenerDeliveryHandlerConfig, subject string, storedSeq uint64, heldForConsumer bool) (durableVerdict, int) {
	if bus.ListenerOwnLaneOf(subject) != "" || bus.IsReaderOwnLane(subject) {
		return durableAcknowledge, 0
	}
	if strings.HasPrefix(subject, contracts.RoleTopicPrefix) {
		return durableDeliver, 0
	}
	if strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		return agentSubjectNeedsDelivery(cfg, agentSubjectSession(subject), storedSeq, heldForConsumer)
	}
	var interval time.Time
	var overlapsPrivate bool
	wakeOwed := func(sessionID string) bool {
		if interval.IsZero() {
			interval = cfg.now().Truncate(followedWakeInterval)
			overlapsPrivate = bus.OverlapsPrivateStreamSubject(subject)
		}
		key := followedWakeKey{session: sessionID, subject: subject}
		return followedWakeOwed(cfg, interval, key, overlapsPrivate)
	}
	if cfg.edge == nil && cfg.registry.AnyStopped(subject, wakeOwed) {
		return durableDeliver, 0
	}
	skipped := 0
	for _, interest := range cfg.registry.Match(cfg.machineID, subject) {
		if cfg.edge == nil {
			if _, state := cfg.sessions.Lookup(interest.SessionID); state == session.Gone && wakeOwed(interest.SessionID) {
				return durableDeliver, 0
			}
		}
		if skipLeftOutInterest(cfg.logger, interest, subject) {
			continue
		}
		entry, err := cfg.sessions.Get(interest.SessionID)
		if err != nil || !entry.ConsumerHoldsStored(storedSeq) {
			return durableDeliver, 0
		}
		skipped++
	}
	return durableAcknowledge, skipped
}

// agentSubjectNeedsDelivery is durableNeedsDelivery for sessionID's agent subject. Every message
// on it is the session's own consumer's to deliver, so this listener delivers none of them; what
// it decides is whether that consumer took the copy.
//
// A copy whose session has a cached record that is not past the gone horizon, and whose consumer
// that record says holds the copy (session.SessionEntry.ConsumerHoldsStored), is held for that
// consumer (consumer_hold.go): before this release it was acknowledged here, counting one skipped
// delivery, which lost the wake of a session whose process had ended while its record still stood.
// The skip is counted when the hold's own decision acknowledges it. It is held only by the
// listener the session's cached interest row names, or by each listener where the row names none
// or none is cached, as agentSubjectDelivery decides a session with no record: every listener's
// durable reads every copy, and one hold per copy is the owner's. A copy whose row names another
// listener, and one whose record names no consumer delivery or a consumer that starts past it, is
// acknowledged as before, counting that skip: the owner holds the first, and no consumer of this
// session holds the second, which the consumer its next registration starts delivers. A listener
// that may not read session consumers (readsSessionConsumers) holds nothing and acknowledges every
// such copy here, as before: an edge listener, which may not report the wake a hold decides, and
// the listener beside envoy-dispatch, whose user may not read the consumer a hold is decided on
// (decideConsumerCopy). A shared listener whose cached row names the edge
// holds none of that edge's sessions' copies either, as a session whose row the edge holds gets
// no wake from any listener on the gone path (reportNoRecordWake).
//
// A copy this listener already held for the consumer is held again - that is, decoded and decided
// on a read of the consumer (decideConsumerCopy) - whatever its record and its row say now: the
// record may have gone during the hold, and a copy the consumer took before the session went owes
// no wake. Neither the record nor the row is read first, so no delete that landed during the hold
// can turn that decision into a silent acknowledgement.
//
// Every other copy is acknowledged with no count when the cached interest row names another
// listener, which decides it itself (session.AgentOwnedElsewhere), and delivered otherwise, to
// agentSubjectDelivery, which reads the session bucket itself, since this cache trails it.
func agentSubjectNeedsDelivery(cfg listenerDeliveryHandlerConfig, sessionID string, storedSeq uint64, heldForConsumer bool) (durableVerdict, int) {
	if heldForConsumer {
		return durableHoldForConsumer, 0
	}
	interest, cached := cfg.registry.CachedInterest(sessionID)
	ours := !cached || interest.MachineID == "" || interest.MachineID == cfg.machineID
	if entry, state := cfg.sessions.Lookup(sessionID); notGone(state) {
		if ours && entry.ConsumerHoldsStored(storedSeq) && readsSessionConsumers(cfg) {
			return durableHoldForConsumer, 0
		}
		return durableAcknowledge, 1
	}
	if ours {
		return durableDeliver, 0
	}
	return durableAcknowledge, 0
}

// agentSubjectSession is the session an agent subject names, in either form: the session alone
// (notifications.agent.<session>) or under a project (notifications.agent.<PROJECT or _>.<session>),
// read through the new form's old twin (contracts.LegacyTwin). A reader that cut the prefix off the
// new form would look up a session named <PROJECT>.<session>, which none is.
func agentSubjectSession(subject string) string {
	if twin, ok := contracts.LegacyTwin(subject); ok {
		subject = twin
	}
	return strings.TrimPrefix(subject, contracts.AgentTopicPrefix)
}
