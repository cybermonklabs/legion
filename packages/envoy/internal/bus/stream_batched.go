package bus

import (
	"context"
	"encoding/json"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

type servedSettings struct {
	allowBatched bool
	allowAtomic  bool
}

type servedStream struct {
	info     *nats.StreamInfo
	settings servedSettings
}

type servedSettingsWriter interface {
	streamInfoServed(stream string, opts ...nats.JSOpt) (servedStream, error)
	updateStreamServed(cfg *nats.StreamConfig, settings servedSettings, opts ...nats.JSOpt) (*nats.StreamInfo, error)
}

type servedJetStream interface {
	nats.JetStreamContext
	servedSettingsWriter
}

func (j namedRequests) servedContext(opts []nats.JSOpt) (context.Context, context.CancelFunc) {
	wait := j.bucketCreateWait
	if wait == 0 {
		wait = clientOwning(j.conn).jetStreamWait()
	}
	return context.WithTimeout(requestContext(opts), wait)
}

func readStreamServed(ctx context.Context, conn *nats.Conn, stream string) (servedStream, error) {
	served, err := requestServed(ctx, conn, func(ctx context.Context, js jetstream.JetStream) (jetstream.Stream, error) {
		return js.Stream(ctx, stream)
	})
	if err != nil {
		return servedStream{}, err
	}
	if err := RefuseOtherStream(stream, served.info.Config.Name); err != nil {
		return servedStream{}, err
	}
	return served, nil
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
