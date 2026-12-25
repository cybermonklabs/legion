package streams

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// recordsStream is the stream of the bucket that records each listener session consumer's name
// and shape (bus.SessionConsumersBucket), which the census reads, after its barrier on the bucket,
// for the session consumers it keeps. The census keeps the stream: it is the hold's own, made by
// the writer hold's create-bucket step, and not of the declared set the build configures.
const recordsStream = "KV_" + bus.SessionConsumersBucket

// retainedTaskStream is a physical stream retained after its active declaration retires. This
// prevents only undeclared-stream deletion: the census still checks settings the server cannot
// turn off, removes server writes it can turn off and reconciles consumers. Retention neither
// creates the stream nor adds it to streams update's declared set.
const retainedTaskStream = "KV_" + legiontasks.Bucket

// contextRecordsStream is the stream of the context source's records, whose readers' positions no
// other store holds, so no census deletes a consumer of it.
const contextRecordsStream = "KV_envoy_context_records"

// CutoverDone is a family's cutover row's state once the writer hold's convert has moved it.
const CutoverDone = "done"

// ConsumerShape is one form of consumer the declared set names, compared by its whole
// configuration and never by name alone: its stream, its name, its filter subjects, where it
// delivers, its deliver group and its ack policy.
type ConsumerShape struct {
	// Stream is the stream the consumer reads.
	Stream string
	// Name is the consumer's durable name. A consumer named Name, or Name~<nuid>, the form
	// the writer hold's convert gives it, takes this shape. Empty for an ordered watcher (Ordered)
	// and for a family (Family).
	Name string
	// Family is a family of durables a grant names by the start of their names: it answers, for a
	// consumer's name, the one filter subject a member of that name has, and false for a name
	// outside the family. A shape's JSON, the form a selection record takes, leaves it out: only the
	// declared set builds a family.
	Family func(name string) (filter string, member bool) `json:"-"`
	// Ordered is a KV watcher's ordered consumer, or an object store reader's, which the server
	// names: unnamed of its own, it acknowledges nothing, delivers to a reply inbox, filters within
	// its bucket's subjects and is removed by the server once it is inactive.
	Ordered bool
	// FilterSubjects are the consumer's filter subjects, in any order.
	FilterSubjects []string
	// AnyFilter is a durable whose filter subjects its creator chooses, which the grant that makes
	// it cannot hold back: the shape takes any, and FilterSubjects is empty. The census judges the OSS
	// Verify runner's by its filters all the same (Census).
	AnyFilter bool
	// Push is a consumer that delivers to a reply inbox its client's connection made for it
	// (nats.Conn.NewInbox): nats.go's own, _INBOX.<nuid>, or <prefix>.<nuid> under one of Inboxes;
	// a consumer with no deliver subject is a pull consumer.
	Push bool
	// Inboxes are the inbox prefixes (nats.CustomInboxPrefix) besides nats.go's own _INBOX under
	// which a Push or Ordered consumer of this shape delivers: an edge listener's connections take
	// its machine's (natsgrant.EdgeInboxPrefix), so its durable and its watchers deliver there.
	Inboxes []string
	// DeliverGroup is a push consumer's deliver group, empty for none.
	DeliverGroup string
	// AckPolicy is the consumer's ack policy.
	AckPolicy nats.AckPolicy
}

// For is the shape s is for a consumer named name, and whether s takes that name: a family's
// member (Family) as that name with its one filter subject, and any other named shape as itself
// when name is its Name or that name's fresh form. An ordered watcher (Ordered) takes no name.
func (s ConsumerShape) For(name string) (ConsumerShape, bool) {
	switch {
	case s.Ordered:
		return ConsumerShape{}, false
	case s.Family != nil:
		filter, member := s.Family(name)
		if !member {
			return ConsumerShape{}, false
		}
		s.Name, s.FilterSubjects = name, []string{filter}
		return s, true
	}
	return s, name == s.Name || freshFormOf(s.Name, name)
}

// ConsumerSet is what a deployment's declared consumers are built from, beyond the code's own
// names: the machine id of each of its listeners, and each Legion daemon's consumers, named
// legion-go-<project>-<kind>.
type ConsumerSet struct {
	ListenerMachineIDs []string
	Daemons            []ConsumerShape
}

