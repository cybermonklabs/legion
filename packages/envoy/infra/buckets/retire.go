package buckets

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/topology"
)

const stopItsReaders = "stop the older listener or Dispatch, or wait for the agent, and run it again"

func retireGrant() []string {
	publish := []string{"$JS.API.CONSUMER.LIST." + bus.Stream, "$JS.API.CONSUMER.DELETE." + bus.Stream + ".*"}
	for _, stream := range prefixed(topology.RetiredBuckets()) {
		for _, call := range []string{"STREAM.INFO", "CONSUMER.LIST", "STREAM.DELETE"} {
			publish = append(publish, "$JS.API."+call+"."+stream)
		}
	}
	return publish
}

func retireUsage(flags *flag.FlagSet, action string) string {
	var others []string
	apply := false
	flags.Visit(func(set *flag.Flag) {
		switch set.Name {
		case "apply":
			apply = true
		case "nats", "inbox-prefix":
		default:
			others = append(others, "--"+set.Name)
		}
	})
	switch {
	case action != "retire" && apply:
		return "--apply is retire's alone: leave it off"
	case action == "retire" && len(others) > 0:
		return "retire takes --nats, --inbox-prefix and --apply alone: leave " + strings.Join(others, " and ") + " off"
	}
	return ""
}

var retiredConsumerGroups = []struct{ prefix, shown string }{
	{consumernames.SessionFixedPrefix, consumernames.SessionFixedPrefix + "*"},
	{consumernames.SessionFreshPrefix, consumernames.SessionFreshPrefix + "*"},
	{bus.ListenerDurable(""), bus.ListenerDurable("") + "<machine>"},
}

func retiredConsumerGroup(name string) int {
	if name == bus.ListenerCIRepairsDurable {
		return -1
	}
	for i, group := range retiredConsumerGroups {
		if strings.HasPrefix(name, group.prefix) {
			return i
		}
	}
	return -1
}

type retirement struct {
	clock    clock.Clock
	stderr   io.Writer
	api      bus.Requester
	deadline time.Time
}

type retiredStream struct {
	name     string
	messages uint64
}

type retired struct {
	streams   []retiredStream
	consumers [][]string
	inUse     []string
}

func (r retired) count() string {
	consumers := 0
	for _, group := range r.consumers {
		consumers += len(group)
	}
	return fmt.Sprintf("%d streams and %d consumers", len(r.streams), consumers)
}

func (r retired) empty() bool {
	return len(r.streams) == 0 && !slices.ContainsFunc(r.consumers, func(group []string) bool { return len(group) > 0 })
}

type printer struct {
	out io.Writer
	err error
}

func (p *printer) line(format string, args ...any) {
	if p.err == nil {
		_, p.err = fmt.Fprintf(p.out, format+"\n", args...)
	}
}

func retireCommand(ctx context.Context, clk clock.Clock, stdout, stderr io.Writer, natsURL string, options []bus.ConnectOption, apply bool) int {
	nc := connect(stderr, natsURL, append(options, bus.WithName(connectionName), bus.WithDialClock(clk), bus.WithPublishRefusalsUnlogged())...)
	if nc == nil {
		return 1
	}
	defer nc.Close()
	r := retirement{clock: clk, stderr: stderr, api: nc.APIRequester(), deadline: clk.Now().Add(refusalWait)}
	found, err := r.find(ctx)
	if err != nil {
		return r.failed(ctx, err, "nothing is deleted")
	}
	out := &printer{out: stdout}
	if found.empty() {
		out.line("nothing is left to delete: this hub holds no store and no consumer of the listener's old path")
		return printResult(stderr, out.err)
	}
	if !apply {
		found.describe(out)
		return printResult(stderr, out.err)
	}
	if len(found.inUse) > 0 {
		stderrf(stderr, "envoy-infra buckets retire: refused: something still uses what it deletes, and nothing is deleted\n")
		for _, use := range found.inUse {
			stderrf(stderr, "  in use: %s\n", use)
		}
		stderrf(stderr, "%s\n", stopItsReaders)
		return 1
	}
	if err := r.remove(ctx, found, out); err != nil {
		return r.failed(ctx, err, "what it had not deleted yet stays")
	}
	return printResult(stderr, out.err)
}

func (r retirement) failed(ctx context.Context, err error, stands string) int {
	if ctx.Err() != nil {
		err = fmt.Errorf("stopped: %w", context.Cause(ctx))
	}
	stderrf(r.stderr, "envoy-infra buckets retire: %v; %s: run it again\n", err, stands)
	return 1
}

func (r retired) describe(out *printer) {
	for _, stream := range r.streams {
		out.line("%s: %d messages", stream.name, stream.messages)
	}
	for i, group := range r.consumers {
		if len(group) > 0 {
			out.line("%s: %d consumers %s", bus.Stream, len(group), retiredConsumerGroups[i].shown)
		}
	}
	if len(r.inUse) == 0 {
		out.line("nothing is deleted: --apply would delete these %s", r.count())
		return
	}
	out.line("nothing is deleted: --apply would refuse to delete these %s, since something still uses them", r.count())
	for _, use := range r.inUse {
		out.line("  in use: %s", use)
	}
	out.line("%s", stopItsReaders)
}

