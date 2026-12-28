package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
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

// TestASweepTakesAFormsMessageStoredBetweenItsListsOfTwoLanes holds a sweep that has listed Dispatch's
// lane while the former holder's Dispatch form held nothing, and then finds a message stored there and
// one on the agent subject before it lists the next lane. No sweep passes the first of the two.
func TestASweepTakesAFormsMessageStoredBetweenItsListsOfTwoLanes(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	proxy := testnats.StartProxy(t, url)
	rig := newFormMailRig(t, url, proxy.URL(), "form-mail-between-"+id.New()[:8])
	list := proxy.Withhold("$JS.API.STREAM.INFO."+bus.Stream, `"subjects_filter":"`+formLanes[1]+`\u003e"`)
	t.Cleanup(list.Release)
	swept := make(chan struct{})
	go func() {
		defer close(swept)
		sweepOnce(testwait.Context(t), rig.harness.config)
	}()
	testwait.Receive(t, "the sweep's list of the second lane, after its list of Dispatch's", list.Held())
	want := []string{rig.store(t, formSubject(t, "INFRA", rig.previous)), rig.store(t, contracts.LegacyAgentSubject(rig.previous))}
	list.Release()
	testwait.Receive(t, "the sweep to end", swept)
	sweepOnce(testwait.Context(t), rig.harness.config)
	rig.requireKept(t, "after two sweeps", want...)
}

func (rig *formMailRig) dueRecord(t *testing.T) bus.StoredTakeoverRecord {
	t.Helper()
	records, err := rig.owner.TakeoverRecords(testwait.Context(t), rig.role)
	if err != nil || len(records) != 1 {
		t.Fatalf("read the takeover record: %v, %v", records, err)
	}
	records[0].Written = rig.harness.config.now().Add(-takeoverRecordRefresh)
	return records[0]
}