// DeclaredConsumers are the consumer shapes the declared set names but the recorded session
// consumers: each listener's durable (bus.ListenerDurable), a push consumer of every notification
// subject the build carries, acknowledged one at a time, delivering under nats.go's _INBOX or, for
// an edge listener, its machine's inbox prefix (natsgrant.EdgeInboxPrefix); Dispatch's three
// durables, in the shape its intakes build them on (bus.DispatchDeliveryConsumer,
// bus.DispatchJobConsumer, bus.DispatchLegionStateConsumer), and the delivery durable also in the
// fallback form its intake creates while its grant refuses the shape's filters, one push consumer
// over bus.DispatchDeliveryFallbackFilter; Dispatch's CI intake's durable (bus.DispatchCIDurable),
// in the shape the intake creates it (bus.DispatchCIDurableConfig), a pull consumer with explicit
// acknowledgement over the CI filters; the durables of Dispatch's CI repair answers, Dispatch's own
// (bus.DispatchCINotificationsDurable) and the webhook listener's (bus.ListenerCIRepairsDurable, by
// bus.ListenerCIRepairsDurableConfig), each a pull consumer with explicit acknowledgement over
// contracts.GithubCIRepairFilter; the merge bot's runner durable
// (bus.DispatchMergeBotRunnerDurable), a pull consumer with explicit acknowledgement under the run
// subject of its deployment's project token, which the census does not know; the OSS Verify
// runner's durable (natsgrant.OSSVFindDurable), a pull consumer with explicit acknowledgement
// under the filters the deployment's Job chooses; the consumer drill's durable
// (natsgrant.ConsumerDrillDurable), a pull consumer with explicit acknowledgement under the
// filters its job chooses; ClickHouse's durable (bus.ClickHouseDurable), in the shape a
// listener's start creates it (bus.ClickHouseDurableConfig), a pull consumer with explicit
// acknowledgement over the build's ClickHouse filters; this build's retention durable
// (bus.RetentionDurable), in the shape a session listener's start creates it
// (bus.RetentionDurableConfig), a pull consumer nothing reads that keeps every message its filters
// cover until the stream's MaxAge once the stream runs interest retention; each proof-frontier
// durable (natsgrant.ProofFrontierProject), a pull consumer with explicit acknowledgement and its
// project's one filter (natsgrant.ProofFrontierFilter); the topology table's declared consumers;
// the intake's two route durables on its
// delivery stream and its body store's readers' ordered consumers (stores.Declared); set's
// daemons'; and on each declared bucket, its watchers' ordered consumers, delivering under _INBOX
// or any listener machine's edge prefix. A push consumer under any of the CI intake, CI repair,
// merge bot runner, OSS Verify, consumer drill, ClickHouse, retention or proof-frontier names is not
// of its shape: a deliver subject is its creator's choosing.
func DeclaredConsumers(set ConsumerSet) []ConsumerShape {
	edges := make([]string, len(set.ListenerMachineIDs))
	for index, machineID := range set.ListenerMachineIDs {
		edges[index] = natsgrant.EdgeInboxPrefix(machineID)
	}
	var shapes []ConsumerShape
	for _, stream := range streamset.Declared(streamset.Settings{}) {
		if stream.Bucket != nil {
			shapes = append(shapes, ConsumerShape{Stream: stream.Name, Ordered: true, Inboxes: edges})
		}
	}
	shapes = append(shapes, ConsumerShape{Stream: recordsStream, Ordered: true, Inboxes: edges})
	for index, machineID := range set.ListenerMachineIDs {
		shapes = append(shapes, ConsumerShape{
			Stream: bus.Stream, Name: bus.ListenerDurable(machineID), FilterSubjects: bus.StreamSubjects(),
			Push: true, Inboxes: edges[index : index+1 : index+1], AckPolicy: nats.AckExplicitPolicy,
		})
	}
	fallback := bus.DispatchDeliveryConsumer()
	fallback.FilterSubject, fallback.FilterSubjects = bus.DispatchDeliveryFallbackFilter, nil
	for _, config := range []nats.ConsumerConfig{bus.DispatchDeliveryConsumer(), fallback, bus.DispatchJobConsumer(), bus.DispatchLegionStateConsumer()} {
		shapes = append(shapes, ConsumerShape{
			Stream: bus.Stream, Name: config.Durable, FilterSubjects: filterSubjects(config),
			Push: true, DeliverGroup: config.DeliverGroup, AckPolicy: config.AckPolicy,
		})
	}
	ci, clickHouse, retention, repairs := bus.DispatchCIDurableConfig(), bus.ClickHouseDurableConfig(), bus.RetentionDurableConfig(), bus.ListenerCIRepairsDurableConfig()
	shapes = append(shapes,
		ConsumerShape{Stream: bus.Stream, Name: ci.Durable, FilterSubjects: filterSubjects(ci), AckPolicy: ci.AckPolicy},
		ConsumerShape{Stream: bus.Stream, Name: bus.DispatchCINotificationsDurable, FilterSubjects: []string{contracts.GithubCIRepairFilter()}, AckPolicy: nats.AckExplicitPolicy},
		ConsumerShape{Stream: bus.Stream, Name: repairs.Durable, FilterSubjects: filterSubjects(repairs), AckPolicy: repairs.AckPolicy},
		ConsumerShape{Stream: bus.Stream, Name: bus.DispatchMergeBotRunnerDurable, AnyFilter: true, AckPolicy: nats.AckExplicitPolicy},
		ConsumerShape{Stream: bus.Stream, Name: natsgrant.OSSVFindDurable, AnyFilter: true, AckPolicy: nats.AckExplicitPolicy},
		ConsumerShape{Stream: bus.Stream, Name: natsgrant.ConsumerDrillDurable, AnyFilter: true, AckPolicy: nats.AckExplicitPolicy},
		ConsumerShape{Stream: bus.Stream, Name: clickHouse.Durable, FilterSubjects: filterSubjects(clickHouse), AckPolicy: clickHouse.AckPolicy},
		ConsumerShape{Stream: bus.Stream, Name: retention.Durable, FilterSubjects: filterSubjects(retention), AckPolicy: retention.AckPolicy},
		ConsumerShape{Stream: bus.Stream, Family: proofFrontierFilter, AckPolicy: nats.AckExplicitPolicy},
	)
	for _, store := range topology.Declared() {
		for _, consumer := range store.Consumers {
			config := consumer.Config
			shapes = append(shapes, ConsumerShape{
				Stream: store.Name(), Name: config.Durable, FilterSubjects: filterSubjects(config),
				Push: config.DeliverSubject != "", DeliverGroup: config.DeliverGroup, AckPolicy: config.AckPolicy,
			})
		}
	}
	for _, store := range stores.Declared(stores.Copies) {
		switch {
		case store.Stream != nil:
			for _, config := range store.Consumers {
				shapes = append(shapes, ConsumerShape{
					Stream: store.Stream.Name, Name: config.Durable, FilterSubjects: filterSubjects(config),
					Push: config.DeliverSubject != "", DeliverGroup: config.DeliverGroup, AckPolicy: config.AckPolicy,
				})
			}
		case store.Object != nil:
			shapes = append(shapes, ConsumerShape{Stream: "OBJ_" + store.Object.Bucket, Ordered: true})
		}
	}
	return append(shapes, set.Daemons...)
}

