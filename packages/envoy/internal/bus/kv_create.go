package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
)

func createBucketStream(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, config *nats.KeyValueConfig) (bucketCreateAnswer, error) {
	answer, err := addBucketStream(ctx, conn, js, config, openOrCreate)
	if errors.Is(err, ErrNoServerVersion) || errors.Is(err, errKeyValueServerTooOld) {
		return answer, namedOn(ctx, conn, err)
	}
	return answer, err
}

func updateInUseBucketStream(ctx context.Context, logger *slog.Logger, js nats.JetStreamContext, stream *nats.StreamConfig, inUse error) error {
	if ctx.Err() != nil {
		return inUse
	}
	info, readErr := js.StreamInfo(stream.Name)
	eventline.APIError("updateInUseBucketStream", "STREAM.INFO", readErr)
	if NoLeader(readErr) {
		return readErr
	}
	if info == nil || ctx.Err() != nil {
		return inUse
	}
	info.Config.Discard = stream.Discard
	info.Config.AllowDirect = stream.AllowDirect
	if !reflect.DeepEqual(&info.Config, stream) {
		return inUse
	}
	update := stream.Name + " STREAM.UPDATE"
	_, err := sentAgainWhile(ctx, logger, update, func(error) bool { return false }, func() (*nats.StreamInfo, error) {
		info, err := js.UpdateStream(stream)
		eventline.APIError("updateInUseBucketStream", "STREAM.UPDATE", err)
		return info, err
	})
	return namedRequest(update, err)
}

func addBucketStream(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, config *nats.KeyValueConfig, mode bucketOpen) (bucketCreateAnswer, error) {
	if err := keyValueServer(conn); err != nil {
		return bucketCreateAnswer{}, err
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
	_, err := js.AccountInfo()
	eventline.APIError("addBucketStream", "INFO", err)
	if err != nil {
		return bucketCreateAnswer{}, err
	}
	version, err := ServerVersion(conn)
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
	if mode == createOnly {
		answer.outcome, err = createStream(js, stream)
	} else {
		_, err = js.AddStream(stream)
		eventline.APIError("addBucketStream", "STREAM.CREATE", err)
	}
	answer.sent = !refusedUnsent(err)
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

var ErrNoServerVersion = errors.New("the connection reports no server version, as one that is not connected does")

var ErrStreamCreateSent = errors.New("a STREAM.CREATE of this create was sent, and may have landed")

func ServerVersion(conn *nats.Conn) (string, error) {
	if version := conn.ConnectedServerVersion(); version != "" {
		return version, nil
	}
	return "", ErrNoServerVersion
}

var errKeyValueServerTooOld = errors.New("nats: key-value requires at least server version 2.6.2")

func keyValueServer(conn *nats.Conn) error {
	version, err := ServerVersion(conn)
	if err != nil {
		return err
	}
	if !natsServerMinVersion(version, 2, 6, 2) {
		return errKeyValueServerTooOld
	}
	return nil
}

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
