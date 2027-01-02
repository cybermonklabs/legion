package calls

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/copies"
	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/catchup/topics"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	pageLog  = "log-a.v1"
	replacer = lossSession
	sleeper  = "ses_p"
	sentFrom = "ses_sender"
)

func envelopeOn(topic, sender string) string {
	envelope := `{"event_id":"event-1","source":"agent","source_event_id":"s-1","topic":"` + topic + `","dedupe_key":"key-1","issued_at":1798387100000,"payload_summary":"secret summary","payload":"secret text","trace_id":"trace-1"`
	if sender != "" {
		envelope += `,"sender":{"session_id":"` + sender + `","title":"secret title"}`
	}
	return envelope + "}"
}

func linkedOn(session, subject string, seq, before uint64) copies.Entry {
	entry := linked(seq, before)
	entry.Session = session
	entry.Header.LogID, entry.Header.MailboxID, entry.Header.ListSeq = pageLog, lossMailbox, 1
	entry.Header.MessageID, entry.Header.Kind = strings.Repeat("a", 64), native.SessionMailCopyKindMessage
	entry.Header.LogTime = linkedAt(seq) * int64(time.Millisecond)
	entry.Body = &native.CopyBody{
		FirstAt: uint64(linkedAt(seq)), PublicationDigest: strings.Repeat("b", 64), Publisher: native.CopyPublisherAgent,
		MentionDedupeKeys: map[string]string{}, OriginSubject: subject, Body: envelopeOn(subject, sentFrom),
	}
	return entry
}

func directTo(session string, seq, before uint64) copies.Entry {
	return linkedOn(session, contracts.LegacyAgentSubject(session), seq, before)
}

