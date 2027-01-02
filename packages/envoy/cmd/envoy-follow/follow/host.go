package follow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

var (
	errNoTopic  = errors.New("no topic is left to follow")
	errStopping = errors.New("the program has not taken the gap, and the command stops")
)

type sessionOf interface {
	Change(changes ...nativeclient.TopicChange)
	SetRights(rights nativeclient.Rights)
}

type host struct {
	program string
	rights  nativeclient.Rights
	out     *handover
	say     func(line string)
	fails   func(error)
	session func() sessionOf
	newer   *newerCopy
	clock   clock.Clock
	isDue   chan struct{}

	mu      sync.Mutex
	list    *topicList
	savedAt time.Time
	hasAGap bool
	shown   string
	asks    []func(changes []nativeclient.TopicChange, known bool, err error)
}

func (h *host) Give(_ context.Context, given nativeclient.Item, answer func(nativeclient.Answer) uint64) error {
	if given.RecordOnly {
		answer(nativeclient.Never)
		return nil
	}
	i := &item{
		putOffs: given.PutOffs,
		handled: func() { answer(nativeclient.Handled) },
		putOff:  func() uint64 { return answer(nativeclient.NotNow) },
	}
	i.topic, i.eventID, i.body = bodyOf(given.Mail)
	switch m := given.Mail; {
	case m.Message != nil:
		i.isAlone = m.Message.GivenAt != 0
		h.judges(i, m.Message.Mail)
	case m.Unreadable != nil:
		h.judges(i, m.Unreadable.Mail)
	default:
		h.mu.Lock()
		h.hasAGap = true
		h.mu.Unlock()
		defer h.gapIsQueued()
	}
	if line := gapLine(given.Mail); line != "" {
		h.say(line)
	}
	h.out.add(i)
	return nil
}

func (h *host) judges(i *item, mail native.SessionMailCopy) {
	i.project, i.isOwn = mail.OriginProject, h.list.names(mail.OriginSubject)
	i.held = func() string {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.list.holds(mail)
	}
}

func (h *host) bringsTheGapOfTheRunBefore() {
	h.mu.Lock()
	isDue := h.list.owesGap && !h.hasAGap && h.clock.Now().Sub(h.savedAt) >= askedEvery
	h.mu.Unlock()
	if isDue {
		h.handsOnGaps(nativeclient.SessionNews{Missing: []nativeclient.MissingMail{{}}}, func(error) {})
		h.gapIsQueued()
	}
}

func (h *host) gapIsQueued() {
	h.mu.Lock()
	h.list.owes(false)
	h.hasAGap = false
	h.mu.Unlock()
	h.out.looksAgain()
}

func (h *host) Save(_ context.Context, n nativeclient.SessionNews, stored func(error)) {
	h.mu.Lock()
	bringsAGap := h.list.takes(n)
	h.hasAGap = h.hasAGap || bringsAGap || n.Gap != nil
	h.savedAt = h.clock.Now()
	report, isSettled, isEmpty, isDue := h.list.report(h.program), h.list.isSettled(), h.list.isEmpty(), h.list.isDue()
	isNews := isSettled && report != h.shown
	var refusals []string
	if isNews {
		h.shown = report
	} else if !isSettled {
		refusals = h.list.saysRefused(n.Refused)
	}
	h.mu.Unlock()
	if isDue {
		h.wakes()
	}
	for _, refusal := range refusals {
		h.say(refusal)
	}
	if isNews {
		h.say(strings.TrimSuffix(report, "\n"))
	}
	if isSettled && isEmpty {
		h.fails(errNoTopic)
	}
	if bringsAGap {
		n.Missing = append(slices.Clip(n.Missing), nativeclient.MissingMail{})
	}
	h.handsOnGaps(n, stored)
	if bringsAGap || n.Gap != nil {
		h.gapIsQueued()
	} else {
		h.out.looksAgain()
	}
}

