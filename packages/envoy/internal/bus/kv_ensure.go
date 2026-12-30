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

	"github.com/sjawhar/envoy/eventline"
)

func namedRequest(request string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", request, err)
}

func EnsureKeyValue(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, config *nats.KeyValueConfig, opts ...BucketOption) (KeyValue, error) {
	owner := clientOwning(conn)
	ctx = withWaitClock(ctx, owner.ownClock())
	for _, opt := range opts {
		ctx = opt(ctx)
	}
	return ensureKeyValue(ctx, owner.log(), owner.ownStartGuard(), owner, conn, js, config)
}

// BucketOption carries a bucket stream setting on the context to EnsureKeyValue's create or
// ClearKeyValueMaxAge's update.
type BucketOption func(context.Context) context.Context

type messageTTLsKey struct{}

// WithMessageTTLs sets allow_msg_ttl so a write with a Nats-TTL header expires on its own.
// EnsureKeyValue sets it in the stream's create request because nats.go's KeyValueConfig has no
// field for it. ClearKeyValueMaxAge sets it in the same update that clears the bucket's age.
// NATS Server 2.11 and later accept it and refuse updates that turn it off once it is enabled.
func WithMessageTTLs() BucketOption {
	return func(ctx context.Context) context.Context { return context.WithValue(ctx, messageTTLsKey{}, true) }
}

func messageTTLsOf(ctx context.Context) bool {
	asked, _ := ctx.Value(messageTTLsKey{}).(bool)
	return asked
}

func ensureKeyValue(ctx context.Context, logger *slog.Logger, guard time.Duration, owner *Client, conn *nats.Conn, js nats.JetStreamContext, config *nats.KeyValueConfig) (KeyValue, error) {
	mode := openOnly
	if _, fixture := fixtureConns.Load(weak.Make(conn)); fixture || !slices.Contains(CopiedBuckets(), config.Bucket) {
		mode = openOrCreate
	}
	return openKeyValue(ctx, logger, guard, owner, conn, js, config, mode)
}

type bucketOpen int

const (
	openOnly bucketOpen = iota
	openOrCreate
	createOnly
)

