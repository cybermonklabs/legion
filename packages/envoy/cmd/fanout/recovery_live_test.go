//go:build natslive && testhooks

package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/id"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/state"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

// renew gives a stream a new identity, as an operator's recovery does.
func renew(t *testing.T, js nats.JetStreamContext, stream string) {
	t.Helper()
	info, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatal(err)
	}
	said := info.Config.Metadata
	said[topology.RecoveryMetadataPrefix+"before"] = said[bus.StreamIDMetadataKey]
	said[topology.RecoveryMetadataPrefix+"through"] = strconv.FormatUint(info.State.LastSeq, 10)
	said[topology.RecoveryMetadataPrefix+"at"] = info.State.LastTime.Format(time.RFC3339Nano)
	said[bus.StreamIDMetadataKey] = id.New()
	if _, err := js.UpdateStream(&info.Config); err != nil {
		t.Fatal(err)
	}
}

func (c *copying) mailEach(t *testing.T, text string) {
	t.Helper()
	for session := range c.sessions {
		if err := c.mail(session, session+" "+text); err != nil {
			t.Fatal(err)
		}
	}
}

// noteLoss notes a loss of the log as a slice does, and returns once every slice stands still.
func (c *copying) noteLoss(t *testing.T) {
	t.Helper()
	ctx, keys := testwait.Context(t), c.readState(t)
	place, stands := c.place(t, keys, 0)
	owner, err := keys.ReadOwner(ctx, 0)
	if err != nil || !stands {
		t.Fatalf("slice 0 has the place %+v: %v", place, err)
	}
	bucket, err := c.mailJS.StreamInfo("KV_" + native.FanoutBucket)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := keys.WriteSign(ctx, 0, native.FanoutSign{
		Store: place.LogID, Bucket: bucket.Config.Metadata[bus.StreamIDMetadataKey], Seq: place.LogSeq, StoredAt: uint64(place.LogAt / 1e6),
	}, owner)
	if err != nil || answer.Outcome != state.Stored {
		t.Fatalf("the note of a loss: %+v, %v", answer, err)
	}
	for slice := range native.FanoutSlices {
		await(t, c, fmt.Sprintf("slice %d to stand still at the note", slice), func() (native.FanoutPlace, bool) {
			place, _ := c.place(t, keys, slice)
			return place, place.Stopped != nil && place.Stopped.Cause == native.FanoutStopSignNote
		})
	}
}

func TestLostCopiesComeAgainAfterARecoveryUnderTheRunningProgram(t *testing.T) {
	for name, both := range map[string]bool{"the mailboxes alone": false, "the mailboxes and then the log": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCopying(t, 1)
			c.createRecords(t)
			first, second, _ := c.pair(t)
			c.requireEachOnce(t)
			last := c.copies(t)
			for seq := last; seq > last-uint64(len(c.sessions)); seq-- {
				if err := c.mailJS.DeleteMsg(native.MailboxStream, seq); err != nil {
					t.Fatal(err)
				}
			}
			c.next, c.stood = 1, map[string][]delivery{}
			if !both {
				renew(t, c.mailJS, native.MailboxStream)
				c.mailEach(t, "after the recovery")
				c.requireEachOnce(t)
				return
			}

			c.noteLoss(t)
			renew(t, c.mailJS, native.MailboxStream)
			for _, p := range []*replica{first, second} {
				await(t, c, "each process to wait for the log's new identity", func() (string, bool) {
					said := p.logs.String()
					return said, strings.Contains(said, "the slice waits for the log's new identity")
				})
			}
			c.mailEach(t, "before the log has its new identity")
			testwait.Pause(2 * time.Second)
			if got := c.copies(t); got != last {
				t.Errorf("%d copies were stored while the note of the log stood, want none", got-last)
			}
			renew(t, c.logJS, bus.Stream)
			c.mailEach(t, "after the recovery")
			for session, sent := range c.sent {
				await(t, c, "the mailbox of "+session+" to hold each message", func() (string, bool) {
					c.readMailboxes(t)
					for _, l := range sent {
						if !slices.ContainsFunc(c.stood[session], func(d delivery) bool { return d.logSeq == l.logSeq }) {
							return fmt.Sprintf("message %d is missing in %v", l.logSeq, c.stood[session]), false
						}
					}
					return "", true
				})
				gaps := 0
				for _, d := range c.stood[session] {
					if d.kind == native.SessionLiveGap {
						gaps++
					}
				}
				if gaps > 1 {
					t.Errorf("%s hears of %d gaps, want one at most", session, gaps)
				}
			}
		})
	}
}
