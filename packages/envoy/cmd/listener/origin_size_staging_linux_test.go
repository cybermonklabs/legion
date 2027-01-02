package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testopen"
)

func TestOriginSizeNoticeWaitsForFileBackedStaging(t *testing.T) {
	t.Parallel()
	require.Equal(t, 2*time.Second, roleForwardBound())
	for _, mode := range []string{"slow_staging", "released_staging", "caller_canceled", "commit_ack_withheld"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			broker, url := testnats.Start(t)
			js, err := jetstream.New(testnats.Connect(t, url))
			require.NoError(t, err)
			stream, err := js.CreateStream(ctx, jetstream.StreamConfig{
				Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Storage: jetstream.FileStorage,
				Replicas: 1, AllowAtomicPublish: true,
			})
			require.NoError(t, err)

			const role = "origin-size-disk-staging"
			original := listenerCopy(role, sizedSender, "The original message.")
			origin := contracts.RoleTopicPrefix + role
			refusal := errors.New("the original copy exceeded the payload limit")
			letter, key := endedOriginCopy{path: originCopyLane, role: role, item: original}.deadLetter(time.Now())
			listenerURL := url
			var heldAck *testnats.HeldReplies
			if mode == "commit_ack_withheld" {
				hold := testnats.StartReplyHold(t, url)
				listenerURL = hold.URL()
				heldAck = hold.Hold(letter.Topic)
				defer hold.Release()
			}
			client := setupPublishTestClientOn(t, listenerURL, originSizeAdmissionOptions()...)
			info, err := stream.Info(ctx)
			require.NoError(t, err)
			require.Equal(t, jetstream.FileStorage, info.Config.Storage)
			require.Equal(t, 1, info.Config.Replicas)
			require.True(t, info.Config.AllowAtomicPublish)

			reserved := make(chan bus.DeliveryPermit, 1)
			prepared := make(chan struct{})
			ready := sync.OnceFunc(func() { close(prepared) })
			defer ready()
			serveOriginSizeStagingAdmission(t, ctx, client, reserved, prepared)
			var logs logtest.Buffer
			cfg := listenerDeliveryHandlerConfig{
				client: client, controllerDeliveryGate: true, now: time.Now,
				logger: logging.NewWithWriter("test", &logs), originCopiesTooLarge: newOriginCopiesTooLargeCounter(metrics.New()),
			}
			caller, cancel := context.WithCancel(ctx)
			defer cancel()
			answer := make(chan error, 1)
			started := time.Now()
			go func() {
				if mode == "slow_staging" {
					endLaneMessage(cfg, role, origin, 0, original, refusal)
					answer <- nil
					return
				}
				answer <- publishOriginSizeNotice(caller, cfg, sessionNoticePath{subject: letter.Topic, session: sizedSender}, letter, key)
			}()

			permit := testwait.Receive(t, "the stored permit to reach the reservation authority", reserved)
			pending, err := stream.GetLastMsgForSubject(ctx, bus.ControllerDeliveryPermits+permit.ID)
			require.NoError(t, err)
			require.Equal(t, permit.Sequence, pending.Sequence)
			require.Equal(t, string(bus.DeliveryPermitPending), string(pending.Data))
			path, watch, release := blockOriginSizeBatchMetadata(t, broker.StoreDir(), permit.ID)
			if heldAck != nil {
				time.Sleep(time.Second)
			}
			ready()
			testwait.UntilBeforeAnswer(t, "JetStream to open the first staged batch's metadata file", "the origin-size notice", answer, func() (bool, bool) {
				opened, err := watch.Opened()
				require.NoError(t, err)
				return opened, opened
			})
			t.Logf("JetStream entered file staging for pending permit %s at %s", permit.ID, path)
			if mode == "slow_staging" {
				blocked := time.Now()
				time.Sleep(2 * time.Second)
				t.Logf("releasing the staged metadata read after %s", time.Since(blocked))
			}
			if mode == "caller_canceled" {
				cancel()
			}
			require.NoError(t, release())

			var publishErr error
			if heldAck != nil {
				testwait.Receive(t, "the broker's actual commit acknowledgement to be withheld", heldAck.Withheld())
				by := time.NewTimer(2500*time.Millisecond - time.Since(started))
				defer by.Stop()
				select {
				case publishErr = <-answer:
					elapsed := time.Since(started)
					require.Less(t, elapsed, 2500*time.Millisecond, "the forwarding budget did not include the admission wait")
					t.Logf("reconciled the committed notice after %s with the commit acknowledgement still withheld", elapsed)
				case <-by.C:
					t.Fatal("the forwarding budget failed to end the wait for the withheld commit acknowledgement")
				}
			} else {
				publishErr = testwait.Receive(t, "the origin-size notice's result", answer)
			}
			settled, err := stream.GetLastMsgForSubject(ctx, bus.ControllerDeliveryPermits+permit.ID)
			require.NoError(t, err)
			stored, storedErr := stream.GetLastMsgForSubject(ctx, letter.Topic)
			if mode == "caller_canceled" {
				require.ErrorIs(t, publishErr, context.Canceled)
				require.ErrorIs(t, storedErr, jetstream.ErrMsgNotFound)
				require.Equal(t, string(bus.DeliveryPermitCanceled), string(settled.Data))
				t.Logf("caller cancellation settled permit %s as canceled with no notice on %s", permit.ID, letter.Topic)
				return
			}
			require.NoError(t, publishErr)
			require.NoError(t, storedErr, "permit settled %q. Listener log:\n%s", settled.Data, logs.String())
			require.Equal(t, string(bus.DeliveryPermitCommitted), string(settled.Data))
			var notice contracts.Envelope
			require.NoError(t, json.Unmarshal(stored.Data, &notice))
			require.Equal(t, letter.EventID, notice.EventID)
			require.Equal(t, letter.Payload, notice.Payload)
			require.Equal(t, key, notice.DedupeKey)
			info, err = stream.Info(ctx, jetstream.WithSubjectFilter(letter.Topic))
			require.NoError(t, err)
			require.Equal(t, uint64(1), info.State.Subjects[letter.Topic])
			t.Logf("permit %s committed one notice %s at stream sequence %d", permit.ID, notice.EventID, stored.Sequence)
		})
	}
}

