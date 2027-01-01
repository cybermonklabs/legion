package writerhold

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/streamset"
)

// AbsentStreams are those of names that the hub does not have, read on nc, whose login must hold
// STREAM.NAMES. The hub's names, read whole, decide, and never one `stream not found`: while a
// stream's group has no leader, each member that knows the group answers its STREAM.INFO, and one
// without a copy answers that of a stream that is there (nats-server jetstream_api.go:2165-2178).
// A stream that the names do not list is absent.
//
// dead are the streams that a restore which died may have left (MissingAccepted): the names list
// such a stream's assignment, though no member has the stream and its group never gets a leader. A
// listed stream of dead is absent too when each reply to its STREAM.INFO, within
// streams.RequestWait on one unbroken connection (streamInfoReplies), is `stream not found`.
//
// A read of the names that draws no answer is made again until ctx ends, so ctx is the bound. Its
// end, the hub's refusal of a read, which ends it at once, and replies that cannot be read whole
// are UNKNOWN in step.
func AbsentStreams(ctx context.Context, nc *nats.Conn, step string, names, dead []string) ([]string, error) {
	absent, err := absentStreams(ctx, nc, streams.RequestWait, names, dead)
	if err != nil {
		return nil, unknownf(step, err, "which of %s the hub does not have", strings.Join(names, ", "))
	}
	return absent, nil
}

func absentStreams(ctx context.Context, nc *nats.Conn, window time.Duration, names, dead []string) ([]string, error) {
	listed, err := awaitStreamNames(ctx, nc)
	if err != nil {
		return nil, err
	}
	var absent []string
	for _, name := range names {
		if slices.Contains(listed, name) {
			if !slices.Contains(dead, name) {
				continue
			}
			replies, err := streamInfoReplies(ctx, nc, name, window)
			if err != nil {
				return nil, fmt.Errorf("whether a member has %s, which a dead restore may have left: %w", name, err)
			}
			if replies.Found > 0 || replies.Other != nil || replies.NotFound == 0 {
				continue
			}
		}
		absent = append(absent, name)
	}
	return absent, nil
}

func awaitStreamNames(ctx context.Context, nc *nats.Conn) ([]string, error) {
	var last error
	for {
		names, err := streams.ListStreamNames(ctx, deniable{nc})
		if err == nil || loginDenied(err) {
			return names, err
		}
		if last == nil || ctx.Err() == nil {
			last = err
		}
		select {
		case <-ctx.Done():
			return nil, last
		case <-time.After(restartPoll):
		}
	}
}

func confirmAbsent(ctx context.Context, nc *nats.Conn, step string, window time.Duration, step1 []StreamReading, dead []string) ([]string, error) {
	read := readAbsent(step1)
	if len(read) == 0 {
		return nil, nil
	}
	within, cancel := context.WithTimeout(ctx, streamInfoWithin)
	defer cancel()
	absent, err := absentStreams(within, nc, window, read, dead)
	if err != nil {
		return nil, unknownf(step, err, "whether the hub has no %s, which one server answered `stream not found`", strings.Join(read, ", "))
	}
	listed := slices.DeleteFunc(read, func(name string) bool { return slices.Contains(absent, name) })
	if len(listed) > 0 {
		return listed, unknownf(step, nil, "one server answered `stream not found` for %s, and the hub lists it: run the command again", strings.Join(listed, ", "))
	}
	return nil, nil
}

func listedInfo(ctx context.Context, nc *nats.Conn, name string) (streamset.Info, error) {
	within, cancel := context.WithTimeout(ctx, streamInfoWithin)
	defer cancel()
	for missed := false; ; missed = true {
		info, found, err := StreamInfo(within, nc, name)
		if err == nil && found || err != nil && (!missed || within.Err() == nil) {
			return info, err
		}
		select {
		case <-within.Done():
			return streamset.Info{}, fmt.Errorf("the hub lists %s, and until the end of the wait for it each answer to its STREAM.INFO was `stream not found`", name)
		case <-time.After(restartPoll):
		}
	}
}

// absentAssignments accepts missing, the names one STREAM.LIST page answered `missing`, only when
// each is a stream of accepted that no reply to its STREAM.INFO, within window,
// finds (absentOnEveryMember), in step: a name outside accepted is UNKNOWN as any list that is not
// whole, and so is one absentOnEveryMember does not find absent. A dead restore's leftover has no
// stream on any member, so every reply is 10059.
func absentAssignments(ctx context.Context, nc *nats.Conn, step string, window time.Duration, missing, accepted []string) error {
	for _, name := range missing {
		if !slices.Contains(accepted, name) {
			return unknownf(step, nil, "%s answered missing %v: the list is not complete", natsserver.JSApiStreamList, missing)
		}
		if err := absentOnEveryMember(ctx, nc, step, window, name, fmt.Sprintf("%s answered %s missing", natsserver.JSApiStreamList, name)); err != nil {
			return err
		}
	}
	return nil
}

// absentOnEveryMember is nil when every reply to stream name's STREAM.INFO, within window
// (streamInfoReplies), answers it not found (err_code 10059), with at least one reply: the
// census's absence rule for a stream a listing left out, seen, which each error names. Any other
// reading is UNKNOWN in step: a member that answers it present (a leaderless group's members each
// answer, and only the one with a local copy finds it), a reply of any other error, and no reply.
func absentOnEveryMember(ctx context.Context, nc *nats.Conn, step string, window time.Duration, name, seen string) error {
	replies, err := streamInfoReplies(ctx, nc, name, window)
	switch {
	case err != nil:
		return unknownf(step, err, "%s, and its STREAM.INFO did not answer", seen)
	case replies.Found > 0:
		return unknownf(step, nil, "%s, and %d of the %d replies to its STREAM.INFO answer it present: the list is not complete",
			seen, replies.Found, replies.Found+replies.NotFound)
	case replies.Other != nil:
		return unknownf(step, replies.Other, "%s, and a reply to its STREAM.INFO is neither the stream nor not found", seen)
	case replies.NotFound == 0:
		return unknownf(step, nil, "%s, and its STREAM.INFO had no reply within %s", seen, window)
	}
	return nil
}
