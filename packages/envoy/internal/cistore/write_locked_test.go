package cistore

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAWriteUnderACallersLockAnswersWhileAReconnectsHandshakeIsHeld(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "52", "5252525252525252525252525252525252525252"}
	ciHead := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
	for _, row := range []struct {
		name  string
		write func(ctx context.Context, w *Writer, stream int64) error
	}{
		{"the workflow runs", func(ctx context.Context, w *Writer, _ int64) error {
			_, err := w.RecordWorkflowRuns(ctx, ciHead, nil, []string{"900"})
			return err
		}},
		{"the check runs", func(ctx context.Context, w *Writer, _ int64) error {
			_, err := w.RecordHeadRuns(ctx, ciHead, []contracts.CIObservation{h.check("check-0", 801, "completed", "success", "2026-09-24T01:00:00Z")})
			return err
		}},
		{"the verify answer", func(ctx context.Context, w *Writer, stream int64) error {
			_, err := w.MarkVerified(ctx, ciHead, 1, stream)
			return err
		}},
		{"the stop of a verify episode", func(ctx context.Context, w *Writer, stream int64) error {
			_, _, err := w.RetireVerify(ctx, contracts.CIVerifyRequest{Head: ciHead, Revision: 1, Episode: 1, ClaimID: "claim", Stream: stream})
			return err
		}},
		{"the record's swap in that stop", func(ctx context.Context, w *Writer, _ int64) error {
			_, _, _, err := w.casHead(ctx, w.store.kv(), ciHead, func(*State) (bool, error) { return true, nil })
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			direct, closeDirect := connectNATS(t)
			t.Cleanup(closeDirect)
			openStore(t, direct)
			hold := testnats.StartHandshakeHold(t, testnats.URL(t))
			client, err := bus.Connect([]string{hold.URL()})
			if err != nil {
				t.Fatalf("connect through the handshake hold: %v", err)
			}
			t.Cleanup(client.Close)
			t.Cleanup(hold.Release)
			conn := client.Connection()
			testnats.OwnConnectTimeout(t, conn)
			w := dispatchWriter(t, conn)
			stream := streamOf(t, w)
			onStandingFake(w.store)
			testwait.Receive(t, "a reconnect's handshake to reach the hold", hold.Hold())

			ctx, cancel := context.WithTimeout(bus.WithLockHeld(context.Background()), time.Hour)
			t.Cleanup(cancel)
			answered := make(chan error, 1)
			go func() { answered <- row.write(ctx, w, stream) }()
			err = testwait.Receive(t, "the write of "+row.name+" to answer while the handshake holds nats.go's lock", answered)
			testnats.RequireLockHeld(t, conn)
			requireLost(t, "a write of "+row.name+" under its caller's lock during a held handshake", err)
		})
	}
}

func TestAWholeListingUnderACallersLockAnswersTheLossOfItsReadOfOtherSpellings(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "53", "5353535353535353535353535353535353535353"}
	r := newCILossRig(t)
	w := dispatchWriter(t, r.conn)
	onStandingFake(w.store)
	ctx, cancel := context.WithTimeout(bus.WithLockHeld(context.Background()), time.Hour)
	t.Cleanup(cancel)
	write := func(ctx context.Context) (bool, error) {
		return w.RecordHeadRuns(ctx, contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha},
			[]contracts.CIObservation{h.check("check-0", 801, "completed", "success", "2026-09-24T01:00:00Z")})
	}
	requireLost(t, "a whole listing whose read of the head's other spellings the drop lost", r.lose(t, "$JS.API.CONSUMER.CREATE.KV_"+bus.CIStateBucket, func() error {
		_, err := write(ctx)
		return err
	}))
	if changed, err := write(r.ctx); err != nil || changed {
		t.Fatalf("the listing written again once the connection was back changed the record %v (%v), want the runs the lost write had landed", changed, err)
	}
}
