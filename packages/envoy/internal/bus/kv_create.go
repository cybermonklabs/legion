package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
)

func createBucketStream(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, config *nats.KeyValueConfig) (bool, error) {
	answer, err := addBucketStream(ctx, conn, js, config, openOrCreate)
	stream := answer.stream
	if errors.Is(err, nats.ErrStreamNameAlreadyInUse) && ctx.Err() == nil {
		info, readErr := js.StreamInfo(stream.Name)
		eventline.APIError("createBucketStream", "STREAM.INFO", readErr)
		if info != nil && ctx.Err() == nil {
			info.Config.Discard = stream.Discard
			info.Config.AllowDirect = stream.AllowDirect
			if reflect.DeepEqual(&info.Config, stream) {
				_, err = js.UpdateStream(stream)
				eventline.APIError("createBucketStream", "STREAM.UPDATE", err)
			}
		}
	}
	return answer.sent, err
}

func addBucketStream(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, config *nats.KeyValueConfig, mode bucketOpen) (bucketCreateAnswer, error) {
	version, err := ServerVersion(conn)
	if err != nil {
		return bucketCreateAnswer{}, err
	}
	if !natsServerMinVersion(version, 2, 6, 2) {
		return bucketCreateAnswer{}, errKeyValueServerTooOld
	}
	if config == nil {
		return bucketCreateAnswer{}, nats.ErrKeyValueConfigRequired
	}
	if !natsBucketName.MatchString(config.Bucket) {
		return bucketCreateAnswer{}, nats.ErrInvalidBucketName
	}
	if err := ctx.Err(); err != nil {
		return bucketCreateAnswer{}, err
	}
	_, err = js.AccountInfo()
	eventline.APIError("addBucketStream", "INFO", err)
	if err != nil {
		return bucketCreateAnswer{}, err
	}
	version, err = ServerVersion(conn)
	if err != nil {
		return bucketCreateAnswer{}, err
	}
	stream, err := bucketStreamConfig(config, version)
	if err != nil {
		return bucketCreateAnswer{}, err
	}
	answer := bucketCreateAnswer{stream: stream}
	if err := ctx.Err(); err != nil {
		return answer, err
	}
	answer.sent = true
	if mode == createOnly {
		answer.outcome, err = createStream(js, stream)
	} else {
		_, err = js.AddStream(stream)
		eventline.APIError("addBucketStream", "STREAM.CREATE", err)
	}
	return answer, err
}

type bucketCreateAnswer struct {
	stream  *nats.StreamConfig
	outcome streamCreateOutcome
	sent    bool
}

type streamCreateOutcome uint8

const (
	streamCreateUnconfirmed streamCreateOutcome = iota
	streamCreateConfirmed
)

type streamCreator interface {
	createStream(cfg *nats.StreamConfig) (streamCreateOutcome, error)
}

func createStream(js nats.JetStreamContext, cfg *nats.StreamConfig) (streamCreateOutcome, error) {
	if reader, ok := js.(streamCreator); ok {
		return reader.createStream(cfg)
	}
	_, err := js.AddStream(cfg)
	eventline.APIError("createStream", "STREAM.CREATE", err)
	return streamCreateUnconfirmed, err
}

func requestStreamCreate(conn *nats.Conn, wait time.Duration, cfg *nats.StreamConfig) (streamCreateOutcome, error) {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	payload, err := json.Marshal(cfg)
	if err != nil {
		return streamCreateUnconfirmed, err
	}
	msg, err := conn.RequestWithContext(ctx, jsAPI("STREAM.CREATE", cfg.Name), payload)
	if err != nil {
		return streamCreateUnconfirmed, err
	}
	var reply struct {
		Error     *nats.APIError `json:"error"`
		Cluster   *struct{}      `json:"cluster"`
		DidCreate bool           `json:"did_create"`
	}
	if err := json.Unmarshal(msg.Data, &reply); err != nil {
		return streamCreateUnconfirmed, err
	}
	if reply.Error != nil {
		eventline.APIErrorCode("requestStreamCreate", "STREAM.CREATE", int(reply.Error.ErrorCode))
	}
	switch {
	case errors.Is(reply.Error, nats.ErrStreamNameAlreadyInUse):
		return streamCreateUnconfirmed, nats.ErrStreamNameAlreadyInUse
	case reply.Error != nil:
		return streamCreateUnconfirmed, reply.Error
	case reply.Cluster == nil:
		return streamCreateUnconfirmed, nil
	case reply.DidCreate:
		return streamCreateConfirmed, nil
	default:
		return streamCreateUnconfirmed, &BucketExistsReply{data: msg.Data}
	}
}