func (h *host) handsOnGaps(n nativeclient.SessionNews, stored func(error)) {
	var gaps []*nativeclient.SessionGap
	for _, missing := range n.Missing {
		if missing.Project != "" && !missing.Since.IsZero() && missing.Until.IsZero() {
			h.say("messages of a project that has become private do not come since " + missing.Since.UTC().Format(time.RFC3339))
			continue
		}
		gaps = append(gaps, gapOf(missing))
	}
	if n.Gap != nil {
		gaps = append(gaps, n.Gap)
	}
	if len(gaps) == 0 {
		stored(nil)
		return
	}
	var left atomic.Int64
	var isAnswered sync.Once
	left.Store(int64(len(gaps)))
	items := make([]*item, len(gaps))
	for at, gap := range gaps {
		shown := &nativeclient.SessionItem{Gap: gap}
		h.say(gapLine(shown))
		i := &item{isAlone: true}
		i.handled = func() {
			if left.Add(-1) == 0 {
				isAnswered.Do(func() { stored(nil) })
			}
		}
		i.putOff = func() uint64 {
			isAnswered.Do(func() { stored(errStopping) })
			return 0
		}
		i.topic, i.eventID, i.body = bodyOf(shown)
		items[at] = i
	}
	h.out.addNext(items...)
}

func gapOf(missing nativeclient.MissingMail) *nativeclient.SessionGap {
	gap := native.SessionMailPageGap{GapID: uuid.Must(uuid.NewV7()).String(), Kind: native.SessionMailGapKindLost, OpenStart: missing.Since.IsZero()}
	if !gap.OpenStart {
		gap.Since = uint64(missing.Since.UnixMilli())
		gap.GapID = uuid.NewSHA1(uuid.Nil, fmt.Appendf(nil, "%s %d %d", missing.Project, gap.Since, missing.Until.UnixMilli())).String()
	}
	return &nativeclient.SessionGap{Gap: gap}
}

func (h *host) WholeList(_ context.Context, answer func([]nativeclient.TopicChange, bool, error)) {
	h.mu.Lock()
	h.asks = append(h.asks, answer)
	h.mu.Unlock()
	h.wakes()
}

func (h *host) wakes() {
	select {
	case h.isDue <- struct{}{}:
	default:
	}
}

func (h *host) watches(ctx context.Context) {
	for ctx.Err() == nil {
		if !h.owesChanges() {
			h.newer.watches(ctx)
		} else if h.newer.isAbsent(ctx) {
			h.changesTheList()
		}
		h.bringsTheGapOfTheRunBefore()
		next := h.clock.NewTimer(askedEvery)
		select {
		case <-next.C():
		case <-h.isDue:
		case <-ctx.Done():
		}
		next.Stop()
	}
}

func (h *host) owesChanges() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.asks) > 0 || h.list.isDue()
}

func (h *host) changesTheList() {
	h.mu.Lock()
	asks := h.asks
	h.asks = nil
	var changes []nativeclient.TopicChange
	if len(asks) > 0 {
		changes = h.list.whole()
	} else {
		changes = h.list.changes()
	}
	h.mu.Unlock()
	for _, answer := range asks {
		answer(changes, true, nil)
	}
	if len(asks) == 0 && len(changes) > 0 {
		h.session().Change(changes...)
	}
}

func (h *host) Tell(w nativeclient.Word) {
	since := w.Since.UTC().Format(time.RFC3339)
	switch w.Kind {
	case nativeclient.WordLastHandled:
		h.mu.Lock()
		h.list.handled = &w
		h.list.judgesTheRunBefore()
		h.mu.Unlock()
	case nativeclient.WordRightsWanted:
		h.session().SetRights(h.rights)
	case nativeclient.WordProjectGone:
		h.out.takeBack(w.Project)
		h.say("a project has become private, so its messages do not come any more")
	case nativeclient.WordMailStill:
		h.say("Envoy has not answered since " + since + ", so messages can be late")
	case nativeclient.WordMailMoves:
		h.say("Envoy answers again")
	case nativeclient.WordTopicsWait:
		h.say("Envoy has not said since " + since + " whether it takes " + strings.Join(w.Topics, ", "))
	case nativeclient.WordHeartbeatRefused:
		h.say(fmt.Sprintf("Envoy does not count this program as running: it says %q", w.Reason))
	case nativeclient.WordCallRefused:
		h.say(fmt.Sprintf("Envoy does not understand the call %q of this command, so the command can be too old", w.Reason))
	}
}
