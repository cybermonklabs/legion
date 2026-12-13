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
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// kvStreamPrefix begins the stream name of every KV bucket: bucket B is stream KV_B.
const kvStreamPrefix = "KV_"

// kvSubjects is the subject space of every KV bucket: bucket B's records are $KV.B.<key>.
const kvSubjects = "$KV.>"

// declaredStoreStreams are the backing streams of every store topology.Declared names
// (topology.Store.Name), read once.
var declaredStoreStreams = func() []string {
	stores := topology.Declared()
	names := make([]string, len(stores))
	for index, store := range stores {
		names[index] = store.Name()
	}
	return names
}()

// isProtectedStream reports whether name is a stream the hold protects: the notification stream,
// every KV bucket's stream and every object store's (topology.ObjectStoreStreamPrefix), the ones
// the build names and any other, the backing stream of every other store topology.Declared
// names, ENVOY_CI_REVISIONS and ENVOY_MEASURE among them, and every stream the steps read by name
// under ctx's declarations (protectedStreamNames), the destination and the origin of each
// declared consumer source among them. The writer census and the postcheck's census refuse a
// server write aimed at any of them or at its subjects. It is wider than streamset.HoldStreams,
// the streams the preflight and the postcheck read by name, beside the extra streams a held
// command names, each one of these (heldStreamNames).
func isProtectedStream(ctx context.Context, name string) bool {
	return name == bus.Stream || name == streamset.MailboxStream || strings.HasPrefix(name, kvStreamPrefix) || strings.HasPrefix(name, topology.ObjectStoreStreamPrefix) ||
		slices.Contains(declaredStoreStreams, name) || slices.Contains(protectedStreamNames(ctx), name)
}

// StreamReading is one protected stream as a step read it by name. Absent is true only for a
// stream the server answered `stream not found` (err_code 10059) for and the workflow declared
// absent; a present stream carries its STREAM.INFO `created` time, `last_seq` and message count,
// which the postcheck compares after the command's last mutation.
type StreamReading struct {
	Name     string    `json:"name"`
	Absent   bool      `json:"absent,omitempty"`
	Created  time.Time `json:"created"`
	LastSeq  uint64    `json:"last_seq"`
	Messages uint64    `json:"messages"`
	// source is the held command's bound drain proof, absent from preflight and JSON readings.
	source *sourceBaseline
}

// ReadProtectedStreams is the preflight's stream reads (step 1), on nc, the operator's
// connection under the prepare grant: the STREAM.INFO of each of streamset.HoldStreams, by name,
// and of streamset.MailboxStream when the build declares it (readStreams). expectedAbsent names the
// protected streams the hold's workflow expects absent (the
// selection bucket for the cutover's first create-bucket, a buckets-create target, and so on); for
// those alone `stream not found` is recorded as expected absence. An absent stream the workflow
// does not declare stops the hold naming it, any other read error is UNKNOWN, and a present stream
// must show no sources, no mirror, no republish, no subject transform, allow_msg_schedules false and no subject_delete_marker_ttl,
// since a listener holding STREAM.UPDATE on a copied bucket could have set any of them before the
// hold, and each makes the server write the stream with no client. Such a stream stops the hold
// naming the stream, each setting and how to remove it before the hold (removeServerWrites). The
// exceptions are the declared mailbox's exact republish and a row's exact consumer source, both
// requiring the complete inventory's disjointness proof (disjointInventory). The
// readings, in streamset.HoldStreams' order, are what the postcheck compares against.
func ReadProtectedStreams(ctx context.Context, nc *nats.Conn, expectedAbsent []string) ([]StreamReading, error) {
	return readStreams(ctx, nc, protectedStreamNames(ctx), expectedAbsent)
}

// heldStreamNames are the streams a held command reads by name on the operator's connection under
// the held grant, right before its change and again in its postcheck (RunHeld, Postcheck):
// streamset.HoldStreams, then each of extra in its order (HeldCommand.ExtraStreams), protected
// streams outside streamset.HoldStreams whose STREAM.INFO the held grant alone holds, as it alone
// holds the CI events stream's (topology.CIEventsStream). The preflight, under the prepare grant,
// reads none of extra. An extra stream that is not a protected stream (isProtectedStream), or that
// streamset.HoldStreams or an earlier entry of extra names already, is UNKNOWN.
func heldStreamNames(ctx context.Context, extra []string) ([]string, error) {
	names := protectedStreamNames(ctx)
	for _, name := range extra {
		if !isProtectedStream(ctx, name) {
			return nil, unknownf(StepPreflight, nil, "the command names %s among the streams only the held grant reads, which is not a protected stream", name)
		}
		if slices.Contains(names, name) {
			return nil, unknownf(StepPreflight, nil, "the command names %s among the streams only the held grant reads, which its reading reads already", name)
		}
		names = append(names, name)
	}
	return names, nil
}

