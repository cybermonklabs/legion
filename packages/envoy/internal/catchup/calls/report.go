package calls

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

// BuildRefused and NoConnectionEnd are why the service gives out no mail at all, beside lists.StoreSettings. Under
// NoConnectionEnd a report reads copies all the same.
const (
	BuildRefused    lists.Case = "build_refused"
	NoConnectionEnd lists.Case = "no_connection_end"
)

const (
	reportWithin = 8 * time.Second
	partWithin   = 2 * time.Second
)

const (
	unreadFanout    = "fanout"
	unreadRecord    = "record"
	unreadList      = "list"
	unreadMailboxes = "mailboxes"
	unreadPresence  = "presence"
	unreadPrivate   = "private_projects"
	unreadMoves     = "moves"
	unreadOldCopy   = "old_copy"
)

var errPartsNamed = errors.New("calls: the parts that were not read have their words")

var unreadWords = []string{unreadFanout, unreadRecord, unreadList, unreadMailboxes, unreadPresence, unreadPrivate, unreadMoves, unreadOldCopy}

// Heard is what the service's own record and the presence say of a session. AbsenceKnown is false for a while after the
// service could store no presences. Last is when the session was last heard, and zero where the store has forgotten it.
// Stopped says that its last program ended by itself.
type Heard struct {
	AbsenceKnown bool
	Last         time.Time
	Stopped      bool
	Programs     []Program
}

// Program has sent a heartbeat in the last 300 seconds. AtHost has the highest number of each mailbox that its host has,
// and counts under MailboxID.
type Program struct {
	ReadsMail bool
	MailboxID string
	AtHost    map[string]uint64
}

type reporting struct {
	*Calls
	store   *stores.Store
	session string
	stopped lists.Case
	mail    *mailCall

	now   int64
	at    lists.Examined
	move  moveRecord
	heard Heard
	looks []openLook

	mu       sync.Mutex
	unread   map[string]bool
	examined map[string]lists.Examined

	by      string
	boxes   []*reportBox
	leftOut *uint64
	slices  []*reportSlice

	waitsFor       *reportBox
	atHost         []ReportCopy
	atHostLeftOut  *uint64
	oldSilent      bool
	oldSilentKnown bool
}

type openLook struct {
	session string
	look    mailrules.Look
	err     error
}

type reportSlice struct {
	number   int
	sessions []string
	place    native.FanoutPlace
	at       time.Time
	passed   uint64
	lag      *int64
	err      error
}

type reportBox struct {
	lists.Reading
	own      bool
	placed   bool
	counts   bool
	noRoom   bool
	err      error
	replaced replaced
	slice    *reportSlice
	lag      *int64

	current bool
	noted   []mailrules.Gap
	view    *mailbox

	waits      waitingBox
	wrong      bool
	open       bool
	after      *uint64
	given      []uint64
	taken      int64
	drained    bool
	shown      bool
	oldest     *ReportCopy
	oldestRead bool
	stuck      stuck
	replayHeld stuck
	newestGone bool
}

// Report tells an operator how the mail of session stands and what holds it back. Each part is read for itself, and the
// whole takes eight seconds at most: what is not read by then stands in Unread. It fails only once ctx is over. What a page
// would bring is read as Mail reads it, so whatever ends a page has its reason here. It writes nothing. stopped is why the
// service gives out no mail at all, or empty.
func (c *Calls) Report(ctx context.Context, conns stores.Conns, session string, stopped lists.Case) (Report, error) {
	store, err := stores.New(conns, c.settings.Places, stores.Tool, new(bus.LeaderAsks))
	if err != nil {
		return Report{}, err
	}
	r := &reporting{
		Calls: c, store: store, session: session, stopped: stopped, unread: map[string]bool{}, examined: map[string]lists.Examined{},
		mail: &mailCall{Calls: c, store: store, conns: conns, caller: Caller{Session: session}, noted: map[string]string{}, reports: true},
	}
	within, cancel := c.settings.Clock.WithTimeout(ctx, reportWithin)
	defer cancel()
	r.readParts(within)
	if r.readsCopies() && len(r.unread) == 0 && !mailrules.KnownHere(r.traces()) {
		return Report{Status: StatusNotKnownHere}, nil
	}
	r.readMailboxes(within)
	r.readFanout(within)
	r.readMail(within)
	if err := ctx.Err(); err != nil {
		return Report{}, &lists.TryAgain{Why: "the report was not ready in time", Err: err}
	}
	return r.answer(), nil
}

