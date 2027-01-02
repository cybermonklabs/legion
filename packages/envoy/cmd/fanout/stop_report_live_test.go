//go:build natslive && testhooks

package main

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestASliceThatStandsStillForARefusedBuildSaysSinceWhen(t *testing.T) {
	t.Parallel()
	r := newRig(t, 2)
	p := r.start(t, tokenUntil(t, start.Add(time.Hour)))
	p.awaitServing(t, native.FanoutSlices)
	keys := r.readState(t)
	r.mailboxes.name(unlisted)
	p.at(t, 9*time.Minute)
	testwait.Eventually(t, "the next connections to be refused", func() bool { return p.counted(hubRefusals) > 0 })
	stood := 10*time.Minute - 5*time.Second
	p.at(t, stood-time.Millisecond)
	for slice := range native.FanoutSlices {
		if place, _ := r.place(t, keys, slice); place.Stopped != nil {
			t.Fatalf("slice %d stands still while its connections are good for another 5 s", slice)
		}
	}
	p.at(t, stood)
	want := native.FanoutStop{Cause: native.FanoutStopHubRefused, Since: start.Add(stood).UnixNano()}
	places := make([]native.FanoutPlace, native.FanoutSlices)
	for slice, c := range p.running() {
		before := c.copied()
		places[slice] = testwait.Until(t, "the place of a slice to say why it stands still, or its copying to go on", func() (native.FanoutPlace, bool) {
			place, _ := r.place(t, keys, slice)
			return place, place.Stopped != nil || c.copied() > before+20
		})
		if stop := places[slice].Stopped; stop == nil || *stop != want {
			t.Fatalf("the place of slice %d holds the stop %+v, want %+v", slice, stop, want)
		}
		if places[slice].LogSeq != c.copied() || places[slice].MailboxSeq != c.copied() {
			t.Errorf("slice %d has copied %d and its place is %+v: the stop moved a position", slice, c.copied(), places[slice])
		}
	}
	refusals := p.counted(hubRefusals)
	testwait.Eventually(t, "two more refusals", func() bool {
		p.clock.Advance(time.Second)
		return p.counted(hubRefusals) >= refusals+2
	})
	for slice := range native.FanoutSlices {
		if place, _ := r.place(t, keys, slice); place.Stopped == nil || *place.Stopped != want || place.LogSeq != places[slice].LogSeq {
			t.Fatalf("after more refusals the place of slice %d is %+v, want it as it was", slice, place)
		}
	}
	r.mailboxes.name(listed)
	testwait.Eventually(t, "each place to move on without the stop", func() bool {
		p.clock.Advance(time.Second)
		for slice := range native.FanoutSlices {
			if place, _ := r.place(t, keys, slice); place.Stopped != nil || place.LogSeq <= places[slice].LogSeq {
				return false
			}
		}
		return true
	})
}

func TestAStopIsWrittenForNoSliceOfAnotherProcess(t *testing.T) {
	t.Parallel()
	r := newRig(t, 2)
	token := tokenUntil(t, start.Add(time.Hour))
	first := r.start(t, token)
	first.awaitServing(t, native.FanoutSlices)
	other := &rig{log: r.log, mailboxes: newSideOn(t, r.mailboxes.conn.ConnectedUrl())}
	second := other.start(t, token)
	second.awaitServing(t, native.FanoutSlices/2)
	first.awaitServing(t, native.FanoutSlices/2)
	keys := r.readState(t)
	r.mailboxes.name(unlisted)
	first.at(t, 9*time.Minute)
	testwait.Eventually(t, "the next connections of one process to be refused", func() bool { return first.counted(hubRefusals) > 0 })
	first.at(t, 10*time.Minute-5*time.Second)
	for slice := range first.running() {
		testwait.Eventually(t, "the places of that process's slices to say why they stand still", func() bool {
			place, _ := r.place(t, keys, slice)
			return place.Stopped != nil
		})
	}
	for slice := range second.running() {
		if place, _ := r.place(t, keys, slice); place.Stopped != nil {
			t.Errorf("slice %d of another process is said to stand still: %+v", slice, place.Stopped)
		}
	}
}