// proofFrontierFilter is the proof-frontier family (ConsumerShape.Family): the one filter of the
// durable named name, and false for a name outside the family.
func proofFrontierFilter(name string) (string, bool) {
	project, member := natsgrant.ProofFrontierProject(name)
	if !member {
		return "", false
	}
	return natsgrant.ProofFrontierFilter(project), true
}

// CensusInput is what a census reads beside the hub.
type CensusInput struct {
	// Settings are the deployment's settings, which the declared set's configuration takes.
	Settings streamset.Settings
	// Clock bounds the missing-stream retry and its waits; nil uses the real clock.
	Clock clock.Clock
	// Phase reads the hold row's phase: the census runs only while it is held.
	Phase Phase
	// Families are the cutover families the declared set names: session, dispatch, and
	// daemon/<project key> for each daemon. Cutovers reads each one's row, verified
	// (holdrecord.Client.Cutovers), family to state: the census runs only once every family's is
	// done, after the writer hold's convert.
	Families []string
	Cutovers func(ctx context.Context) (map[string]string, error)
	// Barrier takes the hold's bucket barrier on bucket (holdrecord.Barrier with this hold's id),
	// so a record committed before it whose apply the leader still holds is read.
	Barrier func(ctx context.Context, bucket string) error
	// MetaBarrier runs listing, the census's listing of every stream and of each kept stream's
	// consumers, inside the hold's meta barrier on the census's connection (writerhold's
	// MetaBarrier.Run with this hold's id): it answers nil only when one meta leader answered the
	// barrier and the listing, every declared server's /raftz?group=_meta_ answering the same term
	// and leader before the barrier and after the listing, and it returns listing's own error as
	// listing returned it. The census removes and repairs nothing until it answers nil, and a census
	// given none is UNKNOWN: a meta leader that has not applied its log can list a stream or a
	// consumer short.
	MetaBarrier func(ctx context.Context, listing func(context.Context) error) error
	// Consumers are the declared consumer shapes but the recorded session consumers
	// (DeclaredConsumers).
	Consumers []ConsumerShape
	// Retired is the topology table's retired list, topology.Retired() when nil.
	Retired []topology.RetiredStream
	// RecordedSessionConsumers reads the session consumers KV_envoy_session_consumers records, after
	// the barrier on it, skipping the bucket's system keys (a key holding a '.': its sentinel
	// envoy.bucket and the hold barrier hold.barrier).
	RecordedSessionConsumers func(ctx context.Context) ([]ConsumerShape, error)
	// RecordedFreshNames reads, after the barrier on KV_envoy_session_consumers, the fresh consumer
	// names the selection records name, family to names: each name in its fresh form,
	// <base>~<nuid>, as a convert or a create gives it, for the listeners' durables, Dispatch's two
	// durables and each daemon's, current and retiring. Under a hold no creator runs, so a consumer
	// in a fresh form no family's list names is a crashed create's orphan, and the census removes
	// it, naming it. It is a plain set per family, which the writer hold reads from the
	// consumer-names records; the census reads their union, since every family's fresh names begin
	// with that family's own base names. With them it reads the gone names: the base names of the
	// notification stream's consumers whose family's store is gone (its database no longer
	// exists), each to why. A consumer of the stream named one of them, or in its fresh form
	// <name>~<nuid>, is left as it is and named (Report.Left), whatever its configuration: the
	// records that alone tell an orphan from a selected name are gone with the store, which is no
	// evidence to delete anything, so the census removes none of them.
	RecordedFreshNames func(ctx context.Context) (fresh map[string][]string, gone map[string]string, err error)
}