func (r *reporting) lacks(word string, errs ...error) {
	if errors.Join(errs...) != nil {
		r.unread[word] = true
	}
}

func (r *reporting) readsCopies() bool {
	return r.stopped != BuildRefused && r.stopped != lists.StoreSettings
}

func (r *reporting) lacksPartsOf(examined lists.Examined) {
	r.lacks(unreadRecord, examined.RecordUnread)
	r.lacks(unreadList, examined.ListUnread)
	r.lacks(unreadMailboxes, examined.MailboxesUnread)
	r.lacks(unreadFanout, examined.FanoutUnread)
}

func (r *reporting) traces() mailrules.SessionTraces {
	traces := tracesOf(r.at.State, r.move)
	traces.Behind, traces.Heard, traces.Look = r.at.Behind != nil, !r.heard.Last.IsZero() || len(r.heard.Programs) != 0, len(r.looks) != 0
	return traces
}

func (r *reporting) readParts(ctx context.Context) {
	var heard, looks error
	var parts sync.WaitGroup
	within := func(read func(ctx context.Context)) { parts.Go(func() { r.forAPart(ctx, read) }) }
	parts.Go(func() { r.at = r.settings.Keeper.Examine(ctx, r.store, r.session) })
	within(func(ctx context.Context) { r.move = readMove(ctx, r.store, r.session) })
	within(func(ctx context.Context) { r.heard, heard = r.settings.Heard(ctx, r.session) })
	within(func(ctx context.Context) { looks = r.readLooks(ctx) })
	parts.Wait()
	r.now = r.settings.Clock.Now().UnixMilli()
	r.lacksPartsOf(r.at)
	r.lacks(unreadRecord, looks)
	if r.move.state == moveUnread {
		r.unread[unreadMoves] = true
	}
	if heard != nil || !r.heard.AbsenceKnown {
		r.unread[unreadPresence] = true
	}
}

func (r *reporting) forAPart(ctx context.Context, read func(ctx context.Context)) {
	ctx, cancel := r.settings.Clock.WithTimeout(ctx, partWithin)
	defer cancel()
	read(ctx)
}

func (r *reporting) readLooks(ctx context.Context) error {
	keys, err := r.store.RecordKeys(ctx, "look")
	if err != nil {
		return err
	}
	looks := make([]openLook, len(keys))
	for i, key := range keys {
		looks[i].session = strings.TrimPrefix(key, "look.")
	}
	var failed []error
	for _, one := range each(ctx, looks, func(ctx context.Context, one openLook) openLook {
		at, stored, err := r.store.ReadLook(ctx, one.session)
		if one.err = err; err == nil && at.Value.Data != nil {
			one.look = forms.Look(stored)
		}
		return one
	}) {
		failed = append(failed, one.err)
		if slices.Contains(one.look.Sessions(), r.session) {
			r.looks = append(r.looks, one)
		}
	}
	return errors.Join(failed...)
}

func (r *reporting) readMailboxes(ctx context.Context) {
	own := &reportBox{Reading: r.at.Reading, own: true, err: errors.Join(r.at.RecordUnread, r.at.ListUnread)}
	own.Session = r.session
	own.placed = r.at.FanoutUnread == nil
	own.counts = own.placed && r.at.MailboxesUnread == nil
	r.boxes = []*reportBox{own}
	if last := own.Newest; last != nil && last.Kind == kindHandover {
		r.forAPart(ctx, func(ctx context.Context) {
			_, end, err := r.settings.Keeper.Way(ctx, r.store, own.State)
			r.lacks(unreadRecord, err)
			r.by, own.own = end.End, err == nil && end.End == ""
		})
	}
	if r.at.RecordUnread != nil {
		return
	}
	if err := own.takes(r.at.Next); err != nil {
		r.lacks(unreadRecord, err)
		return
	}
	names := own.Record.Unfinished
	r.forAPart(ctx, func(ctx context.Context) {
		if ordered, err := r.mail.newestFirst(ctx, own.State); err == nil {
			names = ordered
		} else {
			r.lacks(unreadRecord, err)
			own.err = errors.Join(own.err, err)
		}
	})
	readable := own.counts && r.at.ListUnread == nil
	boxes, left, _ := chooses(names, func(names []string) ([]candidate[*reportBox], error) {
		found := make([]candidate[*reportBox], len(names))
		for i, name := range names {
			found[i].mailbox = new(reportBox)
			found[i].mailbox.Session = name
		}
		if readable {
			found = each(ctx, found, func(ctx context.Context, one candidate[*reportBox]) candidate[*reportBox] {
				one.finished, one.onlyAsked, one.mailbox.err = r.readReplacedBox(ctx, own.State, one.mailbox)
				return one
			})
		}
		for _, one := range found {
			if !errors.Is(one.mailbox.err, errPartsNamed) {
				r.lacks(unreadRecord, one.mailbox.err)
			}
			r.mail.here = append(r.mail.here, leadingHere([]replaced{one.mailbox.replaced})...)
		}
		return found, nil
	})
	r.boxes, r.leftOut = append(r.boxes, boxes...), &left
}

