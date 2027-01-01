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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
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

			info, err := c.logJS.StreamInfo(bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			gone := info.State.LastSeq
			if err := c.logJS.DeleteMsg(bus.Stream, gone); err != nil {
				t.Fatal(err)
			}
			keys := c.readState(t)
			await(t, c, "a slice to note the message that the log lost", func() (error, bool) {
				var err error
				for slice := range native.FanoutSlices {
					if _, _, err = keys.ReadSign(testwait.Context(t), slice); err == nil {
						break
					}
				}
				return err, err == nil
			})
			renew(t, c.mailJS, native.MailboxStream)
			for _, p := range []*replica{first, second} {
				await(t, c, "each process to wait for the log's new identity", func() (string, bool) {
					said := p.logs.String()
					return said, strings.Contains(said, "a slice waits at the note of a loss")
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
				await(t, c, "the mailbox of "+session+" to hold each message that the log still has", func() (string, bool) {
					c.readMailboxes(t)
					for _, l := range sent {
						if l.logSeq != gone && !slices.ContainsFunc(c.stood[session], func(d delivery) bool { return d.logSeq == l.logSeq }) {
							return fmt.Sprintf("message %d is missing in %v", l.logSeq, c.stood[session]), false
						}
					}
					return "", true
				})
			}
		})
	}
}