// ErrNoServerVersion is a connection that reports no server version where a configuration is
// chosen by the version (ServerVersion).
var ErrNoServerVersion = errors.New("the connection reports no server version, as one that is not connected does")

// ErrStreamCreateSent marks the error of a create that sent a STREAM.CREATE whose answer it never
// read: the stream may be there. openKeyValue wraps a failed create with it when a send of that
// call ended unanswered or on a connection that dropped under it, so a caller says what the hub
// may hold rather than that nothing was created. A create the server answered, with a refusal
// included, carries no mark: a refusal made no stream. A create the server left unanswered is sent
// again (sentAgain), and the send after it can end before it sends anything, such as on a
// connection that is reconnecting (ErrNoServerVersion).
var ErrStreamCreateSent = errors.New("a STREAM.CREATE of this create was sent, and may have landed")

// ServerVersion is the version of the server conn is connected to, for a read that chooses a
// configuration by it: the stream a bucket's create makes (addBucketStream) and the one
// `envoy-infra buckets create` judges a bucket against (bus.CopiedBucketStreamConfig). A connection
// that is not connected - reconnecting, or closed - reports none (nats.go@v1.55.0
// nats.go:2820-2832), and nats.go and natsServerMinVersion read none as a version older than any
// minimum, so a configuration chosen by it would be one made for a server older than any the
// deployment runs. No version is ErrNoServerVersion instead.
func ServerVersion(conn *nats.Conn) (string, error) {
	if version := conn.ConnectedServerVersion(); version != "" {
		return version, nil
	}
	return "", ErrNoServerVersion
}

var errKeyValueServerTooOld = errors.New("nats: key-value requires at least server version 2.6.2")

var natsBucketName = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

func bucketStreamConfig(config *nats.KeyValueConfig, serverVersion string) (*nats.StreamConfig, error) {
	history := int64(1)
	if config.History > 0 {
		if config.History > nats.KeyValueMaxHistory {
			return nil, nats.ErrHistoryToLarge
		}
		history = int64(config.History)
	}
	replicas := config.Replicas
	if replicas == 0 {
		replicas = 1
	}
	maxBytes := config.MaxBytes
	if maxBytes == 0 {
		maxBytes = -1
	}
	maxMsgSize := config.MaxValueSize
	if maxMsgSize == 0 {
		maxMsgSize = -1
	}
	duplicates := 2 * time.Minute
	if config.TTL > 0 && config.TTL < duplicates {
		duplicates = config.TTL
	}
	var compression nats.StoreCompression
	if config.Compression {
		compression = nats.S2Compression
	}
	stream := &nats.StreamConfig{
		Name:              "KV_" + config.Bucket,
		Description:       config.Description,
		MaxMsgsPerSubject: history,
		MaxBytes:          maxBytes,
		MaxAge:            config.TTL,
		MaxMsgSize:        maxMsgSize,
		Storage:           config.Storage,
		Replicas:          replicas,
		Placement:         config.Placement,
		AllowRollup:       true,
		DenyDelete:        true,
		Duplicates:        duplicates,
		MaxMsgs:           -1,
		MaxConsumers:      -1,
		AllowDirect:       true,
		RePublish:         config.RePublish,
		Compression:       compression,
	}
	if config.Mirror != nil {
		mirror := copiedSource(config.Mirror)
		if !strings.HasPrefix(mirror.Name, "KV_") {
			mirror.Name = "KV_" + mirror.Name
		}
		stream.Mirror = mirror
		stream.MirrorDirect = true
	} else {
		for _, source := range config.Sources {
			source = copiedSource(source)
			bucket, prefixed := strings.CutPrefix(source.Name, "KV_")
			if !prefixed {
				source.Name = "KV_" + bucket
			}
			if source.External == nil || bucket != config.Bucket {
				source.SubjectTransforms = []nats.SubjectTransformConfig{{Source: fmt.Sprintf("$KV.%s.>", bucket), Destination: fmt.Sprintf("$KV.%s.>", config.Bucket)}}
			}
			stream.Sources = append(stream.Sources, source)
		}
		stream.Subjects = []string{fmt.Sprintf("$KV.%s.>", config.Bucket)}
	}
	if natsServerMinVersion(serverVersion, 2, 7, 2) {
		stream.Discard = nats.DiscardNew
	}
	return stream, nil
}

func copiedSource(source *nats.StreamSource) *nats.StreamSource {
	copied := *source
	if source.OptStartTime != nil {
		start := *source.OptStartTime
		copied.OptStartTime = &start
	}
	if source.External != nil {
		external := *source.External
		copied.External = &external
	}
	return &copied
}
