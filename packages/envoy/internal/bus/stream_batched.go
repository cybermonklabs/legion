package bus

import (
	"context"
	"encoding/json"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// servedSettings are the settings of a stream that nats.go's legacy nats.StreamConfig drops.
type servedSettings struct {
	allowBatched bool
	allowAtomic  bool
}

type servedStream struct {
	info     *nats.StreamInfo
	settings servedSettings
}

// servedSettingsWriter reads a stream with the settings the legacy configuration drops, and sends
// an update that carries them back. Each wrapper of the client's JetStream context must forward
// it to preserve the served settings on each update.
type servedSettingsWriter interface {
	streamInfoServed(stream string, opts ...nats.JSOpt) (servedStream, error)
	updateStreamServed(cfg *nats.StreamConfig, settings servedSettings, opts ...nats.JSOpt) (*nats.StreamInfo, error)
}

func readServedStream(js nats.JetStreamContext, stream string, opts ...nats.JSOpt) (servedStream, error) {
	if writer, ok := js.(servedSettingsWriter); ok {
		return writer.streamInfoServed(stream, opts...)
	}
	info, err := js.StreamInfo(stream, opts...)
	return servedStream{info: info}, err
}

func updateServedStream(js nats.JetStreamContext, cfg *nats.StreamConfig, settings servedSettings, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if writer, ok := js.(servedSettingsWriter); ok {
		return writer.updateStreamServed(cfg, settings, opts...)
	}
	return js.UpdateStream(cfg, opts...)
}

func (j namedRequests) servedContext(opts []nats.JSOpt) (context.Context, context.CancelFunc) {
	wait := j.bucketCreateWait
	if wait == 0 {
		wait = clientOwning(j.conn).jetStreamWait()
	}
	return context.WithTimeout(requestContext(opts), wait)
}

func readStreamServed(ctx context.Context, conn *nats.Conn, stream string) (servedStream, error) {
	return requestServed(ctx, conn, func(ctx context.Context, js jetstream.JetStream) (jetstream.Stream, error) {
		return js.Stream(ctx, stream)
	})
}

func updateStreamWithServedSettings(ctx context.Context, conn *nats.Conn, cfg *nats.StreamConfig, settings servedSettings) (*nats.StreamInfo, error) {
	body, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	var update jetstream.StreamConfig
	if err := json.Unmarshal(body, &update); err != nil {
		return nil, err
	}
	update.AllowBatchPublish = settings.allowBatched
	update.AllowAtomicPublish = settings.allowAtomic
	served, err := requestServed(ctx, conn, func(ctx context.Context, js jetstream.JetStream) (jetstream.Stream, error) {
		return js.UpdateStream(ctx, update)
	})
	return served.info, err
}

// requestServed decodes the answer as the legacy call does, dropping unknown configuration keys
// and translating the server's refusal through legacyAnswer.
func requestServed(ctx context.Context, conn *nats.Conn, send func(context.Context, jetstream.JetStream) (jetstream.Stream, error)) (servedStream, error) {
	js, err := jetstream.New(conn)
	if err != nil {
		return servedStream{}, err
	}
	stream, err := send(ctx, js)
	if err != nil {
		return servedStream{}, legacyAnswer(err)
	}
	info := stream.CachedInfo()
	body, err := json.Marshal(info)
	if err != nil {
		return servedStream{}, err
	}
	var legacy nats.StreamInfo
	if err := json.Unmarshal(body, &legacy); err != nil {
		return servedStream{}, err
	}
	return servedStream{info: &legacy, settings: servedSettings{
		allowBatched: info.Config.AllowBatchPublish, allowAtomic: info.Config.AllowAtomicPublish,
	}}, nil
}
