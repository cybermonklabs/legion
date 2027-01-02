package envoybustest

import (
	"context"
	"log/slog"
	"time"

	nats "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natscred"
)

type (
	Client                  = bus.Client
	ConnectOption           = bus.ConnectOption
	DialOption              = bus.DialOption
	Sender                  = bus.Sender
	StoredMessage           = bus.StoredMessage
	StoredAck               = bus.StoredAck
	RequestOptions          = bus.RequestOptions
	Keep                    = bus.Keep
	KeptCopyExpiry          = bus.KeptCopyExpiry
	KeptCopyIdentity        = bus.KeptCopyIdentity
	KeptRoleCursor          = bus.KeptRoleCursor
	KeptSearch              = bus.KeptSearch
	StoredKeptRoleCursor    = bus.StoredKeptRoleCursor
	KeyValue                = bus.KeyValue
	CIConsumerState         = bus.CIConsumerState
	NotificationStreamState = bus.NotificationStreamState
	SequenceBinding         = bus.SequenceBinding
	SequenceTarget          = bus.SequenceTarget
	StoreNotMadeError       = bus.StoreNotMadeError
	StartTries              = bus.StartTries
	UnreadKeysError         = bus.UnreadKeysError
	BatchItem               = bus.BatchItem
	BatchOutcome            = bus.BatchOutcome
	BatchSends              = bus.BatchSends
	BatchStopError          = bus.BatchStopError
	ConfirmedOutcome        = bus.ConfirmedOutcome
	MessageTooLargeError    = bus.MessageTooLargeError
	RefusedOutcome          = bus.RefusedOutcome
	ReplyPath               = bus.ReplyPath
	ReplyPathState          = bus.ReplyPathState
	ReplyPathStatus         = bus.ReplyPathStatus
	KeptCopyKind            = bus.KeptCopyKind
)

// The bus's durables, buckets, keys, prefixes and settings.
const (
	DispatchCIDurable             = bus.DispatchCIDurable
	DispatchCICopiesPosition      = bus.DispatchCICopiesPosition
	DispatchLegionStateDurable    = bus.DispatchLegionStateDurable
	DispatchMergeBotRunnerDurable = bus.DispatchMergeBotRunnerDurable
	DispatchTopicPrefix           = bus.DispatchTopicPrefix
	InterestBucket                = bus.InterestBucket
	MergeStateBucket              = bus.MergeStateBucket
	PrivateProjectsSyncedKey      = bus.PrivateProjectsSyncedKey
	RoleClaimBucket               = bus.RoleClaimBucket
	SessionBucket                 = bus.SessionBucket
	WebhookRedeliveryBucket       = bus.WebhookRedeliveryBucket
	KeptCopyOutbox                = bus.KeptCopyOutbox
	KeptRoleSubjectPrefix         = bus.KeptRoleSubjectPrefix
	KeptTopicPrefix               = bus.KeptTopicPrefix
	PublishDedupePrefix           = bus.PublishDedupePrefix
	KeptCopyDispatchDelivery      = bus.KeptCopyDispatchDelivery
	KeptExpiredSubjectPrefix      = bus.KeptExpiredSubjectPrefix
	KeptKeepKeyHeader             = bus.KeptKeepKeyHeader
	MessageIDKeyFileEnvVar        = bus.MessageIDKeyFileEnvVar
	ControllerDeliveryGateEnvVar  = bus.ControllerDeliveryGateEnvVar
	NotificationTopicPrefix       = bus.NotificationTopicPrefix
	ReplyConfirmed                = bus.ReplyConfirmed
	ReplyNotSubscribed            = bus.ReplyNotSubscribed
	ReplyPending                  = bus.ReplyPending
	ReplyRefused                  = bus.ReplyRefused
	ConnLockWait                  = bus.ConnLockWait
	RequestTimeout                = bus.RequestTimeout
	ConnectionProbeHeader         = bus.ConnectionProbeHeader
	RelayReplyDone                = bus.RelayReplyDone
	Stream                        = bus.Stream
	RepairBucketsCreate           = bus.RepairBucketsCreate
)

