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

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// TestAListThatARestoreTearsHidesNoMail holds a pass between two requests of one list while the stream
// is restored to an earlier state. A message then comes in on a form that the first request found
// empty, below the end that this request answered. The pass fails and writes nothing, so no pass goes
// past the message, and no last pass ends its record before it.
func TestAListThatARestoreTearsHidesNoMail(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                            string
		sweeps, noPlace, handover, last bool
	}{
		{name: "a takeover, with the sweep's list", sweeps: true},
		{name: "a takeover"},
		{name: "a takeover with no place to start from", noPlace: true},
		{name: "a takeover's last pass", last: true},
		{name: "a hand-over", handover: true},
		{name: "a hand-over's last pass", handover: true, last: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			proxy := testnats.StartProxy(t, url)
			rig := newMailRig(t, url, proxy.URL(), "form-mail-torn-"+id.New()[:8])
			ctx, agent := testwait.Context(t), contracts.LegacyAgentSubject(rig.previous)
			stored := rig.dueRecord(t)
			switch {
			case row.noPlace:
				stored.Record.Next, stored.Record.FloorMissed = 0, true
			case row.handover:
				finished := stored.Record
				finished.Finished = true
				if _, err := rig.owner.WriteTakeoverRecordAt(ctx, stored, finished); err != nil {
					t.Fatalf("finish the takeover's record: %v", err)
				}
				age := time.Duration(0)
				if row.last {
					age = handoverRecordLife + time.Minute
				}
				stored = rig.handover(t, age, rig.previous)
			case row.last:
				stored.Record.ClaimedAt = rig.harness.config.now().Add(-takeoverRecordLife - time.Minute).UnixMilli()
			}
			cfg := rig.harness.config
			want := []string{rig.store(t, agent)}
			snap, err := testnats.SnapshotStream(ctx, rig.owner.Conn, bus.Stream)
			if err != nil {
				t.Fatalf("take a snapshot of the stream: %v", err)
			}
			rig.store(t, agent)
			for range 5 {
				rig.store(t, contracts.LegacyAgentSubject("ses_another_session"))
			}
			later := native.BrokerWakePrefix + rig.previous
			run := func() error {
				_, err := runTakeoverPass(ctx, cfg, stored)
				return err
			}
			if row.sweeps {
				later = native.GithubMergeStatePrefix + `\u003e`
				run = func() error {
					sweepOnce(ctx, cfg)
					return nil
				}
			}
			list := proxy.Withhold("$JS.API.STREAM.INFO."+bus.Stream, `"subjects_filter":"`+later+`","offset":0`)
			t.Cleanup(list.Release)
			ran := make(chan error, 1)
			go func() { ran <- run() }()
			testwait.Receive(t, "a later request of the list, after the one for Dispatch's form", list.Held())
			restoreNotificationStream(t, rig.owner, snap)
			want = append(want, rig.store(t, formSubject(t, "INFRA", rig.previous)), rig.store(t, agent))
			list.Release()
			err = testwait.Receive(t, "the pass to end", ran)
			if !row.sweeps {
				if !errors.Is(err, bus.ErrStreamWentBack) {
					t.Errorf("the pass whose list the restore tore ended with %v, want %v", err, bus.ErrStreamWentBack)
				}
				if left := rig.recordOn(t, stored.Subject); left.Sequence != stored.Sequence {
					t.Errorf("the pass whose list the restore tore wrote its record at %d after %d: %+v, want no write", left.Sequence, stored.Sequence, left.Record)
				}
			}
			sweepOnce(ctx, cfg)
			sweepOnce(ctx, cfg)
			rig.requireKept(t, "after two more sweeps", want...)
		})
	}
}

