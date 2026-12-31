//go:build odatrace

package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lastseqfault"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

// The names of the two listeners' connections in the lastseqfault rows: the first writer's and the
// second's. The seam holds the second's publish by its connection's name.
const (
	lastSeqFirstListener  = "lastseqfault-listener-a"
	lastSeqSecondListener = "lastseqfault-listener-b"
)

// lastSeqSender is the session that sends every role message of the lastseqfault rows, whose own
// subject a dead letter of one would be stored on.
const lastSeqSender = "ses_lsf_sender"

// provisionLastSeqStream makes the notification stream on the rig at three copies, as the listener's
// own provisioning makes it (testnatsstream.Provision).
func provisionLastSeqStream(t *testing.T, rig *lastseqfault.Rig) {
	t.Helper()
	bustest.ProvisionStream(t, rig.Cluster.URLs(), testnatsstream.Settings{Replicas: 3})
}

func publishGivesUp(start, _ time.Time) time.Time { return start.Add(bus.PublishBound) }

func recordWindowGivesUp(start, _ time.Time) time.Time {
	return start.Add(sendRequestBound(takeoverRecordWindow))
}

// lastSeqListener is a listener's delivery configuration (newListenerDeliveryHarnessOn) on a
// connection of its own to url, named name, with its stores' buckets on the rig's cluster.
func lastSeqListener(t *testing.T, url, name string) listenerDeliveryHarness {
	t.Helper()
	return newListenerDeliveryHarnessOn(t, bustest.Client(t, url, bustest.AnsweredOnTheWallClock(t, bus.WithName(name))...))
}

// lastSeqRoleMessage is the n-th role message lastSeqSender publishes to role.
func lastSeqRoleMessage(role string, n int) contracts.Envelope {
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, fmt.Sprintf("lsf-%s-%d", role, n))
	item.SourceSession = lastSeqSender
	item.PayloadSummary = fmt.Sprintf("role message %d to %s", n, role)
	return item
}

// lastSeqPlanted reports whether trial runs a control whose change the row plants itself.
func lastSeqPlanted(trial lastseqfault.Trial) bool {
	return trial.Variant == lastseqfault.PlantedSuccess || trial.Variant == lastseqfault.PlantedNoGate
}

// lastSeqPublished is one publish a tallied configuration made: the event id of the message it
// carried, and whether the stream answered it a duplicate of a copy it held.
type lastSeqPublished struct {
	event     string
	duplicate bool
}

// lastSeqTally records what a listener's configuration published while it ran (tallied): each copy
// its passes kept, each forward its walks made, and each message a dead letter or an expiry notice
// told of.
type lastSeqTally struct {
	mu       sync.Mutex
	kept     []lastSeqPublished
	forwards []lastSeqPublished
	told     map[string]bool
}

// tallied is cfg with its keep, forward, dead letter and expiry notice publishes recorded in the
// tally as they answer, each made as cfg makes it.
func (tally *lastSeqTally) tallied(t *testing.T, cfg listenerDeliveryHandlerConfig) listenerDeliveryHandlerConfig {
	t.Helper()
	tally.told = map[string]bool{}
	keep, forward, deadLetter, notice := cfg.keepPublish, cfg.forwardRole, cfg.publishDeadLetter, cfg.publishExpiryNotice
	cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, kept bus.Keep) (bus.StoredAck, error) {
		ack, err := keep(ctx, subject, item, msgID, kept)
		if err == nil {
			tally.add(&tally.kept, lastSeqPublished{event: item.EventID, duplicate: ack.Duplicate})
		}
		return ack, err
	}
	cfg.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, kept bus.Keep) (func() (bus.StoredAck, error), error) {
		wait, err := forward(ctx, subject, item, msgID, timeout, kept)
		if err != nil {
			return nil, err
		}
		return func() (bus.StoredAck, error) {
			ack, err := wait()
			if err == nil {
				tally.add(&tally.forwards, lastSeqPublished{event: item.EventID, duplicate: ack.Duplicate})
			}
			return ack, err
		}, nil
	}
	cfg.publishDeadLetter = func(ctx context.Context, subject string, item contracts.Envelope, msgID string) error {
		err := deadLetter(ctx, subject, item, msgID)
		if err == nil {
			tally.tell(item.SourceEventID)
		}
		return err
	}
	cfg.publishExpiryNotice = func(ctx context.Context, expiry bus.KeptCopyExpiry) error {
		err := notice(ctx, expiry)
		if err == nil {
			tally.tell(expiry.EventID)
		}
		return err
	}
	return wireTestRoleForwarder(t, cfg)
}

func (tally *lastSeqTally) add(to *[]lastSeqPublished, published lastSeqPublished) {
	tally.mu.Lock()
	defer tally.mu.Unlock()
	*to = append(*to, published)
}

func (tally *lastSeqTally) tell(event string) {
	tally.mu.Lock()
	defer tally.mu.Unlock()
	tally.told[event] = true
}

// toldOf reports whether a dead letter or an expiry notice told of event.
func (tally *lastSeqTally) toldOf(event string) bool {
	tally.mu.Lock()
	defer tally.mu.Unlock()
	return tally.told[event]
}

// publishedOf is how many of published carry event, and how many of those the stream answered a
// duplicate of a copy it held.
func publishedOf(published []lastSeqPublished, event string) (int, int) {
	var count, duplicates int
	for _, p := range published {
		if p.event == event {
			count++
			if p.duplicate {
				duplicates++
			}
		}
	}
	return count, duplicates
}

// lastSeqSeqs is a list of sequences as a line names them.
func lastSeqSeqs(list []uint64) string {
	words := make([]string, len(list))
	for i, seq := range list {
		words[i] = fmt.Sprint(seq)
	}
	return strings.Join(words, ", ")
}