// ErrNotConverted is a census asked for before every family's cutover row is done.
var ErrNotConverted = errors.New("the census runs only after convert")

// Census lists every stream of the account on conn and every consumer of each stream it keeps, and
// removes what the declared set does not name.
//
// A stream outside the set, but retainedTaskStream, it removes with STREAM.DELETE and fails naming.
// A stream of the retired list (in.Retired) it leaves whole, a held run's own start deleting it, and
// where a row has the name of one it leaves the durables the list names.
//
// A consumer whose name matches no shape it removes with CONSUMER.DELETE, a change and no failure,
// where the stream's live retention, read under the hold, is limits. At any other a consumer's delete
// takes each message no other consumer wants, so there it leaves the consumer, and one of
// contextRecordsStream it leaves on any. A consumer that a shape names and whose configuration differs
// it leaves too, since no command makes a declared consumer again on a stream that stays. The one
// exception is the OSS Verify runner's durable, whose filters no grant holds back: one that reads a
// private family of the notification stream (topology.PrivateFamilies) it removes at limits retention,
// once the report holds the consumer's info. Whatever it leaves is Report.Left's, with why, and what
// it does with that durable pages (Report.Pages).
//
// After a complete listing, its first write to the notification stream sets limits retention where
// a listener has moved it to interest, so a consumer's delete cannot take messages with it. That
// change pages and requires a fresh complete listing before any delete. Where the hub refuses it,
// the census deletes no consumer of that stream, judges every other, and fails.
//
// A declared or retained stream that the server writes with no client
// (streamset.ServerWrites: a source, a mirror, a subject transform, or a republish other than the
// one its row declares) it fails naming the setting, and one that the hold's preflight does not
// read (each declared stream outside streamset.HoldStreams) it updates back to the build's
// configuration with STREAM.UPDATE, never deleted. One the preflight reads it does not: the
// preflight refuses such a stream before any held command runs (the writer hold's
// ReadProtectedStreams), naming how to remove the setting before the hold, so under a hold the
// census never meets one. A declared or retained stream that is sealed, or allows message schedules
// or a per-message TTL its declaration does not (its row's, and the notification stream's under
// in.Settings.NotificationsAllowMsgTTL), settings nats-server cannot turn off, fails the census
// naming the setting, and it stops: the hold's window restores that stream from its backup.
//
// Every listing it relies on runs inside in.MetaBarrier, and the census removes and repairs nothing
// until that barrier and its listings were answered by one meta leader; a listing is complete only when
// STREAM.LIST's own total equals the streams it returned, its missing list is empty and
// STREAM.NAMES agrees (ListStreams), and each kept stream's CONSUMER.LIST is whole (ListConsumers);
// otherwise the census is UNKNOWN. A missing STREAM.LIST result is retried every second for at most
// 30 seconds inside that barrier, or the caller's shorter deadline; offline and every other listing
// error return immediately. A
// consumer in a shape's fresh form, <base>~<nuid>, is of its shape only when in.RecordedFreshNames
// names it: under a hold no creator runs, so an unrecorded one is a crashed create's orphan, which no
// shape names. A consumer of a family whose store is gone (the gone names in.RecordedFreshNames reads)
// is left as it is and named. The census writes, so it runs only as
// the operator inside a hold (held; check is the read-only word), only once every family is
// converted, and reads the recorded session consumers and fresh names only after its barrier on
// their bucket.
func Census(ctx context.Context, conn Requester, in CensusInput) (Report, error) {
	return census(ctx, conn, in, streamset.Declared(in.Settings))
}

