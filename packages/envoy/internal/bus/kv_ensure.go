package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"weak"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func namedRequest(request string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", request, err)
}

// EnsureKeyValue opens the KV bucket config names on conn, through js, creating it with config when
// it does not exist. config.Replicas is the deployment's replica count (ReplicasEnvVar): a new
// bucket is created at it, and an existing bucket with fewer copies is raised to it
// (raiseStream, after the read of the bucket's stream every start makes of a bucket it finds).
// A refused create or raise of more than one copy names the setting
// (refusedSettings), and is returned as soon as the server answers it: nothing a server refuses is
// waited out. A bucket a ConnectOwningStream client names (WithKeptBuckets) is raised to
// the deployment's count again by that client's keeper from then on, which also ends a lowering by
// a concurrent start with a lower count; the count holds while every program of the deployment
// carries the same one.
//
// A bucket this start created, and one a concurrent start created while this one looked (the
// server answers that create "stream name already in use"), is waited for on the member answering
// before the handle is opened on it (awaitBucketApplied), since a clustered create is answered
// before every member has applied it. A bucket this start raised is waited for until its copies
// are current (awaitReplicasCurrent). A bucket this start created at more than one copy, one a
// concurrent start created, and one it found with no leader, at any copy count of its own, are
// waited for until the stream has a leader (awaitStreamLeader), since a write to a stream with no
// leader draws no answer.
//
// Every wait of this call is on the cluster, and ends on what the cluster says: the fact it waits
// for, or the server's own error, which is returned at once. Nothing else ends it but ctx, the
// caller's context, or the start's hang guard (startHangGuard), which ctx is bounded by here: a
// cluster electing a leader, or a member catching up, takes as long as the machine makes it take,
// and no shorter clock may decide that a start failed. The error at the end of ctx or of the guard
// names the step that was waiting and what it last read, with ctx's cause wrapped
// (context.DeadlineExceeded, context.Canceled or the guard's errHangGuard). The guard is
// startHangGuard unless the client that owns conn set another (WithStartHangGuard).
//
// A lookup or a create the server leaves unanswered is sent again rather than waited out for
// longer (sentAgain): nats.go sends each request once, and a member answers neither while its
// metadata group is younger than lostQuorumInterval or while it has not yet seen its metadata
// leader go, and a member that is not an existing bucket's stream leader leaves its lookup
// unanswered while that stream's leader is gone (sentAgain lists the paths). The create of a
// bucket of more than one copy is answered only once its stream's group has elected its first
// leader, so on a cluster whose election is slow every send of it can run out unanswered until
// then. A member that knows it has no leader answers an error instead, which unanswered() does
// not match and this call still ends on. Every production caller opens its JetStream context with
// nats.MaxWait(10 * time.Second) (brokerTokens.open in cmd/listener/brokerauth.go, cistore.Open,
// session.OpenSessionRegistry, store.Open, and the client's own context, Client.install), and
// legionagents.Open opens its own with nats.MaxWait(openTimeout), the same ten seconds; the
// known-session bucket's open waits 2 s (internal/session/known.go, knownBucketOpenWait). That
// wait bounds one send and not one step of this call: a step is sent again until it is answered,
// ctx ends or the guard passes, and a send in flight then is abandoned with its answer dropped
// (Bounded). So where the server answers nothing at all, the call costs its hang guard and ends
// naming the step that drew no answer and how many sends it made.
//
// A request the server refuses under the connection's grant is not sent again, since it would be
// refused again: the server answers such a request with nothing and reports the refusal on the
// connection instead, where the client that owns conn records it (recordPublishDenial), and the
// send reads that record rather than take the silence for a member still working (refusedBy).
// A step whose request is refused therefore costs one send and ends with an error naming
// ErrPublishDenied and the subject, `KV_legion_agents STREAM.INFO: bus: NATS denied the publish
// to "$JS.API.STREAM.INFO.KV_legion_agents": ...`, where it would otherwise be sent again until
// the hang guard passed. That reading needs the client conn belongs to: a connection opened
// outside a Client records nothing, so a request of its own the server refuses is sent again
// until ctx ends or the guard passes.
//
// The error names the bucket's stream and the step that drew it:
// `KV_envoy_webhook_redelivery STREAM.INFO: ...` for the lookup of the bucket, which this call
// makes first and makes again while it waits a member out, and
// `KV_envoy_webhook_redelivery create: ...` for the create. A name is the step and not the
// requests inside it, because which requests a send of the create makes depends on the answers it
// draws (the comment on the create below lists them): a list of them would name requests the
// server answered and leave out the one it did not (namedRequest). The read of a found bucket's
// stream names the step it serves and the request, `read KV_<bucket>: KV_<bucket> STREAM.INFO:
// ...` at one copy and `raise KV_<bucket>: KV_<bucket> STREAM.INFO: ...` above it; a raise names
// itself (raiseStream), and a refused create names the setting behind it after the step:
// `KV_envoy_interests create: ENVOY_NATS_REPLICAS=3: ...`. Every request goes through js with its
// errors named (namedJetStream), so one nats.go refuses while it reconnects the connection names
// the reconnect: `KV_envoy_interests STREAM.INFO: bus: NATS is reconnecting`. The create's own
// check of the server's version, which refuses before anything is sent, is named the same way
// (createBucket). Such a send is an answer and not a silence (unanswered), so the step ends on it
// at once, as it would on any answer, and sends it no more.
//
// The handle open this function ends with is sent again too when the server leaves it unanswered
// (wrapKeyValue, sentAgain), on both of its paths: a bucket this start created and one it found
// already there, which is the ordinary start, a restart of a deployment whose buckets exist.
// EnsureKeyValue is how a program opens a bucket it needs before it can serve: the listener's
// start, where losing that answer ends the program for the buckets it must hold before it
// serves, while the legion agent registry's open logs one ERROR, leaves the registry
// unavailable and is retried in the background (openLegionAgentRegistry), and Dispatch's
// webhook redelivery sweep (redeliver.OpenState), which logs the failure and tries again on its
// next pass. A caller that waits on a budget of its own, such as a request or a watcher's
// repair, opens a bucket through OpenKeyValue or WrapKeyValue instead, which send it once.
//
// ctx is the context the caller runs under, so a stop that ends it ends a start that waits: the
// listener's start, which a signal ends at once, runs under no other; the legion agent registry's
// retry passes the retry's context, and the webhook redelivery sweep the context of its pass.
//
// A bucket a listener copies (CopiedBuckets) is never created here, but on a connection a test
// fixture marked as its own (CreateCopiedBucketsOn): a missing one is ErrBucketMissing, named for
// its stream (`KV_envoy_sessions STREAM.INFO: bucket is missing; ...`). A bucket deleted while one
// of its writers runs must not come back while that writer runs, since a write the deleted bucket
// acknowledged is in no bucket after it, and its writer was told it landed. The operator creates
// such a bucket with `envoy-infra buckets create` (CreateMissingCopiedBucket). Every other bucket
// is created when missing.
//
// Its lines, the WARNs of its waits and of a request it sends again, go where the client that owns
// conn writes, and where slog.Default() points at each line when no client owns it (loggerOwning),
// and its hang guard and the limits of its reads run on that client's clock, the real one when no
// client owns conn (WithClock, ownClock), and the guard is that client's (WithStartHangGuard,
// ownStartGuard), startHangGuard when no client owns conn or it set none: it looks that client up
// once (clientOwning).
func EnsureKeyValue(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, config *nats.KeyValueConfig) (KeyValue, error) {
	owner := clientOwning(conn)
	return ensureKeyValue(withWaitClock(ctx, owner.ownClock()), owner.log(), owner.ownStartGuard(), conn, js, config)
}