func eventAt(seq, before uint64) copies.Entry {
	return linkedOn(replacer, contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", "issue.updated"), seq, before)
}

type paged struct {
	t       *testing.T
	calls   *Calls
	request native.SessionMailRequest
	private visible.PrivateList
	stands  map[uint64]chains.Single
	older   func(ctx context.Context) chains.Run
	boxes   []*mailbox
	blocked bool
	more    uint64
	taken   int
	endsAt  uint64
	now     int64
	store   bus.StreamInfo

	fates map[Fate]int

	mu       sync.Mutex
	asked    []uint64
	late     []uint64
	oldAfter []uint64
}

func newPage(t *testing.T) *paged {
	p := &paged{
		t: t, private: visible.PrivateList{State: visible.ListWhole}, stands: map[uint64]chains.Single{}, fates: map[Fate]int{}, now: lossNow, store: firstStored(hoursAgo(71)),
		older: func(context.Context) chains.Run { return chains.Run{Stop: chains.Waits, Why: chains.ForOld} },
	}
	p.calls = New(Settings{Copies: func(what Fate, n int) { p.fates[what] += n }})
	return p
}

func recordAt(place uint64) stores.Session {
	record := stores.Session{MailboxID: lossMailbox, LogID: pageLog, Place: stores.CopyPosition{Seq: place}}
	record.Place.LogSeq = 10 * place
	return record
}

func (p *paged) lists(session string, record stores.Session, row native.FanoutRow, run chains.Run) *mailbox {
	p.t.Helper()
	at := lists.State{
		Session: session, Log: stores.Identity{Name: pageLog}, Row: row, Record: record, NewestList: listentry.List{},
		Mailboxes: stores.Identity{Name: lossMailbox, Info: bus.StreamInfo{State: jetstream.StreamState{Msgs: 1, FirstSeq: 1, LastSeq: 1000}}},
	}
	box, err := newMailbox(at, session == replacer)
	require.NoError(p.t, err)
	box.run, box.replaced.Session = run, session
	p.boxes = append(p.boxes, box)
	return box
}

func (p *paged) goesOn(session string, numbers mailrules.MailboxNumbers, row native.FanoutRow, run chains.Run) *mailbox {
	p.t.Helper()
	p.boxes, p.asked = nil, nil
	box := p.lists(session, recordAt(0), row, run)
	box.numbers = numbers
	if !box.own {
		p.lists(replacer, recordAt(0), native.FanoutRow{}, ofReplica())
	}
	return box
}

func rowOn(before uint64, numbers ...uint64) native.FanoutRow {
	steps := append([]uint64{before}, numbers[:len(numbers)-1]...)
	slices.Reverse(steps)
	newest := numbers[len(numbers)-1]
	return native.FanoutRow{LogID: pageLog, MailboxID: lossMailbox, Copy: newest, Steps: steps, LogSeq: 10 * newest, LogTime: linkedAt(newest) * int64(time.Millisecond), StoredAt: linkedAt(newest) * int64(time.Millisecond)}
}

func TestTheRightsSayWhichMemberASessionIsOf(t *testing.T) {
	t.Parallel()
	for word, want := range map[string]visible.Member{
		"": visible.LimitedMember, native.TokenMemberLimited: visible.LimitedMember, native.TokenMemberFull: visible.FullMember,
		"another": visible.LimitedMember,
	} {
		scope := fullScope
		scope.Member = word
		require.Equal(t, want, readerOf(lists.State{}, scope, lists.Names{}, nil).Member, "%q", word)
	}
}

func (p *paged) reads() native.SessionMailPage {
	p.t.Helper()
	p.request.RequestID = gapID
	last := len(p.boxes) - 1
	r := &reading{boxes: p.boxes[:last], own: p.boxes[last], ownBlocked: p.blocked, more: p.more, now: p.now, first: 1}
	call := &mailCall{Calls: p.calls, request: p.request, caller: Caller{Session: replacer, Scope: fullScope}, bytes: mailrules.AnswerMaxBytes - p.taken}
	ctx, ends := context.WithCancel(p.t.Context())
	defer ends()
	one := func(ctx context.Context, _ string, seq uint64) chains.Single {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.asked = append(p.asked, seq)
		if seq == p.endsAt {
			ends()
		}
		if ctx.Err() != nil {
			return chains.Single{Found: chains.NoAnswer}
		}
		if got, known := p.stands[seq]; known {
			return got
		}
		return chains.Single{Found: chains.Absent}
	}
	late := func(ctx context.Context, session string, seq uint64) chains.Single {
		p.mu.Lock()
		p.late = append(p.late, seq)
		p.mu.Unlock()
		return one(ctx, session, seq)
	}
	reader := visible.ReaderOf(replacer, fullScope)
	for _, box := range p.boxes {
		if !box.own {
			reader.Addressed, reader.Replaced = append(reader.Addressed, box.at.Session), append(reader.Replaced, box.at.Session)
		}
		box.begins(p.request.After)
		box.reads(ctx, one, p.now)
	}
	older := func(ctx context.Context, _ *mailbox, after uint64) chains.Run {
		p.mu.Lock()
		p.oldAfter = append(p.oldAfter, after)
		p.mu.Unlock()
		return p.older(ctx)
	}
	viewer := copies.Viewer{Reader: reader, Private: p.private, MayFollow: []string{topics.EveryTopic}}
	var err error
	r.again, err = call.readAgain(ctx, p.now, againReads{one, late, older}, func() (copies.Viewer, error) { return viewer, nil }, p.boxes)
	require.NoError(p.t, err)
	for _, box := range p.boxes {
		box.judge(viewer, p.now, p.store)
	}
	judgeAgain(viewer, r.again)
	for _, box := range p.boxes {
		next, _, full := box.written(call, p.now, r.first)
		require.False(p.t, full)
		box.numbers = next
	}
	page, err := call.pageOf(r)
	require.NoError(p.t, err)
	require.False(p.t, page.More && page.RetryAfterMs != 0, "a page has one of the two")
	return page
}

func numbersOf(page native.SessionMailPage) (numbers []string) {
	for _, copied := range page.Copies {
		numbers = append(numbers, fmt.Sprint(copied.Session, " ", copied.Seq))
	}
	return numbers
}

func TestAPageBeginsAtAfterOrAtThePlace(t *testing.T) {
	t.Parallel()
	at := func(seq, logSeq uint64) native.SessionPlace {
		return native.SessionPlace{Seq: seq, LogID: pageLog, LogSeq: logSeq}
	}
	for _, each := range []struct {
		name        string
		after       map[string]uint64
		own, others native.SessionPlace
		asked       []uint64
	}{
		{"nothing_is_named", nil, at(5, 50), at(4, 40), nil},
		{"the_place_itself", map[string]uint64{replacer: 5, sleeper: 4}, at(5, 50), at(4, 40), nil},
		{"above_and_below_the_place", map[string]uint64{replacer: 7, sleeper: 2}, at(7, 70), at(2, 20), []uint64{2, 7}},
		{"the_newest_number_of_the_row", map[string]uint64{replacer: 9}, at(9, 90), at(4, 40), nil},
		{"none_yet", map[string]uint64{replacer: 0}, at(0, 0), at(4, 40), nil},
		{"a_mailbox_that_is_not_read", map[string]uint64{"ses_finished": 8}, at(5, 50), at(4, 40), nil},
	} {
		t.Run(each.name, func(t *testing.T) {
			t.Parallel()
			p := newPage(t)
			p.request.After = each.after
			for _, seq := range []uint64{2, 7} {
				p.stands[seq] = chains.Single{Entry: linked(seq, 0), Found: chains.Here}
				entry := p.stands[seq]
				entry.Entry.Header.LogID = pageLog
				p.stands[seq] = entry
			}
			read := recordAt(3)
			read.OthersPlace = json.RawMessage(`{"seq":4,"log_seq":40}`)
			woken := recordAt(5)
			woken.OthersPlace = json.RawMessage(`{"seq":8,"log_seq":80}`)
			p.lists(sleeper, read, rowOn(0, 3, 8), chains.Run{Stop: chains.Waits, Why: chains.ForCopy})
			p.lists(replacer, woken, rowOn(0, 5, 9), chains.Run{Stop: chains.Waits, Why: chains.ForCopy})
			require.Equal(t, map[string]native.SessionPlace{replacer: each.own, sleeper: each.others}, p.reads().Through)
			require.Equal(t, each.asked, p.asked, "a number that the record or the row knows needs no get")
		})
	}

	t.Run("the_page_reaches_what_the_library_has_heard_of", func(t *testing.T) {
		t.Parallel()
		for reach, waits := range map[uint64]bool{0: false, 9: false, 12: true} {
			p := newPage(t)
			p.request.Reach = reach
			p.lists(replacer, recordAt(5), rowOn(5, 9), ofReplica(directTo(replacer, 9, 5)))
			page := p.reads()
			require.Equal(t, []string{replacer + " 9"}, numbersOf(page))
			require.Equal(t, waits, page.RetryAfterMs != 0, reach)
			require.False(t, page.More)
		}
	})

	t.Run("a_mailbox_id_counts_only_beside_a_number", func(t *testing.T) {
		t.Parallel()
		const earlier = "mail-before.v1"
		require.NoError(t, fits(native.SessionMailRequest{MailboxID: earlier}, lossMailbox))
		require.NoError(t, fits(native.SessionMailRequest{MailboxID: lossMailbox, Reach: 1}, lossMailbox))
		for _, request := range []native.SessionMailRequest{{MailboxID: earlier, Reach: 1}, {MailboxID: earlier, After: map[string]uint64{sleeper: 0}}} {
			require.Equal(t, &Refused{Code: native.SessionCallRefusalOtherMailbox, MailboxID: lossMailbox}, fits(request, lossMailbox))
		}
	})
}

func TestAnUnseenCopyIsToldOnlyByAPageThatBeginsAboveIt(t *testing.T) {
	t.Parallel()
	for _, each := range []struct {
		name   string
		after  map[string]uint64
		copies []string
		told   bool
	}{
		{"at_the_place", nil, []string{"ses_p 9"}, true},
		{"below_the_copy", map[string]uint64{sleeper: 5}, []string{"ses_p 6", "ses_p 8", "ses_p 9"}, false},
	} {
		t.Run(each.name, func(t *testing.T) {
			t.Parallel()
			p := newPage(t)
			p.request.After = each.after
			before := directTo(sleeper, 5, 0)
			p.stands[5] = chains.Single{Entry: before, Found: chains.Here}
			record := recordAt(8)
			record.PassedUnseen = json.RawMessage(`{"seq":6}`)
			entries := []copies.Entry{directTo(sleeper, 6, 5), directTo(sleeper, 8, 6), directTo(sleeper, 9, 8)}
			box := p.lists(sleeper, record, rowOn(5, 6, 8, 9), ofReplica(entries[len(entries)-len(each.copies):]...))
			p.lists(replacer, recordAt(0), native.FanoutRow{}, ofReplica())
			page := p.reads()
			require.Equal(t, each.copies, numbersOf(page))
			require.Equal(t, each.told, len(page.Gaps) == 1)
			require.Equal(t, &mailrules.UnseenCopy{Seq: 6, Told: each.told}, box.numbers.PassedUnseen)
		})
	}
}

func TestThroughNamesHowFarThePageReaches(t *testing.T) {
	t.Parallel()
	const moved = 7
	gapAt := func(seq, before, lost, change uint64) copies.Entry {
		entry := gapEntry(seq, before)
		entry.Header.LogID, entry.Header.Change, entry.Gap.LastLostLogSeq = pageLog, change, lost
		return entry
	}
	ofLog := func(entry copies.Entry, log string) copies.Entry {
		entry.Header.LogID = log
		return entry
	}
	since := func(entry copies.Entry) copies.Entry {
		entry.Header.Change = moved
		return entry
	}
	ended := ofOld(9, 0, 10)
	ended.Stop = chains.Complete
	for _, each := range []struct {
		name    string
		place   uint64
		row     native.FanoutRow
		run     chains.Run
		copies  int
		through native.SessionPlace
	}{
		{"there_never_was_a_copy", 0, native.FanoutRow{}, ofReplica(), 0, native.SessionPlace{LogID: pageLog}},
		{"all_copies_have_ended", 0, rowOn(0, 6, 9), ended, 0, native.SessionPlace{Seq: 9, LogID: pageLog, LogSeq: 90}},
		{"a_copy", 5, rowOn(5, 9), ofReplica(since(directTo(replacer, 9, 5))), 1, native.SessionPlace{Seq: 9, LogID: pageLog, LogSeq: 90}},
		{"a_copy_from_before_the_move", 5, rowOn(5, 9), ofReplica(directTo(replacer, 9, 5)), 0, native.SessionPlace{Seq: 9, LogID: pageLog, LogSeq: 90}},
		{"a_gap_that_names_its_last_loss", 5, rowOn(5, 9), ofReplica(gapAt(9, 5, 77, moved)), 0, native.SessionPlace{Seq: 9, LogID: pageLog, LogSeq: 77}},
		{"a_gap_of_another_log", 5, rowOn(5, 9), ofReplica(ofLog(gapAt(9, 5, 77, moved), "log-b.v1")), 0, native.SessionPlace{Seq: 9, LogID: "log-b.v1", LogSeq: 77}},
		{"a_gap_without_a_number", 5, rowOn(5, 9), ofReplica(gapAt(9, 5, 0, moved)), 0, native.SessionPlace{Seq: 9, LogID: pageLog, LogSeq: 50}},
		{"a_gap_from_before_the_move", 5, rowOn(5, 9), ofReplica(gapAt(9, 5, 77, moved-1)), 0, native.SessionPlace{Seq: 9, LogID: pageLog, LogSeq: 50}},
		{"a_gap_behind_a_copy", 5, rowOn(5, 8, 9), ofReplica(since(directTo(replacer, 8, 5)), gapAt(9, 8, 0, moved)), 1, native.SessionPlace{Seq: 9, LogID: pageLog, LogSeq: 80}},
	} {
		t.Run(each.name, func(t *testing.T) {
			t.Parallel()
			p := newPage(t)
			p.lists(replacer, recordAt(each.place), each.row, each.run).at.NewestList.CameBy = new(uint64(moved))
			page := p.reads()
			require.Equal(t, map[string]native.SessionPlace{replacer: each.through}, page.Through)
			require.Len(t, page.Copies, each.copies)
			require.False(t, page.More)
			require.Zero(t, page.RetryAfterMs)
		})
	}

	t.Run("each_ended_copy_counts_once", func(t *testing.T) {
		t.Parallel()
		p := newPage(t)
		box := p.lists(replacer, recordAt(0), rowOn(0, 6, 9), ended)
		page := p.reads()
		require.Len(t, page.Gaps, 1)
		require.Equal(t, uint64(9), page.Gaps[0].LastLost)
		require.Equal(t, 2, box.expired)
		require.Equal(t, []mailrules.NumberRange{{From: 1, To: 9}}, box.numbers.NotedLost)

		again := newPage(t)
		told := again.lists(replacer, recordAt(0), rowOn(0, 6, 9), ended)
		told.numbers = box.numbers
		second := again.reads()
		require.Equal(t, page.Gaps, second.Gaps, "an open gap is told until a receipt names it")
		require.Zero(t, told.expired)
	})
}

func TestAPageHasMoreOrAWaitAndNeverBoth(t *testing.T) {
	t.Parallel()
	waits := func(why chains.Why) chains.Run { return chains.Run{Stop: chains.Waits, Why: why} }
	cut := func(entries ...copies.Entry) chains.Run { return chains.Run{Entries: entries, Stop: chains.More} }
	const none, more, short, long = "none", "more", "short", "long"
	const young, old = chains.RowWithin - time.Millisecond, chains.RowWithin
	for _, each := range []struct {
		name        string
		others, own chains.Run
		handover    time.Duration
		named       bool
		want        string
		copies      []string
	}{
		{"all_is_out", ofReplica(directTo(sleeper, 9, 5)), ofReplica(directTo(replacer, 9, 5)), 0, true, none, []string{"ses_p 9", "ses_a 9"}},
		{"a_mailbox_goes_on", cut(directTo(sleeper, 8, 5)), ofReplica(directTo(replacer, 9, 5)), 0, false, more, []string{"ses_p 8"}},
		{"it_goes_on_and_no_number_has_risen", cut(), ofReplica(directTo(replacer, 9, 5)), 0, false, long, nil},
		{"the_row_is_behind", ofReplica(), waits(chains.ForRow), 0, true, short, nil},
		{"a_row_and_a_copy_are_behind", waits(chains.ForCopy), waits(chains.ForRow), 0, true, long, nil},
		{"a_walk_ran_out_of_time", waits(chains.ForTime), ofReplica(directTo(replacer, 9, 5)), 0, true, short, []string{"ses_a 9"}},
		{"it_did_so_beside_an_old_copy", waits(chains.ForOld), waits(chains.ForTime), 0, true, short, nil},
		{"the_reader_of_old_copies_had_too_little_time", waits(chains.ForReader), ofReplica(directTo(replacer, 9, 5)), 0, true, long, []string{"ses_a 9"}},
		{"an_old_copy", waits(chains.ForOld), ofReplica(directTo(replacer, 9, 5)), 0, true, long, []string{"ses_a 9"}},
		{"an_old_handover_holds_up_the_own_mail", ofReplica(directTo(sleeper, 9, 5)), waits(chains.ForCopy), old, false, short, []string{"ses_p 9"}},
		{"a_young_handover_holds_it_up", ofReplica(directTo(sleeper, 9, 5)), waits(chains.ForCopy), young, false, short, []string{"ses_p 9"}},
		{"a_young_handover_and_a_copy_are_behind", waits(chains.ForCopy), waits(chains.ForCopy), young, false, long, nil},
		{"the_own_mail_goes_on", ofReplica(), cut(directTo(replacer, 8, 5)), 0, true, more, []string{"ses_a 8"}},
	} {
		t.Run(each.name, func(t *testing.T) {
			t.Parallel()
			p := newPage(t)
			p.blocked = each.handover != 0
			p.lists(sleeper, recordAt(5), rowOn(5, 9), each.others).taken = p.now - each.handover.Milliseconds()
			p.lists(replacer, recordAt(5), rowOn(5, 9), each.own)
			page := p.reads()
			require.Equal(t, each.copies, numbersOf(page))
			_, named := page.Through[replacer]
			require.Equal(t, each.named, named)
			require.Equal(t, each.want == more, page.More)
			wait := time.Duration(page.RetryAfterMs) * time.Millisecond
			switch each.want {
			case short:
				require.GreaterOrEqual(t, wait, shortRetryMin)
				require.LessOrEqual(t, wait, shortRetryMax)
			case long:
				require.GreaterOrEqual(t, wait, RetryMin)
				require.LessOrEqual(t, wait, RetryMax)
			default:
				require.Zero(t, wait)
			}
		})
	}

	t.Run("a_copy_that_cannot_be_judged", func(t *testing.T) {
		t.Parallel()
		p := newPage(t)
		p.private.State = visible.ListPartial
		box := p.lists(replacer, recordAt(5), rowOn(5, 6, 7, 8), ofReplica(directTo(replacer, 6, 5), eventAt(7, 6), directTo(replacer, 8, 7)))
		page := p.reads()
		require.Equal(t, []string{"ses_a 6"}, numbersOf(page))
		require.Equal(t, uint64(6), page.Through[replacer].Seq)
		require.NotZero(t, page.RetryAfterMs)
		require.Empty(t, box.hidden)
	})

	t.Run("a_hundred_and_one_copies", func(t *testing.T) {
		t.Parallel()
		p := newPage(t)
		var entries []copies.Entry
		for seq := uint64(1); seq <= 101; seq++ {
			entries = append(entries, directTo(replacer, seq, seq-1))
		}
		p.lists(replacer, recordAt(0), rowOn(0, 101), ofReplica(entries...))
		page := p.reads()
		require.Len(t, page.Copies, 100)
		require.Equal(t, uint64(100), page.Through[replacer].Seq)
		require.True(t, page.More)
	})

	t.Run("a_thirty_third_gap", func(t *testing.T) {
		t.Parallel()
		for _, rises := range []bool{false, true} {
			p := newPage(t)
			full, one := make([]stores.StoredGap, native.SessionMailPageMaxGaps), []stores.StoredGap{{ID: ownWrite, Kind: native.SessionMailGapKindLost, Session: replacer, MailboxID: lossMailbox, Since: 1, Noted: true}}
			for i := range full {
				full[i] = stores.StoredGap{ID: newID(), Kind: native.SessionMailGapKindLost, Session: sleeper, MailboxID: lossMailbox, Since: 1, Noted: true}
			}
			others, own := recordAt(5), recordAt(5)
			var err error
			others.Gaps, err = stores.EncodeGaps(full)
			require.NoError(t, err)
			own.Gaps, err = stores.EncodeGaps(one)
			require.NoError(t, err)
			run := ofReplica()
			if rises {
				run = ofReplica(directTo(sleeper, 9, 5))
			}
			p.lists(sleeper, others, rowOn(5, 9), run)
			p.lists(replacer, own, rowOn(5, 9), ofReplica(directTo(replacer, 9, 5)))
			page := p.reads()
			require.Len(t, page.Gaps, native.SessionMailPageMaxGaps)
			require.Equal(t, sleeper, page.Gaps[31].Session)
			require.Len(t, page.Copies, len(run.Entries))
			require.Equal(t, uint64(5), page.Through[replacer].Seq, "the page came to the mailbox and passed nothing there")
			require.Equal(t, rises, page.More)
			require.Equal(t, rises, page.RetryAfterMs == 0)
		}
	})

	t.Run("the_gaps_of_a_mailbox_that_waits_come_with_it", func(t *testing.T) {
		t.Parallel()
		own := recordAt(5)
		var err error
		own.Gaps, err = stores.EncodeGaps([]stores.StoredGap{{ID: ownWrite, Kind: native.SessionMailGapKindLost, Session: replacer, MailboxID: lossMailbox, Since: 1, Noted: true}})
		require.NoError(t, err)
		for _, blocked := range []bool{false, true} {
			p := newPage(t)
			p.blocked = blocked
			p.lists(sleeper, recordAt(5), rowOn(5, 9), ofReplica(directTo(sleeper, 9, 5)))
			p.lists(replacer, own, rowOn(5, 9), waits(chains.ForCopy))
			require.Equal(t, blocked, len(p.reads().Gaps) == 0)
		}
	})

	t.Run("a_word_that_the_mail_came_here_is_not_told", func(t *testing.T) {
		t.Parallel()
		others := recordAt(5)
		var err error
		others.Gaps, err = stores.EncodeGaps([]stores.StoredGap{
			{ID: ownWrite, Kind: native.SessionMailGapKindWentTo, Session: sleeper, MailboxID: lossMailbox, Since: 1, To: replacer, Noted: true},
			{ID: gapID, Kind: native.SessionMailGapKindWentTo, Session: sleeper, MailboxID: lossMailbox, Since: 1, To: "ses_x", Noted: true},
		})
		require.NoError(t, err)
		p := newPage(t)
		box := p.lists(sleeper, others, rowOn(5, 9), ofReplica(directTo(sleeper, 9, 5)))
		p.lists(replacer, recordAt(5), native.FanoutRow{}, ofReplica())
		page := p.reads()
		require.Len(t, page.Gaps, 1)
		require.Equal(t, gapID, page.Gaps[0].GapID)
		require.Len(t, box.numbers.Gaps, 1, "it leaves the record too, or the mailbox would never be finished")
	})

	t.Run("one_byte_more_than_an_answer_holds", func(t *testing.T) {
		t.Parallel()
		ofSize := func(size int) native.SessionMailPage {
			p := newPage(t)
			first, second := directTo(replacer, 8, 5), directTo(replacer, 9, 8)
			for _, entry := range []copies.Entry{first, second} {
				entry.Body.Body = strings.Replace(entry.Body.Body, "secret text", strings.Repeat("x", size/2), 1)
			}
			second.Body.Body = strings.Replace(second.Body.Body, "secret summary", strings.Repeat("y", size%2), 1)
			p.lists(replacer, recordAt(5), rowOn(5, 8, 9), ofReplica(first, second))
			return p.reads()
		}
		least, most := 1<<19, 1<<20
		for most-least > 1 {
			if middle := (least + most) / 2; len(ofSize(middle).Copies) == 2 {
				least = middle
			} else {
				most = middle
			}
		}
		length := func(page native.SessionMailPage) int {
			t.Helper()
			n, err := native.SessionMailPageSize(gapID, page)
			require.NoError(t, err)
			return n
		}
		whole, cut := ofSize(least), ofSize(most)
		require.False(t, whole.More)
		require.LessOrEqual(t, length(whole), 1_048_576)
		require.Greater(t, length(whole), 1_048_576-64, "nothing is held back that fits")
		require.Equal(t, []string{"ses_a 8"}, numbersOf(cut))
		require.Equal(t, uint64(8), cut.Through[replacer].Seq)
		require.True(t, cut.More)
	})
}

func TestHandledElsewhereOfEachCopy(t *testing.T) {
	t.Parallel()
	input, err := native.AgentInputSubject("alpha", replacer, native.AgentInputInstruction)
	require.NoError(t, err)
	uncertain := json.RawMessage(`{"mailbox_id":"` + lossMailbox + `","seq":7}`)
	for _, each := range []struct {
		name    string
		session string
		change  func(*stores.Session)
		words   []string
	}{
		{"never_replaced", replacer, func(record *stores.Session) { record.MaybeUpTo = uncertain }, []string{"no", "no", "no", "no"}},
		{"it_woke_and_another_one_has_handled_it", replacer, func(record *stores.Session) {
			record.OthersPlace, record.OthersPassedUnseen = json.RawMessage(`{"seq":8,"log_seq":80}`), json.RawMessage(`{"seq":7,"by":"ses_n","told":true}`)
		}, []string{"maybe", "maybe", "yes", "no"}},
		{"it_woke_and_another_one_was_told_that_it_is_missing", replacer, func(record *stores.Session) {
			record.OthersPlace, record.NotedLost = json.RawMessage(`{"seq":8,"log_seq":80}`), [][2]uint64{{7, 7}, {9, 9}}
		}, []string{"yes", "maybe", "yes", "no"}},
		{"in_a_replaced_mailbox", sleeper, func(record *stores.Session) { record.MaybeUpTo = uncertain }, []string{"maybe", "maybe", "no", "no"}},
		{"what_another_mailbox_was_unsure_of", sleeper, func(record *stores.Session) {
			record.MaybeUpTo = json.RawMessage(`{"mailbox_id":"mail-before.v1","seq":7}`)
		}, []string{"no", "no", "no", "no"}},
	} {
		t.Run(each.name, func(t *testing.T) {
			t.Parallel()
			p := newPage(t)
			record := recordAt(0)
			each.change(&record)
			run := ofReplica()
			for seq := uint64(6); seq <= 9; seq++ {
				run.Entries = append(run.Entries, directTo(each.session, seq, seq-1))
			}
			run.Entries[0].Header.MailboxBefore = 0
			box := p.lists(each.session, record, rowOn(0, 6, 7, 8, 9), run)
			if !box.own {
				p.lists(replacer, recordAt(0), native.FanoutRow{}, ofReplica())
			}
			p.request.After = map[string]uint64{each.session: 0}
			var words []string
			for _, copied := range p.reads().Copies {
				words = append(words, copied.HandledElsewhere)
			}
			require.Equal(t, each.words, words)
		})
	}

	t.Run("an_instruction_of_the_daemon", func(t *testing.T) {
		t.Parallel()
		p := newPage(t)
		record := recordAt(0)
		record.OthersPlace = json.RawMessage(`{"seq":9,"log_seq":90}`)
		p.lists(replacer, record, rowOn(0, 8, 9), ofReplica(linkedOn(replacer, input, 8, 0), directTo(replacer, 9, 8)))
		p.request.After = map[string]uint64{replacer: 0}
		page := p.reads()
		require.Equal(t, []string{"ses_a 8", "ses_a 9"}, numbersOf(page))
		require.Equal(t, native.SessionHandledElsewhereNo, page.Copies[0].HandledElsewhere, "nobody else can have followed it")
		require.Equal(t, native.SessionHandledElsewhereYes, page.Copies[1].HandledElsewhere)
	})

	t.Run("an_instruction_handed_on_under_the_name_of_its_session", func(t *testing.T) {
		t.Parallel()
		p := newPage(t)
		record := recordAt(0)
		record.OthersPlace = json.RawMessage(`{"seq":8,"log_seq":80}`)
		instruction := directTo(replacer, 8, 0)
		instruction.Header.FirstSubject = input
		p.lists(replacer, record, rowOn(0, 8), ofReplica(instruction))
		p.request.After = map[string]uint64{replacer: 0}
		page := p.reads()
		require.Equal(t, []string{"ses_a 8"}, numbersOf(page))
		require.Equal(t, native.SessionHandledElsewhereNo, page.Copies[0].HandledElsewhere, "nobody else can have followed it")
	})

	t.Run("an_instruction_to_a_replaced_session", func(t *testing.T) {
		t.Parallel()
		other, err := native.AgentInputSubject("alpha", sleeper, native.AgentInputInstruction)
		require.NoError(t, err)
		p := newPage(t)
		box := p.lists(sleeper, recordAt(5), rowOn(5, 8, 9), ofReplica(linkedOn(sleeper, other, 8, 5), directTo(sleeper, 9, 8)))
		p.lists(replacer, recordAt(0), native.FanoutRow{}, ofReplica())
		require.Equal(t, []string{"ses_p 9"}, numbersOf(p.reads()))
		require.Empty(t, box.numbers.Withheld, "it goes by without a trace")
	})
}

func removedFrom(session string, seq, before uint64) copies.Entry {
	entry := directTo(session, seq, before)
	entry.Header.Kind, entry.Body = native.SessionMailCopyKindProjectRemoved, nil
	entry.Removed = &native.RemovalBody{OriginProject: "ALPHA", FirstAt: uint64(hoursAgo(5))}
	return entry
}

func renewed(before string, through uint64) stores.Identity {
	return stores.Identity{Name: "log-a.v2", Info: bus.StreamInfo{ID: "log-a"}, Loss: native.FanoutLoss{Value: "v2", Before: before, Through: through}}
}

func wordsUnder(t *testing.T, log stores.Identity, session string, record stores.Session, copyAt func(seq, before uint64) copies.Entry) (words []string) {
	t.Helper()
	record.LogID = log.Name
	row, run := rowOn(5, 6, 7, 8, 9), ofReplica()
	row.LogID = log.Name
	for seq := uint64(6); seq <= 9; seq++ {
		entry := copyAt(seq, seq-1)
		entry.Header.LogID = log.Name
		run.Entries = append(run.Entries, entry)
	}
	p := newPage(t)
	p.lists(session, record, row, run).at.Log = log
	if session != replacer {
		p.lists(replacer, recordAt(0), native.FanoutRow{}, ofReplica()).at.Log = log
	}
	for _, copied := range p.reads().Copies {
		words = append(words, copied.HandledElsewhere)
	}
	return words
}

func wordsAfterALoss(t *testing.T, log stores.Identity) []string {
	t.Helper()
	record := recordAt(8)
	record.MailboxID = "mail-a.v1"
	numbers, err := forms.Numbers(sleeper, record)
	require.NoError(t, err)
	cut := mailrules.RecoverMailbox(numbers, mailrules.MailboxRecoveryFacts{
		MailboxID: lossMailbox, Parts: []mailrules.MailboxRecoveryPart{{PreviousPart: "v1", Before: "v1", Through: 5}}, Newest: 5,
		Gap: mailrules.Gap{ID: gapID, Kind: native.SessionMailGapKindLost, Session: sleeper, MailboxID: lossMailbox, Since: hoursAgo(1)},
	})
	record.LogID = log.Name
	require.NoError(t, forms.PutNumbers(&record, cut.Record))
	return wordsUnder(t, log, sleeper, record, func(seq, before uint64) copies.Entry { return directTo(sleeper, seq, before) })
}

func TestACopyThatIsMadeAgainSaysMaybeUpToWhatItsSessionHadHandled(t *testing.T) {
	t.Parallel()
	require.Equal(t, []string{"maybe", "maybe", "maybe", "no"}, wordsAfterALoss(t, renewed("v1", 200)))
}

func TestAPlaceCountsInANewLogOnlyUpToWhatBothLogsHold(t *testing.T) {
	t.Parallel()
	require.Equal(t, []string{"maybe", "no", "no", "no"}, wordsAfterALoss(t, renewed("v1", 69)))
	require.Equal(t, []string{"no", "no", "no", "no"}, wordsAfterALoss(t, renewed("v0", 200)), "the log before the new one is not the one that the place names")
}

func TestAnEventThatIsMadeAgainSaysMaybeUpToWhatTheFormerReaderHadHandled(t *testing.T) {
	t.Parallel()
	record := recordAt(5)
	record.FormerHandled = json.RawMessage(`{"log_id":"` + pageLog + `","log_seq":80}`)
	require.Equal(t, []string{"maybe", "maybe", "maybe", "no"}, wordsUnder(t, renewed("v1", 200), replacer, record, eventAt))
}

func TestASessionThatWakesUnderANewLogNotesWhatItsReaderHadHandledBefore(t *testing.T) {
	t.Parallel()
	log := renewed("v1", 200)
	wakes := func(record *stores.Session, handledBefore uint64) {
		t.Helper()
		handled, err := forms.HandledThrough(stores.Session{
			LogID: log.Name, Place: stores.CopyPosition{Seq: 3, LogSeq: 30, LogID: pageLog},
			Handled: fmt.Appendf(nil, `{"log_id":%q,"log_seq":%d,"message_id":"message-1"}`, pageLog, handledBefore),
		}, log)
		require.NoError(t, err)
		require.NoError(t, changeNumbers(replacer, record, func(numbers *mailrules.MailboxNumbers) { notesFormer(log, numbers, handled) }))
	}
	record := recordAt(5)
	wakes(&record, 80)
	require.Equal(t, []string{"maybe", "maybe", "maybe", "no"}, wordsUnder(t, log, replacer, record, eventAt))
	record.FormerHandled = json.RawMessage(`{"log_id":"` + pageLog + `","log_seq":80}`)
	wakes(&record, 70)
	require.Equal(t, []string{"maybe", "maybe", "maybe", "no"}, wordsUnder(t, log, replacer, record, eventAt), "a lower number of a later reader takes none away")
}

func TestASecondWakeKeepsTheNumberOfTheLogBefore(t *testing.T) {
	t.Parallel()
	log, kept := renewed("v1", 69), mailrules.LogPosition{LogID: pageLog, LogSeq: 80}
	numbers := mailrules.MailboxNumbers{Place: mailrules.Position{Seq: 5, LogID: pageLog, LogSeq: 50}, FormerHandled: kept}
	notesFormer(log, &numbers, forms.CountedIn(log, kept, log.Name))
	require.Equal(t, kept, numbers.FormerHandled, "a copy of the log before that the reader has handled says no")
}

func TestAReaderOfAReplacedMailboxDropsNotedRangesByTheHigherPlace(t *testing.T) {
	t.Parallel()
	for own, want := range map[bool][]mailrules.NumberRange{true: {{From: 7, To: 7}, {From: 11, To: 11}}, false: {{From: 11, To: 11}}} {
		box := &mailbox{
			own: own, from: mailrules.Position{Seq: 10}, losses: []mailrules.MailboxLoss{{Gap: mailrules.Gap{Kind: native.SessionMailGapKindLost, LastLost: 11, Since: 1}, LostThrough: 11}},
			numbers: mailrules.MailboxNumbers{Place: mailrules.Position{Seq: 5}, OthersPlace: mailrules.Position{Seq: 10}, NotedLost: []mailrules.NumberRange{{From: 7, To: 7}}},
		}
		next, changed, full := box.written(&mailCall{}, lossNow, 12)
		require.True(t, changed)
		require.False(t, full)
		require.Equal(t, want, next.NotedLost, "own %v", own)
		require.Equal(t, box.numbers.Place, next.Place)
	}
}

func TestANumberThatWasToldMissingIsAskedForBehindItsReceipt(t *testing.T) {
	t.Parallel()
	for session, by := range map[string]string{replacer: "", sleeper: replacer} {
		t.Run(session, func(t *testing.T) {
			t.Parallel()
			p := newPage(t)
			start := mailrules.MailboxNumbers{MailboxID: lossMailbox, Place: mailrules.Position{Seq: 4, LogID: pageLog, LogSeq: 40}}
			box := p.goesOn(session, start, rowOn(4, 5), ofOld(5, 4, 1))
			require.NotZero(t, p.reads().RetryAfterMs)
			asked := asksSince(lossNow, 5)
			require.Equal(t, asked, box.numbers.MustAsk)

			p.now += waitsAtMost.Milliseconds()
			box = p.goesOn(session, box.numbers, rowOn(4, 5), ofOld(5, 4, 1))
			page := p.reads()
			require.Len(t, page.Gaps, 1)
			require.EqualValues(t, 5, page.Through[session].Seq)
			passed := mailrules.MovePlace(box.numbers, mailrules.Position(page.Through[session]), by)
			require.Equal(t, asked, passed.MustAsk, "a server that comes back can still have it")

			p.stands[5] = chains.Single{Entry: directTo(session, 5, 4), Found: chains.Here}
			box = p.goesOn(session, passed, rowOn(4, 5, 6), ofReplica(directTo(session, 6, 4)))
			page = p.reads()
			require.Equal(t, []string{session + " 6"}, numbersOf(page))
			require.Contains(t, p.asked, uint64(5))
			require.Equal(t, asked, box.numbers.MustAsk, "it was read only to judge the chain")
			passed = mailrules.MovePlace(box.numbers, mailrules.Position(page.Through[session]), by)
			require.Equal(t, asked, passed.MustAsk)
		})
	}
}

func TestAPageAsksNoMoreForACopyThatHasEndedUpToThePlace(t *testing.T) {
	t.Parallel()
	for session, row := range map[string]struct {
		place uint64
		want  []uint64
	}{replacer: {3, []uint64{3, 5, 8}}, sleeper: {5, []uint64{3, 8}}} {
		t.Run(session, func(t *testing.T) {
			t.Parallel()
			p := newPage(t)
			ended := asksSince(hoursAgo(72), 2, 5, 8)
			box := p.goesOn(session, mailrules.MailboxNumbers{
				MailboxID: lossMailbox, Place: mailrules.Position{Seq: 3}, OthersPlace: mailrules.Position{Seq: 5},
				MustAsk: slices.Concat(ended[:1], asksSince(hoursAgo(72)+1, 3), ended[1:]),
			}, rowOn(5, 6), ofReplica(directTo(session, 6, row.place)))
			require.Equal(t, []string{session + " 6"}, numbersOf(p.reads()))
			var left []uint64
			for _, question := range box.numbers.MustAsk {
				left = append(left, question.Seq)
			}
			require.Equal(t, row.want, left)
		})
	}
}

func TestAPageWaitsForTenMinutesAlsoWhereTooManyNumbersAreAskedFor(t *testing.T) {
	t.Parallel()
	p := newPage(t)
	p.stands[5] = chains.Single{Found: chains.NoAnswer}
	above := make([]uint64, 256)
	for i := range above {
		above[i] = uint64(7 + i)
	}
	full := asksSince(lossNow-waitsAtMost.Milliseconds(), above...)
	start := mailrules.MailboxNumbers{MailboxID: lossMailbox, Place: mailrules.Position{Seq: 5, LogID: pageLog, LogSeq: 50}, MustAsk: full}
	box := p.goesOn(replacer, start, rowOn(5, 6), ofReplica(directTo(replacer, 6, 4)))
	require.NotZero(t, p.reads().RetryAfterMs)
	require.Equal(t, slices.Concat(full[1:], asksSince(lossNow, 5)), box.numbers.MustAsk)

	p.now += waitsAtMost.Milliseconds()
	p.goesOn(replacer, box.numbers, rowOn(5, 6), ofReplica(directTo(replacer, 6, 4)))
	require.Equal(t, []string{"ses_a 6"}, numbersOf(p.reads()))
}

func TestATextIsReadLaterOnceItsMessageHasStoodInTheLogForAMinute(t *testing.T) {
	t.Parallel()
	p := newPage(t)
	copied := directTo(replacer, 6, 5)
	stored := time.Unix(0, copied.Header.LogTime)
	removed, gap := removedFrom(replacer, 7, 6), gapEntry(8, 7)
	for _, each := range []struct {
		entry copies.Entry
		after time.Duration
		want  int
	}{{copied, time.Minute, 0}, {copied, time.Minute + 1, 1}, {copied, time.Hour, 2}, {removed, time.Hour, 2}, {gap, time.Hour, 2}} {
		p.calls.settings.Clock = clocktest.New(stored.Add(each.after))
		(&mailCall{Calls: p.calls}).counts(each.entry)
		require.Equal(t, each.want, p.fates[ReadLater], "%d after %s", each.entry.Seq, each.after)
	}
}

func TestTheWordOfAGoneProjectIsALossForAnyOther(t *testing.T) {
	t.Parallel()
	p := newPage(t)
	p.lists(replacer, recordAt(5), rowOn(5, 6), ofReplica(removedFrom(replacer, 6, 5)))
	page := p.reads()
	require.Equal(t, []string{"ses_a 6"}, numbersOf(page))
	require.Equal(t, "ALPHA", page.Copies[0].OriginProject)
	require.Empty(t, page.Gaps)

	p = newPage(t)
	box := p.lists(sleeper, recordAt(5), rowOn(5, 6, 7), ofReplica(removedFrom(sleeper, 6, 5), directTo(sleeper, 7, 6)))
	p.lists(replacer, recordAt(0), native.FanoutRow{}, ofReplica())
	page = p.reads()
	require.Equal(t, []string{"ses_p 7"}, numbersOf(page))
	require.Len(t, page.Gaps, 1)
	require.Equal(t, native.SessionMailPageGap{
		GapID: page.Gaps[0].GapID, Kind: native.SessionMailGapKindLost, Session: sleeper, MailboxID: lossMailbox, LastLost: 6, Since: uint64(hoursAgo(5)),
	}, page.Gaps[0])
	require.NotContains(t, fmt.Sprintf("%+v", page), "ALPHA", "the reader's rights may never have named it")
	require.Equal(t, uint64(7), page.Through[sleeper].Seq)
	require.Empty(t, box.numbers.Withheld, "it is no hidden copy")
	require.Equal(t, []mailrules.NumberRange{{From: 6, To: 6}}, box.numbers.NotedLost)
}

func TestTheWordOfAGoneProjectLiesInNoRangeOfHiddenCopies(t *testing.T) {
	t.Parallel()
	const secret = "notifications.dispatch.issue.SECRET-1.comment.created"
	p := newPage(t)
	p.private.Projects = []string{"SECRET"}
	run := ofReplica(linkedOn(sleeper, secret, 6, 5), removedFrom(sleeper, 7, 6), linkedOn(sleeper, secret, 8, 7), directTo(sleeper, 9, 8))
	box := p.lists(sleeper, recordAt(5), rowOn(5, 6, 7, 8, 9), run)
	p.lists(replacer, recordAt(0), native.FanoutRow{}, ofReplica())
	page := p.reads()
	require.Equal(t, []string{"ses_p 9"}, numbersOf(page))
	require.Len(t, page.Gaps, 1)
	require.EqualValues(t, 7, page.Gaps[0].LastLost)
	require.Equal(t, []mailrules.NumberRange{{From: 6, To: 6}, {From: 8, To: 8}}, box.numbers.Withheld)
	moved := mailrules.MovePlace(box.numbers, mailrules.Position{Seq: 7, LogID: pageLog, LogSeq: 70}, replacer)
	require.Equal(t, &mailrules.UnseenCopy{Seq: 6, By: replacer}, moved.OthersPassedUnseen, "a place at the word has passed the hidden copy below it alone")
}