// census uses the active declarations supplied by Census. Keeping them as an argument also lets
// the real-server regression exercise a later build whose active set no longer names a retained
// stream, without changing the declarations of concurrent calls.
func census(ctx context.Context, conn Requester, in CensusInput, declared []streamset.Stream) (Report, error) {
	if err := requirePhase(ctx, "streams census", in.Phase, natsgrant.OperatorPhaseHeld); err != nil {
		return Report{}, err
	}
	if err := requireConverted(ctx, in); err != nil {
		return Report{}, err
	}
	if in.Barrier == nil || in.RecordedSessionConsumers == nil || in.RecordedFreshNames == nil {
		return Report{Unknown: []string{"no barrier or no reader of the recorded session consumers or fresh names: their consumers cannot be told from planted ones"}}, nil
	}
	if in.MetaBarrier == nil {
		return Report{Unknown: []string{"no meta barrier: a listing that no one meta leader answered with its barrier can miss a stream or a consumer"}}, nil
	}
	if err := in.Barrier(ctx, bus.SessionConsumersBucket); err != nil {
		return Report{Unknown: []string{"the barrier on " + bus.SessionConsumersBucket + ": " + err.Error()}}, nil
	}
	recorded, err := in.RecordedSessionConsumers(ctx)
	if err != nil {
		return Report{Unknown: []string{"read the recorded session consumers: " + err.Error()}}, nil
	}
	freshNames, gone, err := in.RecordedFreshNames(ctx)
	if err != nil {
		return Report{Unknown: []string{"read the recorded fresh consumer names: " + err.Error()}}, nil
	}
	shapes := slices.Concat(in.Consumers, recorded)
	fresh := map[string]bool{}
	for _, names := range freshNames {
		for _, name := range names {
			fresh[name] = true
		}
	}
	held := streamset.HoldStreams()
	retired := in.Retired
	if retired == nil {
		retired = topology.Retired()
	}

	waits := in.Clock
	if waits == nil {
		waits = clock.Real()
	}
	var report Report
	var streams []streamset.Info
	var consumers map[string][]*nats.ConsumerInfo
	listing := func() error {
		return in.MetaBarrier(ctx, func(ctx context.Context) error {
			listed, listedConsumers, err := listCensus(ctx, conn, waits, declared)
			if err == nil {
				streams, consumers = listed, listedConsumers
			}
			return err
		})
	}
	err = listing()
	if err != nil {
		report.Unknown = append(report.Unknown, "the listing inside the meta barrier: "+err.Error())
		return report, nil
	}
	limited, changed := report.limitNotifications(ctx, conn)
	if changed {
		// The first listing still holds the old retention and cannot justify a consumer delete.
		if err := listing(); err != nil {
			report.Unknown = append(report.Unknown, "the listing inside the meta barrier after the retention change: "+err.Error())
			return report, nil
		}
	}
	var kept []streamset.Info
	for _, info := range streams {
		name := info.Config.Name
		stream, ok := keptStream(declared, name)
		if _, listed := retiredStream(retired, name); !ok && listed {
			report.Left = append(report.Left, Finding{Stream: name, What: "retired: a held run deletes it as it starts, but not while the table declares a stream of its name or with an overlapping subject"})
			continue
		}
		if !ok {
			if err := Request(ctx, conn, "$JS.API.STREAM.DELETE."+name, nil, nil); err != nil {
				report.Failures = append(report.Failures, Finding{Stream: name, What: "undeclared, and its delete failed: " + err.Error()})
				return report, nil
			}
			report.Failures = append(report.Failures, Finding{Stream: name, What: "undeclared"})
			report.Changes = append(report.Changes, Finding{Stream: name, What: "removed"})
			continue
		}
		kept = append(kept, info)
		if stream.Transient {
			continue
		}
		if stop := unswitchable(stream, info); stop != "" {
			report.Failures = append(report.Failures, Finding{Stream: name, What: stop + ", which nats-server cannot turn off: the census stops; restore the stream from its backup under the hold"})
			return report, nil
		}
		writes := streamset.ServerWrites(info)
		if declared := stream.Config.RePublish; declared != nil && reflect.DeepEqual(info.Config.RePublish, declared) {
			writes = slices.DeleteFunc(writes, func(write streamset.ServerWrite) bool { return write.Setting == streamset.SettingRePublish })
		}
		if len(writes) == 0 {
			continue
		}
		settings := make([]string, len(writes))
		for index, write := range writes {
			settings[index] = write.Setting
		}
		named := strings.Join(settings, ", ")
		if slices.Contains(held, name) {
			report.Failures = append(report.Failures, Finding{Stream: name, What: named + ": the census updates no stream the hold's preflight reads; `hold set`'s preflight refuses one, naming how to remove it before the hold"})
			continue
		}
		restored := info.Config
		restored.Sources, restored.Mirror, restored.RePublish, restored.SubjectTransform = nil, nil, stream.Config.RePublish, nil
		report.Failures = append(report.Failures, Finding{Stream: name, What: named})
		if err := Request(ctx, conn, "$JS.API.STREAM.UPDATE."+name, restored, nil); err != nil {
			report.Failures = append(report.Failures, Finding{Stream: name, What: "its update back to the build's configuration failed: " + err.Error()})
			return report, nil
		}
		report.Changes = append(report.Changes, Finding{Stream: name, What: "updated back to the build's configuration, without " + named})
	}
	for _, info := range kept {
		name := info.Config.Name
		entry, _ := retiredStream(retired, name)
		reading := consumerCensus{stream: name, shapes: shapes, fresh: fresh, gone: gone, retired: entry.Consumers, keep: keepConsumers(info)}
		if name == bus.Stream && !limited {
			reading.keep = "the stream was not read at limits retention"
		}
		if !report.judge(ctx, conn, reading, consumers[name]) {
			return report, nil
		}
	}
	return report, nil
}