func ensureKeyValue(ctx context.Context, logger *slog.Logger, guard time.Duration, conn *nats.Conn, js nats.JetStreamContext, config *nats.KeyValueConfig) (KeyValue, error) {
	mode := openOnly
	if _, fixture := fixtureConns.Load(weak.Make(conn)); fixture || !slices.Contains(CopiedBuckets(), config.Bucket) {
		mode = openOrCreate
	}
	return openKeyValue(ctx, logger, guard, conn, js, config, mode)
}

type bucketOpen int

const (
	openOnly bucketOpen = iota
	openOrCreate
	createOnly
)

func openKeyValue(ctx context.Context, logger *slog.Logger, guard time.Duration, conn *nats.Conn, js nats.JetStreamContext, config *nats.KeyValueConfig, mode bucketOpen) (KeyValue, error) {
	ctx, cancel := hangGuard(ctx, guard)
	defer cancel()
	ctx = withReadLimit(ctx)
	stream := "KV_" + config.Bucket
	lookup := stream + " STREAM.INFO"
	create := stream + " create"
	js = readsRefusals(conn, namedJetStream(conn, js))
	lookUpBucket := func() (nats.KeyValue, error) {
		kv, err := readAgain(ctx, logger, lookup, readLimitOf(ctx), func() (nats.KeyValue, error) { return js.KeyValue(config.Bucket) })
		return kv, namedRequest(lookup, err)
	}
	kv, err := lookUpBucket()
	created, createdElsewhere := false, false
	var outcome streamCreateOutcome
	switch {
	case errors.Is(err, nats.ErrBucketNotFound) && mode == openOnly:
		err = namedRequest(lookup, ErrBucketMissing)
	case errors.Is(err, nats.ErrBucketNotFound):
		var unread atomic.Bool
		note := func(sent bool, err error) {
			if sent && (unanswered(err) || errors.Is(err, nats.ErrConnectionClosed) ||
				errors.Is(err, nats.ErrConnectionReconnecting) || errors.Is(err, nats.ErrDisconnected)) {
				unread.Store(true)
			}
		}
		send := func() (streamCreateOutcome, error) {
			if mode == createOnly {
				answer, err := addBucketStream(ctx, conn, js, config, mode)
				note(answer.sent, err)
				return answer.outcome, err
			}
			sent, err := createBucket(ctx, conn, js, config)
			note(sent, err)
			return streamCreateUnconfirmed, err
		}
		outcome, err = sentAgain(ctx, logger, create, send)
		switch {
		case errors.Is(err, nats.ErrStreamNameAlreadyInUse) && mode == createOnly:
			err = namedRequest(create, fmt.Errorf("%w: another client made it after the lookup: %w", ErrBucketExists, err))
		case errors.Is(err, ErrBucketExists):
			if unread.Load() {
				err = fmt.Errorf("%w: the stream was already there when the create was sent again after a lost answer", err)
			} else {
				err = fmt.Errorf("%w: another client made it after the lookup", err)
			}
			err = namedRequest(create, err)
		case err == nil || errors.Is(err, nats.ErrStreamNameAlreadyInUse):
			createdElsewhere = err != nil
			kv, err = awaitBucketApplied(ctx, logger, config.Bucket, BucketMissing, lookUpBucket)
		case unanswered(err) || ctx.Err() != nil || errors.Is(err, ErrNoServerVersion):
			err = namedRequest(create, err)
		default:
			err = namedRequest(create, refusedSettings(err, nil, &nats.StreamConfig{Replicas: config.Replicas}))
		}
		if err != nil && unread.Load() {
			err = fmt.Errorf("%w: %w", err, ErrStreamCreateSent)
		}
		created = err == nil
	case err == nil && mode == createOnly:
		err = namedRequest(lookup, ErrBucketExists)
	case err == nil:
		step := "read"
		if config.Replicas > 1 {
			step = "raise"
		}
		var info *nats.StreamInfo
		info, err = readAgain(ctx, logger, lookup, readLimitOf(ctx), func() (*nats.StreamInfo, error) { return js.StreamInfo(stream) })
		if err != nil {
			err = fmt.Errorf("%s %s: %w", step, stream, namedRequest(lookup, err))
			break
		}
		before, raiseErr := raiseStream(ctx, logger, js, info, config.Replicas)
		switch {
		case raiseErr != nil:
			err = raiseErr
		case before > 0:
			err = awaitReplicasCurrent(ctx, logger, js, stream, config.Replicas)
		case leaderless(info):
			err = awaitStreamLeader(ctx, logger, js, afterOpen, stream)
		}
	}
	if err != nil {
		return KeyValue{}, err
	}
	handle, err := wrapKeyValue(ctx, conn, kv, created, startSendsAgain)
	if err == nil && created && (config.Replicas > 1 || createdElsewhere) {
		err = awaitStreamLeader(ctx, logger, js, afterCreate, stream)
	}
	if err != nil {
		return KeyValue{}, err
	}
	handle.createConfirmed = outcome == streamCreateConfirmed
	return handle, nil
}