// TestAPassStopsAtAMessagePastTheEndOfItsNewList holds a pass whose stream loses its newest messages
// while the pass holds one of them, and then stores two more messages of the former holder at earlier
// places: one on the subject whose message the pass holds, and one behind it on a form. The pass
// fails at its new list and copies neither, so the next sweep takes both.
func TestAPassStopsAtAMessagePastTheEndOfItsNewList(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	proxy := testnats.StartProxy(t, url)
	rig := newMailRig(t, url, proxy.URL(), "form-mail-lost-"+id.New()[:8])
	ctx, cfg := testwait.Context(t), rig.harness.config
	agent, form := contracts.LegacyAgentSubject(rig.previous), formSubject(t, "INFRA", rig.previous)
	record := rig.record(t)
	copied := rig.store(t, form)
	var err error
	if cfg.mailList, err = listAllMail(ctx, cfg.client); err != nil {
		t.Fatalf("list the mail: %v", err)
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
		return fmt.Sprintf(`{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":%q},"total":0,"state":{"messages":1,"last_seq":%d,"subjects":{}},"cluster":{"leader":"former","replicas":[{"name":"other","current":true}]}}`, bus.Stream, f.end.Load())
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

func (rig *mailRig) expiredHandover(t *testing.T) bus.StoredTakeoverRecord {
	t.Helper()
	return rig.handover(t, handoverRecordLife+time.Minute, rig.previous)
}

func (rig *mailRig) handover(t *testing.T, age time.Duration, registered ...string) bus.StoredTakeoverRecord {
	t.Helper()
	ctx, successor := testwait.Context(t), "ses_"+rig.role+"_new"
	rig.harness.config.known = openKnownSessionsOn(t, rig.owner.Conn, time.Now)
	registerScoped(t, rig.harness.config.known, "person:ada@example.com", nil, append(registered, successor)...)
	subject := bus.HandoverSubject(rig.role, rig.previous, successor)
	record := bus.TakeoverRecord{Role: rig.role, Previous: rig.previous, ClaimedAt: rig.harness.config.now().Add(-age).UnixMilli(), Next: 1}
	if err := rig.owner.WriteHandoverRecord(ctx, subject, record); err != nil {
		t.Fatalf("write the hand-over record: %v", err)
	}
	return rig.recordOn(t, subject)
}

func (rig *mailRig) recordOn(t *testing.T, subject string) bus.StoredTakeoverRecord {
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
			rig := newMailRig(t, url, former.reads.URL(), "form-mail-former-"+id.New()[:8])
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
				if cfg.mailList, err = listAllMail(ctx, cfg.client); err != nil {
					t.Fatalf("list the mail: %v", err)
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

func (rig *mailRig) growPast(t *testing.T, sequence uint64) {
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

func (rig *mailRig) requireKeptAll(t *testing.T, when string, want ...string) {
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
			rig := newMailRig(t, url, proxy.URL(), "form-mail-restored-"+id.New()[:8])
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
			if cfg.mailList, err = listAllMail(ctx, cfg.client); err != nil {
				t.Fatalf("list the mail: %v", err)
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
				rig.growPast(t, cfg.mailList.last)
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
	rig := newMailRig(t, url, url, "form-mail-failed-"+id.New()[:8])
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
	if cfg.mailList, err = listAllMail(ctx, cfg.client); err != nil {
		t.Fatalf("list the mail: %v", err)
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
// while a former leader answers each read of a subject's end from a stream that ends before the
// record. The pass copies nothing, so it reads no end and finishes the record.
func TestARefusedHandoversLastPassEndsItsRecord(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	former := newFormerLeader(t, url)
	rig := newMailRig(t, url, former.reads.URL(), "form-mail-refused-"+id.New()[:8])
	stored := rig.expiredHandover(t)
	registerScoped(t, rig.harness.config.known, "person:bob@example.com", nil, rig.previous)
	rig.store(t, contracts.LegacyAgentSubject(rig.previous))
	former.end.Store(stored.Sequence - 1)
	former.answers(0, false)
	result, err := runTakeoverPass(testwait.Context(t), rig.harness.config, stored)
	if err != nil || !result.record.Record.Finished {
		t.Errorf("the refused hand-over's last pass left %+v, %v; want its record finished", result.record.Record, err)
	}
}

// TestAPendingHandoversMailCheckFailsOnAFormerLeadersShortStream holds a pending hand-over whose check
// for unread mail meets a former leader's stream that ends before the hand-over's record. Where the
// former leader answers the check itself, the pass does not take that for an empty mailbox: it fails.
// Where it answered the sweep's list, the check finds no mail. Neither pass raises the alert or counts
// the hand-over, and the next sweep does both, once.
func TestAPendingHandoversMailCheckFailsOnAFormerLeadersShortStream(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		swept bool
		fails error
	}{{"the check's own requests", false, bus.ErrStreamWentBack}, {"the sweep's list", true, nil}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			former := newFormerLeader(t, url)
			rig := newMailRig(t, url, former.reads.URL(), "form-mail-pending-"+id.New()[:8])
			countHandoversPending(&rig.harness.config, rig.harness.metrics)
			ctx := testwait.Context(t)
			stored := rig.handover(t, 0)
			rig.store(t, formSubject(t, "INFRA", rig.previous))
			former.end.Store(stored.Sequence - 1)
			former.answers(0, true)
			cfg := rig.harness.config
			if row.swept {
				var err error
				if cfg.mailList, err = listAllMail(ctx, cfg.client); err != nil {
					t.Fatalf("list the mail: %v", err)
				}
				former.retires()
			}
			requireAlerts := func(when string, want int) {
				t.Helper()
				held := handoverPendingRecords(t, rig.harness.logs.String())
				if len(held) != want || want == 1 && held[0].MailCheck != mailFound {
					t.Errorf("%s the pending hand-over logged %+v, want %d lines with mail_check %q", when, held, want, mailFound)
				}
				if count := handoversPendingOn(t, rig.harness); count != int64(want) {
					t.Errorf("%s the pending hand-over is counted %d times, want %d", when, count, want)
				}
			}

			if _, err := runTakeoverPass(ctx, cfg, stored); !errors.Is(err, row.fails) {
				t.Errorf("the pass whose mail check met a former leader's answer ended with %v, want %v", err, row.fails)
			}
			requireAlerts("after that pass", 0)
			former.retires()
			sweepOnce(ctx, rig.harness.config)
			requireAlerts("after the next sweep", 1)
		})
	}
}

// TestAHandoversLastPassFailsWhereItsNewestMessageCannotBeRead holds the last pass of a hand-over
// whose first read of the former holder's newest message a former leader answers from a stream that
// ends before the record. The pass fails there, though the true leader answers each later read, and
// the next sweep takes the message.
func TestAHandoversLastPassFailsWhereItsNewestMessageCannotBeRead(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	former := newFormerLeader(t, url)
	rig := newMailRig(t, url, former.reads.URL(), "form-mail-newest-"+id.New()[:8])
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
	rig := newMailRig(t, url, infos.URL(), "form-mail-clock-"+id.New()[:8])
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

// TestTheListAfterAYoungerMessageReachesIt holds a pass that lists again because a message looks
// younger than its list, and gets a former leader's list, which ends before that message. The pass
// takes neither that list nor the message.
func TestTheListAfterAYoungerMessageReachesIt(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	former := newFormerLeader(t, url)
	rig := newMailRig(t, url, former.reads.URL(), "form-mail-younger-"+id.New()[:8])
	ctx, cfg := testwait.Context(t), rig.harness.config
	stored := rig.dueRecord(t)
	_, end, err := rig.owner.StreamIDAndLastSequence(ctx)
	if err != nil {
		t.Fatalf("read the stream's end: %v", err)
	}
	former.end.Store(end)
	want := []string{rig.store(t, formSubject(t, "INFRA", rig.previous)), rig.store(t, contracts.LegacyAgentSubject(rig.previous))}
	mail, err := listAllMail(ctx, cfg.client)
	if err != nil {
		t.Fatalf("list the mail: %v", err)
	}
	mail.lastStored, mail.bySession = mail.lastStored.Add(-time.Minute), nil
	cfg.mailList = mail
	former.answers(0, false)
	if _, err := runTakeoverPass(ctx, cfg, stored); !errors.Is(err, bus.ErrStreamWentBack) {
		t.Errorf("the pass that a former leader gave its second list ended with %v", err)
	}
	former.retires()
	sweepOnce(ctx, rig.harness.config)
	rig.requireKept(t, "after the next sweep", want...)
}
