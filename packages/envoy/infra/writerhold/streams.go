package writerhold

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
)

// kvStreamPrefix begins the stream name of every KV bucket: bucket B is stream KV_B.
const kvStreamPrefix = "KV_"

// kvSubjects is the subject space of every KV bucket: bucket B's records are $KV.B.<key>.
const kvSubjects = "$KV.>"

// isProtectedStream reports whether name is a stream the hold protects: the notification stream
// and every KV bucket's stream, the ones the build names and any other.
func isProtectedStream(name string) bool {
	return name == bus.Stream || strings.HasPrefix(name, kvStreamPrefix)
}

// StreamReading is one protected stream as a step read it by name. Absent is true only for a
// stream the workflow declared absent and, in step 1's reading, one server answered `stream not
// found` (err_code 10059) for, which confirmAbsent checks under the held grant; a present stream
// carries its STREAM.INFO `created` time, `last_seq` and message count,
// which the postcheck compares after the command's last mutation.
type StreamReading struct {
	Name     string    `json:"name"`
	Absent   bool      `json:"absent,omitempty"`
	Created  time.Time `json:"created"`
	LastSeq  uint64    `json:"last_seq"`
	Messages uint64    `json:"messages"`
}

// ReadProtectedStreams is the preflight's stream reads (step 1), on nc, the operator's
// connection under the prepare grant: the STREAM.INFO of each of streamset.HoldStreams, by name.
// expectedAbsent names the protected streams the hold's workflow expects absent (the selection
// bucket for the cutover's first create-bucket, a buckets-recreate or buckets-restore target, and
// so on); for those alone `stream not found` is recorded as expected absence. It is one server's
// answer, and the prepare grant holds no STREAM.NAMES that could show more, so the caller confirms
// it under the held grant (confirmAbsent). The same answer for a stream the workflow does not
// declare stops the hold naming it, any other read error is UNKNOWN, and a
// present stream must show no sources, no mirror, no republish, no subject transform and
// allow_msg_schedules false, since a listener holding STREAM.UPDATE on a copied bucket could have
// set any of them before the hold, and each makes the server write the stream with no client. Such
// a stream stops the hold naming the stream, each setting and how to remove it before the hold
// (removeServerWrites). The readings, in streamset.HoldStreams' order, are what the postcheck
// compares against. With an error it answers those that it made first.
func ReadProtectedStreams(ctx context.Context, nc *nats.Conn, expectedAbsent []string) ([]StreamReading, error) {
	names := streamset.HoldStreams()
	declared := make(map[string]bool, len(expectedAbsent))
	for _, name := range expectedAbsent {
		if !slices.Contains(names, name) {
			return nil, unknownf(StepPreflight, nil, "the workflow declares %s absent, which is not a protected stream the preflight reads", name)
		}
		declared[name] = true
	}
	readings := make([]StreamReading, 0, len(names))
	for _, name := range names {
		info, found, err := StreamInfo(ctx, nc, name)
		if err != nil {
			return readings, unknownf(StepPreflight, err, "STREAM.INFO of %s", name)
		}
		if !found {
			if !declared[name] {
				return readings, refusef(StepPreflight, "%s answers `stream not found` (err_code %d), and the hold's workflow does not declare it absent", name, jetstream.JSErrCodeStreamNotFound)
			}
			readings = append(readings, StreamReading{Name: name, Absent: true})
			continue
		}
		if err := serverWriters(StepPreflight, info); err != nil {
			return readings, err
		}
		readings = append(readings, readingOf(info))
	}
	return readings, nil
}

// readingOf is the StreamReading of a present stream's info.
func readingOf(info streamset.Info) StreamReading {
	return StreamReading{Name: info.Config.Name, Created: info.Created, LastSeq: info.State.LastSeq, Messages: info.State.Msgs}
}

// serverWriters refuses, in step, a protected stream, info, that the server itself writes with no
// client (streamset.ServerWrites): one that sources or mirrors another stream, republishes,
// transforms its subjects or allows message schedules. The preflight and the postcheck run it.
func serverWriters(step string, info streamset.Info) error {
	return refuseServerWrites(step, info.Config.Name, streamset.ServerWrites(info))
}

// refuseServerWrites refuses, in step, the protected stream stream for writes, settings of its
// configuration through which the server writes it with no client, naming each, and nil for none.
// A message schedule's target must be one of its own stream's subjects (nats-server
// stream.go:6874-6906), so a schedule writes a protected subject only from a protected stream. At
// the preflight, the one step before the hold, the refusal also says how to remove them
// (removeServerWrites).
func refuseServerWrites(step, stream string, writes []streamset.ServerWrite) error {
	if len(writes) == 0 {
		return nil
	}
	named := make([]string, len(writes))
	for index, write := range writes {
		named[index] = write.String()
	}
	what := fmt.Sprintf("the protected stream %s has %s: the server writes it with no client, which the hold cannot fence", stream, strings.Join(named, "; "))
	if step == StepPreflight {
		what += "; " + removeServerWrites(stream, writes)
	}
	return refusef(step, "%s", what)
}

