package main

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type formMailRig struct {
	harness        listenerDeliveryHarness
	owner          *bus.Client
	role, previous string
}

func newFormMailRig(t *testing.T, url, listenerURL, name string) *formMailRig {
	t.Helper()
	rig := &formMailRig{owner: setupPublishTestClientOn(t, url), role: name, previous: "ses_" + name + "_old"}
	rig.harness = newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, listenerURL))
	claimRoleFor(t, rig.harness.registry, rig.harness.sessions, "ses_"+name+"_new", rig.role, nil)
	_, last, err := rig.owner.StreamIDAndLastSequence(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream's end: %v", err)
	}
	record := bus.TakeoverRecord{Role: rig.role, Previous: rig.previous, ClaimedAt: rig.harness.config.now().UnixMilli(), Next: last + 1}
	if err := rig.owner.WriteTakeoverRecord(testwait.Context(t), bus.TakeoverSubject(rig.role, rig.previous, id.New()), record); err != nil {
		t.Fatalf("write the takeover record: %v", err)
	}
	return rig
}

func (rig *formMailRig) store(t *testing.T, subject string) string {
	t.Helper()
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+rig.role, "form-mail-"+id.New())
	if _, err := rig.owner.JS().Publish(subject, marshalListenerEnvelope(t, item)); err != nil {
		t.Fatalf("store a role message on %s: %v", subject, err)
	}
	return item.EventID
}

func (rig *formMailRig) requireKept(t *testing.T, when string, want ...string) {
	t.Helper()
	var got []string
	for _, stored := range storedEnvelopes(t, rig.owner, bus.KeptRoleSubject(rig.role)) {
		got = append(got, stored.item.EventID)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s the role's kept lane holds %q, want %q", when, got, want)
	}
}

// TestASweepTakesAFormsMessageStoredAfterItsList holds a sweep that listed the forms while the former
// holder's Dispatch form held nothing, and then finds a message stored there before it read the
// session's agent subject. Behind a later message on the agent subject, the sweep takes both, in the
// order they were stored. Alone, it waits for the next sweep, which takes it.
func TestASweepTakesAFormsMessageStoredAfterItsList(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		behind bool
	}{{"before a message on the agent subject", true}, {"alone", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			proxy := testnats.StartProxy(t, url)
			rig := newFormMailRig(t, url, proxy.URL(), "form-mail-late-"+id.New()[:8])
			agent := contracts.LegacyAgentSubject(rig.previous)
			read := proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"next_by_subj":"`+agent+`"`)
			t.Cleanup(read.Release)
			swept := make(chan struct{})
			go func() {
				defer close(swept)
				sweepOnce(testwait.Context(t), rig.harness.config)
			}()
			testwait.Receive(t, "the sweep's read of the former holder's agent subject, after its list", read.Held())
			want := []string{rig.store(t, formSubject(t, "INFRA", rig.previous))}
			if row.behind {
				want = append(want, rig.store(t, agent))
			}
			read.Release()
			testwait.Receive(t, "the sweep to end", swept)
			if !row.behind {
				rig.requireKept(t, "after the sweep that listed the form empty")
				sweepOnce(testwait.Context(t), rig.harness.config)
			}
			rig.requireKept(t, "after the sweep", want...)
		})
	}
}

// TestASweepWhoseFormListFailsReadsEachForm holds a sweep whose list of Dispatch's lane the server
// refuses, or answers with fewer subjects than it holds there: the sweep still takes the message on
// the former holder's form.
func TestASweepWhoseFormListFailsReadsEachForm(t *testing.T) {
	t.Parallel()
	list := `"subjects_filter":"` + native.DispatchAgentPrefix + `\u003e"`
	for _, row := range []struct{ name, from, to, says string }{
		{"refused", `"offset":0`, `"offset":"none"`, "read filtered info"},
		{"cut short", `"offset":0`, `"offset":1`, "of the"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			relay := testnats.StartPublishRewriteRelayOn(t, url, "$JS.API.STREAM.INFO."+bus.Stream, func(data []byte) ([]byte, error) {
				if !strings.Contains(string(data), list) {
					return data, nil
				}
				return []byte(strings.Replace(string(data), row.from, row.to, 1)), nil
			})
			rig := newFormMailRig(t, url, relay.URL(), "form-mail-unlisted-"+id.New()[:8])
			want := rig.store(t, formSubject(t, "INFRA", rig.previous))
			sweepOnce(testwait.Context(t), rig.harness.config)
			rig.requireKept(t, "after the sweep", want)
			var logged int
			for line := range strings.SplitSeq(rig.harness.logs.String(), "\n") {
				var record struct{ Msg, Error string }
				if json.Unmarshal([]byte(line), &record) == nil && strings.HasPrefix(record.Msg, "listener kept role sweep could not list the per-session forms") && strings.Contains(record.Error, row.says) {
					logged++
				}
			}
			if logged != 1 {
				t.Errorf("the sweep logged its failed list %d times, want once saying %q:\n%s", logged, row.says, rig.harness.logs.String())
			}
		})
	}
}

// TestATakeoverStartsNoLaterThanTheEndBeforeItsReads holds a start whose lowest message was stored
// after its first read: another subject, read before that, can hold an earlier one by then.
func TestATakeoverStartsNoLaterThanTheEndBeforeItsReads(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	ctx, session := testwait.Context(t), "ses_start_between_"+id.New()[:8]
	_, last, err := client.StreamIDAndLastSequence(ctx)
	if err != nil {
		t.Fatalf("read the stream's end: %v", err)
	}
	store := func(subject string) uint64 {
		ack, err := client.JS().Publish(subject, marshalListenerEnvelope(t, listenerTestEnvelope(contracts.LegacyAgentSubject(session), id.New())))
		if err != nil {
			t.Fatalf("store a message on %s: %v", subject, err)
		}
		return ack.Sequence
	}
	merge, err := native.MergeStateSubject("acme", "widgets", "7", session)
	if err != nil {
		t.Fatal(err)
	}
	var earlier uint64
	start, err := takenStart(ctx, client, session, nil, func(ctx context.Context, subject string) (bus.StoredMessage, error) {
		stored, err := client.NextStoredMessage(ctx, subject, 1)
		if subject == native.DispatchAgentPrefix+"*."+session {
			earlier = store(formSubject(t, "INFRA", session))
			store(merge)
		}
		return stored, err
	})
	if err != nil || earlier == 0 || start > earlier || start <= last {
		t.Fatalf("the scan starts at %d, %v; want no later than the message at %d, stored on Dispatch's form after that form was read, and past the end %d", start, err, earlier, last)
	}
}
