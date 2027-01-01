package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type mailRig struct {
	harness        listenerDeliveryHarness
	owner          *bus.Client
	role, previous string
}

func newMailRig(t *testing.T, url, listenerURL, name string, options ...bus.ConnectOption) *mailRig {
	t.Helper()
	rig := &mailRig{owner: setupPublishTestClientOn(t, url), role: name, previous: "ses_" + name + "_old"}
	rig.harness = newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, listenerURL, options...))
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

func (rig *mailRig) store(t *testing.T, subject string) string {
	t.Helper()
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+rig.role, "form-mail-"+id.New())
	if _, err := rig.owner.JS().Publish(subject, marshalListenerEnvelope(t, item)); err != nil {
		t.Fatalf("store a role message on %s: %v", subject, err)
	}
	return item.EventID
}

func (rig *mailRig) requireKept(t *testing.T, when string, want ...string) {
	t.Helper()
	var got []string
	for _, stored := range storedEnvelopes(t, rig.owner, bus.KeptRoleSubject(rig.role)) {
		got = append(got, stored.item.EventID)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s the role's kept lane holds %q, want %q", when, got, want)
	}
}

// TestASweepTakesAFormsMessageStoredAfterItsList holds a sweep that listed the mail while the former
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
			rig := newMailRig(t, url, proxy.URL(), "form-mail-late-"+id.New()[:8])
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
	rig := newMailRig(t, url, proxy.URL(), "form-mail-between-"+id.New()[:8])
	list := proxy.Withhold("$JS.API.STREAM.INFO."+bus.Stream, `"subjects_filter":"`+native.GithubMergeStatePrefix+`\u003e"`)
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

func (rig *mailRig) record(t *testing.T) bus.StoredTakeoverRecord {
	t.Helper()
	records, err := rig.owner.TakeoverRecords(testwait.Context(t), rig.role)
	if err != nil || len(records) != 1 {
		t.Fatalf("read the takeover record: %v, %v", records, err)
	}
	return records[0]
}

func (rig *mailRig) dueRecord(t *testing.T) bus.StoredTakeoverRecord {
	t.Helper()
	stored := rig.record(t)
	stored.Written = rig.harness.config.now().Add(-takeoverRecordRefresh)
	return stored
}

// TestAPassThatReachesTheEndSavesTheEndOfItsList holds a pass that lists the former holder's mail, and
// then finds a message stored on a form that the list leaves out. The pass saves the end that its list
// was read at, so the next one searches nothing twice and still takes that message.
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
			rig := newMailRig(t, url, proxy.URL(), "form-mail-end-"+id.New()[:8])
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
				if cfg.mailList, err = listAllMail(ctx, cfg.client); err != nil {
					t.Fatalf("list the mail: %v", err)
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
	rig := newMailRig(t, url, reads.URL(), "form-mail-unsettled-"+id.New()[:8])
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
	if lines := linesIn(rig.harness.logs.String(), takeoverPlaceUnreadLine, nil); len(lines) != 0 {
		t.Errorf("a search that found no message logged %v, want no line", lines)
	}
}