// removeServerWrites is how writes, the settings through which the server writes the protected
// stream stream with no client, are removed before the hold, as the preflight's refusal says it:
// the one place of that text. The operator's own grant holds no stream update before the hold
// (natsgrant.Operator's released and prepare phases), and the hold cannot be set while one of them
// stands, so the update is a client's whose own grant holds STREAM.UPDATE of the stream: on a hub
// beside the auth service, which refuses every other static user at the render check, that
// listener's or Dispatch's token through it (natsgrant.KVWrite), and only while the broker's
// BROKER_NATS_STREAMS_OPERATOR_MADE is false (natsgrant.ForCallout). Once it is true, the topology
// Job alone still updates a stream outside a hold, one of its table (natsgrant.Topology), and
// `envoy-infra topology apply` sets that stream back to its row. The command is natscli's
// stream edit, which reads the stream's configuration (STREAM.INFO) and sends it back without the
// setting (STREAM.UPDATE): natscli 0.5.0 is its first release whose --no-republish removes a
// republish, and for a KV_ stream it asks to go on even with --force. It removes a republish, a
// subject transform and a mirror; no command removes sources or message schedules, which only a
// person can remove.
func removeServerWrites(stream string, writes []streamset.ServerWrite) string {
	var removable, flags, personal []string
	for _, write := range writes {
		switch write.Setting {
		case streamset.SettingRePublish:
			removable, flags = append(removable, write.Setting), append(flags, "--no-republish")
		case streamset.SettingSubjectTransform:
			removable, flags = append(removable, write.Setting), append(flags, "--no-transform")
		case streamset.SettingMirror:
			removable, flags = append(removable, write.Setting), append(flags, "--no-mirror")
		default:
			personal = append(personal, write.Setting)
		}
	}
	var parts []string
	if len(removable) > 0 {
		afterwards := "no client outside a hold can remove it, and a person decides"
		if bus.MissingStoreRepair(stream) == bus.RepairTopologyJob {
			afterwards = "the topology Job alone can remove it outside a hold: envoy-infra topology apply sets the stream back to its row"
		}
		parts = append(parts,
			fmt.Sprintf("remove %s before the hold with the credential of a client whose grant holds STREAM.UPDATE of %s (that listener's or Dispatch's token through the auth service, while the broker's BROKER_NATS_STREAMS_OPERATOR_MADE is false), with natscli 0.5.0 or later, answering yes to its question for a KV stream: nats stream edit %s %s --force",
				strings.Join(removable, " and "), stream, stream, strings.Join(flags, " ")),
			"once BROKER_NATS_STREAMS_OPERATOR_MADE is true, or the hub's streamsOperatorMade input is, "+afterwards)
	}
	if len(personal) > 0 {
		parts = append(parts, fmt.Sprintf("no command removes %s: only a person can remove it", strings.Join(personal, " and ")))
	}
	return strings.Join(parts, "; ")
}

// streamInfoWithin bounds how long StreamInfo sends a STREAM.INFO again while nothing answers it: a
// clustered stream's info is answered by its group's leader, so a request sent while the group
// elects one, after a server's restart or a restore, draws no answer within streams.RequestWait or
// "no responders".
const streamInfoWithin = 60 * time.Second

// StreamInfo is the STREAM.INFO of stream name (streams.StreamInfo, the one read of it, which reads
// the answer's err_code as the server sent it), sent again, each within streams.RequestWait, while
// no answer comes, within streamInfoWithin. found is false for `stream not found` (err_code 10059)
// alone; any other error answer, an answer that does not decode, one for another stream, a read the
// hub refuses nc's login, or no answer within streamInfoWithin, is the error. A request that the window's own deadline ends is
// no answer of the hub's, so when one ends the window, the error is the attempt's before it (no
// responders, say), the hub's last word. The hold's preflight and postcheck read each protected
// stream through it, and `envoy-infra buckets` each bucket it may create.
func StreamInfo(ctx context.Context, nc requester, name string) (streamset.Info, bool, error) {
	within, cancel := context.WithTimeout(ctx, streamInfoWithin)
	defer cancel()
	var last error
	for {
		info, found, err := streams.StreamInfo(within, deniable{nc}, name)
		if err == nil || !streamUnanswered(err) {
			return info, found, err
		}
		if within.Err() != nil {
			if last != nil && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
				err = last
			}
			return streamset.Info{}, false, err
		}
		last = err
		select {
		case <-within.Done():
			return streamset.Info{}, false, last
		case <-time.After(restartPoll):
		}
	}
}