// The controller delivery authority's request and answer types, each the same type as internal/bus's.
type (
	ControllerDeliveryAnswer              = bus.ControllerDeliveryAnswer
	ControllerDeliveryStateRequest        = bus.ControllerDeliveryStateRequest
	ControllerDeliveryReserveRequest      = bus.ControllerDeliveryReserveRequest
	ControllerDeliveryFinishRequest       = bus.ControllerDeliveryFinishRequest
	ControllerDeliveryBatchReserveRequest = bus.ControllerDeliveryBatchReserveRequest
	ControllerDeliveryBatchFinishRequest  = bus.ControllerDeliveryBatchFinishRequest
	ControllerArchitectReturnRequest      = bus.ControllerArchitectReturnRequest
	ControllerArchitectReturnAnswer       = bus.ControllerArchitectReturnAnswer
)

// The controller delivery authority's operations, its epoch header, its permit and duplicate prefixes and a committed permit's result.
const (
	ControllerDeliveryEpochHeader                   = bus.ControllerDeliveryEpochHeader
	ControllerDeliveryStateOperation                = bus.ControllerDeliveryStateOperation
	ControllerDeliveryReserveOperation              = bus.ControllerDeliveryReserveOperation
	ControllerDeliveryFinishOperation               = bus.ControllerDeliveryFinishOperation
	ControllerDeliveryBatchReserveOperation         = bus.ControllerDeliveryBatchReserveOperation
	ControllerDeliveryBatchFinishOperation          = bus.ControllerDeliveryBatchFinishOperation
	ControllerDeliveryReturnArchitectOperation      = bus.ControllerDeliveryReturnArchitectOperation
	ControllerDeliveryAcceptArchitectOperation      = bus.ControllerDeliveryAcceptArchitectOperation
	ControllerDeliveryArchitectDispositionOperation = bus.ControllerDeliveryArchitectDispositionOperation
	ControllerDeliveryPermits                       = bus.ControllerDeliveryPermits
	ControllerDeliveryDuplicates                    = bus.ControllerDeliveryDuplicates
	DeliveryPermitCommitted                         = bus.DeliveryPermitCommitted
)

const SequenceUnknown = bus.SequenceUnknown

// The bus's errors, each the same value as internal/bus's.
var (
	ErrInvalidKey                = bus.ErrInvalidKey
	ErrInvalidSubject            = bus.ErrInvalidSubject
	ErrNoStreamID                = bus.ErrNoStreamID
	ErrNotAcknowledged           = bus.ErrNotAcknowledged
	ErrNotCaptured               = bus.ErrNotCaptured
	ErrPublishDenied             = bus.ErrPublishDenied
	ErrPublishUnconfirmed        = bus.ErrPublishUnconfirmed
	ErrReconnecting              = bus.ErrReconnecting
	ErrRefused                   = bus.ErrRefused
	ErrRequestLostWithConnection = bus.ErrRequestLostWithConnection
	ErrStreamFull                = bus.ErrStreamFull
	ErrStreamNotMade             = bus.ErrStreamNotMade
	ErrSubscriptionHeld          = bus.ErrSubscriptionHeld
	ErrTooLarge                  = bus.ErrTooLarge
	ErrUnacknowledged            = bus.ErrUnacknowledged
	ErrUnavailable               = bus.ErrUnavailable
	ErrUnreadableSubject         = bus.ErrUnreadableSubject
	ErrWindowDeadline            = bus.ErrWindowDeadline
	ErrBatchStopped              = bus.ErrBatchStopped
	ErrBatchSubjectTooLong       = bus.ErrBatchSubjectTooLong
	ErrDuplicateInProcess        = bus.ErrDuplicateInProcess
	ErrReplyPathShut             = bus.ErrReplyPathShut
	ErrSharedInboxTakesNoBatch   = bus.ErrSharedInboxTakesNoBatch
	ErrStreamTakesNoBatch        = bus.ErrStreamTakesNoBatch
	ErrUnsent                    = bus.ErrUnsent
	ErrWindowStopped             = bus.ErrWindowStopped
)

