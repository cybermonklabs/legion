package streams

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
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

// CutoverDone is a family's cutover row's state once the writer hold's convert has moved it.
const CutoverDone = "done"

// ConsumerShape is one form of consumer the declared set names, compared by its whole
// configuration and never by name alone: its stream, its name, its filter subjects, where it
// delivers, its deliver group and its ack policy.
type ConsumerShape struct {
	// Stream is the stream the consumer reads.
	Stream string
	// Name is the consumer's durable name. A consumer named Name, or Name~<nuid>, the form
	// the writer hold's convert gives it, takes this shape. Empty for an ordered watcher (Ordered).
	Name string
	// Ordered is a KV watcher's ordered consumer, which the server names: unnamed of its own, it
	// acknowledges nothing, delivers to a reply inbox, filters within its bucket's subjects and is
	// removed by the server once it is inactive.
	Ordered bool
	// FilterSubjects are the consumer's filter subjects, in any order.
	FilterSubjects []string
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
// bus.DispatchJobConsumer, bus.DispatchLegionStateConsumer); each consumer a row of
// topology.Declared declares, in its row's shape on the row's backing stream, Dispatch's
// dispatch-ci-revisions on ENVOY_CI_REVISIONS among them, which a census keeps under its own name
// (fixed mode) or in a fresh form a selection record names (fresh mode); set's daemons'; and on
// each declared bucket, its watchers' ordered consumers, delivering under _INBOX or any listener
// machine's edge prefix.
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
	for _, config := range []nats.ConsumerConfig{bus.DispatchDeliveryConsumer(), bus.DispatchJobConsumer(), bus.DispatchLegionStateConsumer()} {
		shapes = append(shapes, ConsumerShape{
			Stream: bus.Stream, Name: config.Durable, FilterSubjects: filterSubjects(config),
			Push: true, DeliverGroup: config.DeliverGroup, AckPolicy: config.AckPolicy,
		})
	}
	for _, store := range topology.Declared() {
		for _, consumer := range store.Consumers {
			config := consumer.Config
			shapes = append(shapes, ConsumerShape{
				Stream: store.Name(), Name: config.Durable, FilterSubjects: filterSubjects(config),
				Push: config.DeliverSubject != "", DeliverGroup: config.DeliverGroup, AckPolicy: config.AckPolicy,
			})
		}
	}
	return append(shapes, set.Daemons...)
}

