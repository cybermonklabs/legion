package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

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

func (rig *formMailRig) record(t *testing.T) bus.StoredTakeoverRecord {
	t.Helper()
	records, err := rig.owner.TakeoverRecords(testwait.Context(t), rig.role)
	if err != nil || len(records) != 1 {
		t.Fatalf("read the takeover record: %v, %v", records, err)
	}
	return records[0]
}

func (rig *formMailRig) dueRecord(t *testing.T) bus.StoredTakeoverRecord {
	t.Helper()
	stored := rig.record(t)
	stored.Written = rig.harness.config.now().Add(-takeoverRecordRefresh)
	return stored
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
			cfg.placeAge = time.Nanosecond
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
			var late string
			if err := rig.passAround(t, cfg, stored, proxy, agent, func() { late = rig.store(t, formSubject(t, "INFRA", rig.previous)) }); err != nil {
				t.Errorf("run the pass: %v", err)
			}
			rig.requireKept(t, "after the pass whose list leaves the form out", want...)
			if next := rig.record(t).Record.Next; next != end {
				t.Errorf("the pass saved the place %d, want %d, the end that its list was read at", next, end)
			}
			sweepOnce(ctx, rig.harness.config)
			rig.requireKept(t, "after the next sweep", append(want, late)...)
		})
	}
}

// TestAPassThatFindsNoSettledPlaceSavesThePlaceItReached holds a pass that reached the end of its list
// and then finds no message from the time before that end on, as where the last ones were deleted.
func TestAPassThatFindsNoSettledPlaceSavesThePlaceItReached(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	reads := bustest.StartUnreadableReads(t, url)
	rig := newFormMailRig(t, url, reads.URL(), "form-mail-unsettled-"+id.New()[:8])
	ctx, cfg := testwait.Context(t), rig.harness.config
	cfg.placeAge = time.Nanosecond
	stored := rig.dueRecord(t)
	rig.store(t, contracts.LegacyAgentSubject("ses_another_session"))
	reads.Fail(bustest.SinceRead, ">", -1)
	if _, err := runTakeoverPass(ctx, cfg, stored); err != nil {
		t.Fatalf("run the pass: %v", err)
	}
	if next := rig.record(t).Record.Next; next != stored.Record.Next {
		t.Errorf("the pass saved the place %d, want %d, the place it reached", next, stored.Record.Next)
	}
}

// TestAPassSavesNoEndBeforeThePlaceItsRecordHolds holds a sweep whose list of the forms is older than
// the place that a claim's own pass has saved since.
func TestAPassSavesNoEndBeforeThePlaceItsRecordHolds(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	rig := newFormMailRig(t, url, url, "form-mail-older-"+id.New()[:8])
	rig.harness.config.placeAge = time.Nanosecond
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
	if next := rig.record(t).Record.Next; next != stored.Record.Next {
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
			cfg.placeAge = time.Nanosecond
			stored := rig.dueRecord(t)
			want := []string{rig.store(t, agent), rig.store(t, agent)}
			rig.store(t, contracts.LegacyAgentSubject("ses_another_session"))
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
			if next := rig.record(t).Record.Next; next != place {
				t.Errorf("the pass saved the place %d, want %d, before the message that it did not read", next, place)
			}
			reads.Heal()
			sweepOnce(ctx, rig.harness.config)
			rig.requireKept(t, "after the next sweep", want...)
		})
	}
}