func createBucket(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, config *nats.KeyValueConfig) (bool, error) {
	sent, err := createBucketStream(ctx, conn, js, config)
	if errors.Is(err, ErrNoServerVersion) || errors.Is(err, errKeyValueServerTooOld) {
		return sent, namedOn(ctx, conn, err)
	}
	return sent, err
}

// logged to logger with the bucket's name (awaitApplied), so a start that waited says which bucket
// it waited for.
func awaitBucketApplied[T any](ctx context.Context, logger *slog.Logger, bucket string, missing func(error) bool, read func() (T, error)) (T, error) {
	return awaitApplied(ctx, logger, "the bucket", "envoy nats kv bucket not applied yet, waiting", slog.String("bucket", bucket), missing, read)
}

// BucketMissing reports whether err is an answer that the bucket's stream is not there, however
// the legacy or the jetstream package names it: the answer a member that has not applied a create
// of it gives (bucketAppliedInterval), and the answer to the lookup of a bucket nobody has created
// yet.
func BucketMissing(err error) bool {
	return errors.Is(err, nats.ErrBucketNotFound) || errors.Is(err, jetstream.ErrBucketNotFound) || streamNotFound(err)
}

func streamNotFound(err error) bool {
	return errors.Is(err, nats.ErrStreamNotFound) || errors.Is(err, jetstream.ErrStreamNotFound)
}

