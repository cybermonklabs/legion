package streams

import (
	"github.com/sjawhar/envoy/internal/mutant"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// captureLanes has row's stream, which the hub holds, capture the keyed lanes it lacks
// (topology.Store.HeldSubjects), all in one update, and reports whether the run goes on. It captures
// none while a consumer no declaration names reads one of them (laneReaders) or deny fails, since from
// the capture on that consumer is given what the lane's readers are given, and any client the deny
// leaves out can store there. It then names on Report.Pages what keeps them out, leaves them owed, and
// goes on: an owed lane fails no run.
func (r *Report) captureLanes(ctx context.Context, conn *nats.Conn, row topology.Store, deny func(context.Context, []string) error) bool {
	stream := row.Name()
	keep := func(why string) bool {
		r.Pages = append(r.Pages, Finding{Stream: stream, What: "it captures not one more of " + strings.Join(row.HeldSubjects, ", ") + ": " + why +
			"; run `envoy-infra streams update --lanes` again once that is settled"})
		return true
	}
	if len(row.HeldSubjects) == 0 {
		return true
	}
	read, _, err := reconcile.ReadStream(ctx, conn, stream)
	if err != nil {
		return keep("read " + stream + ": " + err.Error())
	}
	lanes := slices.DeleteFunc(slices.Clone(row.HeldSubjects), func(lane string) bool { return slices.Contains(read.Config.Subjects, lane) })
	if len(lanes) == 0 {
		return true
	}
	judged := lanes
	if mutant.On("one-lane-read") {
		judged = lanes[:1]
	}
	readers, err := laneReaders(ctx, conn, stream, judged)
	if err != nil {
		return keep(err.Error())
	}
	if len(readers) > 0 {
		return keep(strings.Join(readers, "; "))
	}
	if err := deny(ctx, lanes); err != nil && !mutant.On("past-deny") {
		return keep(err.Error())
	}
	err = read.Set(ctx, conn, func(c *nats.StreamConfig) { c.Subjects = append(slices.Clone(c.Subjects), lanes...) })
	if mutant.On("lane-by-lane") {
		c, _, _ := reconcile.ReadStream(ctx, conn, stream)
		err = c.Set(ctx, conn, func(c *nats.StreamConfig) { c.MaxMsgs = 1 << 40 })
	}
	switch {
	case err != nil && (answered(err) || mutant.On("unanswered-is-refusal")):
		return keep(err.Error())
	case err != nil:
		r.Unknown = append(r.Unknown, stream+": "+err.Error())
		return false
	}
	r.owed = slices.DeleteFunc(r.owed, func(change reconcile.Change) bool {
		captured := change.Stream == stream && change.Owing == reconcile.OwedLane
		if captured {
			r.Left = slices.DeleteFunc(r.Left, func(left Finding) bool { return left.What == change.String() })
		}
		return captured
	})
	r.Changes = append(r.Changes, Finding{Stream: stream, What: "captures " + strings.Join(lanes, ", ")})
	return true
}

// laneReaders names each consumer of stream that reads a subject of lanes and is none of these:
//   - a consumer the build declares, by its whole configuration (DeclaredConsumers), but one whose
//     filters its creator chooses (ConsumerShape.AnyFilter);
//   - a listener's durable, listener-<machine id>, or a fresh name of it that its selection record
//     names;
//   - a session's consumer, s-<session>, or a fresh one that the session's record names and that is
//     that session's by its metadata (consumernames.OwnsFamily), whose every filter on a lane is a
//     literal subject of that session's.
//
// Metadata alone exempts none, since whoever makes a consumer writes it. A record it cannot read is
// its error.
func laneReaders(ctx context.Context, conn *nats.Conn, stream string, lanes []string) ([]string, error) {
	consumers, err := ListConsumers(ctx, conn, stream)
	if err != nil {
		return nil, err
	}
	declared := DeclaredConsumers(ConsumerSet{})
	records := consumernames.NewKVStore(bus.ConnRequester{Conn: conn})
	var readers []string
	for _, consumer := range consumers {
		filters := filterSubjects(consumer.Config)
		if len(filters) == 0 {
			filters = []string{">"}
		}
		filters = slices.DeleteFunc(filters, func(filter string) bool {
			return !slices.ContainsFunc(lanes, func(lane string) bool { return topology.SubjectsOverlap(filter, lane) })
		})
		if mutant.On("no-consumer-read") || len(filters) == 0 || slices.ContainsFunc(declared, func(shape ConsumerShape) bool {
			return shape.Stream == stream && shape.Name == consumer.Name && !shape.AnyFilter && configMismatch(shape, consumer.Config) == ""
		}) {
			continue
		}
		own, err := ownLaneReader(ctx, records, consumer, filters)
		if err != nil {
			return nil, err
		}
		if !own {
			readers = append(readers, "consumer "+consumer.Name+", which no declaration names, reads "+strings.Join(filters, ", "))
		}
	}
	return readers, nil
}

func ownLaneReader(ctx context.Context, records *consumernames.KVStore, consumer *nats.ConsumerInfo, filters []string) (bool, error) {
	if mutant.On("listener-by-metadata") && strings.HasPrefix(consumer.Config.Metadata[consumernames.LogicalMetadataKey], consumernames.ListenerDurablePrefix) {
		return true, nil
	}
	base := consumernames.LogicalOf(consumer.Name)
	fresh := base != consumer.Name
	if machine, ok := strings.CutPrefix(base, consumernames.ListenerDurablePrefix); ok && machine != "" {
		if !fresh || mutant.On("fresh-without-record") {
			return true, nil
		}
		return selects(ctx, records, consumernames.DurableKey(base), consumer.Name)
	}
	session, fixed := strings.CutPrefix(consumer.Name, consumernames.SessionFixedPrefix)
	if !fixed {
		if !fresh || base != consumernames.SessionPrefix {
			return false, nil
		}
		session = filters[0][strings.LastIndexByte(filters[0], '.')+1:]
	}
	for _, filter := range filters {
		if strings.ContainsAny(filter, "*>") || !strings.HasSuffix(filter, "."+session) {
			return false, nil
		}
	}
	if fixed {
		return true, nil
	}
	info := &jetstream.ConsumerInfo{Name: consumer.Name, Config: jetstream.ConsumerConfig{Metadata: consumer.Config.Metadata}}
	if consumernames.OwnsFamily(consumernames.SessionFamily, session, info) != nil && !mutant.On("no-owns-family") {
		return false, nil
	}
	return selects(ctx, records, session, consumer.Name)
}

// selects reports whether the selection record of key names consumer, as its current selection or as
// the one its open operation makes.
func selects(ctx context.Context, records *consumernames.KVStore, key, consumer string) (bool, error) {
	record, _, err := records.Read(ctx, key)
	switch {
	case errors.Is(err, consumernames.ErrNoRecord) || errors.Is(err, consumernames.ErrRecordDeleted) || err != nil && mutant.On("failed-read-is-none"):
		return false, nil
	case err != nil:
		return false, errors.New("the selection record of consumer " + consumer + " is not read: " + err.Error())
	}
	return record.Current == consumer || record.Op != nil && record.Op.Candidate == consumer, nil
}