func TestAPassThatIsNotDueWritesNoRecordForAPlaceAlone(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	rig := newFormMailRig(t, url, url, "form-mail-not-due-"+id.New()[:8])
	ctx, cfg := testwait.Context(t), rig.harness.config
	cfg.placeAge = time.Nanosecond
	stored := rig.dueRecord(t)
	stored.Written = cfg.now()
	rig.store(t, contracts.LegacyAgentSubject("ses_another_session"))
	if _, err := runTakeoverPass(ctx, cfg, stored); err != nil {
		t.Fatalf("run the pass: %v", err)
	}
	if got := rig.record(t); got.Sequence != stored.Sequence {
		t.Errorf("a pass that found nothing wrote the record again, at %d after %d, with the place %d", got.Sequence, stored.Sequence, got.Record.Next)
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
	stored := rig.record(t)
	stored.Record.ClaimedAt = cfg.now().Add(-takeoverRecordLife - time.Minute).UnixMilli()
	pass, err := runTakeoverPass(ctx, cfg, stored)
	if err != nil || !pass.record.Record.Finished {
		t.Fatalf("the pass past the record's life left %+v, %v; want it finished", pass.record.Record, err)
	}
	rig.requireKept(t, "after the record's last pass", want)
}

// TestASweepsListHoldsTheMailOfEachForm holds the list over one message on each per-session form of a
// session and on its agent subject under a project and under none: it names each of those subjects once,
// and no subject that a client stored a message on by a literal wildcard.
func TestASweepsListHoldsTheMailOfEachForm(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	captureLanes(t, client.JS())
	session := "ses_form_mail_each_" + id.New()[:8]
	store := func(subject string, data []byte) {
		t.Helper()
		if _, err := client.JS().Publish(subject, data); err != nil {
			t.Fatalf("store a message on %s: %v", subject, err)
		}
	}
	want := []string{contracts.AgentSubject("INFRA", session), contracts.AgentSubject(contracts.NoProject, session)}
	for _, subject := range append([]string{contracts.LegacyAgentSubject(session), contracts.AgentSubject("*", session), contracts.AgentSubject("INFRA", "*")}, want...) {
		store(subject, marshalListenerEnvelope(t, listenerTestEnvelope(subject, "form-mail-"+id.New())))
	}
	for _, form := range ownFormCopies(t, session) {
		store(form.subject, form.data)
		want = append(want, form.subject)
	}
	mail, err := listFormMail(testwait.Context(t), client)
	if err != nil {
		t.Fatal(err)
	}
	listed := slices.Sorted(slices.Values(mail.forms[session]))
	slices.Sort(want)
	if !slices.Equal(listed, want) {
		t.Errorf("the list names %q for the session, want each of %q once", listed, want)
	}
	if wild := mail.forms["*"]; len(wild) != 0 {
		t.Errorf("the list names %q for a session *, want no name that holds a wildcard", wild)
	}
	for _, own := range bus.SessionOwnSubjects(session) {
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

// TestATakeoverReadsAFormerHoldersFormsByFullName holds each read of a takeover to one subject's
// name, on the former holder's forms and on its agent subject under a project and under none: on a
// stream of 65,536 subjects or more, nats-server answers a wildcard read from the middle of the log by
// reading each block up to the next match, and stores nothing meanwhile.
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
		h.forms = []string{formSubject(t, "INFRA", h.previous), mergeState,
			contracts.AgentSubject("INFRA", h.previous), contracts.AgentSubject(contracts.NoProject, h.previous)}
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
		for i, subject := range []string{h.forms[0], h.forms[2], h.agent(), h.forms[1], h.forms[3], h.forms[0], h.forms[2]} {
			h.storeRoleMessage(t, subject, fmt.Sprintf("full-name-%d", i))
			h.want = append(h.want, h.eventID)
		}
	}
	ownLanes := append([]string{contracts.AgentTopicPrefix}, formLanes[:]...)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			before := len(reads.Reads())
			row.run(t, holders[row.name])
			for _, asked := range reads.Reads()[before:] {
				ofMail := slices.ContainsFunc(ownLanes, func(lane string) bool { return strings.HasPrefix(asked.Subject, lane) })
				if ofMail && asked.Kind != bustest.LastRead && strings.ContainsAny(asked.Subject, "*>") {
					t.Errorf("a read from the middle of the log names no one subject: %+v", asked)
				}
			}
		})
	}
}