func listCensus(ctx context.Context, conn Requester, waits clock.Clock, declared []streamset.Stream) ([]streamset.Info, map[string][]*nats.ConsumerInfo, error) {
	end := waits.Now().Add(30 * time.Second)
	within, cancel := waits.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var listed []streamset.Info
	var lastMissing error
	for {
		var err error
		listed, _, err = ListStreams(within, conn, nil)
		if err == nil {
			break
		}
		var missing *missingStreams
		if !errors.As(err, &missing) || missing.Subject != streamListSubject {
			if within.Err() != nil {
				return nil, nil, errors.Join(lastMissing, err)
			}
			return nil, nil, err
		}
		lastMissing = err
		if err := waits.Sleep(within, time.Second); err != nil {
			return nil, nil, errors.Join(lastMissing, err)
		}
		if !waits.Now().Before(end) {
			return nil, nil, lastMissing
		}
	}
	listedConsumers := map[string][]*nats.ConsumerInfo{}
	for _, info := range listed {
		name := info.Config.Name
		if _, ok := keptStream(declared, name); !ok {
			continue
		}
		var err error
		if listedConsumers[name], err = ListConsumers(ctx, conn, name); err != nil {
			return nil, nil, err
		}
	}
	return listed, listedConsumers, nil
}

func (r *Report) limitNotifications(ctx context.Context, conn Requester) (limited, changed bool) {
	changed, err := LimitsRetention(ctx, conn)
	if changed {
		r.Changes = append(r.Changes, Finding{Stream: bus.Stream, What: "set retention from Interest to Limits"})
		r.Pages = append(r.Pages, Finding{Stream: bus.Stream, What: "it stood at another retention than its row's, which a session listener's " +
			bus.NotificationsRetentionEnvVar + " (notificationsRetention) sets again unless it is changed"})
	}
	switch {
	case err == nil:
		return true, changed
	case !changed && answered(err):
		r.Failures = append(r.Failures, Finding{Stream: bus.Stream, What: err.Error() + ": the census deletes no consumer of it", Err: err})
	default:
		r.Unknown = append(r.Unknown, err.Error())
	}
	return false, changed
}

// consumerCensus is what the census judges one stream's consumers by.
type consumerCensus struct {
	stream  string
	shapes  []ConsumerShape
	fresh   map[string]bool
	gone    map[string]string
	retired []string
	// keep is why no consumer of the stream is deleted, and empty where one may be (keepConsumers).
	keep string
}

// judge leaves or deletes each of listed, the consumers of c.stream, by the census's rule (Census),
// and reports whether the census goes on: not past a read that fails, nor past a delete that does.
func (r *Report) judge(ctx context.Context, conn Requester, c consumerCensus, listed []*nats.ConsumerInfo) bool {
	for _, consumer := range listed {
		finding := Finding{Stream: c.stream, Consumer: consumer.Name}
		if slices.Contains(c.retired, consumer.Name) {
			continue
		}
		if why, ok := goneName(c.gone, c.stream, consumer.Name); ok {
			finding.What = why
			r.Left = append(r.Left, finding)
			continue
		}
		var declared bool
		finding.What, declared = shapeMismatch(c.shapes, c.fresh, c.stream, consumer)
		families := privateFamilies(consumer.Config)
		private := c.stream == bus.Stream && consumer.Name == natsgrant.OSSVFindDurable && len(families) > 0
		if private {
			finding.What = fmt.Sprintf("its filter subjects %v read the private families %s", filterSubjects(consumer.Config), strings.Join(families, ", "))
		}
		switch {
		case finding.What == "":
			continue
		case declared && !private:
			r.Left = append(r.Left, finding)
			continue
		}
		if private {
			r.Pages = append(r.Pages, Finding{Stream: finding.Stream, Consumer: finding.Consumer, What: finding.What + ": have its maker choose filters that read none of them"})
		}
		if c.keep != "" {
			finding.What += "; left, since " + c.keep
			r.Left = append(r.Left, finding)
			continue
		}
		if private {
			var info json.RawMessage
			if err := Request(ctx, conn, "$JS.API.CONSUMER.INFO."+c.stream+"."+consumer.Name, nil, &info); err != nil {
				r.Unknown = append(r.Unknown, err.Error())
				return false
			}
			r.Infos = append(r.Infos, Finding{Stream: finding.Stream, Consumer: finding.Consumer, What: string(info)})
		}
		if err := Request(ctx, conn, "$JS.API.CONSUMER.DELETE."+c.stream+"."+consumer.Name, nil, nil); err != nil {
			finding.What += ", and its delete failed: " + err.Error()
			r.Failures = append(r.Failures, finding)
			return false
		}
		finding.What = "removed: " + finding.What
		r.Changes = append(r.Changes, finding)
	}
	return true
}

