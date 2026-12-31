package streams

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// recordsStream is the stream of the bucket that records each listener session consumer's name
// and shape (bus.SessionConsumersBucket), which the census reads, after its barrier on the bucket,
// for the declared session consumers. The census takes the stream as declared: it is the hold's own,
// made by the writer hold's create-bucket step, and not of the declared set the build configures.
const recordsStream = "KV_" + bus.SessionConsumersBucket

const (
	hubLag      = signedrecord.SignedAtSkew
	clockMargin = signedrecord.SignedAtSkew + hubLag
)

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
	// it cannot hold back: the shape takes any, and FilterSubjects is empty.
	AnyFilter bool
	// FewerFilters is a durable that may name only some of FilterSubjects, and at least one.
	FewerFilters bool `json:"-"`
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
// consumers: each listener's durable (bus.ListenerDurable), a push consumer of every subject the
// stream stores, acknowledged one at a time, delivering under nats.go's _INBOX or, for
// an edge listener, its machine's inbox prefix (natsgrant.EdgeInboxPrefix), and the same durable
// over subjects of bus.StreamSubjects alone, which a listener that runs an earlier build reads,
// some with fewer subjects than this build's; Dispatch's delivery
// and Legion state durables, in the shape its intakes build them on (bus.DispatchDeliveryConsumer,
// bus.DispatchLegionStateConsumer), the job durable that its older builds made
// (bus.DispatchJobConsumer), and the delivery durable also in the
// fallback form its intake creates while its grant refuses the shape's filters, one push consumer
// over bus.DispatchDeliveryFallbackFilter; Dispatch's CI intake's durable (bus.DispatchCIDurable),
// in the shape the intake creates it (bus.DispatchCIDurableConfig), a pull consumer with explicit
// acknowledgement over the CI filters; the listener's CI repairs durable
// (bus.ListenerCIRepairsDurable), in the shape a listener's start creates it
// (bus.ListenerCIRepairsDurableConfig), a pull consumer with explicit acknowledgement over every
// repository's repair subject; the merge bot's runner durable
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
// or any listener machine's edge prefix. A push consumer under any of the CI intake, CI repairs,
// merge bot runner, OSS Verify, consumer drill, ClickHouse, retention or proof-frontier names takes no shape:
// a deliver subject is its creator's choosing, so the census names it as different (Census).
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
		listener := ConsumerShape{
			Stream: bus.Stream, Name: bus.ListenerDurable(machineID), FilterSubjects: []string{bus.ListenerDurableFilter},
			Push: true, Inboxes: edges[index : index+1 : index+1], AckPolicy: nats.AckExplicitPolicy,
		}
		earlier := listener
		earlier.FilterSubjects, earlier.FewerFilters = bus.StreamSubjects(), true
		shapes = append(shapes, earlier, listener)
	}
	fallback := bus.DispatchDeliveryConsumer()
	fallback.FilterSubject, fallback.FilterSubjects = bus.DispatchDeliveryFallbackFilter, nil
	for _, config := range []nats.ConsumerConfig{bus.DispatchDeliveryConsumer(), fallback, bus.DispatchJobConsumer(), bus.DispatchLegionStateConsumer()} {
		shapes = append(shapes, ConsumerShape{
			Stream: bus.Stream, Name: config.Durable, FilterSubjects: filterSubjects(config),
			Push: true, DeliverGroup: config.DeliverGroup, AckPolicy: config.AckPolicy,
		})
	}
	ci, clickHouse, retention := bus.DispatchCIDurableConfig(), bus.ClickHouseDurableConfig(), bus.RetentionDurableConfig()
	repairs := bus.ListenerCIRepairsDurableConfig()
	shapes = append(shapes,
		ConsumerShape{Stream: bus.Stream, Name: ci.Durable, FilterSubjects: filterSubjects(ci), AckPolicy: ci.AckPolicy},
		ConsumerShape{Stream: bus.Stream, Name: repairs.Durable, FilterSubjects: filterSubjects(repairs), AckPolicy: repairs.AckPolicy},
		ConsumerShape{Stream: bus.Stream, Name: bus.DispatchCINotificationsDurable, FilterSubjects: []string{contracts.GithubCIRepairFilter()}, AckPolicy: nats.AckExplicitPolicy},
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
	// Phase reads the hold row's phase: the census runs only while it is held.
	Phase Phase
	// Cutovers reads the broker's cutover rows, verified (holdrecord.Client.Cutovers), family to
	// state: the census runs only once ConvertedFamily's is done, after the writer hold's convert.
	Cutovers func(ctx context.Context) (map[string]string, error)
	// Barrier takes the hold's bucket barrier on bucket (holdrecord.Barrier with this hold's id),
	// so a record committed before it whose apply the leader still holds is read.
	Barrier func(ctx context.Context, bucket string) error
	// HeldSince is when the hold began: the signing time of the held row under which the hold's journal
	// records hold set as done. An undeclared stream made since then is a failure.
	HeldSince time.Time
	// MetaBarrier runs listing, the census's listing of every stream and of each declared stream's
	// consumers, inside the hold's meta barrier on the census's connection (writerhold's
	// MetaBarrier.Run with this hold's id): it answers nil only when one meta leader answered the
	// barrier and the listing, every declared server's /raftz?group=_meta_ answering the same term
	// and leader before the barrier and after the listing, and it returns listing's own error as
	// listing returned it. The census decides nothing until it answers nil, and a census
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
	// names the selection records name: each name in its fresh form, <base>~<nuid>, as a convert or a
	// create gives it, current and retiring. Under a hold no creator runs, so a consumer in a fresh
	// form that is not among them is a crashed create's orphan, and the census names it so.
	RecordedFreshNames func(ctx context.Context) ([]string, error)
}