func readBucketStream(ctx context.Context, logger *slog.Logger, js nats.JetStreamContext, bucket string) (*nats.StreamInfo, error) {
	stream := "KV_" + bucket
	info, err := readAgain(ctx, logger, stream+" STREAM.INFO", readLimitOf(ctx), func() (*nats.StreamInfo, error) { return js.StreamInfo(stream) })
	if err != nil {
		return nil, fmt.Errorf("raise %s: %w", stream, err)
	}
	return info, nil
}

func raiseStream(ctx context.Context, logger *slog.Logger, js nats.JetStreamContext, info *nats.StreamInfo, replicas int) (int, error) {
	if info.Config.Replicas >= replicas {
		return 0, nil
	}
	raise := func(current *nats.StreamInfo) (nats.StreamConfig, bool) {
		raised := current.Config
		raised.Replicas = replicas
		return raised, true
	}
	update, err := updateStream(ctx, logger, js, info, raise, func(again *nats.StreamInfo) bool { return again.Config.Replicas >= replicas })
	if err != nil {
		return 0, fmt.Errorf("raise %s: %w", info.Config.Name, refusedSettings(err, &update.from.Config, &update.sent))
	}
	return info.Config.Replicas, nil
}

func awaitReplicasCurrent(ctx context.Context, logger *slog.Logger, js nats.JetStreamContext, stream string, replicas int) error {
	return awaitStream(ctx, logger, js, afterRaise, stream, fmt.Sprintf("%d copies were not current", replicas), "envoy nats kv raised copies not current yet, waiting", func(info *nats.StreamInfo) string {
		return copiesBehind(info, replicas)
	})
}

func copiesBehind(info *nats.StreamInfo, replicas int) string {
	if short := leaderNotServing(info); short != "" {
		return short
	}
	var behind []string
	if copies := 1 + len(info.Cluster.Replicas); copies != replicas {
		behind = append(behind, fmt.Sprintf("%d copies of %d", copies, replicas))
	}
	for _, peer := range info.Cluster.Replicas {
		switch {
		case peer.Offline:
			behind = append(behind, peer.Name+" offline")
		case !peer.Current:
			behind = append(behind, fmt.Sprintf("%s not current, lag %d", peer.Name, peer.Lag))
		case peer.Lag > 0:
			behind = append(behind, fmt.Sprintf("%s lag %d", peer.Name, peer.Lag))
		}
	}
	return strings.Join(behind, ", ")
}