// readStreams reads the STREAM.INFO of each of names, by name, in its order, on nc (StreamInfo):
// the preflight's reading of streamset.HoldStreams (ReadProtectedStreams) and a held command's own
// reading of those and its extra streams (heldStreamNames). expectedAbsent names the streams for
// which alone `stream not found` is recorded as expected absence, each one of names; one that is
// not is UNKNOWN. An absent stream expectedAbsent does not name stops the step naming it, any other
// read error is UNKNOWN, and a present stream the server writes with no client is refused
// (serverWriters). The readings are in names' order.
func readStreams(ctx context.Context, nc *nats.Conn, names, expectedAbsent []string) ([]StreamReading, error) {
	declared := make(map[string]bool, len(expectedAbsent))
	for _, name := range expectedAbsent {
		if !slices.Contains(names, name) {
			return nil, unknownf(StepPreflight, nil, "the workflow declares %s absent, which is not a protected stream the step reads", name)
		}
		declared[name] = true
	}
	readings := make([]StreamReading, 0, len(names))
	for _, name := range names {
		info, found, err := StreamInfo(ctx, nc, name)
		if err != nil {
			return nil, unknownf(StepPreflight, err, "STREAM.INFO of %s", name)
		}
		if !found {
			if !declared[name] {
				return nil, refusef(StepPreflight, "%s is absent (stream not found, err_code %d), and the hold's workflow does not declare it absent", name, jetstream.JSErrCodeStreamNotFound)
			}
			readings = append(readings, StreamReading{Name: name, Absent: true})
			continue
		}
		if err := serverWriters(ctx, nc, StepPreflight, info, nil); err != nil {
			return nil, err
		}
		readings = append(readings, readingOf(info))
	}
	if err := disjointInventory(ctx, nc, StepPreflight, presentStreams(readings)); err != nil {
		return nil, err
	}
	return readings, nil
}

// readingOf is the StreamReading of a present stream's info.
func readingOf(info streamset.Info) StreamReading {
	return StreamReading{Name: info.Config.Name, Created: info.Created, LastSeq: info.State.LastSeq, Messages: info.State.Msgs}
}

// classifyServerWrites is the hold's one reading of the settings through which the server writes
// a stream with no client, streamset.ServerWrites: the preflight and the postcheck (serverWriters)
// and the census (writersInside) refuse a protected stream by it. It is a variable only so that
// TestHoldRefusesAProtectedStoreWithSubjectDeleteMarkers can show that a classification without
// subject_delete_marker_ttl lets a marker-enabled protected stream through all three.
var classifyServerWrites = streamset.ServerWrites

