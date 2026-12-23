//go:build unix

package natscallout

import (
	"context"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestActorcheckReplayCallout(t *testing.T) {
	t.Parallel()
	const (
		account       = "system:serviceaccount:example-ns:actorcheck"
		inbox         = "_INBOX_envoy._actorcheck"
		stream        = "KV_actorcheck_replay"
		key           = "$KV.actorcheck_replay.proof"
		siblingStream = "KV_actorcheck_replay_other"
		siblingKey    = "$KV.actorcheck_replay_other.proof"
	)
	listed, err := config.ParseNATSServices("actorcheck/-/*="+account, boot.Settings{})
	require.NoError(t, err)
	h := startJSReadHub(t, listed)
	for _, bucket := range []string{"actorcheck_replay", "actorcheck_replay_other"} {
		_, err := h.js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket})
		require.NoError(t, err)
	}
	// The exact requests must reach the sibling stream when the caller has broader permissions.
	_, err = h.js.StreamInfo(siblingStream)
	require.NoError(t, err)
	_, err = h.js.Publish(siblingKey, []byte("control"))
	require.NoError(t, err)

	client := h.connectsAs(t, account, inbox, "actorcheck/"+account)
	client.refused(t, "$JS.API.STREAM.INFO."+siblingStream, nil)
	client.refused(t, siblingKey, []byte("must not write"))
	client.refused(t, "$JS.API.STREAM.MSG.GET."+stream, map[string]string{"last_by_subj": key})
	_, err = client.SubscribeSync("_INBOX_envoy._other.>")
	require.NoError(t, err)
	require.NoError(t, client.Flush())
	testwait.Eventually(t, "actorcheck's subscription to another inbox is refused", func() bool {
		return client.errs.seen(`Permissions Violation for Subscription to "_INBOX_envoy._other.>"`)
	})

	js, err := jetstream.New(client.Conn)
	require.NoError(t, err)
	client.answers(t, "$JS.API.STREAM.INFO."+stream, func(ctx context.Context) error {
		_, err := js.Stream(ctx, stream)
		return err
	})
	first := []byte("first proof")
	opts := []jetstream.PublishOpt{
		jetstream.WithExpectStream(stream), jetstream.WithExpectLastSequencePerSubject(0), jetstream.WithRetryAttempts(0),
	}
	client.answers(t, key, func(ctx context.Context) error {
		_, err := js.Publish(ctx, key, first, opts...)
		return err
	})
	_, err = js.Publish(testwait.Context(t), key, []byte("replay"), opts...)
	var apiErr *jetstream.APIError
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, jetstream.JSErrCodeStreamWrongLastSequence, apiErr.ErrorCode)
	stored, err := h.js.GetLastMsg(stream, key)
	require.NoError(t, err)
	require.Equal(t, first, stored.Data)

	h.refusesUnlisted(t, "system:serviceaccount:other-ns:actorcheck", inbox)
}
