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

	mu    sync.Mutex
	list  *topicList
	shown string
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
		i.project, i.isAlone = m.Message.Mail.OriginProject, m.Message.GivenAt != 0
	case m.Unreadable != nil:
		i.project = m.Unreadable.Mail.OriginProject
	}
	if line := gapLine(given.Mail); line != "" {
		h.say(line)
	}
	h.out.add(i)
	return nil
}

func (h *host) Save(_ context.Context, n nativeclient.SessionNews, stored func(error)) {
	h.mu.Lock()
	changes := h.list.takes(n)
	report, isSettled, isEmpty := h.list.report(h.program), h.list.isSettled(), h.list.isEmpty()
	isNews := isSettled && report != h.shown
	var refusals []string
	if isNews {
		h.shown = report
	} else if !isSettled {
		refusals = h.list.saysRefused(n.Refused)
	}
	h.mu.Unlock()
	if len(changes) > 0 {
		h.session().Change(changes...)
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
	h.handsOnGaps(n, stored)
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
	for _, i := range slices.Backward(items) {
		h.out.addNext(i)
	}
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
	changes := h.list.whole()
	h.mu.Unlock()
	answer(changes, true, nil)
}

func (h *host) Tell(w nativeclient.Word) {
	since := w.Since.UTC().Format(time.RFC3339)
	switch w.Kind {
	case nativeclient.WordRightsWanted:
		h.session().SetRights(h.rights)
	case nativeclient.WordProjectGone:
		h.out.takeBack(w.Project)
		h.say("a project has become private, so its messages do not come any more")
	case nativeclient.WordMailStill:
		h.say("Envoy has not answered since " + since + ", so no message comes")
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