// TestAPassWhoseSearchForAPlaceGetsNoAnswerSavesThePlaceItReached holds a pass that reached the end of
// its list while no server answers its search for the place to save. The bus asks again after 5 seconds
// and the search ends at 10, so the second request gets as long as the first had: an answer just before
// the end still gives the place. Without one the pass ends there, saves the place that it reached, past
// each message that it copied, and logs the failed search.
func TestAPassWhoseSearchForAPlaceGetsNoAnswerSavesThePlaceItReached(t *testing.T) {
	t.Parallel()
	const asksAgain, ends = 5 * time.Second, 10 * time.Second
	for _, row := range []struct {
		name             string
		copies, answered bool
	}{{"no answer", false, false}, {"no answer, after a copy", true, false}, {"an answer just before the end", false, true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			proxy := testnats.StartProxy(t, url)
			bounds := &heldBounds{Fake: heldToTheGiveUpOn(t, clocktest.New(time.Now()))}
			rig := newMailRig(t, url, proxy.URL(), "form-mail-unanswered-"+id.New()[:8], bus.WithClock(bounds))
			ctx, cfg := testwait.Context(t), rig.harness.config
			cfg.placeAge, cfg.clock = time.Nanosecond, bounds
			end := func() uint64 {
				t.Helper()
				_, last, err := rig.owner.StreamIDAndLastSequence(ctx)
				if err != nil {
					t.Fatalf("read the stream's end: %v", err)
				}
				return last
			}
			stored := rig.dueRecord(t)
			place := stored.Record.Next
			var want []string
			if row.copies {
				want = append(want, rig.store(t, contracts.LegacyAgentSubject(rig.previous)))
				place = end() + 1
			}
			for range 2 {
				rig.store(t, contracts.LegacyAgentSubject("ses_another_session"))
			}
			if row.answered {
				place = end()
			}
			search := proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"next_by_subj":"\u003e"`)
			t.Cleanup(search.Release)
			began := bounds.Now()
			passed := make(chan error, 1)
			go func() {
				_, err := runTakeoverPass(ctx, cfg, stored)
				passed <- err
			}()
			testwait.Receive(t, "the pass's search for a place", search.Held())
			bounds.AwaitArmedAt(t, "the wait for an answer to the search's first request", began.Add(asksAgain))
			bounds.Advance(asksAgain)
			testwait.Eventually(t, "the search's second request", func() bool { return search.Requests() == 2 })
			bounds.Advance(ends - asksAgain - time.Millisecond)
			if row.answered {
				search.Release()
			} else {
				bounds.Advance(time.Millisecond)
			}
			if err := testwait.Receive(t, "the pass to end by the end of its search", passed); err != nil {
				t.Fatalf("run the pass: %v", err)
			}
			rig.requireKept(t, "after the pass", want...)
			if got := rig.record(t); got.Sequence == stored.Sequence || got.Record.Next != place {
				t.Errorf("the pass left the record at %d with the place %d, want it written after %d with the place %d", got.Sequence, got.Record.Next, stored.Sequence, place)
			}
			lines := linesIn(rig.harness.logs.String(), takeoverPlaceUnreadLine, nil)
			if row.answered && len(lines) != 0 {
				t.Errorf("the answered search logged %v, want no line", lines)
			}
			if !row.answered && (len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["previous_session_id"] != rig.previous) {
				t.Errorf("the unanswered search logged %v, want one WARN that names %s", lines, rig.previous)
			}
		})
	}
}

// TestAPassSavesNoPlacePastTheEndOfItsList holds a pass whose stream loses the message at its list's
// end and the one after it while the pass reads, so the first message from that end on stands past both.
func TestAPassSavesNoPlacePastTheEndOfItsList(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	proxy := testnats.StartProxy(t, url)
	rig := newMailRig(t, url, proxy.URL(), "form-mail-past-"+id.New()[:8])
	ctx, cfg, other := testwait.Context(t), rig.harness.config, contracts.LegacyAgentSubject("ses_another_session")
	cfg.placeAge = time.Nanosecond
	stored := rig.dueRecord(t)
	rig.store(t, other)
	_, end, err := rig.owner.StreamIDAndLastSequence(ctx)
	if err != nil {
		t.Fatalf("read the stream's end: %v", err)
	}
	if err := rig.passAround(t, cfg, stored, proxy, contracts.LegacyAgentSubject(rig.previous), func() {
		rig.store(t, other)
		rig.store(t, other)
		for _, sequence := range []uint64{end, end + 1} {
			if err := rig.owner.JS().DeleteMsg(bus.Stream, sequence); err != nil {
				t.Errorf("delete the message at %d: %v", sequence, err)
			}
		}
	}); err != nil {
		t.Fatalf("run the pass: %v", err)
	}
	if next := rig.record(t).Record.Next; next != end+1 {
		t.Errorf("the pass saved the place %d, want %d, right after its list's end", next, end+1)
	}
}

// TestAPassSavesNoEndBeforeThePlaceItsRecordHolds holds a sweep whose list of the mail is older than
// the place that a claim's own pass has saved since.
func TestAPassSavesNoEndBeforeThePlaceItsRecordHolds(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	rig := newMailRig(t, url, url, "form-mail-older-"+id.New()[:8])
	rig.harness.config.placeAge = time.Nanosecond
	ctx, sweep := testwait.Context(t), rig.harness.config
	var err error
	if sweep.mailList, err = listAllMail(ctx, sweep.client); err != nil {
		t.Fatalf("list the mail for the sweep: %v", err)
	}
	copied := rig.store(t, contracts.LegacyAgentSubject(rig.previous))
	if _, err := runTakeoverPass(ctx, rig.harness.config, rig.dueRecord(t)); err != nil {
		t.Fatalf("run the claim's pass: %v", err)
	}
	stored := rig.dueRecord(t)
	if stored.Record.Next <= sweep.mailList.last+1 {
		t.Fatalf("the claim's pass saved the place %d, want one past the end %d of the sweep's list", stored.Record.Next, sweep.mailList.last)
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
			rig := newMailRig(t, url, reads.URL(), "form-mail-short-"+id.New()[:8])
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
	rig := newMailRig(t, url, url, "form-mail-not-due-"+id.New()[:8])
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
	rig := newMailRig(t, url, url, "form-mail-last-"+id.New()[:8])
	ctx, cfg := testwait.Context(t), rig.harness.config
	mail, err := listAllMail(ctx, cfg.client)
	if err != nil || len(mail.bySession[rig.previous]) != 0 {
		t.Fatalf("the list before the message is %+v, %v; want one that leaves out the former holder's Dispatch form", mail, err)
	}
	cfg.mailList = mail
	want := rig.store(t, formSubject(t, "INFRA", rig.previous))
	stored := rig.record(t)
	stored.Record.ClaimedAt = cfg.now().Add(-takeoverRecordLife - time.Minute).UnixMilli()
	pass, err := runTakeoverPass(ctx, cfg, stored)
	if err != nil || !pass.record.Record.Finished {
		t.Fatalf("the pass past the record's life left %+v, %v; want it finished", pass.record.Record, err)
	}
	rig.requireKept(t, "after the record's last pass", want)
}

// TestASweepsListHoldsEachSubjectOfASessionsMail holds the list over one message on each per-session
// form of a session and on its agent subject under a project and under none: it names each of those
// subjects once, and no subject that a client stored a message on by a literal wildcard.
func TestASweepsListHoldsEachSubjectOfASessionsMail(t *testing.T) {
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
	mail, err := listAllMail(testwait.Context(t), client)
	if err != nil {
		t.Fatal(err)
	}
	listed := slices.Sorted(slices.Values(mail.bySession[session]))
	slices.Sort(want)
	if !slices.Equal(listed, want) {
		t.Errorf("the list names %q for the session, want each of %q once", listed, want)
	}
	if wild := mail.bySession["*"]; len(wild) != 0 {
		t.Errorf("the list names %q for a session *, want no name that holds a wildcard", wild)
	}
	for _, own := range bus.SessionOwnSubjects(session) {
		if !slices.ContainsFunc(mail.subjects(session), func(subject string) bool { return bus.SubjectsOverlap(own, subject) }) {
			t.Errorf("the list %q holds no message of the session's own %s", mail.bySession[session], own)
		}
	}
}

// TestASweepWhoseMailListFailsListsEachFormerHoldersMail holds a sweep whose list of Dispatch's lane the
// server refuses, or answers with fewer subjects than it holds there: the sweep still takes the message
// on the former holder's form.
func TestASweepWhoseMailListFailsListsEachFormerHoldersMail(t *testing.T) {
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
			rig := newMailRig(t, url, relay.URL(), "form-mail-unlisted-"+id.New()[:8])
			want := rig.store(t, formSubject(t, "INFRA", rig.previous))
			sweepOnce(testwait.Context(t), rig.harness.config)
			rig.requireKept(t, "after the sweep", want)
			var logged int
			for line := range strings.SplitSeq(rig.harness.logs.String(), "\n") {
				var record struct{ Msg, Error string }
				if json.Unmarshal([]byte(line), &record) == nil && strings.HasPrefix(record.Msg, "listener kept role sweep could not list the subjects that hold a session's mail") && strings.Contains(record.Error, row.says) {
					logged++
				}
			}
			if logged != 1 {
				t.Errorf("the sweep logged its failed list %d times, want once saying %q:\n%s", logged, row.says, rig.harness.logs.String())
			}
		})
	}
}

// TestATakeoverReadsAFormerHoldersMailByFullName holds each read of a takeover to one subject's
// name, on the former holder's forms and on its agent subject under a project and under none: on a
// stream of 65,536 subjects or more, nats-server answers a wildcard read from the middle of the log by
// reading each block up to the next match, and stores nothing meanwhile.
func TestATakeoverReadsAFormerHoldersMailByFullName(t *testing.T) {
	t.Parallel()
	reads, harness := unreadableHarness(t)
	js := harness.client.JS()
	type holder struct {
		*unreadableTakeover
		subjects []string
		after    uint64
		want     []string
		seqs     []uint64
		direct   bus.StoredMessage
	}
	holders := map[string]*holder{}
	pass := func(record func(*holder) bus.TakeoverRecord, listed bool) func(*testing.T, *holder) {
		return func(t *testing.T, h *holder) {
			stored := h.write(t, record(h))
			cfg := h.harness.config
			if listed {
				mail, err := listAllMail(testwait.Context(t), cfg.client)
				if err != nil {
					t.Fatal(err)
				}
				cfg.mailList = mail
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
			for i, copied := range storedEnvelopes(t, cfg.client, bus.KeptRoleSubject(h.role)) {
				raw, err := cfg.client.JS().GetMsg(bus.Stream, copied.seq)
				if err != nil {
					t.Fatal(err)
				}
				stored := bus.StoredMessage{Subject: raw.Subject, Sequence: copied.seq, MsgID: raw.Header.Get(natsgo.MsgIdHdr), Keep: bus.KeepOf(raw.Subject, raw.Header)}
				if _, sequence, ok := bus.KeptFrameOriginal(stored, copied.item, h.role); !ok || sequence != h.seqs[i] {
					t.Errorf("kept copy %d names original sequence %d, %t; want %d", i, sequence, ok, h.seqs[i])
				}
			}
			direct, err := cfg.client.NextStoredMessage(testwait.Context(t), h.direct.Subject, h.direct.Sequence)
			if err != nil || direct.Sequence != h.direct.Sequence || string(direct.Data) != string(h.direct.Data) {
				t.Errorf("the takeover removed the genuine direct frame at %d on %s: %+v, %v", h.direct.Sequence, h.direct.Subject, direct, err)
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
		h.subjects = []string{formSubject(t, "INFRA", h.previous), mergeState,
			formSubject(t, contracts.NoProject, h.previous), h.agent()}
		for _, subject := range h.subjects {
			if _, err := js.Publish(subject, marshalListenerEnvelope(t, listenerTestEnvelope(contracts.RoleTopicPrefix+"another-role", "full-name."+id.New()))); err != nil {
				t.Fatalf("store another role's message on %s: %v", subject, err)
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
		for i, subject := range []string{h.subjects[0], h.subjects[2], h.agent(), h.subjects[1], h.subjects[2], h.subjects[0], h.subjects[2]} {
			h.storeRoleMessage(t, subject, fmt.Sprintf("full-name-%d", i))
			h.want = append(h.want, h.eventID)
			h.seqs = append(h.seqs, h.first)
		}
		subject := contracts.AgentSubject("INFRA", h.previous)
		item := listenerTestEnvelope(contracts.LegacyAgentSubject(h.previous), "full-name-direct-"+id.New())
		data := marshalListenerEnvelope(t, item)
		ack, err := js.Publish(subject, data)
		if err != nil {
			t.Fatal(err)
		}
		h.direct = bus.StoredMessage{Subject: subject, Data: data, Sequence: ack.Sequence}
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			before, own := len(reads.Reads()), bus.SessionOwnSubjects(holders[row.name].previous)
			row.run(t, holders[row.name])
			for _, asked := range reads.Reads()[before:] {
				ofMail := slices.ContainsFunc(own, func(subject string) bool { return bus.SubjectsOverlap(subject, asked.Subject) })
				searchesForAPlace := asked.Kind == bustest.SinceRead && asked.Subject == ">"
				if ofMail && !searchesForAPlace && asked.Kind != bustest.LastRead && strings.ContainsAny(asked.Subject, "*>") {
					t.Errorf("a read from the middle of the log names no one subject: %+v", asked)
				}
			}
		})
	}
}

func (rig *mailRig) passAround(t *testing.T, cfg listenerDeliveryHandlerConfig, stored bus.StoredTakeoverRecord, proxy *testnats.Proxy, subject string, change func()) error {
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

// TestAStartKeepsMailStoredBetweenItsListAndItsReads holds the start of a pass with no saved place that
// read the agent subject as empty before a message came in there, and a listed form after a later one
// did. The start lies at the end of its list, so the pass takes both messages in order.
func TestAStartKeepsMailStoredBetweenItsListAndItsReads(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	proxy := testnats.StartProxy(t, url)
	rig := newMailRig(t, url, proxy.URL(), "form-mail-start-"+id.New()[:8])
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

func TestAMalformedDispatchFormCannotExtendAKeepOrRequestAReceipt(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	const subject = "notifications.dispatch.agent.ses_malformed_keep"
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+"malformed-keep", "malformed-keep")
	header := natsgo.Header{
		bus.KeptKeepForHeader:     {"3h0m0s"},
		bus.KeptKeepKeyHeader:     {"publish.forged-keep"},
		bus.KeptReceiptsHeader:    {"true"},
		bus.KeptReceiptIDHeader:   {"envoy.receipt.malformed-keep.forged"},
		bus.KeptReceiptKeyHeader:  {"forged"},
		bus.KeptReceiptRoleHeader: {"malformed-keep"},
	}
	ack, err := client.JS().PublishMsg(&natsgo.Msg{Subject: subject, Header: header, Data: marshalListenerEnvelope(t, item)})
	if err != nil {
		t.Fatal(err)
	}
	stored, err := client.NextStoredMessage(testwait.Context(t), subject, ack.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	if window := bus.KeptCopyWindow(stored, listenerRoleKeepWindow); window != time.Hour {
		t.Errorf("a malformed Dispatch form extended the ordinary keep to %s", window)
	}
	if stored.Keep.Receipts || stored.Keep.Receipt != (bus.KeptReceipt{}) {
		t.Errorf("a malformed Dispatch form acquired a receipt obligation: %+v", stored.Keep)
	}
}

// TestAHandoversLastPassCopiesTheMailBeforeAnUnreadableMessage holds the last pass of a hand-over
// whose former holder's newest message the stream's leader lists and cannot read. The pass copies
// the message before that one, stops there and leaves its record to a later pass.
func TestAHandoversLastPassCopiesTheMailBeforeAnUnreadableMessage(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	reads := bustest.StartUnreadableReads(t, url)
	rig := newMailRig(t, url, reads.URL(), "form-mail-unreadable-"+id.New()[:8])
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