func (r *reporting) readReplacedBox(ctx context.Context, own lists.State, box *reportBox) (finished, onlyAsked bool, err error) {
	read, err := r.follows(ctx, r.store, own, []string{box.Session}, r.foretells)
	if err != nil {
		return false, false, err
	}
	box.replaced = read[0]
	at := box.replaced.At
	if finished, onlyAsked, err = box.replaced.finished(r.now); err != nil {
		return false, false, err
	}
	if finished && box.replaced.Here {
		_, wrong, err := placeAboveAll(at.State, true)
		if err != nil {
			return false, false, err
		}
		finished = !wrong
	}
	if finished {
		return true, onlyAsked, nil
	}
	next, err := r.settings.Keeper.Present(at.State)
	if examined, foretold := r.examinedAs(box.Session); foretold {
		next, err = examined.Next, nil
	}
	if err != nil {
		return false, onlyAsked, err
	}
	box.Reading, box.placed, box.counts = at, true, true
	return false, onlyAsked, box.takes(next)
}

func (r *reporting) foretells(ctx context.Context, store *stores.Store, session string, read readsOne) (lists.Reading, error) {
	var at lists.Reading
	var err error
	r.forAPart(ctx, func(ctx context.Context) { at, err = read(ctx) })
	if err == nil && !ofAnotherLog(at.State) && !at.State.Turning() || errors.Is(err, lists.ErrChanged) {
		return at, err
	}
	examined := r.settings.Keeper.Examine(ctx, store, session)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.examined[session] = examined
	r.lacksPartsOf(examined)
	if err = errors.Join(examined.RecordUnread, examined.ListUnread, examined.MailboxesUnread, examined.FanoutUnread); err != nil {
		err = fmt.Errorf("%w: %w", errPartsNamed, err)
	}
	return examined.Reading, err
}

func (r *reporting) examinedAs(session string) (lists.Examined, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	examined, foretold := r.examined[session]
	return examined, foretold
}

func (b *reportBox) takes(next stores.Session) error {
	stored, err := forms.Numbers(b.Session, b.Record)
	if err != nil {
		return err
	}
	b.noted = stored.Gaps
	b.current = stored.MailboxID == "" || stored.MailboxID == b.Mailboxes.Name
	b.Record = next
	b.view, err = newMailbox(b.State, b.own)
	return err
}

func (b *reportBox) readable() bool {
	return b.view != nil && b.counts && (b.Record.MailboxID == "" || b.Record.MailboxID == b.Mailboxes.Name)
}

func (r *reporting) readFanout(ctx context.Context) {
	for _, box := range r.boxes {
		if !box.placed {
			continue
		}
		number := topology.FanoutSliceOf(box.Session)
		at := slices.IndexFunc(r.slices, func(at *reportSlice) bool { return at.number == number })
		if at < 0 {
			at = len(r.slices)
			r.slices = append(r.slices, &reportSlice{number: number, place: box.Place, at: box.PlaceAt})
		}
		box.slice = r.slices[at]
		box.slice.sessions = append(box.slice.sessions, box.Session)
	}
	unread := make([]error, len(r.boxes))
	r.forAPart(ctx, func(ctx context.Context) {
		each(ctx, r.slices, func(ctx context.Context, at *reportSlice) *reportSlice {
			if at.place.LogID == r.at.Log.Name {
				at.passed = at.place.LogSeq
			}
			at.lag, at.err = r.lagAbove(ctx, at.passed, at.place.LogAt)
			return at
		})
		for i, box := range r.boxes {
			if box.Behind != nil && box.Behind.LogID == r.at.Log.Name {
				box.lag, unread[i] = r.lagAbove(ctx, box.Behind.LogSeq, box.BehindAt.UnixNano())
			}
		}
	})
	for _, at := range r.slices {
		r.lacks(unreadFanout, at.err)
	}
	r.lacks(unreadFanout, unread...)
}

