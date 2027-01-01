package writerhold

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
)

const missingStoreFlag = "missing-store"

type storesRead struct {
	missing, expectedAbsent, optInAbsent []string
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
	expected, declared := holdrecord.ExpectedAbsent(d), streamset.Declared(streamset.Settings{})
	for _, store := range stores {
		stream, _ := streamset.Find(declared, store)
		switch {
		case !slices.Contains(absent, store):
			if _, err := listedInfo(ctx, nc, store); err != nil {
				return storesRead{}, unknownf(StepStores, err, "STREAM.INFO of %s", store)
			}
		case slices.Contains(expected, store):
			read.expectedAbsent = append(read.expectedAbsent, store)
		case stream.OptIn():
			read.optInAbsent = append(read.optInAbsent, store)
		default:
			read.missing = append(read.missing, store)
		}
	}
	if len(read.missing) > 0 {
		if err := op.oneAccount(ctx, read.missing); err != nil {
			return storesRead{}, err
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

func releaseStores(ctx context.Context, op *Operator, d holdrecord.Done, holdID string, stdout io.Writer) error {
	read, err := op.readStores(ctx, d)
	if err != nil {
		return err
	}
	if len(read.missing) > 0 {
		return refusef(StepStores, "%s; put each back and run the same hold release again, or end the hold without them: envoy-infra hold abort --hold %s --reason R --nats URL... %s",
			lacks(read.missing), holdID, missingStoreArgs(read.missing))
	}
	for _, store := range read.expectedAbsent {
		fmt.Fprintf(stdout, "the hub does not hold %s, which was absent when the hold was set\n", store)
	}
	printOptInAbsent(stdout, read)
	return nil
}

func abortStores(ctx context.Context, op *Operator, d holdrecord.Done, named []string, stdout io.Writer) error {
	judged := d.Complete || len(named) > 0
	read, err := op.readStores(ctx, d)
	switch {
	case err != nil && judged:
		return err
	case err != nil:
		fmt.Fprintf(stdout, "the hub's stores were not compared with the table, and the abort goes on: %v\n", err)
		return nil
	case judged && len(read.missing) == 0:
		return refusef(StepStores, "the hub holds every store that the hold needs, so none is to be named: %s", withNoneMissing(d))
	case judged && !slices.Equal(named, read.missing):
		return refusef(StepStores, "%s; to end the hold without them, run the same hold abort with exactly: %s", lacks(read.missing), missingStoreArgs(read.missing))
	case len(read.missing) > 0:
		fmt.Fprintf(stdout, "%s; the abort ends the hold without them\n", lacks(read.missing))
	}
	printOptInAbsent(stdout, read)
	return nil
}

func printOptInAbsent(stdout io.Writer, read storesRead) {
	for _, store := range read.optInAbsent {
		fmt.Fprintf(stdout, "the hub does not hold %s, which is made only on request: make it again if the hub had it before the hold\n", store)
	}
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