// serverWriters refuses, in step, a protected stream, info, that the server itself writes with no
// client (classifyServerWrites): one that sources or mirrors another stream, republishes,
// transforms its subjects, allows message schedules or stores subject delete markers. The
// preflight and the postcheck run it. A seal and an enabled message TTL without a declaration are
// refused too. Only the exactly declared mailbox republish and consumer source are left out;
// sourceAdmission reads the origin and its epoch consumer without changing either. baseline is
// a kept destination's drain proof, nil otherwise; admission's origin read also checks its identity.
func serverWriters(ctx context.Context, nc *nats.Conn, step string, info streamset.Info, baseline *sourceBaseline) error {
	if err := mailboxSettings(ctx, step, info); err != nil {
		return err
	}
	declared, _ := streamset.Find(streamDeclarations(ctx), info.Config.Name)
	if info.Config.Sealed {
		return refusef(step, "the protected stream %s is sealed", info.Config.Name)
	}
	if info.Config.AllowMsgTTL && !declared.Config.AllowMsgTTL {
		return refusef(step, "the protected stream %s has undeclared allow_msg_ttl", info.Config.Name)
	}
	writes := classifyServerWrites(info)
	if streamset.AdmitsMailboxRepublish(declared, info) {
		writes = slices.DeleteFunc(writes, func(write streamset.ServerWrite) bool { return write.Setting == streamset.SettingRePublish })
	}
	if declared.Source != nil && len(info.Config.Sources) > 0 {
		admitted, err := sourceAdmission(ctx, nc, step, declared, info, baseline)
		if err != nil {
			return err
		}
		if admitted {
			writes = slices.DeleteFunc(writes, func(write streamset.ServerWrite) bool { return write.Setting == streamset.SettingSources })
		}
	}
	return refuseServerWrites(step, info.Config.Name, writes)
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
// beside the auth service, which refuses every other static user at the render check, the topology
// service's token through it (natsgrant.Topology, the identity `envoy-infra topology apply`
// connects as), and only while the broker's BROKER_NATS_STREAMS_OPERATOR_MADE is false
// (natsgrant.ForCallout). No serving grant, a listener's or Dispatch's, holds a stream's update
// (natsgrant.KVWrite). The command is natscli's stream edit, which reads the stream's
// configuration (STREAM.INFO) and sends it back without the setting (STREAM.UPDATE), under the
// topology service's inbox prefix (natsgrant.TopologyInbox), the one its grant subscribes:
// natscli 0.5.0 is its first release whose --no-republish removes a republish, and for a KV_
// stream it asks to go on even with --force. It removes a republish, a subject transform and a
// mirror; no command removes sources, message schedules or subject_delete_marker_ttl, which only a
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
		parts = append(parts,
			fmt.Sprintf("remove %s before the hold with the credential of a client whose grant holds STREAM.UPDATE of %s (the topology service's token through the auth service, while the broker's BROKER_NATS_STREAMS_OPERATOR_MADE is false), with natscli 0.5.0 or later, answering yes to its question for a KV stream: nats stream edit %s %s --force --inbox-prefix %s",
				strings.Join(removable, " and "), stream, stream, strings.Join(flags, " "), natsgrant.TopologyInbox),
			"once BROKER_NATS_STREAMS_OPERATOR_MADE is true, or the hub's streamsOperatorMade input is, no client outside a hold can remove it, and a person decides")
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
// alone; any other error answer, an answer that does not decode, one for another stream, or no
// answer within streamInfoWithin, is the error. A request that the window's own deadline ends is
// no answer of the hub's, so when one ends the window, the error is the attempt's before it (no
// responders, say), the hub's last word. The hold's preflight and postcheck read each protected
// stream through it, and `envoy-infra buckets` each bucket it may create.
func StreamInfo(ctx context.Context, nc *nats.Conn, name string) (streamset.Info, bool, error) {
	within, cancel := context.WithTimeout(ctx, streamInfoWithin)
	defer cancel()
	var last error
	for {
		info, found, err := streams.StreamInfo(within, nc, name)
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

// streamInfoReplies sends one STREAM.INFO of name on an inbox of its own and reads every reply
// within streams.RequestWait, each as streams.DecodeStreamInfo reads one: with a stream's group
// leaderless, each member that knows the group answers itself (nats-server
// jetstream_api.go:2100-2134), a member with the stream answering it and one without a local copy
// answering 10059 (2165-2178), so the first reply alone says nothing of the others. It waits the
// whole window, and only the window's own deadline ends the reading cleanly: any other end of it,
// a closed connection or a subscription the client dropped as a slow consumer, is its error, since
// the replies read until then may not be every member's.
func streamInfoReplies(ctx context.Context, nc *nats.Conn, name string) (streamReplies, error) {
	subject := fmt.Sprintf(natsserver.JSApiStreamInfoT, name)
	inbox := nc.NewInbox()
	sub, err := nc.SubscribeSync(inbox)
	if err != nil {
		return streamReplies{}, fmt.Errorf("subscribe to the replies of %s: %w", subject, err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := nc.PublishRequest(subject, inbox, nil); err != nil {
		return streamReplies{}, fmt.Errorf("request %s: %w", subject, err)
	}
	window, cancel := context.WithTimeout(ctx, streams.RequestWait)
	defer cancel()
	var replies streamReplies
	for {
		msg, err := sub.NextMsgWithContext(window)
		switch {
		case err == nil:
		case ctx.Err() != nil:
			return streamReplies{}, fmt.Errorf("request %s: %w", subject, ctx.Err())
		case window.Err() != nil && errors.Is(err, context.DeadlineExceeded):
			return replies, nil
		default:
			return streamReplies{}, fmt.Errorf("read the replies of %s within its window: %w", subject, err)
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
}
