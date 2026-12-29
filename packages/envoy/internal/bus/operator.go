package bus

import (
	"context"
	"slices"

	"github.com/nats-io/nats.go"
)

// NotificationStreamConfig is ENVOY_NOTIFICATIONS as this build makes it, at replicas copies, a
// byte limit of maxBytes, 0 for none, and per-message TTL allowed when allowMsgTTL: the stream
// ConnectOwningStream ensures under WithReplicas, WithStreamMaxBytes and WithStreamMessageTTL, in a
// configuration of its own. The operator makes the stream with it beside the auth service
// (internal/streamset, envoy-infra streams), where no start makes it (StreamsOperatorMadeEnvVar).
func NotificationStreamConfig(replicas int, maxBytes int64, allowMsgTTL bool) nats.StreamConfig {
	cfg := parseConnectOptions([]ConnectOption{WithReplicas(replicas), WithStreamMaxBytes(maxBytes), WithStreamMessageTTL(allowMsgTTL)}).streamConfig()
	cfg.Subjects = slices.Clone(cfg.Subjects)
	return cfg
}

// EnsureNotificationStream makes ENVOY_NOTIFICATIONS on conn, through js, with cfg when the server
// has none, under a fresh StreamIDMetadataKey, or reconciles the deployed one towards cfg by a
// start's own rules (ensureStreamWithConfig): subjects only added, limits only raised, copies
// raised, its StreamIDMetadataKey and allow_batched kept, and a stream a newer build stamped left
// as it is. It returns the subjects the stream carries afterwards. It reads whether conn's server
// caps a stream with no consumer cap first, as a start does (connectedDefaultsAnUnsetCap), through
// the read of the client that owns conn, natsversion.ConnectedVersion when none does (versionRead).
// It is the operator's make and raise of the stream (envoy-infra streams update), the one writer of
// it beside the auth service; every other program there only reads it (readOperatorMadeStream). Its
// lines go where the client that owns conn writes, or where slog.Default() points when none does
// (loggerOwning), and its waits on the cluster run on that client's clock, the real one when none
// does (withWaitClock, ownClock), the client looked up once (clientOwning).
func EnsureNotificationStream(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, cfg nats.StreamConfig) ([]string, error) {
	owner := clientOwning(conn)
	defaultsAnUnsetCap, err := owner.connectedDefaultsAnUnsetCap(ctx, conn)
	if err != nil {
		return nil, err
	}
	return ensureStreamWithConfig(withWaitClock(ctx, owner.ownClock()), owner.log(), owner.readsOwnRefusals(conn, namedJetStream(conn, js)), consumerNamesOn(owner, conn), &cfg, defaultsAnUnsetCap, atStart)
}