// streamUnanswered reports whether err is a JetStream request no server answered: its bound ran
// out, or no responder took it. Not `unanswered`: forcedorder_test.go, built under odatrace, has
// its own.
func streamUnanswered(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, nats.ErrTimeout) || errors.Is(err, nats.ErrNoResponders)
}

// streamReplies is what every reply to one STREAM.INFO said, within its window.
type streamReplies struct {
	// Found are the replies that hold the stream; NotFound the 10059 ones.
	Found, NotFound int
	// Other is the first reply that is neither, an error any other code or a body that does not
	// decode; nil for none.
	Other error
}

const hubRoundTrip = 5 * time.Second

type streamRepliesConn interface {
	LastError() error
	NewInbox() string
	SubscribeSync(string) (*nats.Subscription, error)
	PublishRequest(string, string, []byte) error
	FlushWithContext(context.Context) error
	Stats() nats.Statistics
	Status() nats.Status
}

// streamInfoReplies sends one STREAM.INFO of name on an inbox of its own and reads every reply
// within window, each as streams.DecodeStreamInfo reads one: with a stream's group
// leaderless, each member that knows the group answers itself (nats-server
// jetstream_api.go:2100-2134), a member with the stream answering it and one without a local copy
// answering 10059 (2165-2178), so the first reply alone says nothing of the others. It waits the
// whole window, and only the window's own deadline ends the reading cleanly: any other end of it,
// a closed connection, a subscription the client dropped as a slow consumer or the hub's refusal of
// the request, is its error, since the replies read until then may not be every member's. So is a
// connection that was not one and the same from the request to the window's end: nats.go keeps a
// request made between two dials until it is connected again, which the window would not wait for,
// and the replies on their way to a connection that ends are lost. At the window's end the hub
// answers a ping within hubRoundTrip, with no reply before it that the window missed. The window
// starts after the request, since every call on the connection waits for a dial in progress.
func streamInfoReplies(ctx context.Context, nc streamRepliesConn, name string, window time.Duration) (streamReplies, error) {
	subject := fmt.Sprintf(natsserver.JSApiStreamInfoT, name)
	inbox := nc.NewInbox()
	sub, err := nc.SubscribeSync(inbox)
	if err != nil {
		return streamReplies{}, fmt.Errorf("subscribe to the replies of %s: %w", subject, err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	var replies streamReplies
	err = untilDenied(ctx, nc, subject, func(undenied context.Context) error {
		reconnects := nc.Stats().Reconnects
		if nc.Status() != nats.CONNECTED {
			return fmt.Errorf("request %s: the connection to the hub is down", subject)
		}
		if err := nc.PublishRequest(subject, inbox, nil); err != nil {
			return fmt.Errorf("request %s: %w", subject, err)
		}
		within, cancel := context.WithTimeout(undenied, window)
		defer cancel()
		for {
			msg, err := sub.NextMsgWithContext(within)
			switch {
			case err == nil:
			case ctx.Err() != nil:
				return fmt.Errorf("request %s: %w", subject, ctx.Err())
			case within.Err() != nil && errors.Is(err, context.DeadlineExceeded):
				if err := unbrokenWindow(undenied, nc, sub, reconnects); err != nil {
					return fmt.Errorf("read the replies of %s within its window: %w", subject, err)
				}
				return nil
			default:
				return fmt.Errorf("read the replies of %s within its window: %w", subject, err)
			}
			switch _, found, err := streams.DecodeStreamInfo(name, msg.Data); {
			case err != nil:
				if replies.Other == nil {
					replies.Other = err
				}
			case !found:
				replies.NotFound++
			default:
				replies.Found++
			}
		}
	})
	if err != nil {
		return streamReplies{}, err
	}
	return replies, nil
}

func unbrokenWindow(ctx context.Context, nc streamRepliesConn, sub *nats.Subscription, reconnects uint64) error {
	// nats.go reports a line that died without closing as connected until its pings fail, minutes later.
	within, cancel := context.WithTimeout(ctx, hubRoundTrip)
	defer cancel()
	if err := nc.FlushWithContext(within); err != nil {
		return fmt.Errorf("the connection to the hub gave no answer at its end, so a reply can be lost: %w", err)
	}
	if nc.Status() != nats.CONNECTED || nc.Stats().Reconnects != reconnects {
		return errors.New("the connection to the hub was lost in it, so a reply can be too")
	}
	late, _, err := sub.Pending()
	if err != nil {
		return err
	}
	if late > 0 {
		return fmt.Errorf("the connection to the hub brought %d more after its end", late)
	}
	return nil
}