// CensusInput is what a census reads beside the hub.
type CensusInput struct {
	// Settings are the deployment's settings, which the declared set's configuration takes.
	Settings streamset.Settings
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
	// listing returned it. The census decides and changes nothing until it answers nil, and a census
	// given none is UNKNOWN: a meta leader that has not applied its log can list a stream or a
	// consumer short.
	MetaBarrier func(ctx context.Context, listing func(context.Context) error) error
	// Consumers are the declared consumer shapes but the recorded session consumers
	// (DeclaredConsumers).
	Consumers []ConsumerShape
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
// removes what the declared set does not name, except retainedTaskStream: a stream outside it,
// removed with STREAM.DELETE; a consumer whose name matches no shape, or whose configuration
// differs from its shape's, removed with CONSUMER.DELETE. Retention exempts only stream deletion:
// the same setting checks, repairs and consumer reconciliation still apply. A declared or retained
// stream that the server writes with no client
// (streamset.ServerWrites: a source, a mirror, a republish, a subject transform or delete markers)
// it fails naming
// the setting, and one that the hold's preflight does not read (outside streamset.HoldStreams:
// ENVOY_MEASURE and the Legion task bucket) it updates back to the build's configuration with
// STREAM.UPDATE, its allow_atomic kept (streamset.Info.UpdateConfig), never deleted. One the
// preflight reads it updates nowhere: the preflight refuses
// such a stream before any held command runs (the writer hold's ReadProtectedStreams), naming how
// to remove the setting before the hold, so under a hold the census never meets one. The declared
// mailbox's exact republish is kept only after MailboxDisjoint proves its whole destination
// language disjoint from every declared, protected and listed subject; an unsafe mailbox stops the
// census before any reconcile. A declared or retained stream that is sealed, allows undeclared
// per-message TTL or allows message schedules, settings nats-server cannot turn off, fails the
// census naming the setting, and it stops: the hold's window restores that stream from its backup.
// Every listing it relies on runs inside in.MetaBarrier, and the
// census decides and changes nothing until that barrier and its listings were answered by one meta
// leader; a listing is complete only when STREAM.LIST's own total equals the streams it returned,
// its missing list is empty and STREAM.NAMES agrees (ListStreams), and each kept stream's
// CONSUMER.LIST is whole (ListConsumers); otherwise the census is UNKNOWN and changes nothing. A
// consumer in a shape's fresh form, <base>~<nuid>, is kept only when in.RecordedFreshNames names
// it: under a hold no creator runs, so an unrecorded one is a crashed create's orphan, removed and
// named. A consumer of a family whose store is gone (the gone names in.RecordedFreshNames reads) is
// left as it is and named, neither a change nor a failure. The census writes, so it runs only as
// the operator inside a hold (held; check is the read-only word), only once every family is
// converted, and reads the recorded session consumers and fresh names only after its barrier on
// their bucket. It keeps an existing KV_legion_tasks stream even after its active declaration is
// retired, without declaring or creating it. The sources of a declared stream whose row declares a
// consumer source (streamset.Stream.Source) are not a server write to remove: the census judges
// them and the origin's consumers against that declaration (streamset.JudgeSource) and fails on
// each finding, removing, replacing and making again nothing it names, and an update back to the
// build's configuration keeps them. A leftover of an earlier epoch, or of any epoch where the
// stream holds no source, is judged by its configuration as CONSUMER.LIST answered it, key by key,
// and by the listing's streams (topology.ConsumerSource.JudgeLeftover), and fails, naming its epoch
// and what is not proved safe, unless it delivers to its own epoch's subject, which no source of
// the stream names and no stream stores, is durable, bounds its deliveries not yet acknowledged by
// the declared MaxAckPending, has no inactive threshold and has the declared ack and flow
// settings. It removes no epoch's consumer of such a source (streamset.SourceFamily), a leftover
// among them, whatever its findings; every other consumer of the origin that no shape takes it
// removes, as on every kept stream.
func Census(ctx context.Context, conn *nats.Conn, in CensusInput) (Report, error) {
	return census(ctx, conn, in, streamset.Declared(in.Settings))
}

// census uses the active declarations supplied by Census. Keeping them as an argument also lets
// the real-server regression exercise a later build whose active set no longer names a retained
// stream, without changing the declarations of concurrent calls.
func census(ctx context.Context, conn *nats.Conn, in CensusInput, declared []streamset.Stream) (Report, error) {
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

	var streams []streamset.Info
	var consumers map[string][]*nats.ConsumerInfo
	var configs map[string]map[string]map[string]json.RawMessage
	err = in.MetaBarrier(ctx, func(ctx context.Context) error {
		listed, _, err := ListStreams(ctx, conn, nil)
		if err != nil {
			return err
		}
		listedConsumers := map[string][]*nats.ConsumerInfo{}
		listedConfigs := map[string]map[string]map[string]json.RawMessage{}
		for _, info := range listed {
			name := info.Config.Name
			if _, ok := keptStream(declared, name); !ok {
				continue
			}
			if listedConsumers[name], listedConfigs[name], err = listConsumers(ctx, conn, name); err != nil {
				return err
			}
		}
		streams, consumers, configs = listed, listedConsumers, listedConfigs
		return nil
	})
	if err != nil {
		return Report{Unknown: []string{"the listing inside the meta barrier: " + err.Error()}}, nil
	}
	if err := streamset.MailboxDisjoint(declared, streams, []string{"$KV.>"}); err != nil {
		return Report{Failures: []Finding{{Stream: streamset.MailboxStream, What: err.Error()}}}, nil
	}
	var report Report
	var kept []string
	keptInfo := map[string]streamset.Info{}
	for _, info := range streams {
		name := info.Config.Name
		stream, ok := keptStream(declared, name)
		if !ok {
			if err := Request(ctx, conn, "$JS.API.STREAM.DELETE."+name, nil, nil); err != nil {
				report.Failures = append(report.Failures, Finding{Stream: name, What: "undeclared, and its delete failed: " + err.Error()})
				return report, nil
			}
			report.Failures = append(report.Failures, Finding{Stream: name, What: "undeclared"})
			report.Changes = append(report.Changes, Finding{Stream: name, What: "removed"})
			continue
		}
		kept = append(kept, name)
		keptInfo[name] = info
		if stream.Transient {
			continue
		}
		if stop := unswitchable(info, declaresMsgTTL(stream)); stop != "" {
			report.Failures = append(report.Failures, Finding{Stream: name, What: stop + ", which nats-server cannot turn off: the census stops; restore the stream from its backup under the hold"})
			return report, nil
		}
		writes := streamset.ServerWrites(info)
		if streamset.AdmitsMailboxRepublish(stream, info) {
			writes = slices.DeleteFunc(writes, func(write streamset.ServerWrite) bool { return write.Setting == streamset.SettingRePublish })
		}
		if stream.Source != nil {
			// The row's consumer source is judged below, and kept whatever is wrong with it.
			writes = slices.DeleteFunc(writes, func(write streamset.ServerWrite) bool { return write.Setting == streamset.SettingSources })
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
		restored.Mirror, restored.RePublish, restored.SubjectTransform, restored.SubjectDeleteMarkerTTL = nil, nil, nil, 0
		if stream.Source == nil {
			restored.Sources = nil
		}
		report.Failures = append(report.Failures, Finding{Stream: name, What: named})
		if err := Request(ctx, conn, "$JS.API.STREAM.UPDATE."+name, info.UpdateConfig(restored), nil); err != nil {
			report.Failures = append(report.Failures, Finding{Stream: name, What: "its update back to the build's configuration failed: " + err.Error()})
			return report, nil
		}
		report.Changes = append(report.Changes, Finding{Stream: name, What: "updated back to the build's configuration, without " + named})
	}
	for _, stream := range declared {
		info, ok := keptInfo[stream.Name]
		if stream.Source == nil || !ok {
			continue
		}
		origin := stream.Source.Origin
		findings := streamset.JudgeSource(stream, info, streamset.SourceReading{
			Origin: keptInfo[origin], Consumers: consumers[origin], Configs: configs[origin], Inventory: streams,
		})
		report.Failures = append(report.Failures, sourceFailures(stream, findings, "the census replaces, removes and makes again no source and no epoch's consumer")...)
	}
	for _, name := range kept {
		for _, consumer := range consumers[name] {
			if why, ok := goneName(gone, name, consumer.Name); ok {
				report.Left = append(report.Left, Finding{Stream: name, Consumer: consumer.Name, What: why})
				continue
			}
			if streamset.SourceFamily(declared, name, consumer.Name) {
				continue
			}
			if reason := shapeMismatch(shapes, fresh, name, consumer); reason != "" {
				if err := Request(ctx, conn, "$JS.API.CONSUMER.DELETE."+name+"."+consumer.Name, nil, nil); err != nil {
					report.Failures = append(report.Failures, Finding{Stream: name, Consumer: consumer.Name, What: reason + ", and its delete failed: " + err.Error()})
					return report, nil
				}
				report.Failures = append(report.Failures, Finding{Stream: name, Consumer: consumer.Name, What: reason})
				report.Changes = append(report.Changes, Finding{Stream: name, Consumer: consumer.Name, What: "removed"})
			}
		}
	}
	return report, nil
}

// keptStream is the declared stream named name, or a protected stream with no configuration of
// the build's: the records bucket, which the writer hold's create-bucket step makes, or the
// retained task stream. An active declaration always takes precedence.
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

// unswitchable names the first setting of info's stream nats-server cannot turn off once it is on,
// and is empty for none: allow_msg_ttl only where the table does not declare it (msgTTLDeclared),
// since a stream whose row declares it holds the table's own setting, which the census keeps.
func unswitchable(info streamset.Info, msgTTLDeclared bool) string {
	switch {
	case info.Config.Sealed:
		return "sealed"
	case info.Config.AllowMsgTTL && !msgTTLDeclared:
		return "allow_msg_ttl"
	case info.AllowMsgSchedules:
		return "allow_msg_schedules"
	}
	return ""
}

// declaresMsgTTL reports whether the table declares stream with a per-message TTL: its row's
// rendered configuration, or, for the records bucket, which the census keeps with no configuration
// of the build's (keptStream), the topology row of bus.SessionConsumersBucket, whose records carry a
// 30-day Nats-TTL (consumernames.RecordTTL).
func declaresMsgTTL(stream streamset.Stream) bool {
	if stream.Config.AllowMsgTTL {
		return true
	}
	if stream.Name != recordsStream {
		return false
	}
	for _, row := range topology.Declared() {
		if row.Name() == recordsStream {
			return row.Config().AllowMsgTTL
		}
	}
	return false
}

// shapeMismatch is why consumer, of stream, matches no shape, and empty when one takes it: no shape
// of its stream names it, the one that does has another configuration, or its name is a shape's
// fresh form that fresh, the recorded fresh names, does not hold.
func shapeMismatch(shapes []ConsumerShape, fresh map[string]bool, stream string, consumer *nats.ConsumerInfo) string {
	mismatch := ""
	for _, shape := range shapes {
		if shape.Stream != stream {
			continue
		}
		if shape.Ordered {
			if orderedWatcher(stream, consumer.Config, shape.Inboxes) {
				return ""
			}
			continue
		}
		own, freshForm := consumer.Name == shape.Name, freshFormOf(shape.Name, consumer.Name)
		if !own && !freshForm {
			continue
		}
		if freshForm && !fresh[consumer.Name] {
			mismatch = "a fresh name of " + shape.Name + " that no selection record names: under a hold no creator runs, so it is a crashed create's orphan"
			continue
		}
		reason := configMismatch(shape, consumer.Config)
		if reason == "" {
			return ""
		}
		mismatch = "named for " + shape.Name + ", but " + reason
	}
	if mismatch != "" {
		return mismatch
	}
	return "its name matches no declared consumer"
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
	case !slices.Equal(want, got):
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

// orderedWatcher reports whether config is a KV watcher's ordered consumer on stream, a bucket's:
// no durable name, no acknowledgement, delivery under nats.go's _INBOX or one of inboxes (a
// listener's edge prefix), every filter within the bucket's subjects, and an inactive threshold,
// past which the server removes it.
func orderedWatcher(stream string, config nats.ConsumerConfig, inboxes []string) bool {
	bucket, isBucket := strings.CutPrefix(stream, "KV_")
	if !isBucket || config.Durable != "" || config.AckPolicy != nats.AckNonePolicy || config.InactiveThreshold <= 0 {
		return false
	}
	if _, inbox := inboxRest(config.DeliverSubject, inboxes); !inbox {
		return false
	}
	filters := filterSubjects(config)
	return len(filters) > 0 && !slices.ContainsFunc(filters, func(filter string) bool {
		return !strings.HasPrefix(filter, "$KV."+bucket+".")
	})
}

// filterSubjects are config's filter subjects, its one FilterSubject or its FilterSubjects.
func filterSubjects(config nats.ConsumerConfig) []string {
	if config.FilterSubject != "" {
		return []string{config.FilterSubject}
	}
	return slices.Clone(config.FilterSubjects)
}