// keepConsumers is why the census deletes no consumer of the stream info describes, as the hub
// listed it under the hold, and empty where its live retention is limits, the one retention at which a
// consumer's delete takes no message.
func keepConsumers(info streamset.Info) string {
	switch {
	case info.Config.Name == contextRecordsStream:
		return "no census deletes a consumer of this stream"
	case info.Config.Retention != nats.LimitsPolicy:
		return "the stream stands at " + info.Config.Retention.String() + " retention, where its delete takes each message that no other consumer wants"
	}
	return ""
}

// privateFamilies are the private families of the notification stream (topology.PrivateFamilies)
// that a consumer of config's filters reads, every one of them for a consumer with no filter.
func privateFamilies(config nats.ConsumerConfig) []string {
	filters := filterSubjects(config)
	if len(filters) == 0 {
		filters = []string{">"}
	}
	return slices.DeleteFunc(topology.PrivateFamilies(), func(family string) bool {
		return !slices.ContainsFunc(filters, func(filter string) bool { return topology.SubjectsOverlap(filter, family) })
	})
}

// retiredStream is the stream of retired named name, and false for a name it does not hold.
func retiredStream(retired []topology.RetiredStream, name string) (topology.RetiredStream, bool) {
	at := slices.IndexFunc(retired, func(stream topology.RetiredStream) bool { return stream.Name == name })
	if at < 0 {
		return topology.RetiredStream{}, false
	}
	return retired[at], true
}

// keptStream is the declared stream named name, the intake's stores among them (rows of the
// topology table), or a protected stream with no configuration of the build's: the records
// bucket, which the writer hold's create-bucket step makes, or the retained task stream. An active
// declaration always takes precedence.
func keptStream(declared []streamset.Stream, name string) (streamset.Stream, bool) {
	if stream, ok := streamset.Find(declared, name); ok {
		return stream, true
	}
	if name == recordsStream || name == retainedTaskStream {
		return streamset.Stream{Name: name, Protected: true}, true
	}
	return streamset.Stream{}, false
}

// requireConverted refuses a census, naming convert, until every family in.Families names has a
// cutover row in state done. A census that names no family is refused too: it would check nothing.
func requireConverted(ctx context.Context, in CensusInput) error {
	if len(in.Families) == 0 || in.Cutovers == nil {
		return fmt.Errorf("streams census: %w: no family named, so no cutover row was read", ErrNotConverted)
	}
	rows, err := in.Cutovers(ctx)
	if err != nil {
		return fmt.Errorf("streams census: read the cutover rows: %w", err)
	}
	var waiting []string
	for _, family := range in.Families {
		if state := rows[family]; state != CutoverDone {
			waiting = append(waiting, fmt.Sprintf("%s (%s)", family, cmp.Or(state, "no row")))
		}
	}
	if len(waiting) > 0 {
		return fmt.Errorf("streams census: %w: run convert first; not done: %s", ErrNotConverted, strings.Join(waiting, ", "))
	}
	return nil
}

// unswitchable names the first setting of info's stream nats-server cannot turn off once it is on
// and stream, its declaration, does not carry, and is empty for none: a declaration carries only a
// per-message TTL, its row's or the notification stream's under Settings.NotificationsAllowMsgTTL.
func unswitchable(stream streamset.Stream, info streamset.Info) string {
	switch {
	case info.Config.Sealed:
		return "sealed"
	case info.Config.AllowMsgTTL && !stream.Config.AllowMsgTTL:
		return "allow_msg_ttl"
	case info.AllowMsgSchedules:
		return "allow_msg_schedules"
	}
	return ""
}

// shapeMismatch is why consumer, of stream, matches no shape, and empty when one takes it: no shape
// of its stream names it, the one that does has another configuration, or its name is a shape's
// fresh form that fresh, the recorded fresh names, does not hold. declared reports that a shape names
// it, so only its configuration differs.
func shapeMismatch(shapes []ConsumerShape, fresh map[string]bool, stream string, consumer *nats.ConsumerInfo) (why string, declared bool) {
	for _, shape := range shapes {
		if shape.Stream != stream {
			continue
		}
		if shape.Ordered {
			if orderedWatcher(stream, consumer.Config, shape.Inboxes) {
				return "", true
			}
			continue
		}
		taken, takes := shape.For(consumer.Name)
		if !takes {
			continue
		}
		if freshFormOf(taken.Name, consumer.Name) && !fresh[consumer.Name] {
			why = "a fresh name of " + taken.Name + " that no selection record names: under a hold no creator runs, so it is a crashed create's orphan"
			continue
		}
		reason := configMismatch(taken, consumer.Config)
		if reason == "" {
			return "", true
		}
		why, declared = "named for "+taken.Name+", but "+reason, true
	}
	if why == "" {
		why = "its name matches no declared consumer"
	}
	return why, declared
}

