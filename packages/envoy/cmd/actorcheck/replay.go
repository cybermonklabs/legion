package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"net/url"
	"slices"
	"time"

	"authelia.com/provider/oauth2/handler/rfc9449"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const (
	replayTimeout = 2 * time.Second
	// A verifier can see a proof at the early edge of its window; another
	// verifier can still accept it at the late edge on a slower clock.
	minReplayRetention = 3*ciphertoken.ProofClockSkew + ciphertoken.ProofLifespan
)

type durableReplay struct {
	js            jetstream.JetStream
	subjectPrefix string
	conditions    []jetstream.PublishOpt
}

func openReplay(ctx context.Context, c *replayConfig) (rfc9449.DPoPReplayStorage, func(), error) {
	if c == nil {
		return nil, nil, errors.New("replay is required for every listener")
	}
	opts := []nats.Option{nats.Name("actorcheck"), nats.CustomInboxPrefix(natsgrant.ActorcheckInbox), nats.IgnoreDiscoveredServers(),
		nats.Timeout(replayTimeout), nats.MaxReconnects(-1), nats.ReconnectBufSize(-1)}
	u, err := url.Parse(c.NATSURL)
	if err != nil {
		return nil, nil, errors.New("invalid replay NATS origin")
	}
	if u.Scheme == "tls" {
		opts = append(opts, nats.Secure(&tls.Config{MinVersion: tls.VersionTLS12, ServerName: u.Hostname()}))
	}
	var keeper natscred.Keeper
	if c.NATSTokenFile != "" {
		reader := natscred.ServiceFile(c.NATSTokenFile, "replay.nats_token_file")
		if _, err := reader.Read(); err != nil {
			return nil, nil, errors.New("cannot read replay NATS service token file")
		}
		option, keep := natscred.Service(reader)
		keeper = keep
		opts = append(opts, option)
	}
	conn, err := nats.Connect(c.NATSURL, opts...)
	if err != nil {
		return nil, nil, errors.New("cannot connect to replay NATS")
	}
	js, err := jetstream.New(conn)
	if err != nil {
		conn.Close()
		return nil, nil, errors.New("cannot initialize replay JetStream client")
	}
	const streamName = "KV_" + topology.ActorcheckReplayBucket
	const prefix = "$KV." + topology.ActorcheckReplayBucket + "."
	bounded, cancel := context.WithTimeout(ctx, replayTimeout)
	defer cancel()
	stream, err := js.Stream(bounded, streamName)
	if err != nil {
		conn.Close()
		return nil, nil, errors.New("cannot read replay bucket stream configuration")
	}
	settings := stream.CachedInfo().Config
	if settings.Storage != jetstream.FileStorage || settings.Retention != jetstream.LimitsPolicy || settings.MaxAge < minReplayRetention ||
		settings.NoAck || settings.Sealed || settings.SubjectDeleteMarkerTTL != 0 || settings.SubjectTransform != nil ||
		settings.Mirror != nil || len(settings.Sources) != 0 || !slices.Equal(settings.Subjects, []string{prefix + ">"}) ||
		settings.Discard != jetstream.DiscardNew && (settings.MaxMsgs > 0 || settings.MaxBytes > 0) {
		conn.Close()
		return nil, nil, errors.New("replay bucket does not preserve acknowledged proofs for the required window")
	}
	if keeper != nil {
		go keeper.Keep(ctx, conn)
	}
	return durableReplay{js, prefix, []jetstream.PublishOpt{
		jetstream.WithExpectStream(streamName), jetstream.WithExpectLastSequencePerSubject(0), jetstream.WithRetryAttempts(0),
	}}, conn.Close, nil
}

func (d durableReplay) CheckAndSetDPoPProofUsed(ctx context.Context, jti, jkt, _, _, target string, _ time.Time) (bool, error) {
	// Proof IDs are chosen by their signers, so one actor's key must not
	// reserve another actor's ID on the same target.
	digest := sha256.Sum256([]byte(jkt + "\x00" + jti + "\x00" + target))
	ctx, cancel := context.WithTimeout(ctx, replayTimeout)
	defer cancel()
	_, err := d.js.Publish(ctx, d.subjectPrefix+hex.EncodeToString(digest[:]), nil, d.conditions...)
	var api *jetstream.APIError
	if errors.As(err, &api) && (api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence || api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant) {
		return true, nil
	}
	return false, err
}
