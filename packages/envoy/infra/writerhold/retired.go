package writerhold

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/topology"
)

// retiredPrefix begins the key by which a held command's journal entries name a retired stream: its
// intent, that the run is about to delete it, and its done entry, that the hub did.
const retiredPrefix = "retired."

var mutation = os.Getenv("RETIRED_CONTROL")

// findRetired reads which streams of the retired list the hub holds and this run is to delete (due),
// each by its name with what it stores. It leaves out, and prints, one whose place a row has taken: a
// row of its name, or one that captures a subject it captures too, whose messages a new stream may
// still be waiting for. gone are the streams the hub holds no more whose delete an earlier run of the
// hold named in its intent and no entry of d records as done, since that run was cut before its own.
func (c HeldCommand) findRetired(ctx context.Context, nc *nats.Conn, d holdrecord.Done, stdout io.Writer) (due, gone map[string]string, err error) {
	rows, retired := c.rows, c.retired
	if rows == nil {
		rows = topology.Declared()
	}
	if retired == nil {
		retired = topology.Retired()
	}
	unread := func(err error) error { return unknownf(StepRetired, err, "read the retired streams the hub holds") }
	names, err := streams.ListStreamNames(ctx, nc)
	if err != nil {
		return nil, nil, unread(err)
	}
	due, gone = map[string]string{}, map[string]string{}
	var present []string
	for _, stream := range retired {
		switch {
		case slices.Contains(names, stream.Name):
			present = append(present, stream.Name)
		case mutation != "unrecorded" && deleteUnrecorded(d, stream.Name):
			gone[stream.Name] = "by an earlier run of this hold, which was cut before it recorded that"
		}
	}
	if len(present) == 0 {
		return due, gone, nil
	}
	// The held grant reads the info of declared streams alone, and every stream's in the one list.
	listed, _, err := streams.ListStreams(ctx, nc, nil)
	if err != nil {
		return nil, nil, unread(err)
	}
	for _, info := range listed {
		name := info.Config.Name
		if !slices.Contains(present, name) {
			continue
		}
		if why := successor(rows, info.Config); why != "" {
			fmt.Fprintf(stdout, "KEPT the retired stream %s: %s\n", name, why)
			continue
		}
		consumers, err := streams.ListConsumers(ctx, nc, name)
		if err != nil {
			return nil, nil, unread(err)
		}
		readers := make([]string, len(consumers))
		for i, consumer := range consumers {
			readers[i] = consumer.Name
		}
		due[name] = fmt.Sprintf("%d messages, %d bytes, consumers [%s]", info.State.Msgs, info.State.Bytes, strings.Join(readers, ", "))
	}
	return due, gone, nil
}

func deleteUnrecorded(d holdrecord.Done, stream string) bool {
	named := false
	for _, op := range d.Ops {
		if _, recorded := op.Outputs[retiredPrefix+stream]; recorded {
			return false
		}
		_, intended := op.Inputs[retiredPrefix+stream]
		named = named || intended
	}
	return named
}

// successor is the row that takes the place of the stream config describes, and why it does, and
// empty for none.
func successor(rows []topology.Store, config nats.StreamConfig) string {
	if mutation == "successor" {
		return ""
	}
	for _, row := range rows {
		if row.Name() == config.Name {
			return "the table declares " + row.Name() + " again"
		}
		for _, capture := range row.Config().Subjects {
			for _, subject := range config.Subjects {
				if mutation != "overlap" && topology.SubjectsOverlap(capture, subject) {
					return fmt.Sprintf("the table declares %s, whose subject %s overlaps its %s", row.Name(), capture, subject)
				}
			}
		}
	}
	return ""
}

// deleteRetired deletes each stream of due, its consumers and messages with it, and returns what it
// deleted, as a stop's record names it, beside the error of a delete the hub did not confirm, which
// may have landed all the same.
func deleteRetired(ctx context.Context, nc *nats.Conn, due map[string]string, stdout io.Writer) (string, error) {
	var deleted []string
	for _, name := range slices.Sorted(maps.Keys(due)) {
		if err := streams.Request(ctx, nc, "$JS.API.STREAM.DELETE."+name, nil, nil); err != nil {
			deleted = append(deleted, "the delete of the retired stream "+name+" was sent and not confirmed")
			return strings.Join(deleted, "; "), unknownf(StepRetired, err, "delete %s", name)
		}
		fmt.Fprintf(stdout, "DELETED the retired stream %s: %s\n", name, due[name])
		deleted = append(deleted, "deleted the retired stream "+name)
	}
	return strings.Join(deleted, "; "), nil
}

// withRetired is entry, a journal entry's inputs or outputs, with each of retired under what the run
// did or is about to do to it.
func withRetired(entry map[string]string, did string, retired map[string]string) map[string]string {
	if len(retired) == 0 {
		return entry
	}
	named := maps.Clone(entry)
	if named == nil {
		named = make(map[string]string, len(retired))
	}
	for name, stored := range retired {
		named[retiredPrefix+name] = did + ": " + stored
	}
	return named
}
