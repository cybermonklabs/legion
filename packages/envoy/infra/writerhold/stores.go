package writerhold

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
)

const missingStoreFlag = "missing-store"

type storesRead struct {
	missing, expectedAbsent, found []string
}

func tableStores() []string {
	names := streamset.HoldStreams()
	for _, stream := range streamset.Declared(streamset.Settings{}) {
		if !stream.Transient && !slices.Contains(names, stream.Name) {
			names = append(names, stream.Name)
		}
	}
	slices.Sort(names)
	return names
}

func readStoresMadeOnRequest(ctx context.Context, nc *nats.Conn) ([]StreamReading, error) {
	var readings []StreamReading
	for _, stream := range streamset.Declared(streamset.Settings{}) {
		if !stream.OptIn() {
			continue
		}
		_, found, err := StreamInfo(ctx, nc, stream.Name)
		if loginDenied(err) {
			return readings, unknownf(StepPreflight, err, "the hub refuses the operator the STREAM.INFO of %s, which a broker older than this command does not grant before the hold: deploy the broker first, then run the command again", stream.Name)
		}
		if err != nil {
			return readings, unknownf(StepPreflight, err, "STREAM.INFO of %s", stream.Name)
		}
		readings = append(readings, StreamReading{Name: stream.Name, Absent: !found})
	}
	return readings, nil
}

func (op *Operator) readStores(ctx context.Context, d holdrecord.Done) (storesRead, error) {
	nc, err := op.Connect(ctx)
	if err != nil {
		return storesRead{}, unknownf(StepStores, err, "connect to read which stores the hub has")
	}
	defer nc.Close()
	within, cancel := context.WithTimeout(ctx, streamInfoWithin)
	defer cancel()
	stores := tableStores()
	absent, err := AbsentStreams(within, nc, StepStores, stores, MissingAccepted(d.Workflow))
	if err != nil {
		return storesRead{}, err
	}
	var read storesRead
	expected := holdrecord.ExpectedAbsent(d)
	for _, store := range expected {
		if !slices.Contains(absent, store) {
			read.found = append(read.found, store)
		}
	}
	for _, store := range stores {
		switch {
		case !slices.Contains(absent, store):
			if _, err := listedInfo(ctx, nc, store); err != nil {
				return read, unknownf(StepStores, err, "STREAM.INFO of %s", store)
			}
		case slices.Contains(expected, store):
			read.expectedAbsent = append(read.expectedAbsent, store)
		default:
			read.missing = append(read.missing, store)
		}
	}
	if len(read.missing) > 0 {
		if err := op.oneAccount(ctx, read.missing); err != nil {
			return read, err
		}
	}
	return read, nil
}

func (op *Operator) oneAccount(ctx context.Context, unlisted []string) error {
	what := fmt.Sprintf("the operator's login finds no %s", strings.Join(unlisted, ", "))
	render, err := readRender(ctx, op.Hub.Host, StepStores)
	if err != nil {
		return unknownf(StepStores, err, "%s, and whether the hub has more than one account could not be read", what)
	}
	for _, server := range render.Servers {
		if keys := accountKeys(render.parsed[server]); len(keys) > 0 {
			return unknownf(StepStores, nil, "%s, and %s's configuration declares accounts (%s): the operator's login reads its own account's stores alone, so a store outside it is not known to be missing",
				what, server, strings.Join(keys, ", "))
		}
	}
	return nil
}

func releaseStores(ctx context.Context, op *Operator, d holdrecord.Done, holdID string, stdout io.Writer) ([]string, error) {
	read, err := op.readStores(ctx, d)
	if err != nil {
		return read.found, err
	}
	if len(read.missing) > 0 {
		return read.found, refusef(StepStores, "%s; put each back and run the same hold release again, or end the hold without them: envoy-infra hold abort --hold %s --reason R --nats URL... %s",
			lacks(read.missing), holdID, missingStoreArgs(read.missing))
	}
	for _, store := range read.expectedAbsent {
		fmt.Fprintf(stdout, "the hub does not hold %s, which was absent when the hold was set\n", store)
	}
	return read.found, nil
}

func abortStores(ctx context.Context, op *Operator, d holdrecord.Done, named []string, stdout io.Writer) ([]string, error) {
	judged := d.Complete || len(named) > 0
	read, err := op.readStores(ctx, d)
	switch {
	case err != nil && judged:
		return read.found, err
	case err != nil:
		fmt.Fprintf(stdout, "the hub's stores were not compared with the table, and the abort goes on: %v\n", err)
	case judged && len(read.missing) == 0:
		return read.found, refusef(StepStores, "the hub holds every store that the hold needs, so none is to be named: %s", withNoneMissing(d))
	case judged && !slices.Equal(named, read.missing):
		return read.found, refusef(StepStores, "%s; to end the hold without them, run the same hold abort with exactly: %s", lacks(read.missing), missingStoreArgs(read.missing))
	case len(read.missing) > 0:
		fmt.Fprintf(stdout, "%s; the abort ends the hold without them\n", lacks(read.missing))
	}
	return read.found, nil
}

func withNoneMissing(d holdrecord.Done) string {
	if d.Complete {
		return "the record is complete, so run hold release"
	}
	return "run the same hold abort without --" + missingStoreFlag
}

func lacks(stores []string) string {
	return "the hub lacks " + strings.Join(stores, ", ")
}

func missingStoreArgs(stores []string) string {
	args := make([]string, len(stores))
	for i, store := range stores {
		args[i] = "--" + missingStoreFlag + " " + store
	}
	return strings.Join(args, " ")
}