func Connect(urls []string, options ...ConnectOption) (*Client, error) {
	return bus.Connect(urls, options...)
}

func ConnectOwningStream(urls []string, options ...ConnectOption) (*Client, error) {
	return bus.ConnectOwningStream(urls, options...)
}

func ConnectCIPurgeOperator(urls []string, token string, inboxPrefix string) (*bus.CIPurgeOperator, error) {
	return bus.ConnectCIPurgeOperator(urls, token, inboxPrefix)
}

func Dial(name string, urls []string, environment func(string) (string, bool), options ...bus.DialOption) (*nats.Conn, error) {
	return bus.Dial(name, urls, environment, options...)
}

func WithName(name string) ConnectOption {
	return bus.WithName(name)
}

func WithEnvironment(lookup func(string) (string, bool)) ConnectOption {
	return bus.WithEnvironment(lookup)
}

func WithInboxPrefix(prefix string) DialOption {
	return bus.WithInboxPrefix(prefix)
}

func WithReplicas(n int) ConnectOption {
	return bus.WithReplicas(n)
}

func WithRequestWait(d time.Duration) ConnectOption {
	return bus.WithRequestWait(d)
}

func WithStreamSubjectsRefresh(every time.Duration) ConnectOption {
	return bus.WithStreamSubjectsRefresh(every)
}

func WithWindowClock(c clock.Clock) ConnectOption {
	return bus.WithWindowClock(c)
}

func WithPublishAcknowledgementClock(clock bus.AcknowledgementClock) ConnectOption {
	return bus.WithPublishAcknowledgementClock(clock)
}

func WithClock(c clock.Clock) bus.DialOption {
	return bus.WithClock(c)
}

func WithConnectInBackground() bus.DialOption {
	return bus.WithConnectInBackground()
}

func WithLogger(logger *slog.Logger) bus.DialOption {
	return bus.WithLogger(logger)
}

func WithProcessCredential(credential natscred.Credential) (bus.DialOption, error) {
	return bus.WithProcessCredential(credential)
}

func WithPromptReconnect() bus.DialOption {
	return bus.WithPromptReconnect()
}

func WithReconnectWait(d time.Duration) bus.DialOption {
	return bus.WithReconnectWait(d)
}

func WithSilentCutDetection() bus.DialOption {
	return bus.WithSilentCutDetection()
}

func WithSilentCutPingInterval(interval time.Duration) bus.DialOption {
	return bus.WithSilentCutPingInterval(interval)
}

func WithWriteDeadline(d time.Duration) bus.DialOption {
	return bus.WithWriteDeadline(d)
}

func StreamConfig() nats.StreamConfig {
	return bus.StreamConfig()
}

func MissingStore(stream string, operatorMade, processMakesIt bool, answer error) error {
	return bus.MissingStore(stream, operatorMade, processMakesIt, answer)
}

func StreamCaptures(topic string) bool {
	return bus.StreamCaptures(topic)
}

func StreamEpoch(created time.Time) int64 {
	return bus.StreamEpoch(created)
}

func ClickHouseDurableConfig() nats.ConsumerConfig {
	return bus.ClickHouseDurableConfig()
}

func DispatchCIDurableConfig() nats.ConsumerConfig {
	return bus.DispatchCIDurableConfig()
}

func ListenerDurable(machineID string) string {
	return bus.ListenerDurable(machineID)
}

func RetentionDurableConfig() nats.ConsumerConfig {
	return bus.RetentionDurableConfig()
}