func openKeyValue(ctx context.Context, logger *slog.Logger, guard time.Duration, owner *Client, conn *nats.Conn, js nats.JetStreamContext, config *nats.KeyValueConfig, mode bucketOpen) (KeyValue, error) {
	ctx, cancel := hangGuard(ctx, guard)
	defer cancel()
	ctx = withReadLimit(ctx)
	stream := "KV_" + config.Bucket
	lookup := stream + " STREAM.INFO"
	create := stream + " create"
	reads := owner.readsOwnRefusals(conn, namedJetStream(conn, js))
	reads.createsMissing = mode != openOnly
	js = reads
	lookUpBucket := func() (nats.KeyValue, error) {
		kv, err := readAgain(ctx, logger, lookup, readLimitOf(ctx), func() (nats.KeyValue, error) { return js.KeyValue(config.Bucket) })
		eventline.APIError("openKeyValue", "STREAM.INFO", err)
		return kv, namedRequest(lookup, err)
	}
	kv, err := lookUpBucket()
	created, createdElsewhere := false, false
	_, operatorMade := operatorMadeOn(conn)
	var outcome streamCreateOutcome
	switch {
	case errors.Is(err, nats.ErrBucketNotFound) && mode == openOnly:
		err = namedRequest(lookup, ErrBucketMissing)
	case errors.Is(err, nats.ErrBucketNotFound) && operatorMade:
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
		acknowledged := err == nil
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
		if err != nil && (acknowledged || unread.Load()) {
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
		eventline.APIError("openKeyValue", "STREAM.INFO", err)
		if err != nil {
			err = fmt.Errorf("%s %s: %w", step, stream, namedRequest(lookup, err))
			break
		}
		before, raiseErr := 0, error(nil)
		if !operatorMade {
			before, raiseErr = raiseStream(ctx, logger, js, info, config.Replicas)
		}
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
	handle, err := wrapKeyValue(ctx, conn, kv, created, startSendsAgain, mode)
	eventline.APIError("openKeyValue", "STREAM.INFO", err)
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

func awaitBucketApplied[T any](ctx context.Context, logger *slog.Logger, bucket string, missing func(error) bool, read func() (T, error)) (T, error) {
	return awaitApplied(ctx, logger, "the bucket", "envoy nats kv bucket not applied yet, waiting", slog.String("bucket", bucket), missing, read)
}

func BucketMissing(err error) bool {
	return errors.Is(err, nats.ErrBucketNotFound) || errors.Is(err, jetstream.ErrBucketNotFound) || streamNotFound(err)
}

func streamNotFound(err error) bool {
	return errors.Is(err, nats.ErrStreamNotFound) || errors.Is(err, jetstream.ErrStreamNotFound)
}

func readBucketStream(ctx context.Context, logger *slog.Logger, js nats.JetStreamContext, bucket string, each func(send func() (*nats.StreamInfo, error)) (*nats.StreamInfo, error)) (*nats.StreamInfo, error) {
	stream := "KV_" + bucket
	info, err := readAgainEach(ctx, logger, stream+" STREAM.INFO", readLimitOf(ctx), each, func() (*nats.StreamInfo, error) { return js.StreamInfo(stream) })
	eventline.APIError("readBucketStream", "STREAM.INFO", err)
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
	update, err := updateStream(ctx, logger, js, info, servedSettings{}, raise, func(again *nats.StreamInfo) bool { return again.Config.Replicas >= replicas })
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

func SetKeyValueMaxAge(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, bucket string, maxAge time.Duration) (time.Duration, error) {
	if maxAge <= 0 {
		return 0, nil
	}
	return setKeyValueMaxAge(ctx, conn, js, bucket, maxAge)
}

// ClearKeyValueMaxAge clears the existing bucket's maximum age and, with WithMessageTTLs, enables
// per-message expiry. The update preserves the rest of the deployed configuration. On a connection
// with StreamsOperatorMadeEnvVar set it writes nothing, leaving the bucket as its maker configured it.
func ClearKeyValueMaxAge(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, bucket string, opts ...BucketOption) error {
	for _, opt := range opts {
		ctx = opt(ctx)
	}
	_, err := setKeyValueMaxAge(ctx, conn, js, bucket, 0)
	return err
}

func setKeyValueMaxAge(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, bucket string, maxAge time.Duration) (time.Duration, error) {
	owner := clientOwning(conn)
	_, operatorMade := operatorMadeOn(conn)
	ctx, cancel := hangGuard(withWaitClock(ctx, owner.ownClock()), owner.ownStartGuard())
	defer cancel()
	ctx = withReadLimit(ctx)
	js = owner.readsOwnRefusals(conn, namedJetStream(conn, js))
	logger := owner.log()
	stream := "KV_" + bucket
	read := stream + " STREAM.INFO"
	info, err := readAgain(ctx, logger, read, readLimitOf(ctx), func() (*nats.StreamInfo, error) { return js.StreamInfo(stream) })
	eventline.APIError("setKeyValueMaxAge", "STREAM.INFO", err)
	if err != nil {
		return 0, fmt.Errorf("set %s max age: %w", stream, namedRequest(read, err))
	}
	allowMessageTTLs := messageTTLsOf(ctx)
	matches := func(current *nats.StreamInfo) bool {
		return current.Config.MaxAge == maxAge && (!allowMessageTTLs || current.Config.AllowMsgTTL)
	}
	if operatorMade || matches(info) {
		return info.Config.MaxAge, nil
	}
	age := func(current *nats.StreamInfo) (nats.StreamConfig, bool) {
		aged := current.Config
		aged.MaxAge = maxAge
		aged.AllowMsgTTL = aged.AllowMsgTTL || allowMessageTTLs
		return aged, true
	}
	if _, err := updateStream(ctx, logger, js, info, servedSettings{}, age, matches); err != nil {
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
// On the connection of a process with StreamsOperatorMadeEnvVar set it writes nothing, and one WARN
// says what the bucket keeps and what age asks for.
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
	js = readsRefusals(conn, namedJetStream(conn, js))
	logger := loggerOwning(conn)
	stream := "KV_" + bucket
	read := stream + " STREAM.INFO"
	enough := func(config *nats.StreamConfig) bool { return config.MaxAge == 0 || config.MaxAge >= age }
	info, err := readAgain(ctx, logger, read, readLimitOf(ctx), func() (*nats.StreamInfo, error) { return js.StreamInfo(stream) })
	eventline.APIError("RaiseMaxAge", "STREAM.INFO", err)
	if err != nil {
		return fmt.Errorf("raise %s's max age: %w", stream, namedRequest(read, err))
	}
	if enough(&info.Config) {
		return nil
	}
	if _, operatorMade := operatorMadeOn(conn); operatorMade {
		logger.Warn("KV bucket keeps a value for less than this build needs, and "+StreamsOperatorMadeEnvVar+"=1 leaves it as its maker set it",
			slog.String("bucket", bucket), slog.String("max_age", info.Config.MaxAge.String()), slog.String("needed", age.String()))
		return nil
	}
	raise := func(current *nats.StreamInfo) (nats.StreamConfig, bool) {
		raised := current.Config
		raised.MaxAge = age
		return raised, true
	}
	if _, err := updateStream(ctx, logger, js, info, servedSettings{}, raise, func(again *nats.StreamInfo) bool { return enough(&again.Config) }); err != nil {
		return fmt.Errorf("raise %s's max age: %w", stream, err)
	}
	return nil
}
