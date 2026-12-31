package buckets

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/topology"
)

var projectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

// createPrivateProjects serves create's --empty-private-projects and --private-projects-bucket on the
// command's own connection. It makes envoy_private_projects where it is absent. With finish
// (--empty-private-projects), for a hub that no Dispatch serves, such as single-node compose, it
// writes in it the completion marker alone, a finished list that names no private project, so the
// hub's listeners hold a list and act for each project as public. Without finish
// (--private-projects-bucket alone), it writes nothing in the bucket, and a Dispatch beside the hub
// writes the list.
//
// It publishes the marker with an expected last stream sequence of 0, so the marker lands only in a
// stream that has never held a message, and never finishes a list that Dispatch has begun. Where the
// stream has held a message, or the server refuses the marker for that reason, it reads the bucket
// and writes nothing (judgePrivateProjects). The read of the stream and its create are sent again
// while the user's grant refuses them, as create's other requests are (untilGranted), and the whole
// step ends by deadline, the command's one deadline.
func createPrivateProjects(ctx context.Context, clk clock.Clock, stdout, stderr io.Writer, deadline time.Time, conn *nats.Conn, js nats.JetStreamContext, replicas int, finish bool) int {
	ctx, cancel := clk.WithDeadline(ctx, deadline)
	defer cancel()
	stream := "KV_" + bus.PrivateProjectsBucket
	info, err := untilGranted(ctx, clk, stderr, deadline, "read "+stream, func() (*nats.StreamInfo, error) {
		sent, cancel := clock.WithShownTimeout(clk, ctx, bus.RequestTimeout)
		defer cancel()
		return js.StreamInfo(stream, nats.Context(sent))
	})
	if errors.Is(err, nats.ErrStreamNotFound) {
		config, ok := privateProjectsStream(replicas)
		if !ok {
			stderrf(stderr, "envoy-infra buckets create: the topology declares no %s; nothing is written\n", stream)
			return 1
		}
		_, err := untilGranted(ctx, clk, stderr, deadline, "create "+stream, func() (*nats.StreamInfo, error) {
			sent, cancel := clock.WithShownTimeout(clk, ctx, bus.RequestTimeout)
			defer cancel()
			return js.AddStream(&config, nats.Context(sent))
		})
		if err != nil && !errors.Is(err, nats.ErrStreamNameAlreadyInUse) {
			stderrf(stderr, "envoy-infra buckets create: create %s: %v; nothing is written\n", stream, err)
			return 1
		}
		if _, err := fmt.Fprintf(stdout, "created %s (%d copies)\n", bus.PrivateProjectsBucket, replicas); err != nil {
			return printResult(stderr, err)
		}
		if !finish {
			return 0
		}
		return finishPrivateProjects(ctx, stdout, stderr, conn, js)
	}
	if err != nil {
		stderrf(stderr, "envoy-infra buckets create: read %s: %v; nothing is written\n", stream, err)
		return 1
	}
	if !finish {
		_, err := fmt.Fprintf(stdout, "%s present: left as it is, and nothing is written in it\n", bus.PrivateProjectsBucket)
		return printResult(stderr, err)
	}
	if info.State.LastSeq > 0 {
		return judgePrivateProjects(ctx, stdout, stderr, conn, js)
	}
	return finishPrivateProjects(ctx, stdout, stderr, conn, js)
}

// finishPrivateProjects publishes the completion marker, its value the time in the form Dispatch's
// writer stores, with an expected last stream sequence of 0. A stream that has held any message,
// such as one where Dispatch wrote a project's key after the read before it, refuses the marker,
// and the bucket is judged instead.
func finishPrivateProjects(ctx context.Context, stdout, stderr io.Writer, conn *nats.Conn, js nats.JetStreamContext) int {
	marker := nats.NewMsg("$KV." + bus.PrivateProjectsBucket + "." + bus.PrivateProjectsSyncedKey)
	marker.Data = []byte(time.Now().UTC().Format(time.RFC3339Nano))
	_, err := js.PublishMsg(marker, nats.ExpectLastSequence(0), nats.Context(ctx))
	switch {
	case err == nil:
		_, err = fmt.Fprintf(stdout, "wrote in %s its completion marker alone, a finished list that names no private project\n", bus.PrivateProjectsBucket)
		return printResult(stderr, err)
	case bus.IsCASConflict(err):
		return judgePrivateProjects(ctx, stdout, stderr, conn, js)
	}
	stderrf(stderr, "envoy-infra buckets create: write the completion marker in %s: %v\n", bus.PrivateProjectsBucket, err)
	return 1
}

// judgePrivateProjects reads a bucket that has held a message, and writes nothing. It reads the
// bucket as a listener does (privateProjects.read in cmd/listener): the stream's state from its
// leader, then each entry it holds, and judges the completion marker with bus.PrivateProjectsMarker.
// A marker that counts, one that the NATS server did not write and whose value is a time, holds a
// finished list, alone as an earlier run wrote it or with the project keys of a Dispatch beside the
// hub, and the run ends at 0, so the compose one-shot runs again at each start. A bucket without
// such a marker, one with a project's key alone above all, holds no list a listener takes and fails
// the run.
func judgePrivateProjects(ctx context.Context, stdout, stderr io.Writer, conn *nats.Conn, js nats.JetStreamContext) int {
	kv, err := bus.OpenKeyValue(ctx, conn, js, bus.PrivateProjectsBucket)
	if err != nil {
		stderrf(stderr, "envoy-infra buckets create: open %s: %v; nothing is written\n", bus.PrivateProjectsBucket, err)
		return 1
	}
	state, err := kv.ReadLeadersState(ctx)
	if err != nil {
		stderrf(stderr, "envoy-infra buckets create: read the state of %s from its stream's leader: %v; nothing is written\n", bus.PrivateProjectsBucket, err)
		return 1
	}
	held, err := kv.HeldEntriesFrom(ctx, ">", state)
	if err != nil {
		stderrf(stderr, "envoy-infra buckets create: list %s: %v; nothing is written\n", bus.PrivateProjectsBucket, err)
		return 1
	}
	named, other := 0, 0
	for _, entry := range held.Entries {
		switch key := entry.Key(); {
		case key == bus.PrivateProjectsSyncedKey:
		case projectKey.MatchString(key):
			named++
		default:
			other++
		}
	}
	marker := "no completion marker"
	switch found, counts := bus.PrivateProjectsMarker(held); {
	case found && counts:
		if named == 0 && other == 0 {
			_, err = fmt.Fprintf(stdout, "%s holds its completion marker alone, a finished list that names no private project: left as it is\n", bus.PrivateProjectsBucket)
		} else {
			_, err = fmt.Fprintf(stdout, "%s holds a finished list, its completion marker with %d project keys and %d other keys: left as it is\n", bus.PrivateProjectsBucket, named, other)
		}
		return printResult(stderr, err)
	case found:
		marker = "a completion marker that does not count (the NATS server wrote it, or its value is no time)"
	}
	stderrf(stderr, "envoy-infra buckets create: refused: %s has held messages, and holds %d project keys, %d other keys and %s; it is left as it is and nothing is written. "+
		"--empty-private-projects finishes only a list that no Dispatch writes; a hub that Dispatch serves gets its bucket from envoy-infra topology apply, or from create --private-projects-bucket, and its list from Dispatch's sync\n",
		bus.PrivateProjectsBucket, named, other, marker)
	return 1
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
