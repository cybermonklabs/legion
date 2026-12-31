package buckets

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/topology"
)

// emptyPrivateProjects serves create's --empty-private-projects, for a hub that no Dispatch serves,
// such as single-node compose: it makes envoy_private_projects where it is absent, and writes in it
// a finished list that names no private project through the writer Dispatch writes its list with
// (bus.PrivateProjects.Sync), so the hub's listeners hold a list and act for each project as public.
// A bucket that holds any message, a completion marker or a project's key, is left as it is and
// nothing is written; Sync also deletes no key that its read does not name.
func emptyPrivateProjects(ctx context.Context, stdout, stderr io.Writer, natsURL string, options []bus.ConnectOption, js nats.JetStreamContext, replicas int) int {
	ctx, cancel := context.WithTimeout(ctx, refusalWait)
	defer cancel()
	stream := "KV_" + bus.PrivateProjectsBucket
	info, err := js.StreamInfo(stream, nats.Context(ctx))
	if errors.Is(err, nats.ErrStreamNotFound) {
		config, ok := privateProjectsStream(replicas)
		if !ok {
			stderrf(stderr, "envoy-infra buckets create: the topology declares no %s; nothing is written\n", stream)
			return 1
		}
		if _, err := js.AddStream(&config, nats.Context(ctx)); err != nil && !errors.Is(err, nats.ErrStreamNameAlreadyInUse) {
			stderrf(stderr, "envoy-infra buckets create: create %s: %v; nothing is written\n", stream, err)
			return 1
		}
		if _, err := fmt.Fprintf(stdout, "created %s (%d copies)\n", bus.PrivateProjectsBucket, replicas); err != nil {
			return printResult(stderr, err)
		}
		info, err = js.StreamInfo(stream, nats.Context(ctx))
	}
	if err != nil {
		stderrf(stderr, "envoy-infra buckets create: read %s: %v; nothing is written\n", stream, err)
		return 1
	}
	if info.State.Msgs > 0 {
		_, err := fmt.Fprintf(stdout, "%s holds %d messages, a list that Dispatch or an earlier run wrote: left as it is, and nothing is written\n",
			bus.PrivateProjectsBucket, info.State.Msgs)
		return printResult(stderr, err)
	}
	writer, err := bus.ConnectPrivateProjects([]string{natsURL}, append(slices.Clone(options), bus.WithName(connectionName+"-private-projects"))...)
	if err != nil {
		stderrf(stderr, "envoy-infra buckets create: connect the private projects' writer: %v; nothing is written\n", err)
		return 1
	}
	defer writer.Close()
	if !writer.AwaitConnected(ctx) {
		stderrf(stderr, "envoy-infra buckets create: the private projects' writer did not connect: %v; nothing is written\n", context.Cause(ctx))
		return 1
	}
	noPrivateProject := func(context.Context, map[string]int64) (map[string]bus.ProjectPrivacy, error) {
		return map[string]bus.ProjectPrivacy{}, nil
	}
	if _, err := writer.Sync(ctx, noPrivateProject); err != nil {
		stderrf(stderr, "envoy-infra buckets create: write a finished list that names no private project in %s: %v\n", bus.PrivateProjectsBucket, err)
		return 1
	}
	_, err = fmt.Fprintf(stdout, "wrote in %s a finished list that names no private project\n", bus.PrivateProjectsBucket)
	return printResult(stderr, err)
}

func privateProjectsStream(replicas int) (nats.StreamConfig, bool) {
	for _, row := range topology.Declared() {
		if row.Name() == "KV_"+topology.PrivateProjectsBucket {
			config := row.Config()
			config.Replicas = replicas
			return config, true
		}
	}
	return nats.StreamConfig{}, false
}
