package bus

import (
	"errors"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	jsClusterNoPeers             = 10005
	jsClusterNotLeader           = 10009
	jsStreamReplicasNotSupported = 10074
)

// ClusterStateAnswer reports whether err carries an answer nats-server gives from its cluster's
// state, with the answer's JetStream API error code: a stream or a bucket's stream the cluster
// cannot place at the copies asked for (jsClusterNoPeers, nats.JSErrCodeInsufficientResourcesErr
// at errors.json:103, jsStreamReplicasNotSupported), the meta group with no leader, which is
// JetStream's "temporarily unavailable" (nats.JSErrCodeJetStreamNotAvailable at errors.json:43,
// server/jetstream_api.go:1466), or a member that leads no longer (jsClusterNotLeader). Each is
// what a hub answers while it has fewer members than the deployment's copies, as during a rolling
// restart of its servers or while a cluster forms, and the same request succeeds once the members
// are back, with no setting of the asker changed: a start that ends on one only crash-loops until
// then. The answer is read by its code alone, through the legacy package's *nats.APIError or the
// jetstream package's *jetstream.APIError (a bucket's handle open, wrapKeyValue), and never by
// its text. Any other error is (0, false).
func ClusterStateAnswer(err error) (code int, ok bool) {
	code, _, ok = apiErrorCode(err)
	if !ok {
		return 0, false
	}
	switch code {
	case jsClusterNoPeers, int(nats.JSErrCodeJetStreamNotAvailable), jsClusterNotLeader,
		int(nats.JSErrCodeInsufficientResourcesErr), jsStreamReplicasNotSupported:
		return code, true
	}
	return 0, false
}

// APIErrorCode is the JetStream API error code of the server's answer that err carries, in the form of either client
// package.
func APIErrorCode(err error) (code int, ok bool) {
	code, _, ok = apiErrorCode(err)
	return code, ok
}

func apiErrorCode(err error) (code, status int, ok bool) {
	var legacy *nats.APIError
	var api *jetstream.APIError
	switch {
	case errors.As(err, &legacy):
		return int(legacy.ErrorCode), legacy.Code, true
	case errors.As(err, &api):
		return int(api.ErrorCode), api.Code, true
	}
	return 0, 0, false
}

const (
	jsAccountResourcesExceeded = 10002
	jsMaximumConsumersLimit    = 10026
	jsMaximumStreamsLimit      = 10027
	jsMemoryResourcesExceeded  = 10028
	jsStorageResourcesExceeded = 10047
	jsStreamMaxBytesRequired   = 10113
)

// AccountStateAnswer reports whether err carries an answer nats-server gives from the state of the
// asker's account or of the server itself, which no setting of the asker's changes, with the
// answer's JetStream API error code: the account at one of its JetStream limits, its resources
// (jsAccountResourcesExceeded), its consumers (jsMaximumConsumersLimit), its streams
// (jsMaximumStreamsLimit), or its memory or storage (jsMemoryResourcesExceeded,
// jsStorageResourcesExceeded); and any other answer whose HTTP status is 500 or more, the server
// failing a request it took, but for the server's refusal of the configuration asked for
// (nats.JSStreamInvalidConfig, 10052, status 500), which a setting can make: SessionMaxAgeEnvVar
// below the session bucket's two-minute duplicate window is refused so (server/stream.go:2026-2027,
// SetKeyValueMaxAge). An operator who raises the account's limit or frees what it counts (a stream
// or a consumer deleted, stored messages gone) lifts each, as the server's own recovery does, with
// nothing of the asker changed, so a start that ends on one only crash-loops until then, and every
// program of a deployment shares the account and would be refused alike.
//
// It reads a request whose byte limit a setting chooses, as StreamMaxBytesEnvVar chooses the
// notification stream's: an account that requires every stream to set one is answered by that
// setting, and is not this (BucketAccountStateAnswer reads a bucket's). An answer
// ClusterStateAnswer reads is the cluster's, and not this either. The answer is read by its code
// and its status alone, through the legacy package's *nats.APIError or the jetstream package's
// *jetstream.APIError as ClusterStateAnswer reads them, and never by its text. Any other error is
// (0, false), the account limits a setting of the asker's answers among them: a stream byte limit
// above the account's (JSStreamMaxStreamBytesExceeded, 10122, which StreamMaxBytesEnvVar sets) and
// no tier of the account's limits at the copies asked for (JSNoLimitsErr, 10120, which
// ReplicasEnvVar sets).
func AccountStateAnswer(err error) (code int, ok bool) {
	return accountStateAnswer(err, false)
}

// BucketAccountStateAnswer is AccountStateAnswer for a request that creates a KV bucket, whose byte
// limit is the asker's code and no setting (EnsureKeyValue): there an account that requires every
// stream to set a byte limit (jsStreamMaxBytesRequired) is the account's state too.
func BucketAccountStateAnswer(err error) (code int, ok bool) {
	return accountStateAnswer(err, true)
}

func accountStateAnswer(err error, bucket bool) (code int, ok bool) {
	if _, cluster := ClusterStateAnswer(err); cluster {
		return 0, false
	}
	code, status, ok := apiErrorCode(err)
	if !ok {
		return 0, false
	}
	switch {
	case code == jsAccountResourcesExceeded, code == jsMaximumConsumersLimit, code == jsMaximumStreamsLimit,
		code == jsMemoryResourcesExceeded, code == jsStorageResourcesExceeded,
		code == jsStreamMaxBytesRequired && bucket,
		status >= 500 && code != int(nats.JSStreamInvalidConfig):
		return code, true
	}
	return 0, false
}