// ConvertedFamily is the one cutover family that a hold of this build converts.
const ConvertedFamily = consumernames.SessionFamily

const retiredRow = "this build converts nothing of the family, which an older release did, and gives its row no meaning"

// UnknownFamilies says of each cutover row of rows, family to state, whose family this build neither
// converts nor knows as retired, why no census of this build can judge it.
func UnknownFamilies(rows map[string]string) []string {
	var unknown []string
	for _, family := range slices.Sorted(maps.Keys(rows)) {
		if family != ConvertedFamily && !retiredFamily(family) {
			unknown = append(unknown, fmt.Sprintf("cutover row %q: this build does not know the family; a newer build can have written the row for something that it converts and this one cannot judge, so run the census with an envoy-infra newer than this one", family))
		}
	}
	return unknown
}

var projectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

func retiredFamily(family string) bool {
	project, daemon := strings.CutPrefix(family, "daemon/")
	return family == consumernames.DispatchFamily || daemon && projectKey.MatchString(project)
}

// ErrNotConverted is a census asked for before ConvertedFamily's cutover row is done.
var ErrNotConverted = errors.New("the census runs only after convert")

// RequireConverted refuses a census (ErrNotConverted) over the cutover rows rows, family to state,
// unless ConvertedFamily's is done, and names the state of that row.
func RequireConverted(rows map[string]string) error {
	if state := rows[ConvertedFamily]; state != CutoverDone {
		return fmt.Errorf("streams census: %w: run convert first; not done: %s (%s)", ErrNotConverted, ConvertedFamily, cmp.Or(state, "no row"))
	}
	return nil
}