func (rig *formMailRig) passAround(t *testing.T, cfg listenerDeliveryHandlerConfig, stored bus.StoredTakeoverRecord, proxy *testnats.Proxy, subject string, change func()) error {
	t.Helper()
	read := proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"next_by_subj":"`+subject+`"`)
	t.Cleanup(read.Release)
	passed := make(chan error, 1)
	go func() {
		_, err := runTakeoverPass(testwait.Context(t), cfg, stored)
		passed <- err
	}()
	testwait.Receive(t, "the pass's read of "+subject, read.Held())
	change()
	read.Release()
	return testwait.Receive(t, "the pass to end", passed)
}

// TestAPassStopsAtAMessagePastTheEndOfItsNewList holds a pass whose stream loses its newest messages
// while the pass holds one of them, and then stores two more messages of the former holder at earlier
// places: one on the subject whose message the pass holds, and one behind it on a form. The pass
// fails at its new list and copies neither, so the next sweep takes both.
func TestAPassStopsAtAMessagePastTheEndOfItsNewList(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	proxy := testnats.StartProxy(t, url)
	rig := newFormMailRig(t, url, proxy.URL(), "form-mail-lost-"+id.New()[:8])
	ctx, cfg := testwait.Context(t), rig.harness.config
	agent, form := contracts.LegacyAgentSubject(rig.previous), formSubject(t, "INFRA", rig.previous)
	record := rig.record(t)
	copied := rig.store(t, form)
	var err error
	if cfg.formMail, err = listFormMail(ctx, cfg.client); err != nil {
		t.Fatalf("list the forms: %v", err)
	}
	snap, err := testnats.SnapshotStream(ctx, rig.owner.Conn, bus.Stream)
	if err != nil {
		t.Fatalf("take a snapshot of the stream: %v", err)
	}
	for range 5 {
		rig.store(t, contracts.LegacyAgentSubject("ses_another_session"))
	}
	rig.store(t, agent)

	var stored []string
	err = rig.passAround(t, cfg, record, proxy, form, func() {
		restoreNotificationStream(t, rig.owner, snap)
		stored = []string{rig.store(t, agent), rig.store(t, form)}
	})

	if !errors.Is(err, bus.ErrStreamWentBack) {
		t.Errorf("the pass whose new list ends before a message that it holds answered %v", err)
	}
	rig.requireKept(t, "after the pass", copied)
	sweepOnce(ctx, rig.harness.config)
	rig.requireKept(t, "after the next sweep", append([]string{copied}, stored...)...)
}

type formerLeader struct {
	infos, reads *testnats.UnansweredRelay
	inbox        string
	end          atomic.Uint64
}

func newFormerLeader(t *testing.T, url string) *formerLeader {
	t.Helper()
	f := &formerLeader{infos: testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO."+bus.Stream), inbox: "test.former-leader." + id.New()}
	f.reads = testnats.StartUnansweredRelayOn(t, f.infos.URL(), "$JS.API.STREAM.MSG.GET."+bus.Stream)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	answer := func(inbox, stream, asked string, body func() string) {
		if _, err := conn.Subscribe(inbox, func(request *natsgo.Msg) {
			if strings.Contains(string(request.Data), asked) {
				_ = request.Respond([]byte(body()))
				return
			}
			if real, err := conn.Request(stream, request.Data, 5*time.Second); err == nil {
				_ = request.Respond(real.Data)
			}
		}); err != nil {
			t.Fatalf("answer %s: %v", inbox, err)
		}
	}
	answer(f.inbox+".info", f.infos.Subject(), `"subjects_filter"`, func() string {
		return fmt.Sprintf(`{"total":0,"state":{"messages":1,"last_seq":%d,"subjects":{}},"cluster":{"leader":"former","replicas":[{"name":"other","current":true}]}}`, f.end.Load())
	})
	answer(f.inbox+".read", f.reads.Subject(), `"next_by_subj"`, func() string { return `{"error":{"code":404,"err_code":10037,"description":"no message found"}}` })
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("start the former leader: %v", err)
	}
	return f
}

func (f *formerLeader) answers(infosBefore int, reads bool) {
	if reads {
		f.reads.Misdirect(0, 1<<10, f.inbox+".read")
	}
	f.infos.Misdirect(infosBefore, 1<<10, f.inbox+".info")
}

func (f *formerLeader) retires() {
	f.reads.Misdirect(0, 0, "")
	f.infos.Misdirect(0, 0, "")
}

func (rig *formMailRig) expiredHandover(t *testing.T) bus.StoredTakeoverRecord {
	t.Helper()
	ctx, successor := testwait.Context(t), "ses_"+rig.role+"_new"
	rig.harness.config.known = openKnownSessionsOn(t, rig.owner.Conn, time.Now)
	registerScoped(t, rig.harness.config.known, "person:ada@example.com", nil, rig.previous, successor)
	subject := bus.HandoverSubject(rig.role, rig.previous, successor)
	record := bus.TakeoverRecord{Role: rig.role, Previous: rig.previous, ClaimedAt: rig.harness.config.now().Add(-handoverRecordLife - time.Minute).UnixMilli(), Next: 1}
	if err := rig.owner.WriteHandoverRecord(ctx, subject, record); err != nil {
		t.Fatalf("write the hand-over record: %v", err)
	}
	return rig.recordOn(t, subject)
}

func (rig *formMailRig) recordOn(t *testing.T, subject string) bus.StoredTakeoverRecord {
	t.Helper()
	records, err := rig.owner.TakeoverRecords(testwait.Context(t), rig.role)
	if err != nil {
		t.Fatalf("read the takeover records: %v", err)
	}
	i := slices.IndexFunc(records, func(stored bus.StoredTakeoverRecord) bool { return stored.Subject == subject })
	if i < 0 {
		t.Fatalf("no record on %s among %v", subject, records)
	}
	return records[i]
}

// TestAPassTakesNothingFromAFormerLeadersShortStream holds a pass whose list of a last pass, or whose
// read of the former holder's agent subject, a former leader answers from a stream that ends before
// a message the pass knows of. The pass fails, and the next sweep takes every message in order.
func TestAPassTakesNothingFromAFormerLeadersShortStream(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                         string
		last, handover, later, start bool
	}{
		{name: "the agent subject's read"},
		{name: "the agent subject's read, with a later message on a form", later: true},
		{name: "the agent subject's read of a pass with no saved place", later: true, start: true},
		{name: "the list of a takeover's last pass", last: true},
		{name: "the list of a hand-over's last pass", last: true, handover: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			former := newFormerLeader(t, url)
			rig := newFormMailRig(t, url, former.reads.URL(), "form-mail-former-"+id.New()[:8])
			ctx := testwait.Context(t)
			agent, form := contracts.LegacyAgentSubject(rig.previous), formSubject(t, "INFRA", rig.previous)
			stored := rig.dueRecord(t)
			if row.handover {
				stored = rig.expiredHandover(t)
			}
			cfg := rig.harness.config
			_, end, err := rig.owner.StreamIDAndLastSequence(ctx)
			if err != nil {
				t.Fatalf("read the stream's end: %v", err)
			}
			former.end.Store(end)
			var want []string
			if row.last {
				if !row.handover {
					stored.Record.ClaimedAt = cfg.now().Add(-takeoverRecordLife - time.Minute).UnixMilli()
				}
				want = append(want, rig.store(t, form))
				former.answers(len(bus.SessionOwnSubjects(rig.previous)), false)
			} else {
				want = append(want, rig.store(t, agent))
				if row.later {
					want = append(want, rig.store(t, form))
				}
				if row.start {
					stored.Record.Next, stored.Record.FloorMissed = 0, true
				}
				rig.store(t, contracts.LegacyAgentSubject("ses_another_session"))
				if cfg.formMail, err = listFormMail(ctx, cfg.client); err != nil {
					t.Fatalf("list the forms: %v", err)
				}
				former.answers(0, true)
			}

			if _, err := runTakeoverPass(ctx, cfg, stored); !errors.Is(err, bus.ErrStreamWentBack) {
				t.Errorf("the pass that a former leader answered ended with %v", err)
			}

			former.retires()
			rig.requireKept(t, "after the pass")
			sweepOnce(ctx, rig.harness.config)
			rig.requireKept(t, "after the next sweep", want...)
		})
	}
}

func (rig *formMailRig) growPast(t *testing.T, sequence uint64) {
	t.Helper()
	for {
		_, end, err := rig.owner.StreamIDAndLastSequence(testwait.Context(t))
		if err != nil {
			t.Fatalf("read the stream's end: %v", err)
		}
		if end > sequence {
			return
		}
		rig.store(t, contracts.LegacyAgentSubject("ses_another_session"))
	}
}

func (rig *formMailRig) requireKeptAll(t *testing.T, when string, want ...string) {
	t.Helper()
	kept := map[string]int{}
	var got []string
	for _, stored := range storedEnvelopes(t, rig.owner, bus.KeptRoleSubject(rig.role)) {
		kept[stored.item.EventID]++
		if slices.Contains(want, stored.item.EventID) {
			got = append(got, stored.item.EventID)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s the role's kept lane holds %v, want %q once each and in order", when, kept, want)
	}
}

// TestAPassFailsOnAStreamThatWentBackBehindItsList holds a pass whose list was made before the stream
// lost its newest messages. The stream has since grown past the list's end, so only the times of its
// messages tell. The pass fails on the first of them that it reads, on any subject, and writes
// nothing, so the next sweep takes every message in order. Where it reads none, it saves no place past
// the one that its list leaves out.
func TestAPassFailsOnAStreamThatWentBackBehindItsList(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		start, held     bool
		behind, scanMax int
		fails           bool
	}{
		{name: "only a form that the list leaves out"},
		{name: "a form that the list leaves out, then the agent subject", fails: true, behind: 1},
		{name: "a form that the list leaves out, then the agent subject, with no saved place", start: true, fails: true, behind: 1},
		{name: "the subject whose lost message the scan holds, then a form", held: true, fails: true, behind: 1},
		{name: "a form's younger message behind the lost one that the scan holds, in a pass of one message", held: true, fails: true, behind: 6, scanMax: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			proxy := testnats.StartProxy(t, url)
			rig := newFormMailRig(t, url, proxy.URL(), "form-mail-restored-"+id.New()[:8])
			ctx, cfg := testwait.Context(t), rig.harness.config
			cfg.keptScanMax = row.scanMax
			agent, form, other := contracts.LegacyAgentSubject(rig.previous), formSubject(t, "INFRA", rig.previous), contracts.LegacyAgentSubject("ses_another_session")
			stored := rig.dueRecord(t)
			var want []string
			if row.held {
				want = append(want, rig.store(t, form))
				stored.Record.Next += 2
			}
			if row.start {
				stored.Record.Next, stored.Record.FloorMissed = 0, true
			}
			snap, err := testnats.SnapshotStream(ctx, rig.owner.Conn, bus.Stream)
			if err != nil {
				t.Fatalf("take a snapshot of the stream: %v", err)
			}
			rig.store(t, other)
			if row.held {
				rig.store(t, agent)
			}
			for range 8 {
				rig.store(t, other)
			}
			if cfg.formMail, err = listFormMail(ctx, cfg.client); err != nil {
				t.Fatalf("list the forms: %v", err)
			}
			first, second := form, agent
			if row.held {
				first, second = agent, form
			}
			restore := func() {
				restoreNotificationStream(t, rig.owner, snap)
				want = append(want, rig.store(t, first))
				for range row.behind - 1 {
					rig.store(t, other)
				}
				if row.behind > 0 {
					want = append(want, rig.store(t, second))
				}
				rig.growPast(t, cfg.formMail.last)
			}
			if row.held {
				err = rig.passAround(t, cfg, stored, proxy, form, restore)
			} else {
				restore()
				_, err = runTakeoverPass(ctx, cfg, stored)
			}
			if errors.Is(err, bus.ErrStreamWentBack) != row.fails || err != nil && !row.fails {
				t.Errorf("the pass over a stream that went back ended with %v, want a failure: %t", err, row.fails)
			}

			sweepOnce(ctx, rig.harness.config)
			rig.requireKeptAll(t, "after the next sweep", want...)
		})
	}
}

// TestAFailedPassWritesNothing holds a pass that copied a message before the stream lost its newest
// ones, that message among them. The pass fails at its next read. A place saved past the copy would
// hide the message that then comes in below it.
func TestAFailedPassWritesNothing(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	rig := newFormMailRig(t, url, url, "form-mail-failed-"+id.New()[:8])
	ctx, agent := testwait.Context(t), contracts.LegacyAgentSubject(rig.previous)
	stored := rig.dueRecord(t)
	snap, err := testnats.SnapshotStream(ctx, rig.owner.Conn, bus.Stream)
	if err != nil {
		t.Fatalf("take a snapshot of the stream: %v", err)
	}
	rig.store(t, agent)
	for range 9 {
		rig.store(t, contracts.LegacyAgentSubject("ses_another_session"))
	}
	cfg := rig.harness.config
	if cfg.formMail, err = listFormMail(ctx, cfg.client); err != nil {
		t.Fatalf("list the forms: %v", err)
	}
	var late string
	setTakeoverFaults(t, cfg, takeoverFaultSet{beforeCopy: func(_, _ string, _ uint64) error {
		if late == "" {
			restoreNotificationStream(t, rig.owner, snap)
			late = rig.store(t, agent)
		}
		return nil
	}})
	if _, err := runTakeoverPass(ctx, cfg, stored); !errors.Is(err, bus.ErrStreamWentBack) {
		t.Errorf("the pass whose stream ends before its list ended with %v", err)
	}
	if next := rig.record(t).Record.Next; next != stored.Record.Next {
		t.Errorf("the failed pass moved the record's place from %d to %d", stored.Record.Next, next)
	}
	sweepOnce(ctx, rig.harness.config)
	rig.requireKeptAll(t, "after the next sweep", late)
}

// TestARefusedHandoversLastPassEndsItsRecord holds the last pass of a hand-over between two principals
// while the replaced session's newest message cannot be read. The pass copies nothing, so it asks for
// no message and ends the record.
func TestARefusedHandoversLastPassEndsItsRecord(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	reads := bustest.StartUnreadableReads(t, url)
	rig := newFormMailRig(t, url, reads.URL(), "form-mail-refused-"+id.New()[:8])
	stored := rig.expiredHandover(t)
	registerScoped(t, rig.harness.config.known, "person:bob@example.com", nil, rig.previous)
	agent := contracts.LegacyAgentSubject(rig.previous)
	rig.store(t, agent)
	reads.Fail(bustest.LastRead, agent, -1)
	result, err := runTakeoverPass(testwait.Context(t), rig.harness.config, stored)
	if err != nil || !result.record.Record.Finished {
		t.Errorf("the refused hand-over's last pass left %+v, %v; want its record finished", result.record.Record, err)
	}
}

// TestAHandoversLastPassCopiesTheMailBeforeAnUnreadableMessage holds the last pass of a hand-over
// whose former holder's newest message the stream's leader lists and cannot read. The pass copies
// the message before that one, stops there and leaves its record to a later pass.
func TestAHandoversLastPassCopiesTheMailBeforeAnUnreadableMessage(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	reads := bustest.StartUnreadableReads(t, url)
	rig := newFormMailRig(t, url, reads.URL(), "form-mail-unreadable-"+id.New()[:8])
	stored := rig.expiredHandover(t)
	agent := contracts.LegacyAgentSubject(rig.previous)
	want := rig.store(t, agent)
	rig.store(t, agent)
	reads.Fail(bustest.LastRead, agent, -1)
	reads.Before(func(read bustest.StoredRead) {
		if read.Kind == bustest.NextRead && read.Subject == agent {
			reads.Fail(bustest.NextRead, agent, -1)
		}
	})

	_, err := runTakeoverPass(testwait.Context(t), rig.harness.config, stored)

	if left := rig.recordOn(t, stored.Subject).Record; !errors.Is(err, bus.ErrUnreadableSubject) || left.Finished {
		t.Errorf("the last pass before an unreadable message left %+v, %v; want its record unfinished and the unreadable message named", left, err)
	}
	rig.requireKept(t, "after the pass", want)
}

// TestAHandoversLastPassFailsWhereItsNewestMessageCannotBeRead holds the last pass of a hand-over
// whose first read of the former holder's newest message a former leader answers from a stream that
// ends before the record. The pass fails there, though the true leader answers each later read, and
// the next sweep takes the message.
func TestAHandoversLastPassFailsWhereItsNewestMessageCannotBeRead(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	former := newFormerLeader(t, url)
	rig := newFormMailRig(t, url, former.reads.URL(), "form-mail-newest-"+id.New()[:8])
	stored := rig.expiredHandover(t)
	want := rig.store(t, contracts.LegacyAgentSubject(rig.previous))
	former.end.Store(stored.Sequence - 1)
	former.infos.Misdirect(0, 1, former.inbox+".info")

	_, err := runTakeoverPass(testwait.Context(t), rig.harness.config, stored)

	if left := rig.recordOn(t, stored.Subject).Record; !errors.Is(err, bus.ErrStreamWentBack) || left.Finished {
		t.Errorf("the pass whose newest message a former leader answered left %+v, %v; want a failure and its record unfinished", left, err)
	}
	rig.requireKept(t, "after the pass")
	sweepOnce(testwait.Context(t), rig.harness.config)
	if left := rig.recordOn(t, stored.Subject).Record; !left.Finished {
		t.Errorf("the next sweep left the hand-over's record at %+v; want its last pass through and the record finished", left)
	}
	rig.requireKept(t, "after the next sweep", want)
}

// TestAPassTakesAMessageThatIsYoungerThanItsWholeStreamsEnd holds a pass of a whole stream whose last
// message carries an earlier time than the one before it, as after a change of leader. The message
// looks younger than each list, and the pass takes it.
func TestAPassTakesAMessageThatIsYoungerThanItsWholeStreamsEnd(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	infos := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO."+bus.Stream)
	rig := newFormMailRig(t, url, infos.URL(), "form-mail-clock-"+id.New()[:8])
	ctx := testwait.Context(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	inbox := "test.earlier-end." + id.New()
	if _, err := conn.Subscribe(inbox, func(request *natsgo.Msg) {
		answer, err := conn.Request(infos.Subject(), request.Data, 5*time.Second)
		if err != nil {
			t.Errorf("ask the stream: %v", err)
			return
		}
		var info map[string]any
		if err := json.Unmarshal(answer.Data, &info); err != nil {
			t.Errorf("read the stream's answer: %v", err)
			return
		}
		info["state"].(map[string]any)["last_ts"] = time.Now().Add(-time.Minute).UTC()
		body, _ := json.Marshal(info)
		_ = request.Respond(body)
	}); err != nil {
		t.Fatalf("answer with an earlier end: %v", err)
	}
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	want := []string{rig.store(t, contracts.LegacyAgentSubject(rig.previous)), rig.store(t, formSubject(t, "INFRA", rig.previous))}
	infos.Misdirect(0, 1<<10, inbox)
	if _, err := runTakeoverPass(ctx, rig.harness.config, rig.dueRecord(t)); err != nil {
		t.Errorf("run the pass: %v", err)
	}
	rig.requireKept(t, "after the pass", want...)
}

// TestAStartKeepsMailStoredBetweenItsListAndItsReads holds the start of a pass with no saved place that
// read the agent subject as empty before a message came in there, and a listed form after a later one
// did. The start lies at the end of its list, so the pass takes both messages in order.
func TestAStartKeepsMailStoredBetweenItsListAndItsReads(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	proxy := testnats.StartProxy(t, url)
	rig := newFormMailRig(t, url, proxy.URL(), "form-mail-start-"+id.New()[:8])
	agent, form := contracts.LegacyAgentSubject(rig.previous), formSubject(t, "INFRA", rig.previous)
	store := func(subject string) string {
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+rig.role, "form-mail-"+id.New())
		message := natsgo.NewMsg(subject)
		message.Data = marshalListenerEnvelope(t, item)
		message.Header.Set(bus.KeptKeepForHeader, maxRoleKeepWindow.String())
		if _, err := rig.owner.JS().PublishMsg(message); err != nil {
			t.Fatalf("store a role message on %s: %v", subject, err)
		}
		return item.EventID
	}
	stored := rig.dueRecord(t)
	store(form)
	stored.Record.Next, stored.Record.FloorMissed = 0, true
	stored.Record.ClaimedAt = time.Now().Add(maxRoleKeepWindow + time.Millisecond).UnixMilli()
	var want []string
	if err := rig.passAround(t, rig.harness.config, stored, proxy, form, func() {
		want = []string{store(agent), store(form)}
	}); err != nil {
		t.Errorf("run the pass: %v", err)
	}
	var got []string
	for _, kept := range storedEnvelopes(t, rig.owner, (keptLane{role: rig.role, keepFor: maxRoleKeepWindow}).subject()) {
		got = append(got, kept.item.EventID)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the pass copied %q, want both messages stored during its start, in order: %q", got, want)
	}
}

// TestTheListAfterAYoungerMessageReachesIt holds a pass that lists again because a message looks
// younger than its list, and gets a former leader's list, which ends before that message. The pass
// takes neither that list nor the message.
func TestTheListAfterAYoungerMessageReachesIt(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	former := newFormerLeader(t, url)
	rig := newFormMailRig(t, url, former.reads.URL(), "form-mail-younger-"+id.New()[:8])
	ctx, cfg := testwait.Context(t), rig.harness.config
	stored := rig.dueRecord(t)
	_, end, err := rig.owner.StreamIDAndLastSequence(ctx)
	if err != nil {
		t.Fatalf("read the stream's end: %v", err)
	}
	former.end.Store(end)
	want := []string{rig.store(t, formSubject(t, "INFRA", rig.previous)), rig.store(t, contracts.LegacyAgentSubject(rig.previous))}
	mail, err := listFormMail(ctx, cfg.client)
	if err != nil {
		t.Fatalf("list the forms: %v", err)
	}
	mail.lastStored, mail.forms = mail.lastStored.Add(-time.Minute), nil
	cfg.formMail = mail
	former.answers(0, false)
	if _, err := runTakeoverPass(ctx, cfg, stored); !errors.Is(err, bus.ErrStreamWentBack) {
		t.Errorf("the pass that a former leader gave its second list ended with %v", err)
	}
	former.retires()
	sweepOnce(ctx, rig.harness.config)
	rig.requireKept(t, "after the next sweep", want...)
}