func serveOriginSizeStagingAdmission(t *testing.T, ctx context.Context, client *bus.Client, reserved chan<- bus.DeliveryPermit, prepared <-chan struct{}) {
	t.Helper()
	_, err := client.ServeControllerDelivery(ctx, func(ctx context.Context, operation string, data []byte) bus.ControllerDeliveryAnswer {
		switch operation {
		case bus.ControllerDeliveryStateOperation:
			return bus.ControllerDeliveryAnswer{Value: json.RawMessage(`{"epoch":1}`)}
		case bus.ControllerDeliveryReserveOperation:
			return keptDeliveryTestReply(data, func(request bus.ControllerDeliveryReserveRequest) (any, error) {
				select {
				case reserved <- request.Permit:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				select {
				case <-prepared:
					return struct{}{}, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			})
		case bus.ControllerDeliveryFinishOperation:
			return bus.ControllerDeliveryAnswer{Value: json.RawMessage(`{}`)}
		default:
			return bus.ControllerDeliveryAnswer{Error: fmt.Sprintf("unexpected operation %s", operation)}
		}
	})
	require.NoError(t, err)
	require.NoError(t, client.Conn.FlushWithContext(ctx))
}

func blockOriginSizeBatchMetadata(t *testing.T, storeDir, permitID string) (string, *testopen.Watcher, func() error) {
	t.Helper()
	const digits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	hash := sha256.Sum256([]byte(permitID))
	var dirName [8]byte
	for i := range dirName {
		dirName[i] = digits[int(hash[i])%len(digits)]
	}
	streamDir := filepath.Join(storeDir, natsserver.JetStreamStoreDir, natsserver.DEFAULT_GLOBAL_ACCOUNT, "streams", bus.Stream)
	require.DirExists(t, streamDir)
	dir := filepath.Join(streamDir, "batches", string(dirName[:]))
	require.NoError(t, os.MkdirAll(dir, 0o700))
	path := filepath.Join(dir, natsserver.JetStreamMetaFile)
	require.NoError(t, syscall.Mkfifo(path, 0o600))
	writer, err := os.OpenFile(path, os.O_RDWR, 0)
	require.NoError(t, err)
	release := sync.OnceValue(func() error { return errors.Join(os.Remove(path), writer.Close()) })
	t.Cleanup(func() { require.NoError(t, release()) })
	watch := testopen.Watch(t, path)
	probe, err := os.Open(path)
	require.NoError(t, err)
	require.NoError(t, probe.Close())
	opened, err := watch.Opened()
	require.NoError(t, err)
	require.True(t, opened, "the watch did not detect the control open of %s", path)
	return path, watch, release
}