// Census lists every stream of the account on conn and every consumer of each, and reports what
// differs from the declared set. It changes and deletes nothing that it lists: it sends no stream
// update, no stream delete and no consumer delete. What a census writes on the hub is the hold's own:
// in.Barrier puts the hold's barrier key, and in.MetaBarrier makes the stream
// natsgrant.HoldBarrierStream and deletes it, and first deletes one that another hold left.
//
// It names in Report.Left, neither a change nor a failure:
//   - an undeclared stream older than the hold, with its creation time, its subjects and what it
//     holds: its owner declares it, or an administrator deletes it in a later hold;
//   - each consumer of an undeclared stream, older than the hold or not, with the consumer's info as
//     the hub answered it, which shows whether anybody uses the stream;
//   - a consumer whose name matches no shape, or whose configuration differs from its shape's, with
//     the consumer's info as the hub answered it and its owner, who puts it right. With no known
//     owner, an administrator deletes it in a later hold. A consumer in a shape's fresh form,
//     <base>~<nuid>, matches it only when in.RecordedFreshNames names it: under a hold no creator
//     runs, so an unrecorded one is a crashed create's orphan;
//   - a cutover row of a retired family, dispatch or daemon/<project key>, which no route deletes.
//
// It is UNKNOWN, before it reads the hub, over a cutover row of any other family but ConvertedFamily
// (UnknownFamilies).
//
// An administrator deletes such a stream or consumer with the operator's login, which has the
// deletes only while the hold row is held (natsgrant.Operator); no login that a person has outside a
// hold can. Whether anybody uses what is older than the hold shows only while the programs run, so
// its delete waits for a later hold.
//
// It fails, naming each:
//   - an undeclared stream made since the hold began (in.HeldSince): a program that the hold should
//     have stopped still makes streams. An administrator can delete the stream in this hold;
//   - a declared stream that the server writes with no client (streamset.ServerWrites: a source, a
//     mirror, a republish or a subject transform) by a setting its declaration does not have;
//   - a declared stream that is sealed, or allows message schedules or a per-message TTL its
//     declaration does not (the notification stream's under in.Settings.NotificationsAllowMsgTTL
//     alone), settings nats-server cannot turn off: the hold's window restores that stream from its
//     backup.
//
// A stream that the census takes for older was made before the hold, unless the server that wrote its
// creation time was then more than signedrecord.SignedAtSkew behind the broker. The hold's time is the
// clock of the machine that set the hold, which the broker takes only within that skew of its own. The
// creation time is the clock of the server that led the meta group when the stream was made. So a
// stream counts as older only when it was made more than twice the skew before the hold's time, the
// skew once for each clock. No answer of the hub says which server wrote a creation time. The hub
// answers beside each stream the time of the server that answers for it now, and the census fails when
// that is more than the skew behind this machine's, but that can be another server than the writer. A
// server whose clock was fast only makes the census fail over an older stream.
//
// Every listing it relies on runs inside in.MetaBarrier, and the census decides nothing until that
// barrier and its listings were answered by one meta leader; a listing is complete only when
// STREAM.LIST's own total equals the streams it returned, its missing list is empty and STREAM.NAMES
// agrees (ListStreams), and each declared stream's CONSUMER.LIST is whole (ListConsumers); otherwise
// the census is UNKNOWN. It runs only as the operator inside a hold (held; check is the word for any
// other time), only once ConvertedFamily is converted, and reads the recorded session consumers and
// fresh names only after its barrier on their bucket.
func Census(ctx context.Context, conn Requester, in CensusInput) (Report, error) {
	return census(ctx, conn, in, streamset.Declared(in.Settings))
}