func (r *reporting) lagAbove(ctx context.Context, place uint64, atHole int64) (*int64, error) {
	state := r.at.Log.Info.State
	since := state.FirstTime
	if place >= state.LastSeq || state.Msgs == 0 {
		return new(int64), nil
	}
	if place >= state.FirstSeq {
		got, err := r.store.ReadLog(ctx, place+1)
		switch {
		case err == nil || errors.Is(err, bus.ErrBrokenHeader):
			since = got.Value.StoredAt
		case !stores.MissingNumber(err):
			return nil, err
		default:
			since = time.Unix(0, atHole)
		}
	}
	return new(max(0, r.now-since.UnixMilli())), nil
}

func (r *reporting) answer() Report {
	own := r.boxes[0]
	out := Report{
		Status: StatusReport, Session: r.session, At: r.now, MailboxID: own.Mailboxes.Name, LogID: own.Log.Name,
		Reasons: []ReportReason{}, Mailboxes: []ReportMailbox{}, MailboxesLeftOut: r.leftOut, AtHost: r.atHost, AtHostLeftOut: r.atHostLeftOut, Unread: []string{},
	}
	for i, box := range r.boxes {
		ruled := mailrules.ReportReasons(r.factsOf(box))
		reasons := answered(ruled)
		if i != 0 {
			reasons = ofSession(box.Session, reasons)
		}
		out.Reasons = append(out.Reasons, reasons...)
		mailbox := box.answer()
		holdsMore := mailrules.LogMayHoldMore(ruled)
		if holdsMore || box.slice != nil && box.slice.lag != nil && (i != 0 || r.at.ListUnread == nil) {
			mailbox.LogMayHoldMore = &holdsMore
		}
		out.Mailboxes = append(out.Mailboxes, mailbox)
	}
	var ofOthers []ReportReason
	for _, look := range r.looks {
		ofOthers = append(ofOthers, answered(mailrules.ReportReasons(mailrules.ReportFacts{
			LookOpen: true, LookSession: look.session, LookSince: look.look.Since,
		}))...)
	}
	for _, session := range slices.Sorted(maps.Keys(r.examined)) {
		examined := r.examined[session]
		facts := mailrules.ReportFacts{
			ListKnown: true, ListKind: kindList, ListWriting: examined.LogBehind != 0, ListLost: true, LogBehind: examined.LogBehind, ListWritingSince: r.now,
			ListUnchecked: examined.Unchecked,
		}
		if writing := examined.Copy.Writing; writing != nil {
			facts.ListWritingSince = writing.Since
		}
		if examined.Turning() && examined.LogBehind == 0 {
			facts.ListWriting, facts.ListLost = true, false
		}
		ofOthers = append(ofOthers, ofSession(session, answered(mailrules.ReportReasons(facts)))...)
	}
	listed := min(len(ofOthers), listedMax)
	out.Reasons, out.ReasonsLeftOut = append(out.Reasons, ofOthers[:listed]...), uint64(len(ofOthers)-listed)
	if !slices.ContainsFunc(r.boxes, func(box *reportBox) bool { return box.view == nil }) {
		r.answerRecords(&out)
	}
	for _, at := range r.slices {
		fanout := ReportFanout{Slice: at.number, Sessions: at.sessions, Passed: at.passed, LogLast: own.Log.Info.State.LastSeq, LagMS: at.lag}
		if !at.at.IsZero() {
			fanout.WrittenAt = at.at.UnixMilli()
		}
		out.Fanout = append(out.Fanout, fanout)
	}
	for _, word := range unreadWords {
		if r.unread[word] {
			out.Unread = append(out.Unread, word)
		}
	}
	return out
}

