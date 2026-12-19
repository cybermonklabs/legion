package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
)

// Canonical policy for the listener's durable consumer. DeliverSubject is
// deliberately not part of the policy: it is fixed at creation and preserved
// for the consumer's lifetime (nats.Bind attaches to whatever subject the
// server has persisted).
//
// consumerInactiveThreshold lets the server delete a machine's durable
// consumer once its listener has been gone this long. The notification
// stream only retains 72h of messages, so a consumer inactive longer than
// that has already lost data and its durability protects nothing; without
// a threshold, every decommissioned machine leaves a consumer behind
// forever, silently accumulating pending state.
const (
	consumerAckWait           = 60 * time.Second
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

// consumerMaxDeliverBuild is a test build's delivery limit of the listener's durable, as
// strconv.Atoi reads it, which l-v-acks (cmd/dispatch's TestEachAcknowledgementIsCountedWhereItIsSent)
// sets with -ldflags "-X main.consumerMaxDeliverBuild=3", so a message whose every delivery the
// listener answers with a NAK reaches the last delivery the limit allows within seconds. It is
// empty in every other build, whose durables take consumerMaxDeliver.
var consumerMaxDeliverBuild string

// listenerConsumerMaxDeliver is the MaxDeliver of the listener's durable: consumerMaxDeliverBuild
// when a build set it, and consumerMaxDeliver otherwise. The create and drift-correction paths
// stamp it (applyListenerConsumerPolicy), and a delivery's answer reads it to tell the last
// delivery the limit allows (deliveryMessage.lastDelivery). A build that set it to anything but a
// positive count is a broken build, and stops.
func listenerConsumerMaxDeliver() int {
	if consumerMaxDeliverBuild == "" {
		return consumerMaxDeliver
	}
	limit, err := strconv.Atoi(consumerMaxDeliverBuild)
	if err != nil || limit <= 0 {
		panic("main.consumerMaxDeliverBuild is " + strconv.Quote(consumerMaxDeliverBuild) + ", which is no positive count")
	}
	return limit
}

// applyListenerConsumerPolicy stamps the canonical consumer policy onto
// config. Shared by the create and drift-correction paths so the policy has
// exactly one definition: the drift correction applies it to a copy of the
// durable's config and updates the durable when the copy differs. The policy
// has no idle heartbeat: the create path sets none, so a durable the listener
// creates has none. listenerDurableRefusal refuses an existing durable whose
// heartbeat or ack policy differs, since NATS cannot change either in place.
// The policy sets no deliver policy, start sequence or start time: the fixed
// mode's create sets deliver-new itself (ensureFixedDurable), the fresh mode's
// create the start its selection record names (ensureFreshDurable), and NATS
// refuses a change of deliver policy in place, so the drift correction leaves
// an existing durable's start as it is and the durable keeps its cursor.
func applyListenerConsumerPolicy(config *nats.ConsumerConfig, subjects []string) {
	config.FilterSubject = ""
	config.FilterSubjects = subjects
	config.AckPolicy = nats.AckExplicitPolicy
	config.AckWait = listenerConsumerAckWait()
	config.MaxAckPending = consumerMaxAckPending
	config.MaxDeliver = listenerConsumerMaxDeliver()
	config.InactiveThreshold = consumerInactiveThreshold
}

// errListenerDurableRefused marks a durable startListenerSubscription will not bind however often
// it is asked: no retry can succeed, so the listener's startup exits at once.
var errListenerDurableRefused = errors.New("listener durable refused")

// durableRefused reports whether err ends a start's durable at once, as no retry can get past it:
// the listener's own refusal of the durable (errListenerDurableRefused), or the server's refusal of
// a request of the durable's read, create or update under the connection's grant
// (bus.ErrPublishDenied), which the server gives again however often the request is sent.
func durableRefused(err error) bool {
	return errors.Is(err, errListenerDurableRefused) || errors.Is(err, bus.ErrPublishDenied)
}

// durableRefusedLine is the line a start logs when its durable is refused (durableRefused), at the
// check after the NATS connect and at the bind, with the refusal as its error. The deployed
// durable-refusal metric filter matches it exactly (defined in the deployment repository's listener
// infrastructure), so both sites use this constant.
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

// listenerDurable reads the machine's durable (durableInfoWithTime: the current of its record in
// the fresh naming mode), within ctx. It returns a nil info when there is none,
// listenerDurableRefusal's error when the listener's policy cannot use the one there is, and the
// lookup's error when NATS cannot say: in the fixed mode bus.ErrReconnecting while nats.go
// reconnects the connection, since the read goes through a JetStream context of the client's that
// waits for nothing and names that refusal itself (bus.Client.ConsumerInfoWithTime, built as
// bus.Client.JS is), and ctx's error once ctx has ended. It keeps the time the server wrote on the
// CONSUMER.INFO answer of the physical durable it read: acquisition, the acquisition of the binding
// the read is an attempt of (nil for a read that is none), takes the read (bindAcquisition.read),
// the one that finds another process holding the binding as its evidence. A not-found answer
// carries no time, so for an acquisition the read then reads the server's time from a stream info
// answer (bus.Client.StreamInfoTime) and the acquisition takes that
// (bindAcquisition.readMissing); that read's error is the attempt's, retried as a lookup's is, and
// no local time stands in for it.
func listenerDurable(ctx context.Context, client *bus.Client, consumer string, acquisition *bindAcquisition) (*nats.ConsumerInfo, error) {
	info, at, err := durableInfoWithTime(ctx, client, consumer)
	if errors.Is(err, nats.ErrConsumerNotFound) {
		if acquisition != nil {
			at, err := client.StreamInfoTime(bus.Stream)
			if err != nil {
				return nil, err
			}
			acquisition.readMissing(at)
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := listenerDurableRefusal(info.Name, info.Config); err != nil {
		return nil, err
	}
	acquisition.read(info, at, client.SubSubject())
	return info, nil
}

// startListenerSubscription preserves the durable consumer so restarts resume
// from the last ACKed non-role message instead of skipping pending work.
//
// The consumer is always created server-side and then bound, never created by
// js.Subscribe: the client library deletes consumers it created itself on
// Unsubscribe()/Drain(), and both the bus reconnect recovery and the SIGTERM
// drain paths trigger exactly that — silently resetting the durable cursor.
// The config drift-correction also stamps consumerInactiveThreshold onto
// consumers created before the threshold existed.
//
// In the fresh consumer naming mode the durable is created and corrected through its selection
// record (ensureFreshDurable), and the physical name it names is bound. In the fixed mode a client
// whose marker gate is shut (bus.Client.GateOnMarker) creates, corrects and binds nothing:
// bus.ErrMarkerUnread until a read of the cutover marker on its connection says the store is not
// converted.
//
// Its requests through the client's JetStream context wait for no connection, so one made while
// nats.go reconnects fails at once as bus.ErrReconnecting (bus.Client.JS), and the bind or the
// rebuild that called it tries again. acquisition is the acquisition of the binding this attempt
// belongs to, whose evidence its read of the durable gives, in either mode (ensureFixedDurable,
// ensureFreshDurable); nil keeps none. ctx bounds the requests it makes itself, the durable's
// check, create and correction, and once ctx has ended it starts no bind: a start's bind passes
// the listener's stop, so a signal ends them rather than their own 10 s. The bind's own lookup of
// the durable takes no context (nats.go v1.55.0 js.go, subscribe), which is why
// startListenerSubscriptionWithin stops waiting for an attempt at the stop.
func startListenerSubscription(ctx context.Context, client *bus.Client, consumer string, handler nats.MsgHandler, acquisition *bindAcquisition) (*nats.Subscription, error) {
	subjects := bus.StreamSubjects()
	if client.ConsumerNames() == consumernames.ModeFresh {
		physical, err := ensureFreshDurable(ctx, client, consumer, subjects, acquisition)
		if err != nil {
			return nil, err
		}
		consumer = physical
	} else if err := ensureFixedDurable(ctx, client, consumer, subjects, acquisition); err != nil {
		return nil, err
	} else if err := client.MarkerUnread(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return client.Subscribe(
		"",
		handler,
		nats.Bind(bus.Stream, consumer),
		nats.ManualAck(),
	)
}

// startListenerSubscriptionWithin waits for the bind only while ctx is live. Its own requests
// take ctx, but nats.go's lookup inside Subscribe does not. A bind still in flight when ctx ends
// is left to the client's drain; the buffered result lets the attempt finish without a receiver.
// acquisition is the bind's read of the durable (startListenerSubscription, listenerDurable).
func startListenerSubscriptionWithin(ctx context.Context, client *bus.Client, consumer string, handler nats.MsgHandler, acquisition *bindAcquisition) error {
	attempt := make(chan error, 1)
	go func() {
		_, err := startListenerSubscription(ctx, client, consumer, handler, acquisition)
		attempt <- err
	}()
	var err error
	select {
	case err = <-attempt:
	case <-ctx.Done():
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	return err
}

// ensureFixedDurable is startListenerSubscription's create in the fixed naming mode: the durable
// named consumer, created or its policy corrected in place (correctListenerDurable), each request
// within ctx. Each write first asks the client's marker gate (bus.Client.MarkerUnread), so a shut
// gate creates and corrects nothing. Its read of the durable is acquisition's (listenerDurable).
func ensureFixedDurable(ctx context.Context, client *bus.Client, consumer string, subjects []string, acquisition *bindAcquisition) error {
	info, err := listenerDurable(ctx, client, consumer, acquisition)
	switch {
	case err != nil:
		return err
	case info == nil:
		// The durable starts at deliver policy new. A create happens only for a machine id with
		// no durable, or for one whose durable was deleted, so every message stored before it is
		// one this listener never held. Deliver-new needs no clock, where a start time would
		// compare this listener's clock with the server's, and a create during a rebuild replays
		// nothing either. What it gives up: a message stored between this process's start and the
		// create is not seen by this new durable; the session's own consumer still delivers the
		// message, and the other listeners' durables still decide its wake. On a self-health
		// rebuild that recreates a deleted durable, a message stored between the deletion and the
		// create is missed too, and where this listener holds the session's interest row the other
		// listeners acknowledge it with no wake, so that wake is not reported; this is accepted,
		// since the gap is one probe interval and the event is rare.
		config := listenerDurableConfig(client, consumer, subjects)
		config.DeliverPolicy = nats.DeliverNewPolicy
		if err := client.MarkerUnread(); err != nil {
			return err
		}
		_, err := client.JS().AddConsumer(bus.Stream, &config, nats.Context(ctx))
		return err
	}
	return correctListenerDurable(ctx, client, info, subjects)
}

// listenerDurableConfig is the configuration the listener creates its durable named name with, in
// either naming mode: the canonical policy on subjects (applyListenerConsumerPolicy), delivering to
// a random inbox. The deliver subject is a random inbox, not a derivable name: on a shared NATS
// account a predictable subject would let any client hold interest on it, shadow-reading deliveries
// and making the consumer look push-bound so the listener could never attach. It is client's
// connection's own inbox, under the connection's inbox prefix, which an edge listener's grant
// subscribes in place of every reply inbox. The fresh mode adds its start and metadata.
func listenerDurableConfig(client *bus.Client, name string, subjects []string) nats.ConsumerConfig {
	config := nats.ConsumerConfig{Durable: name, DeliverSubject: client.Connection().NewInbox()}
	applyListenerConsumerPolicy(&config, subjects)
	return config
}

// correctListenerDurable brings the durable info describes to the canonical policy on subjects, in
// place, in the fixed naming mode (the fresh mode writes its create's whole configuration instead,
// ensureFreshDurable), its update within ctx: a setting NATS cannot change in place is refused
// (listenerDurableRefusal), and any other drift is updated once the client's marker gate admits it
// (a client with no gate always does). Only a field the policy writes can differ: the copy shares
// every other one, the server-set metadata included.
func correctListenerDurable(ctx context.Context, client *bus.Client, info *nats.ConsumerInfo, subjects []string) error {
	if err := listenerDurableRefusal(info.Name, info.Config); err != nil {
		return err
	}
	corrected := info.Config
	applyListenerConsumerPolicy(&corrected, subjects)
	if reflect.DeepEqual(corrected, info.Config) {
		return nil
	}
	if err := client.MarkerUnread(); err != nil {
		return err
	}
	_, err := client.JS().UpdateConsumer(bus.Stream, &corrected, nats.Context(ctx))
	return err
}

// errListenerDurableBindExhausted marks a bind still refused at its deadline: something other than
// a rolling deploy's old task holds the durable, or JetStream keeps failing the lookup, so the start
// ends and the runtime starts the listener again on a fresh connection.
var errListenerDurableBindExhausted = errors.New("listener durable bind exhausted")

// During a rolling deploy the durable's push binding is the old task's until that task stops, which
// takes its deregistration from the load balancer and its own shutdown: 35 to 71 s in production.
// The bind is polled every durableBindInterval, so it lands within one interval of the old task's
// exit, and given up at durableBindDeadline, the 135 s the backoff it replaced took to exhaust, so
// the subscribe-exhausted page and the runtime's relaunch come no later than they did.
const (
	durableBindInterval = 2 * time.Second
	durableBindDeadline = 135 * time.Second
	durableBindLogEvery = 30 * time.Second
)

// durableBindIntervalBuild is a test build's startup bind interval, as time.ParseDuration reads
// it, which a test that runs the listener's binary sets with -ldflags
// "-X main.durableBindIntervalBuild=100ms" (promptListenerBinary), so a bind refused at the start
// is tried again within that interval rather than 2 s. It is empty in every other build. The
// self-health rebind keeps its own pair (durableRebindInterval, durableRebindDeadline).
var durableBindIntervalBuild string

// listenerDurableBindInterval is durableBindIntervalBuild when a build set it, and
// durableBindInterval otherwise. A build that set it to no positive duration stops at package init.
var listenerDurableBindInterval = listenerBuildDuration("durableBindIntervalBuild", durableBindIntervalBuild, durableBindInterval)

// durableBind is how many attempts a bind took and how long it waited, read on its clock.
type durableBind struct {
	attempts int
	waited   time.Duration
}

// bindListenerDurable binds consumer through startListenerSubscription every interval until it
// binds, the bus's auto-resubscribe after a reconnect binds it, the durable is refused
// (errListenerDurableRefused, returned as is), the connection's grant refuses a request of the
// bind (bus.ErrPublishDenied, returned as is: the grant refuses it again however often it is
// sent, so waiting out deadline would only delay the start's end), deadline passes
// (errListenerDurableBindExhausted, wrapping the last failure), or ctx ends (ctx.Err()). ctx's end
// ends it at once, an attempt under way included: the attempt's own requests take ctx, and the
// bind's lookup of the durable, which takes no context (startListenerSubscription), is left to the
// bus, whose drain takes a bind still in flight (bus.Client.Drain); an attempt ctx ended is not
// logged as a failure. It logs the first failure and then one every durableBindLogEvery, and the
// bind itself. A failure the selection bucket's sentinel causes in the fresh mode (sentinelRefusal:
// absent, another family, malformed) is logged once more each time its reason changes, naming the
// bucket, the key and the reason, and its end once the sentinel stops refusing. Its retry waits,
// its deadline and its record of how long it waited (durableBind.waited) run on clk: the real clock
// in main.go, and a clocktest.Fake a test moves past each wait rather than waiting it out.
//
// Every attempt belongs to acquisition, whose first read that found another process holding the
// binding stands through them all, and a bind, by an attempt or by the auto-resubscribe, publishes
// the acquisition's evidence and writes its bind record (bindAcquisition.bound) before it returns,
// so before its caller calls setOwned(true). A nil acquisition keeps none.
func bindListenerDurable(ctx context.Context, clk clock.Clock, client *bus.Client, consumer string, handler nats.MsgHandler, logger *logging.Logger, interval, deadline time.Duration, acquisition *bindAcquisition) (durableBind, error) {
	start := clk.Now()
	var bind durableBind
	var sentinel string
	sentinelChanged := func(err error) {
		reason, _ := sentinelRefusal(err)
		if reason == sentinel {
			return
		}
		if reason == "" {
			logger.Info("the selection bucket's sentinel no longer refuses the listener's durable",
				slog.String("bucket", consumernames.SessionBucket), slog.String("key", consumernames.SentinelKey), slog.String("was", sentinel))
		} else {
			logger.Error("the listener's durable waits on the selection bucket's sentinel",
				slog.String("bucket", consumernames.SessionBucket), slog.String("key", consumernames.SentinelKey),
				slog.String("reason", reason), slog.String("error", err.Error()))
		}
		sentinel = reason
	}
	bound := func(autoResubscribe bool) (durableBind, error) {
		acquisition.bound(client.SubSubject())
		sentinelChanged(nil)
		logger.Info("durable bound",
			slog.Int("attempts", bind.attempts),
			slog.Int64("waited_ms", bind.waited.Milliseconds()),
			slog.Bool("auto_resubscribe", autoResubscribe),
		)
		return bind, nil
	}
	var logged time.Time
	for {
		if err := ctx.Err(); err != nil {
			bind.waited = clk.Now().Sub(start)
			return bind, err
		}
		bind.attempts++
		err := startListenerSubscriptionWithin(ctx, client, consumer, handler, acquisition)
		bind.waited = clk.Now().Sub(start)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return bind, ctxErr
		}
		if err == nil {
			return bound(false)
		}
		sentinelChanged(err)
		if durableRefused(err) {
			return bind, err
		}
		if bind.waited >= deadline {
			return bind, fmt.Errorf("%w after %d attempts in %s: %w", errListenerDurableBindExhausted, bind.attempts, bind.waited.Round(time.Millisecond), err)
		}
		wait := min(interval, deadline-bind.waited)
		if logged.IsZero() || clk.Now().Sub(logged) >= durableBindLogEvery {
			logged = clk.Now()
			logger.Warn("subscribe failed, retrying",
				slog.String("error", err.Error()),
				slog.Int("attempt", bind.attempts),
				slog.String("retry_in", wait.String()),
				slog.String("deadline", deadline.String()),
			)
		}
		if err := clk.Sleep(ctx, wait); err != nil {
			bind.waited = clk.Now().Sub(start)
			return bind, err
		}
		// A reconnect during the wait re-subscribes the subscription the failed attempt registered
		// (bus.Client.workThroughReconnects, off nats.go's callback goroutine and never under a hook run's
		// context), which binds it once the durable is free. Another attempt would replace that
		// handle with a bind racing the server's release of it, which can be refused with "consumer
		// is already bound to a subscription".
		if client.SubOK() {
			bind.waited = clk.Now().Sub(start)
			return bound(true)
		}
	}
}

// errDurableUnbound marks a durable consumer that exists but does not deliver to this listener:
// the health endpoint quotes it as "durable consumer unavailable: not bound to this listener's
// subscription", and the self-health monitor treats it as terminal so the rebuild runs.
var errDurableUnbound = errors.New("not bound to this listener's subscription")

// durableUnbound reports whether consumer info describes a durable that is not delivering to
// client's own subscription. PushBound alone is not enough: it says *some* subscriber is bound,
// not this one. During a rolling deploy two tasks of one machine id bind the same durable by name
// (TestARoleMessageReachesItsHolderOnceAcrossTwoTasksOfOneMachine, cmd/listener/startup_test.go),
// so a durable deleted and recreated server-side and then taken by the replacement reads
// PushBound == true on the task that is receiving nothing at all.
// The deliver subject is what tells the two apart: a recreated durable delivers to a fresh inbox,
// while this listener's subscription still holds the old one.
func durableUnbound(info *nats.ConsumerInfo, client *bus.Client) bool {
	return info == nil || !info.PushBound || info.Config.DeliverSubject != client.SubSubject()
}

// durableProbeConfirm is how long durableProbe waits before its confirming read.
const durableProbeConfirm = 250 * time.Millisecond

// durableProbe is the self-health monitor's durable check. A consumer that is gone is reported as
// nats.ErrConsumerNotFound, and one that exists but delivers elsewhere as errDurableUnbound; both
// are terminal, so the monitor rebuilds. Any other error is deliberately reported as success and
// that is load-bearing: a JetStream deadline or a reconnect gap must not count as a probe failure,
// because the monitor splits its transient and terminal counts on exactly that.
//
// The binding-evidence observer captures generation, subscription and metric-clock time before
// each native read and observes its raw result. It changes no health return or confirming wait;
// neither an unclassified read error nor an interrupted wait is positive binding evidence.
//
// Each read runs under ctx, so the shutdown's cancellation cuts a read the server has not
// answered rather than leaving it to run out. ctx carries no deadline of its own, so nats.go puts
// the JetStream handle's 10 s MaxWait (internal/bus/nats.go:247) under it, and a read stays
// bounded as it was before. A read ctx cuts fails with ctx's own error, context.Canceled or
// context.DeadlineExceeded, which is no ErrConsumerNotFound and so reads as success like any
// other unclassified error.
//
// An unbound read is confirmed by a second read, because one is not enough: the rebuild
// unsubscribes the live handle before it binds (internal/bus/nats.go:341-348), so a single stale
// answer taken during somebody else's rebuild would cost this listener a working subscription, and
// the server's PushBound is one round trip old anyway. A confirming read that fails, or that reads
// bound, returns whatever the rules above return for it. ctx ending during the confirming wait
// reports success too: the unbound read was never confirmed, and an unconfirmed read is no more a
// probe failure than an unclassified error is.
func durableProbe(ctx context.Context, client *bus.Client, consumer string, bindings *bindEvidenceHolder) error {
	for read := range 2 {
		if read > 0 && clock.Real().Sleep(ctx, durableProbeConfirm) != nil {
			return nil
		}
		evidence := bindings.beginMetricRead(client.SubSubject())
		info, err := durableInfo(ctx, client, consumer)
		evidence.settled(info, err, client.SubSubject())
		if err != nil {
			if errors.Is(err, nats.ErrConsumerNotFound) {
				return err
			}
			return nil
		}
		if !durableUnbound(info, client) {
			return nil
		}
	}
	return errDurableUnbound
}

// The rebind pair is deliberately far shorter than the startup pair above. durableBindInterval and
// durableBindDeadline (2 s / 135 s) wait out a rolling deploy's old task holding the durable; these
// run inside the self-health monitor, whose rebuild is synchronous and which shutdownListener waits
// for inside the one 10 s budget it shares with the HTTP stop (main.go:930-950), so a rebind that
// cannot land must give up long before that budget is spent. awaitDurableBound keeps to the
// deadline even against a server that never answers: each read is cut where the deadline falls,
// not at the JetStream handle's 10 s MaxWait (internal/bus/nats.go:247), which would stretch the
// 3 s here to 13 s.
const (
	durableRebindInterval = 250 * time.Millisecond
	durableRebindDeadline = 3 * time.Second
)

// awaitDurableBound waits until the server itself reports consumer delivering to client's own
// subscription, so a rebuild reports success only once the binding exists rather than once the
// subscribe call returned. It returns ctx.Err() when ctx ends first, an error wrapping
// errDurableUnbound, naming how long it waited, once deadline passes, and a read the connection's
// grant refuses (bus.ErrPublishDenied) at once, since no later read gets past it. Each read runs
// under ctx and ends no later than deadline, so neither a cancellation nor the deadline waits on
// a read the server has not answered. Its waits, its deadline and the bound on each read run on
// clk, the real clock in main.go and a clocktest.Fake a test moves.
func awaitDurableBound(ctx context.Context, clk clock.Clock, client *bus.Client, consumer string, interval, deadline time.Duration) error {
	start := clk.Now()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		waited := clk.Now().Sub(start)
		if waited >= deadline {
			return fmt.Errorf("durable %s %w after %s", consumer, errDurableUnbound, waited.Round(time.Millisecond))
		}
		// The read's bound is on clk and shown to nats.go as a deadline it can read: on the real
		// clock it is the read context's own deadline (clock.WithShownTimeout).
		readCtx, cancel := clock.WithShownTimeout(clk, ctx, deadline-waited)
		info, err := durableInfo(readCtx, client, consumer)
		cancel()
		if errors.Is(err, bus.ErrPublishDenied) {
			return fmt.Errorf("read durable %s: %w", consumer, err)
		}
		if err == nil && !durableUnbound(info, client) {
			return nil
		}
		if err := clk.Sleep(ctx, min(interval, deadline-clk.Now().Sub(start))); err != nil {
			return err
		}
	}
}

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
// subject, stored at stream sequence storedSeq and, where heldForConsumer, held by this listener for
// a session's consumer, read from the subject alone, and how many sessions of this machine take an acknowledged
// message another way. A role lane's subject is always delivered. A session's agent subject is
// decided by agentSubjectNeedsDelivery: held for the session's consumer, acknowledged as another
// listener's, or delivered. Any other subject is delivered when it matches a topic of an
// interest of this machine (the registry's subject index) whose session's consumer does not hold
// it (session.SessionEntry.ConsumerHoldsStored; a message stored below a consumer's start is in
// no consumer, and fanoutDelivery in cmd/listener/delivery.go decides it); with none, the fan-out
// would deliver it to nobody and report nothing. On a listener that is not an edge, a subject
// is also delivered when a stopped row (store.Registry.AnyStopped), or an interest of this machine
// whose session is gone, follows it and is owed a wake (followedWakeOwed). The fan-out reports
// that wake (reportFollowedWakes). A subject that reaches a private subject for that follower
// or whose wake is already stored for the interval needs no decode for that wake. An
// interest that matches subject only through a topic its session's consumer filter leaves out is
// no recipient at all, an earlier build's row,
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