// census is Census against the declarations given, which a test can choose.
func census(ctx context.Context, conn Requester, in CensusInput, declared []streamset.Stream) (Report, error) {
	if err := requirePhase(ctx, "streams census", in.Phase, natsgrant.OperatorPhaseHeld); err != nil {
		return Report{}, err
	}
	if in.Cutovers == nil {
		return Report{}, fmt.Errorf("streams census: %w: no reader of the cutover rows", ErrNotConverted)
	}
	rows, err := in.Cutovers(ctx)
	if err != nil {
		return Report{}, fmt.Errorf("streams census: read the cutover rows: %w", err)
	}
	if unknown := UnknownFamilies(rows); len(unknown) > 0 {
		return Report{Unknown: unknown}, nil
	}
	if err := RequireConverted(rows); err != nil {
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
	freshNames, err := in.RecordedFreshNames(ctx)
	if err != nil {
		return Report{Unknown: []string{"read the recorded fresh consumer names: " + err.Error()}}, nil
	}
	shapes := slices.Concat(in.Consumers, recorded)
	fresh := map[string]bool{}
	for _, name := range freshNames {
		fresh[name] = true
	}

	var streams []streamset.Info
	var listedAt time.Time
	var consumers map[string][]*nats.ConsumerInfo
	err = in.MetaBarrier(ctx, func(ctx context.Context) error {
		listed, _, err := ListStreams(ctx, conn, nil)
		if err != nil {
			return err
		}
		at := time.Now()
		listedConsumers := map[string][]*nats.ConsumerInfo{}
		for _, info := range listed {
			name := info.Config.Name
			if listedConsumers[name], err = ListConsumers(ctx, conn, name); err != nil {
				return err
			}
		}
		streams, listedAt, consumers = listed, at, listedConsumers
		return nil
	})
	if err != nil {
		return Report{Unknown: []string{"the listing inside the meta barrier: " + err.Error()}}, nil
	}
	var report Report
	for _, family := range slices.Sorted(maps.Keys(rows)) {
		if retiredFamily(family) {
			report.Left = append(report.Left, Finding{Family: family, What: retiredRow})
		}
	}
	for _, info := range streams {
		name := info.Config.Name
		stream, ok := declaredStream(declared, name)
		if !ok {
			finding, older := undeclaredStream(info, in.HeldSince, listedAt)
			if older {
				report.Left = append(report.Left, finding)
			} else {
				report.Failures = append(report.Failures, finding)
			}
			for _, consumer := range consumers[name] {
				report.Left = append(report.Left, Finding{Stream: name, Consumer: consumer.Name, What: "a consumer of an undeclared stream, which goes with the stream: its position shows whether anybody uses it", Info: consumer})
			}
			continue
		}
		for _, consumer := range consumers[name] {
			if why := shapeMismatch(shapes, fresh, name, consumer); why != "" {
				report.Left = append(report.Left, Finding{Stream: name, Consumer: consumer.Name, What: why + "; " + consumerOwner(name, consumer.Name), Info: consumer})
			}
		}
		if stream.Transient {
			continue
		}
		if stop := unswitchable(stream, info); stop != "" {
			report.Failures = append(report.Failures, Finding{Stream: name, What: stop + ", which nats-server cannot turn off: restore the stream from its backup under the hold"})
			continue
		}
		if writes := undeclaredWrites(stream, info); len(writes) > 0 {
			report.Failures = append(report.Failures, Finding{Stream: name, What: strings.Join(writes, ", ") +
				", which its declaration does not have: the server writes the stream with no client; the census sends no update, so take it out of the stream by hand and run the census again"})
		}
	}
	return report, nil
}

func undeclaredStream(info streamset.Info, heldSince, listedAt time.Time) (finding Finding, older bool) {
	made, began := info.Created.UTC().Format(time.RFC3339), heldSince.UTC().Format(time.RFC3339)
	why := "before the hold began at " + began
	behind := listedAt.Sub(info.Taken)
	switch {
	case !info.Created.Before(heldSince):
		why = "since the hold began at " + began + ": a program that the hold should have stopped still makes streams"
	case !info.Created.Before(heldSince.Add(-clockMargin)):
		why = fmt.Sprintf("less than %s before the hold began at %s, and the clocks that wrote the two times can stand that far apart: a program that the hold should have stopped may have made it", clockMargin, began)
	case behind > hubLag:
		why = fmt.Sprintf("before the hold began at %s, but the hub server that answers for the stream now reads %s, %s behind this machine's clock, so a slow clock may have written the time it was made: a program that the hold should have stopped may have made it",
			began, info.Taken.UTC().Format(time.RFC3339), behind.Round(time.Second))
	default:
		older = true
	}
	next := "find that program and stop it; then the stream's owner declares it, or an administrator deletes it in this hold with the operator's login, and the census runs again in this hold, or `envoy-infra hold abort` ends the hold"
	if older {
		next = "its owner declares it, or an administrator deletes it in a later hold with the operator's login, which can delete it only in a hold, after a reading outside the hold that shows that nobody uses it"
	}
	return Finding{Stream: info.Config.Name, Subjects: info.Config.Subjects, What: fmt.Sprintf("undeclared, made at %s, %s; %d messages, %d bytes, %d consumers; the census leaves it: %s",
		made, why, info.State.Msgs, info.State.Bytes, info.State.Consumers, next)}, older
}

func undeclaredWrites(stream streamset.Stream, info streamset.Info) []string {
	declared := streamset.ServerWrites(streamset.Info{StreamInfo: nats.StreamInfo{Config: stream.Config}})
	var writes []string
	for _, write := range streamset.ServerWrites(info) {
		if slices.Contains(declared, write) {
			continue
		}
		text := write.String()
		if write.Detail != "" {
			text += fmt.Sprintf(" (in full %q)", write.Detail)
		}
		writes = append(writes, text)
	}
	return writes
}

func consumerOwner(stream, consumer string) string {
	base := consumer
	if cut := strings.LastIndexByte(consumer, '~'); cut > 0 && nuidLike(consumer[cut+1:]) {
		base = consumer[:cut]
	}
	owner := natsgrant.ProtectedConsumerOwner(stream, base)
	switch {
	case owner != "":
	case stream == bus.Stream && (base == consumernames.SessionPrefix || strings.HasPrefix(base, consumernames.SessionFixedPrefix)):
		owner = "the session listener, when the session registers again"
	case stream == bus.Stream && base == natsgrant.ConsumerDrillDurable:
		owner = "the consumer drill's job, which manages it"
	case stream == topology.CIEventsStream && base == topology.ClickHouseCIDurable:
		owner = "its reader, or the webhook listener that makes it"
	case slices.ContainsFunc(topology.Declared(), func(store topology.Store) bool {
		return store.Name() == stream && slices.ContainsFunc(store.Consumers, func(declared topology.Consumer) bool { return declared.Config.Durable == base })
	}):
		owner = "the topology Job, by its next run"
	default:
		return "no owner is known: an administrator deletes it only once the declaration names it as retired and nobody uses it, in a later hold with the operator's login, which can delete it only in a hold"
	}
	return "its owner puts it right: " + owner
}

// declaredStream is the declared stream named name, the intake's stores among them (rows of the
// topology table), or the records bucket, which the writer hold's create-bucket step makes and which
// has no configuration of the build's.
func declaredStream(declared []streamset.Stream, name string) (streamset.Stream, bool) {
	if stream, ok := streamset.Find(declared, name); ok {
		return stream, true
	}
	if name == recordsStream {
		return streamset.Stream{Name: name, Protected: true}, true
	}
	return streamset.Stream{}, false
}

// unswitchable names the first setting of info's stream nats-server cannot turn off once it is on
// and stream, its declaration, does not carry, and is empty for none: only a declaration of the
// notification stream under Settings.NotificationsAllowMsgTTL carries one, a per-message TTL.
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
		taken, takes := shape.For(consumer.Name)
		if !takes {
			continue
		}
		if freshFormOf(taken.Name, consumer.Name) && !fresh[consumer.Name] {
			mismatch = "a fresh name of " + taken.Name + " that no selection record names: under a hold no creator runs, so it is a crashed create's orphan"
			continue
		}
		reason := configMismatch(taken, consumer.Config)
		if reason == "" {
			return ""
		}
		mismatch = "named for " + taken.Name + ", but " + reason
	}
	if mismatch != "" {
		return mismatch
	}
	return "its name matches no declared consumer"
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
	filtered := shape.AnyFilter || slices.Equal(want, got)
	if shape.FewerFilters {
		filtered = len(got) > 0 && !slices.ContainsFunc(got, func(filter string) bool { return !slices.Contains(want, filter) })
	}
	switch {
	case !filtered:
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