func ListConsumers(ctx context.Context, conn *nats.Conn, stream string) ([]*jetstream.ConsumerInfo, error) {
	return bus.ListConsumers(ctx, conn, stream)
}

func SessionReplies(sessionID string) string {
	return bus.SessionReplies(sessionID)
}

func SessionResumeSubject(sessionID string) string {
	return bus.SessionResumeSubject(sessionID)
}

func DispatchPostEventID(post listenerwire.DispatchPost) string {
	return bus.DispatchPostEventID(post)
}

func MsgIDKey(item contracts.Envelope) bus.MsgKey {
	return bus.MsgIDKey(item)
}

func ForwardMsgID(key string, subject string) string {
	return bus.ForwardMsgID(key, subject)
}

func DeliverSubject(sessionID string) string {
	return bus.DeliverSubject(sessionID)
}

func StoredMsgID(item contracts.Envelope) string {
	return bus.StoredMsgID(item)
}

func KeyedMessageID(msgID string) bool {
	return bus.KeyedMessageID(msgID)
}

func KeptRoleSubject(role string) string {
	return bus.KeptRoleSubject(role)
}

func KeptRoleCursorSubject(role string) string {
	return bus.KeptRoleCursorSubject(role)
}

func KeptExpiredSubject(role string) string {
	return bus.KeptExpiredSubject(role)
}

func KeptMsgID(dedupeKey string, role string) string {
	return bus.KeptMsgID(dedupeKey, role)
}

func KeptAttemptMsgID(dedupeKey string, role string, attempt int) string {
	return bus.KeptAttemptMsgID(dedupeKey, role, attempt)
}

func KeptCopyAttempt(msgID string, dedupeKey string, role string) int {
	return bus.KeptCopyAttempt(msgID, dedupeKey, role)
}

func ValidatedKeptAttempt(stored StoredMessage, item contracts.Envelope, role string) (attempt int, after uint64, known bool) {
	return bus.ValidatedKeptAttempt(stored, item, role)
}

func TakenFrameDedupeKey(key string, source string, seq uint64) string {
	return bus.TakenFrameDedupeKey(key, source, seq)
}

func LoadMessageIDKey(lookup func(string) (string, bool)) (*bus.MessageIDKey, error) {
	return bus.LoadMessageIDKey(lookup)
}

func NewKeyValue(kv nats.KeyValue, watch jetstream.KeyValue, streams jetstream.JetStream) KeyValue {
	return bus.NewKeyValue(kv, watch, streams)
}

func OpenKeyValue(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, bucket string) (KeyValue, error) {
	return bus.OpenKeyValue(ctx, conn, js, bucket)
}

func IsCASConflict(err error) bool {
	return bus.IsCASConflict(err)
}

func WithConnectedVersion(read func(context.Context, *nats.Conn) (string, error)) ConnectOption {
	return bus.WithConnectedVersion(read)
}

func WithCredential(option nats.Option, keeper natscred.Keeper) bus.DialOption {
	return bus.WithCredential(option, keeper)
}

func WithMaxPayloadCap(n int64) ConnectOption {
	return bus.WithMaxPayloadCap(n)
}

func BatchItemAnswer(index int, outcome BatchOutcome) error {
	return bus.BatchItemAnswer(index, outcome)
}

func ClassifyKeptCopy(item contracts.Envelope) KeptCopyKind {
	return bus.ClassifyKeptCopy(item)
}

func RefusedPublishSubject(err error) (string, bool) {
	return bus.RefusedPublishSubject(err)
}

func KeepFor(keepFor time.Duration, key string) Keep {
	return bus.KeepFor(keepFor, key)
}

func KeptRoleForSubject(keepFor time.Duration, role string) string {
	return bus.KeptRoleForSubject(keepFor, role)
}

func KeptRoleForSubjects(role string) string {
	return bus.KeptRoleForSubjects(role)
}