// SetKeyValueMaxAge sets the maximum age of the existing bucket's stream to maxAge when it carries
// another, and returns the age the bucket carries once it has: maxAge, whether it was written now
// or already there, and 0 only when no age was asked for and the bucket was left alone - so a
// caller that must know the age it is expiring against is answered by this call and makes no
// second read of its own. As raiseStream does for the copies, the update writes back the
// stream's deployed configuration with only its MaxAge changed, so the bucket's replicas,
// history, discard policy, direct get, rollup, delete settings, metadata and the rest stay as
// they are. A non-positive maxAge sets none: a caller whose setting is unset leaves the bucket's
// own age standing (ParseSessionMaxAge), as it leaves one copy alone.
// An age an answer never came for succeeds when the stream, read again, carries it, and is sent
// again, set on that read, while it does not; one the server refused as overlapping the bucket's
// own stream is sent again (updateStream). Its error names the bucket's stream:
// `set KV_envoy_sessions max age: ...`. js sends on conn, and a request made while nats.go
// reconnects conn fails as ErrReconnecting, whatever nats.go answers it (namedJetStream):
// `set KV_envoy_sessions max age: KV_envoy_sessions STREAM.INFO: bus: NATS is reconnecting`.
//
// The session registry's start makes this call right after it opens the bucket, and a failed call
// fails that start, so it waits on the cluster as EnsureKeyValue does: the read is sent again
// while the server leaves it unanswered (sentAgain), and the read and the update end when ctx
// ends or the start's hang guard passes (startHangGuard), the update in flight then abandoned
// (updateStream). The session reaper also makes this call on each pass, under a context of one
// RequestTimeout, since a pass has no start behind it and its next tick asks again. Its lines go
// where EnsureKeyValue's go: to the logger of the client that owns conn (loggerOwning), and its hang
// guard and the limits of its reads run on that client's clock, the real one when no client owns
// conn (WithClock, ownClock), and the guard is that client's, startHangGuard unless it set another
// (WithStartHangGuard, ownStartGuard), the client looked up once (clientOwning).
func SetKeyValueMaxAge(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, bucket string, maxAge time.Duration) (time.Duration, error) {
	if maxAge <= 0 {
		return 0, nil
	}
	owner := clientOwning(conn)
	ctx, cancel := hangGuard(withWaitClock(ctx, owner.ownClock()), owner.ownStartGuard())
	defer cancel()
	ctx = withReadLimit(ctx)
	js = readsRefusals(conn, namedJetStream(conn, js))
	logger := owner.log()
	stream := "KV_" + bucket
	read := stream + " STREAM.INFO"
	info, err := readAgain(ctx, logger, read, readLimitOf(ctx), func() (*nats.StreamInfo, error) { return js.StreamInfo(stream) })
	if err != nil {
		return 0, fmt.Errorf("set %s max age: %w", stream, namedRequest(read, err))
	}
	if info.Config.MaxAge == maxAge {
		return maxAge, nil
	}
	age := func(current *nats.StreamInfo) (nats.StreamConfig, bool) {
		aged := current.Config
		aged.MaxAge = maxAge
		return aged, true
	}
	if _, err := updateStream(ctx, logger, js, info, age, func(again *nats.StreamInfo) bool { return again.Config.MaxAge == maxAge }); err != nil {
		return 0, fmt.Errorf("set %s max age: %w", stream, err)
	}
	return maxAge, nil
}

// RaiseMaxAge raises the stream of the existing bucket to keep a key's latest value for age when
// it keeps it for less. A bucket EnsureKeyValue creates is created with the age in its config;
// this is for one an earlier build created with a shorter one, since a create that finds the
// bucket there changes nothing. A bucket that keeps values as long or longer is left alone, and
// so is one that keeps them forever, which JetStream writes as a MaxAge of 0: an operator's
// longer age stands, unlimited included. As SetKeyValueMaxAge does, the update writes back the
// stream's deployed configuration with only its MaxAge changed, so the bucket's replicas,
// history, discard policy, direct get, rollup, delete settings, metadata and the rest stay as
// they are; an age an answer never came for succeeds when the stream, read again, keeps values as
// long, and is sent again, raised from that read, while it does not (updateStream). Its error
// names the bucket's stream: `raise KV_envoy_listener's max age: ...`.
//
// A start makes this call right after it opens the bucket, so it waits on the cluster as
// SetKeyValueMaxAge does: the read is sent again while the server leaves it unanswered (readAgain),
// a request the grant refuses ends it at once (readsRefusals), and the read and the update end
// when ctx ends or the start's hang guard passes (startHangGuard), the update in flight then
// abandoned. Its lines go where SetKeyValueMaxAge's go: to the logger of the client that owns conn
// (loggerOwning).
func RaiseMaxAge(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, bucket string, age time.Duration) error {
	ctx, cancel := hangGuard(ctx, startHangGuard)
	defer cancel()
	ctx = withReadLimit(ctx)
	js = readsRefusals(conn, js)
	logger := loggerOwning(conn)
	stream := "KV_" + bucket
	read := stream + " STREAM.INFO"
	enough := func(config *nats.StreamConfig) bool { return config.MaxAge == 0 || config.MaxAge >= age }
	info, err := readAgain(ctx, logger, read, readLimitOf(ctx), func() (*nats.StreamInfo, error) { return js.StreamInfo(stream) })
	if err != nil {
		return fmt.Errorf("raise %s's max age: %w", stream, namedRequest(read, err))
	}
	if enough(&info.Config) {
		return nil
	}
	raise := func(current *nats.StreamInfo) (nats.StreamConfig, bool) {
		raised := current.Config
		raised.MaxAge = age
		return raised, true
	}
	if _, err := updateStream(ctx, logger, js, info, raise, func(again *nats.StreamInfo) bool { return enough(&again.Config) }); err != nil {
		return fmt.Errorf("raise %s's max age: %w", stream, err)
	}
	return nil
}
