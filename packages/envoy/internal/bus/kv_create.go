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
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
)

func createBucketStream(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, config *nats.KeyValueConfig) (bucketCreateAnswer, error) {
	answer, err := addBucketStream(ctx, conn, js, config, openOrCreate)
	if errors.Is(err, ErrNoServerVersion) || errors.Is(err, errKeyValueServerTooOld) {
		return answer, namedOn(ctx, conn, err)
	}
	return answer, err
}

func updateInUseBucketStream(ctx context.Context, logger *slog.Logger, js nats.JetStreamContext, stream *nats.StreamConfig, err error) error {
	if !errors.Is(err, nats.ErrStreamNameAlreadyInUse) {
		return err
	}
	inUse := err
	lookup := stream.Name + " STREAM.INFO"
	update := stream.Name + " STREAM.UPDATE"
	var sends atomic.Int32
	var inFlight atomic.Pointer[string]
	_, err = sentAgain(ctx, logger, update, func() (*nats.StreamInfo, error) {
		again := sends.Add(1) > 1
		inFlight.Store(&lookup)
		defer inFlight.Store(nil)
		info, err := js.StreamInfo(stream.Name)
		switch {
		case streamNotFound(err):
			return nil, inUse
		case err != nil:
			return nil, namedRequest(lookup, err)
		}
		current := info.Config
		current.Discard = stream.Discard
		current.AllowDirect = stream.AllowDirect
		switch {
		case !reflect.DeepEqual(&current, stream):
			return nil, inUse
		case again && info.Config.Discard == stream.Discard && info.Config.AllowDirect == stream.AllowDirect:
			return info, nil
		}
		inFlight.Store(&update)
		info, err = js.UpdateStream(stream)
		return info, namedRequest(update, err)
	})
	if step := inFlight.Load(); err != nil && step != nil {
		err = namedRequest(*step, err)
	}
	return err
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
	if _, err := js.AccountInfo(); err != nil {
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
	}
	answer.sent = !refusedBeforeSending(err)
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
	if conn.IsClosed() {
		return "", nats.ErrConnectionClosed
	}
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