func (r retirement) find(ctx context.Context) (retired, error) {
	found := retired{consumers: make([][]string, len(retiredConsumerGroups))}
	for _, stream := range prefixed(topology.RetiredBuckets()) {
		info, err := asked(ctx, r, "read "+stream, func(ctx context.Context) (bus.StreamInfo, error) {
			return bus.ReadStreamInfo(ctx, bus.JetStreamAPI{Requests: r.api}, stream)
		})
		if errors.Is(err, nats.ErrStreamNotFound) {
			continue
		}
		if err != nil && !errors.Is(err, bus.ErrNoStreamID) {
			return retired{}, err
		}
		consumers, err := r.consumersOf(ctx, stream)
		if err != nil {
			return retired{}, err
		}
		found.streams = append(found.streams, retiredStream{name: stream, messages: info.State.Msgs})
		for _, consumer := range consumers {
			found.noteUse(stream, consumer)
		}
	}
	consumers, err := r.consumersOf(ctx, bus.Stream)
	if err != nil {
		return retired{}, err
	}
	for _, consumer := range consumers {
		if group := retiredConsumerGroup(consumer.Name); group >= 0 {
			found.consumers[group] = append(found.consumers[group], consumer.Name)
			found.noteUse(bus.Stream, consumer)
		}
	}
	return found, nil
}

func (r *retired) noteUse(stream string, consumer jetstream.ConsumerInfo) {
	switch {
	case consumer.PushBound:
		r.inUse = append(r.inUse, fmt.Sprintf("%s: a program is bound to the consumer %s", stream, consumer.Name))
	case consumer.NumWaiting > 0:
		r.inUse = append(r.inUse, fmt.Sprintf("%s: %d pulls wait on the consumer %s", stream, consumer.NumWaiting, consumer.Name))
	}
}

func (r retirement) remove(ctx context.Context, found retired, out *printer) error {
	for _, stream := range found.streams {
		gone, err := r.delete(ctx, "STREAM.DELETE", stream.name)
		switch {
		case err != nil:
			return err
		case gone:
			out.line("%s is already gone", stream.name)
		default:
			out.line("deleted %s (%d messages)", stream.name, stream.messages)
		}
	}
	for i, group := range found.consumers {
		if len(group) == 0 {
			continue
		}
		for _, name := range group {
			if _, err := r.delete(ctx, "CONSUMER.DELETE", bus.Stream+"."+name); err != nil {
				return err
			}
		}
		out.line("deleted %d consumers %s of %s", len(group), retiredConsumerGroups[i].shown, bus.Stream)
	}
	return nil
}

func (r retirement) delete(ctx context.Context, family, name string) (gone bool, err error) {
	_, err = asked(ctx, r, "delete "+name, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, r.request(ctx, family, name, nil, nil)
	})
	if errors.Is(err, nats.ErrStreamNotFound) || errors.Is(err, nats.ErrConsumerNotFound) {
		return true, nil
	}
	return false, err
}

const consumerListReads = 3

func (r retirement) consumersOf(ctx context.Context, stream string) ([]jetstream.ConsumerInfo, error) {
	for range consumerListReads {
		consumers, whole, err := r.readConsumers(ctx, stream)
		if errors.Is(err, nats.ErrStreamNotFound) {
			return nil, nil
		}
		if err != nil || whole {
			return consumers, err
		}
	}
	return nil, fmt.Errorf("list the consumers of %s: they changed during each of %d reads", stream, consumerListReads)
}

type consumerPage struct {
	Total     int                      `json:"total"`
	Consumers []jetstream.ConsumerInfo `json:"consumers"`
	Missing   []string                 `json:"missing"`
}

func (r retirement) readConsumers(ctx context.Context, stream string) (consumers []jetstream.ConsumerInfo, whole bool, err error) {
	listed := map[string]bool{}
	for total := -1; ; {
		offset := max(0, len(consumers)-1)
		page, err := asked(ctx, r, "list the consumers of "+stream, func(ctx context.Context) (page consumerPage, err error) {
			err = r.request(ctx, "CONSUMER.LIST", stream, map[string]int{"offset": offset}, &page)
			return page, err
		})
		if err != nil {
			return nil, false, err
		}
		if len(page.Missing) > 0 {
			return nil, false, fmt.Errorf("list the consumers of %s: the servers did not say whether these are in use: %s", stream, strings.Join(page.Missing, ", "))
		}
		if total < 0 {
			total = page.Total
		}
		before, shared := len(consumers), 0
		for _, consumer := range page.Consumers {
			if listed[consumer.Name] {
				shared++
				continue
			}
			listed[consumer.Name] = true
			consumers = append(consumers, consumer)
		}
		switch {
		case page.Total != total || before > 0 && shared != 1:
			return nil, false, nil
		case len(consumers) == total:
			return consumers, true, nil
		case len(consumers) == before || len(consumers) > total:
			return nil, false, nil
		}
	}
}

func asked[T any](ctx context.Context, r retirement, what string, send func(ctx context.Context) (T, error)) (T, error) {
	value, err := untilGranted(ctx, r.clock, r.stderr, r.deadline, what, func() (T, error) {
		bounded, cancel := clock.WithShownTimeout(r.clock, ctx, bus.RequestTimeout)
		defer cancel()
		return send(bounded)
	})
	if err != nil {
		err = fmt.Errorf("%s: %w", what, err)
	}
	return value, err
}

func (r retirement) request(ctx context.Context, family, name string, body, answer any) error {
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return err
		}
	}
	reply, err := r.api.RequestWithContext(ctx, "$JS.API."+family+"."+name, data)
	if err != nil {
		return err
	}
	var said struct {
		Error *nats.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &said); err != nil {
		return fmt.Errorf("decode the answer: %w", err)
	}
	if said.Error != nil {
		eventline.APIError("buckets.retirement.request", family, said.Error)
		return said.Error
	}
	if answer == nil {
		return nil
	}
	if err := json.Unmarshal(reply.Data, answer); err != nil {
		return fmt.Errorf("decode the answer: %w", err)
	}
	return nil
}