func (r *reporting) answerRecords(out *Report) {
	refused := []ReportRefused{}
	out.Gaps, out.GivenAgain, out.Late = []ReportGap{}, []ReportStretch{}, new(uint64)
	for _, box := range r.boxes {
		numbers := box.view.numbers
		for _, one := range numbers.Refused {
			if one.Seq > box.view.place().Seq {
				refused = append(refused, ReportRefused{Seq: one.Seq, Notice: one.Notice})
			}
		}
		for _, gap := range r.mail.toTell(numbers.Gaps) {
			told := ReportGap{
				GapID: gap.ID, Kind: gap.Kind, Session: gap.Session, MailboxID: gap.MailboxID, LastLost: gap.LastLost, Since: gap.Since,
				To: gap.To, OpenStart: gap.OpenStart, Reason: gap.Reason, Noted: slices.ContainsFunc(box.noted, func(noted mailrules.Gap) bool { return noted.ID == gap.ID }),
			}
			if !told.Noted {
				told.GapID = ""
			}
			out.Gaps = append(out.Gaps, told)
		}
		if open := numbers.GivenAgain; open != nil {
			out.GivenAgain = append(out.GivenAgain, ReportStretch{Session: box.Session, Since: open.Since, GivenAt: open.GivenAt, Next: open.Next, To: open.To})
		}
		*out.Late += uint64(len(numbers.Late))
	}
	slices.SortFunc(refused, func(a, b ReportRefused) int { return cmp.Compare(a.Seq, b.Seq) })
	gapsLeft := max(0, len(out.Gaps)-listedMax)
	if gapsLeft != 0 {
		slices.SortStableFunc(out.Gaps, func(a, b ReportGap) int { return lossFirst(a) - lossFirst(b) })
	}
	out.Gaps, out.GapsLeftOut = out.Gaps[:len(out.Gaps)-gapsLeft], new(uint64(gapsLeft))
	left := max(0, len(refused)-listedMax)
	out.RefusedAbovePlace, out.RefusedLeftOut = refused[left:], new(uint64(left))
}

func lossFirst(gap ReportGap) int {
	if gap.Kind == native.SessionMailGapKindLost {
		return 0
	}
	return 1
}

func answered(reasons []mailrules.ReportReason) []ReportReason {
	out := make([]ReportReason, len(reasons))
	for i, reason := range reasons {
		out[i] = ReportReason(reason)
		if out[i].Since != nil && *out[i].Since == 0 {
			out[i].Since = nil
		}
		if out[i].Change != nil && *out[i].Change == 0 {
			out[i].Change = nil
		}
	}
	return out
}

func ofSession(session string, reasons []ReportReason) []ReportReason {
	for i := range reasons {
		reasons[i].Session = session
	}
	return reasons
}

func (b *reportBox) answer() ReportMailbox {
	out := ReportMailbox{Session: b.Session}
	if b.counts {
		out.Newest = new(newestIn(b.State))
	}
	if b.view == nil {
		return out
	}
	out.Place = reportPlace(b.view.place(), b.Log.Name)
	withheld, unseen := heldBack(b.view.numbers, b.own)
	out.WithheldNewest, out.PassedUnseen = Known[uint64]{Read: true, Value: withheld}, Known[uint64]{Read: true, Value: unseen}
	if count := mailrules.ReportWaiting(b.waits.facts); count.Known && b.current {
		out.Waiting, out.WaitingIsLeast = new(uint64(count.Count)), &count.IsLeast
		out.Oldest = Known[ReportCopy]{Read: b.oldestRead || b.oldest != nil, Value: b.oldest}
	}
	return out
}

func reportPlace(place mailrules.Position, logID string) *ReportPlace {
	out := &ReportPlace{Seq: place.Seq, LogSeq: place.LogSeq}
	if place.LogID != logID {
		out.LogID = place.LogID
	}
	return out
}

func heldBack(numbers mailrules.MailboxNumbers, own bool) (withheldNewest, passedUnseen *uint64) {
	if n := len(numbers.Withheld); n != 0 && numbers.Withheld[n-1].To > numbers.PlaceFor(!own).Seq {
		withheldNewest = &numbers.Withheld[n-1].To
	}
	unseen := numbers.PassedUnseen
	if !own && (unseen == nil || unseen.Seq <= numbers.OthersPlace.Seq) {
		unseen = numbers.OthersPassedUnseen
	}
	if unseen != nil {
		passedUnseen = &unseen.Seq
	}
	return withheldNewest, passedUnseen
}