// goneName is why consumer, of stream, is a gone family's (the gone names
// CensusInput.RecordedFreshNames reads): named one of gone's names, or in that name's fresh form,
// on the notification stream; and false for any other.
func goneName(gone map[string]string, stream, consumer string) (string, bool) {
	if stream != bus.Stream {
		return "", false
	}
	if why, ok := gone[consumer]; ok {
		return why, true
	}
	if cut := strings.LastIndexByte(consumer, '~'); cut > 0 && nuidLike(consumer[cut+1:]) {
		why, ok := gone[consumer[:cut]]
		return why, ok
	}
	return "", false
}

// freshFormOf reports whether name is shape's fresh form, <shape>~<nuid>, the name a convert or a
// create gives it.
func freshFormOf(shape, name string) bool {
	suffix, found := strings.CutPrefix(name, shape+"~")
	return found && nuidLike(suffix)
}

// nuidLike reports whether s is a nuid: 22 base-62 characters.
func nuidLike(s string) bool {
	if len(s) != 22 {
		return false
	}
	for _, r := range s {
		if !('0' <= r && r <= '9' || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z') {
			return false
		}
	}
	return true
}

// configMismatch names the first setting of config that differs from shape's, and is empty when
// none does.
func configMismatch(shape ConsumerShape, config nats.ConsumerConfig) string {
	want, got := slices.Sorted(slices.Values(shape.FilterSubjects)), slices.Sorted(slices.Values(filterSubjects(config)))
	switch {
	case !shape.AnyFilter && !slices.Equal(want, got):
		return fmt.Sprintf("its filter subjects are %v, want %v", got, want)
	case shape.Push != (config.DeliverSubject != ""):
		return fmt.Sprintf("its deliver subject is %q", config.DeliverSubject)
	case shape.Push && !replyInbox(config.DeliverSubject, shape.Inboxes):
		return fmt.Sprintf("it delivers to %q, which is no reply inbox its client's connection made", config.DeliverSubject)
	case config.DeliverGroup != shape.DeliverGroup:
		return fmt.Sprintf("its deliver group is %q, want %q", config.DeliverGroup, shape.DeliverGroup)
	case config.AckPolicy != shape.AckPolicy:
		return fmt.Sprintf("its ack policy is %s, want %s", config.AckPolicy, shape.AckPolicy)
	}
	return ""
}

// replyInbox reports whether subject is a reply inbox a connection makes (nats.Conn.NewInbox):
// nats.go's own, _INBOX.<nuid>, or <prefix>.<nuid> under one of inboxes, a connection's custom
// prefixes (ConsumerShape.Inboxes).
func replyInbox(subject string, inboxes []string) bool {
	rest, found := inboxRest(subject, inboxes)
	return found && nuidLike(rest)
}

// inboxRest is subject past the inbox prefix it begins with, nats.go's _INBOX or one of inboxes,
// and false when it begins with none.
func inboxRest(subject string, inboxes []string) (string, bool) {
	if rest, found := strings.CutPrefix(subject, nats.InboxPrefix); found {
		return rest, true
	}
	for _, prefix := range inboxes {
		if rest, found := strings.CutPrefix(subject, prefix+"."); found {
			return rest, true
		}
	}
	return "", false
}

// orderedWatcher reports whether config is an ordered consumer on stream, a KV bucket's (a
// watcher's) or an object store's (a reader's): no durable name, no acknowledgement, delivery under
// nats.go's _INBOX or one of inboxes (a listener's edge prefix), every filter within the bucket's
// subjects, and an inactive threshold, past which the server removes it.
func orderedWatcher(stream string, config nats.ConsumerConfig, inboxes []string) bool {
	subjects := ""
	if bucket, isBucket := strings.CutPrefix(stream, "KV_"); isBucket {
		subjects = "$KV." + bucket + "."
	} else if bucket, isObjects := strings.CutPrefix(stream, "OBJ_"); isObjects {
		subjects = "$O." + bucket + "."
	}
	if subjects == "" || config.Durable != "" || config.AckPolicy != nats.AckNonePolicy || config.InactiveThreshold <= 0 {
		return false
	}
	if _, inbox := inboxRest(config.DeliverSubject, inboxes); !inbox {
		return false
	}
	filters := filterSubjects(config)
	return len(filters) > 0 && !slices.ContainsFunc(filters, func(filter string) bool {
		return !strings.HasPrefix(filter, subjects)
	})
}

// filterSubjects are config's filter subjects, its one FilterSubject or its FilterSubjects.
func filterSubjects(config nats.ConsumerConfig) []string {
	if config.FilterSubject != "" {
		return []string{config.FilterSubject}
	}
	return slices.Clone(config.FilterSubjects)
}