// TestAPassThatReachesTheEndSavesTheEndOfItsList holds a pass that lists the forms, and then finds a
// message stored on a form that the list leaves out. The pass saves the end that its list was read at,
// so the next one searches nothing twice and still takes that message.
func TestAPassThatReachesTheEndSavesTheEndOfItsList(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		listed, copies bool
	}{{"the sweep's list", true, false}, {"its own list", false, false}, {"its own list, after a copy", false, true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			proxy := testnats.StartProxy(t, url)
			rig := newFormMailRig(t, url, proxy.URL(), "form-mail-end-"+id.New()[:8])
			ctx, cfg, agent := testwait.Context(t), rig.harness.config, contracts.LegacyAgentSubject(rig.previous)
			stored := rig.dueRecord(t)
			var want []string
			if row.copies {
				stored.Written = cfg.now()
				want = append(want, rig.store(t, agent))
			}
			rig.store(t, contracts.LegacyAgentSubject("ses_another_session"))
			_, end, err := rig.owner.StreamIDAndLastSequence(ctx)
			if err != nil {
				t.Fatalf("read the stream's end: %v", err)
			}
			if row.listed {
				if cfg.formMail, err = listFormMail(ctx, cfg.client); err != nil {
					t.Fatalf("list the forms: %v", err)
				}
			}
			read := proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"next_by_subj":"`+agent+`"`)
			t.Cleanup(read.Release)
			passed := make(chan takeoverPassResult, 1)
			go func() {
				result, err := runTakeoverPass(ctx, cfg, stored)
				if err != nil {
					t.Errorf("run the pass: %v", err)
				}
				passed <- result
			}()
			testwait.Receive(t, "the pass's read of the agent subject, after the list", read.Held())
			late := rig.store(t, formSubject(t, "INFRA", rig.previous))
			read.Release()
			testwait.Receive(t, "the pass to end", passed)
			rig.requireKept(t, "after the pass whose list leaves the form out", want...)
			if next := rig.dueRecord(t).Record.Next; next != end+1 {
				t.Errorf("the pass saved the place %d, want %d, after the end that its list was read at", next, end+1)
			}
			sweepOnce(ctx, rig.harness.config)
			rig.requireKept(t, "after the next sweep", append(want, late)...)
		})
	}
}

// TestAPassSavesNoEndBeforeThePlaceItsRecordHolds holds a sweep whose list of the forms is older than
// the place that a claim's own pass has saved since.
func TestAPassSavesNoEndBeforeThePlaceItsRecordHolds(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	rig := newFormMailRig(t, url, url, "form-mail-older-"+id.New()[:8])
	ctx, sweep := testwait.Context(t), rig.harness.config
	var err error
	if sweep.formMail, err = listFormMail(ctx, sweep.client); err != nil {
		t.Fatalf("list the forms for the sweep: %v", err)
	}
	copied := rig.store(t, contracts.LegacyAgentSubject(rig.previous))
	if _, err := runTakeoverPass(ctx, rig.harness.config, rig.dueRecord(t)); err != nil {
		t.Fatalf("run the claim's pass: %v", err)
	}
	stored := rig.dueRecord(t)
	if stored.Record.Next <= sweep.formMail.last+1 {
		t.Fatalf("the claim's pass saved the place %d, want one past the end %d of the sweep's list", stored.Record.Next, sweep.formMail.last)
	}
	if _, err := runTakeoverPass(ctx, sweep, stored); err != nil {
		t.Fatalf("run the sweep's pass: %v", err)
	}
	if next := rig.dueRecord(t).Record.Next; next != stored.Record.Next {
		t.Errorf("the sweep's pass moved the record's place from %d to %d", stored.Record.Next, next)
	}
	rig.requireKept(t, "after both passes", copied)
}

// TestAPassThatDoesNotReachTheEndSavesNoEnd holds the place of a pass whose record is due to be
// written again and that leaves a message of the former holder unread.
func TestAPassThatDoesNotReachTheEndSavesNoEnd(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		fails bool
	}{{"a read that fails", true}, {"the limit of messages", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			reads := bustest.StartUnreadableReads(t, url)
			rig := newFormMailRig(t, url, reads.URL(), "form-mail-short-"+id.New()[:8])
			ctx, cfg, agent := testwait.Context(t), rig.harness.config, contracts.LegacyAgentSubject(rig.previous)
			stored := rig.dueRecord(t)
			want := []string{rig.store(t, agent), rig.store(t, agent)}
			place := stored.Record.Next
			if row.fails {
				reads.Fail(bustest.NextRead, agent, -1)
			} else {
				cfg.keptScanMax = 1
				first, err := rig.owner.NextStoredMessage(ctx, agent, place)
				if err != nil {
					t.Fatalf("read the first message: %v", err)
				}
				place = first.Sequence + 1
			}
			if _, err := runTakeoverPass(ctx, cfg, stored); (err != nil) != row.fails {
				t.Fatalf("the pass answered %v, want an error: %t", err, row.fails)
			}
			if next := rig.dueRecord(t).Record.Next; next != place {
				t.Errorf("the pass saved the place %d, want %d, before the message that it did not read", next, place)
			}
			reads.Heal()
			sweepOnce(ctx, rig.harness.config)
			rig.requireKept(t, "after the next sweep", want...)
		})
	}
}

// TestARecordsLastPassReadsAFormThatItsSweepsListLeavesOut holds the pass that ends a takeover record
// past its life over a message stored on the former holder's Dispatch form after the sweep's list. No
// later pass reads for that record, so this one must not trust the list.
func TestARecordsLastPassReadsAFormThatItsSweepsListLeavesOut(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	rig := newFormMailRig(t, url, url, "form-mail-last-"+id.New()[:8])
	ctx, cfg := testwait.Context(t), rig.harness.config
	mail, err := listFormMail(ctx, cfg.client)
	if err != nil || len(mail.forms[rig.previous]) != 0 {
		t.Fatalf("the list before the message is %+v, %v; want one that leaves out the former holder's Dispatch form", mail, err)
	}
	cfg.formMail = mail
	want := rig.store(t, formSubject(t, "INFRA", rig.previous))
	records, err := cfg.client.TakeoverRecords(ctx, rig.role)
	if err != nil || len(records) != 1 {
		t.Fatalf("read the takeover record: %v, %v", records, err)
	}
	records[0].Record.ClaimedAt = cfg.now().Add(-takeoverRecordLife - time.Minute).UnixMilli()
	pass, err := runTakeoverPass(ctx, cfg, records[0])
	if err != nil || !pass.record.Record.Finished {
		t.Fatalf("the pass past the record's life left %+v, %v; want it finished", pass.record.Record, err)
	}
	rig.requireKept(t, "after the record's last pass", want)
}

// TestASweepsListHoldsTheMailOfEachForm holds the list over one message on each per-session form of a
// session: it leaves out no subject that holds one.
func TestASweepsListHoldsTheMailOfEachForm(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	captureLanes(t, client.JS())
	session := "ses_form_mail_each_" + id.New()[:8]
	forms := ownFormCopies(t, session)
	for _, form := range forms {
		if _, err := client.JS().Publish(form.subject, form.data); err != nil {
			t.Fatalf("store a message on %s: %v", form.subject, err)
		}
	}
	mail, err := listFormMail(testwait.Context(t), client)
	if err != nil {
		t.Fatal(err)
	}
	for _, form := range forms {
		if !slices.Contains(mail.forms[session], form.subject) {
			t.Errorf("the list %q leaves out the message on %s", mail.forms[session], form.subject)
		}
	}
	for _, own := range takenSubjects(session) {
		if !slices.ContainsFunc(mail.subjects(session), func(subject string) bool { return bus.SubjectsOverlap(own, subject) }) {
			t.Errorf("the list %q holds no message of the session's own %s", mail.forms[session], own)
		}
	}
}

// TestASweepWhoseFormListFailsListsEachFormerHoldersForms holds a sweep whose list of Dispatch's lane the server
// refuses, or answers with fewer subjects than it holds there: the sweep still takes the message on
// the former holder's form.
func TestASweepWhoseFormListFailsListsEachFormerHoldersForms(t *testing.T) {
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
// after its list: the agent subject, read before that message was stored, can hold an earlier one by
// then.
func TestATakeoverStartsNoLaterThanTheEndBeforeItsReads(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	ctx, session := testwait.Context(t), "ses_start_between_"+id.New()[:8]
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
	last := store(merge)
	agent := contracts.LegacyAgentSubject(session)
	var earlier uint64
	start, err := takenStart(ctx, client, session, nil, func(ctx context.Context, subject string) (bus.StoredMessage, error) {
		stored, err := client.NextStoredMessage(ctx, subject, last+1)
		if subject == agent {
			earlier = store(agent)
			store(merge)
		}
		return stored, err
	})
	if err != nil || earlier == 0 || start > earlier || start <= last {
		t.Fatalf("the scan starts at %d, %v; want no later than the message at %d, stored on the agent subject after that subject was read, and past the end %d", start, err, earlier, last)
	}
}

// TestATakeoverReadsAFormerHoldersFormsByFullName holds each read of a takeover to one subject's
// name: on a stream of 65,536 subjects or more, nats-server answers a wildcard read from the middle
// of the log by reading each block up to the next match, and stores nothing meanwhile.
func TestATakeoverReadsAFormerHoldersFormsByFullName(t *testing.T) {
	t.Parallel()
	reads, harness := unreadableHarness(t)
	js := harness.client.JS()
	type holder struct {
		*unreadableTakeover
		forms []string
		after uint64
		want  []string
	}
	holders := map[string]*holder{}
	pass := func(record func(*holder) bus.TakeoverRecord, listed bool) func(*testing.T, *holder) {
		return func(t *testing.T, h *holder) {
			stored := h.write(t, record(h))
			cfg := h.harness.config
			if listed {
				mail, err := listFormMail(testwait.Context(t), cfg.client)
				if err != nil {
					t.Fatal(err)
				}
				cfg.formMail = mail
			}
			if _, err := runTakeoverPass(testwait.Context(t), cfg, stored); err != nil {
				t.Fatalf("run the pass: %v", err)
			}
			var kept []string
			for _, copied := range storedEnvelopes(t, cfg.client, bus.KeptRoleSubject(h.role)) {
				kept = append(kept, copied.item.EventID)
			}
			if !slices.Equal(kept, h.want) {
				t.Errorf("the pass kept %q, want each of the former holder's messages once, in the order the stream stored them: %q", kept, h.want)
			}
		}
	}
	rows := []struct {
		name string
		run  func(*testing.T, *holder)
	}{
		{"a pass with no saved place", pass(func(*holder) bus.TakeoverRecord { return bus.TakeoverRecord{FloorMissed: true} }, false)},
		{"a pass with a saved place", pass(func(h *holder) bus.TakeoverRecord { return bus.TakeoverRecord{Next: h.after} }, false)},
		{"a pass of a sweep with a list", pass(func(h *holder) bus.TakeoverRecord {
			return bus.TakeoverRecord{Next: h.after, ClaimedAt: time.Now().UnixMilli()}
		}, true)},
		{"the mail check of a held handover", func(t *testing.T, h *holder) {
			record := bus.TakeoverRecord{Role: h.role, Previous: h.previous, ClaimedAt: time.Now().UnixMilli()}
			unread, err := handoverUnread(testwait.Context(t), h.harness.config, record)
			if err != nil || !unread {
				t.Errorf("the mail check answered %t, %v; want the replaced session's unread message found", unread, err)
			}
		}},
	}
	for i, row := range rows {
		h := &holder{unreadableTakeover: &unreadableTakeover{
			reads: reads, harness: harness, role: fmt.Sprintf("full-name-role-%d", i), previous: fmt.Sprintf("ses_full_name_%d", i),
		}}
		mergeState, err := native.MergeStateSubject("acme", "widgets", "7", h.previous)
		if err != nil {
			t.Fatal(err)
		}
		h.forms = []string{formSubject(t, "INFRA", h.previous), mergeState}
		for _, form := range h.forms {
			if _, err := js.Publish(form, marshalListenerEnvelope(t, listenerTestEnvelope(contracts.RoleTopicPrefix+"another-role", "full-name."+id.New()))); err != nil {
				t.Fatalf("store another role's message on %s: %v", form, err)
			}
		}
		holders[row.name] = h
	}
	_, last, err := harness.client.StreamIDAndLastSequence(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		h := holders[row.name]
		h.after = last + 1
		for i, subject := range []string{h.forms[0], h.agent(), h.forms[1], h.forms[0]} {
			h.storeRoleMessage(t, subject, fmt.Sprintf("full-name-%d", i))
			h.want = append(h.want, h.eventID)
		}
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			before := len(reads.Reads())
			row.run(t, holders[row.name])
			for _, asked := range reads.Reads()[before:] {
				underForm := slices.ContainsFunc(formLanes[:], func(lane string) bool { return strings.HasPrefix(asked.Subject, lane) })
				if underForm && asked.Kind != bustest.LastRead && strings.ContainsAny(asked.Subject, "*>") {
					t.Errorf("a read from the middle of the log names no one subject: %+v", asked)
				}
			}
		})
	}
}
