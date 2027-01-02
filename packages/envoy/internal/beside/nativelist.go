package beside

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

const changeWait = 5 * time.Second

type ownMail struct {
	Changes         []nativeclient.TopicChange     `json:"changes,omitempty"`
	List            *nativeclient.SavedList        `json:"list,omitempty"`
	ListConfirmedAt time.Time                      `json:"list_confirmed_at"`
	PathChangeSaved string                         `json:"path_change_saved,omitempty"`
	ListWasAsked    bool                           `json:"list_was_asked,omitempty"`
	ProjectRecord   string                         `json:"project_record,omitempty"`
	Replaced        []nativeclient.ReplacedSession `json:"replaced,omitempty"`
	LeftOut         nativeclient.LeftOutSessions   `json:"left_out"`
}

func (o ownMail) topics() []string {
	if o.List == nil {
		return nil
	}
	return o.List.Topics
}

func (o ownMail) lastWish(topic string) *nativeclient.TopicChange {
	for i := range slices.Backward(o.Changes) {
		if o.Changes[i].Topic == topic {
			return &o.Changes[i]
		}
	}
	return nil
}

func (o ownMail) waitsFor(topic string) bool {
	wish := o.lastWish(topic)
	return wish != nil && !wish.Ends
}

func (o *ownMail) wish(topic string, ends, wasFollowed bool) nativeclient.TopicChange {
	one := nativeclient.TopicChange{ID: id.New(), Topic: topic, Ends: ends, WasFollowed: wasFollowed}
	o.Changes = append(o.Changes, one)
	return one
}

func (l *link) changeMail(edit func(*asked, *ownMail)) error {
	return l.change(func(a *asked) {
		own := a.Mail[l.session]
		own.Changes, own.Replaced = slices.Clone(own.Changes), slices.Clone(own.Replaced)
		edit(a, &own)
		if a.Mail == nil {
			a.Mail = map[string]ownMail{}
		}
		a.Mail[l.session] = own
	})
}

func (l *link) replaced() []string {
	earlier := without(l.wants().Conversations, []string{l.session})
	slices.Reverse(earlier)
	return earlier
}

func (l *link) startsEmpty() bool {
	var sources struct {
		Kind string `json:"kind"`
	}
	return json.Unmarshal(l.sources(), &sources) == nil && sources.Kind == "none"
}

func roleTopic(topic string) bool { return strings.HasPrefix(topic, contracts.RoleTopicPrefix) }

func (l *link) mailAtStart() (*nativeclient.SessionMail, error) {
	now := time.Now().UTC()
	isNew := l.isNew && l.startsEmpty()
	earlier := l.replaced()
	err := l.changeMail(func(a *asked, own *ownMail) {
		for session, other := range a.Mail {
			if session != l.session && now.Sub(other.ListConfirmedAt) > handledKept {
				delete(a.Mail, session)
			}
		}
		if own.ListConfirmedAt.IsZero() {
			own.ListConfirmedAt = now
		}
		known := own.Replaced
		own.Replaced = nil
		for _, session := range earlier {
			if native.ValidNativeSessionID(session) {
				one := nativeclient.ReplacedSession{Session: session}
				if at := slices.IndexFunc(known, func(r nativeclient.ReplacedSession) bool { return r.Session == session }); at >= 0 {
					one = known[at]
				}
				own.Replaced = append(own.Replaced, one)
			}
		}
		own.Replaced = append(own.Replaced, slices.DeleteFunc(known, func(r nativeclient.ReplacedSession) bool { return slices.Contains(earlier, r.Session) })...)
		own.Replaced = own.Replaced[:min(len(own.Replaced), native.SessionListMaxReplaces)]
		for _, topic := range forms(a.Topics) {
			wish := own.lastWish(topic)
			if wish == nil && !slices.Contains(own.topics(), topic) || wish != nil && wish.Ends {
				own.wish(topic, false, !isNew)
			}
		}
		for _, topic := range a.ending() {
			if !roleTopic(topic) {
				own.wish(topic, true, false)
			}
		}
		a.Leaving = slices.DeleteFunc(a.Leaving, func(topic string) bool { return !roleTopic(topic) })
	})
	if err != nil {
		return nil, err
	}
	all := l.wants()
	own := all.Mail[l.session]
	return &nativeclient.SessionMail{
		Changes: own.Changes, List: own.List, ListConfirmedAt: own.ListConfirmedAt, PathChangeSaved: own.PathChangeSaved, ListWasAsked: own.ListWasAsked,
		ProjectRecord: own.ProjectRecord, ProjectRecordLost: all.Unread && own.ProjectRecord == "", IsNew: isNew, Replaced: own.Replaced, LeftOut: own.LeftOut,
	}, nil
}

func (l *link) takeChangesBack() error {
	if len(l.wants().Mail[l.session].Changes) == 0 {
		return nil
	}
	return l.changeMail(func(a *asked, own *ownMail) {
		for _, one := range own.Changes {
			if one.Ends && !slices.Contains(forms(a.Topics), one.Topic) && !slices.Contains(a.Leaving, one.Topic) {
				a.Leaving = append(a.Leaving, one.Topic)
			}
		}
		own.Changes = nil
	})
}

func (n *nativeSide) changeTopics(edit func(*asked), follow, end []string) (waits []string, err error) {
	n.saving.Lock()
	defer n.saving.Unlock()
	var made []nativeclient.TopicChange
	err = n.l.changeMail(func(a *asked, own *ownMail) {
		before := forms(a.Topics)
		edit(a)
		after := forms(a.Topics)
		for _, topic := range forms(follow) {
			wish := own.lastWish(topic)
			switch {
			case !slices.Contains(after, topic), wish == nil && slices.Contains(own.topics(), topic):
			case wish != nil && !wish.Ends:
				waits = append(waits, wish.ID)
			default:
				made = append(made, own.wish(topic, false, slices.Contains(before, topic)))
			}
		}
		for _, topic := range forms(end) {
			wish := own.lastWish(topic)
			switch {
			case slices.Contains(after, topic):
			case wish != nil && wish.Ends:
				waits = append(waits, wish.ID)
			case wish != nil, slices.Contains(own.topics(), topic), slices.Contains(before, topic):
				made = append(made, own.wish(topic, true, false))
			}
		}
	})
	if err != nil {
		return nil, err
	}
	n.session.Change(made...)
	for _, one := range made {
		waits = append(waits, one.ID)
	}
	return waits, nil
}

func (n *nativeSide) unfollowed(topics []string) {
	_, err := n.changeTopics(func(a *asked) {
		a.Topics = slices.DeleteFunc(a.Topics, func(topic string) bool { return listedAs(topic, topics) })
	}, nil, topics)
	if err != nil {
		n.l.Log.Error("a removed subscription is not on the disk", "topics", topics, "error", err)
	}
}

func (n *nativeSide) ask(ctx context.Context, edit func(*asked), follow, end []string) (trouble string, err error) {
	n.asks(follow)
	defer n.asks(nil)
	waits, err := n.changeTopics(edit, follow, end)
	if err != nil {
		return "", err
	}
	late := time.NewTimer(changeWait)
	defer late.Stop()
	for {
		n.mu.Lock()
		saved := n.saved
		n.mu.Unlock()
		waiting := n.l.wants().Mail[n.l.session].Changes
		if !slices.ContainsFunc(waiting, func(c nativeclient.TopicChange) bool { return slices.Contains(waits, c.ID) }) {
			return "", nil
		}
		select {
		case <-saved:
			continue
		case <-ctx.Done():
		case <-n.over:
		case <-late.C:
		}
		return noAnswer, nil
	}
}

func (n *nativeSide) asks(topics []string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.asking = topics
}

func (n *nativeSide) WholeList(_ context.Context, answer func(changes []nativeclient.TopicChange, known bool, err error)) {
	n.saves.Go(func() {
		<-n.ready
		n.saving.Lock()
		defer n.saving.Unlock()
		var all []nativeclient.TopicChange
		known := true
		err := n.l.changeMail(func(a *asked, own *ownMail) {
			known = !a.Unread
			for _, topic := range forms(a.Topics) {
				if wish := own.lastWish(topic); wish != nil && !wish.Ends {
					all = append(all, *wish)
					continue
				}
				all = append(all, own.wish(topic, false, true))
			}
		})
		answer(all, known, err)
	})
}

func (n *nativeSide) Save(_ context.Context, said nativeclient.SessionNews, stored func(error)) {
	n.saves.Go(func() {
		<-n.ready
		told, err := n.save(said, stored)
		if err != nil {
			n.l.Log.Error("what Envoy says of the agent's topics is not on the disk", "error", err)
			return
		}
		for _, one := range told {
			n.l.say(one)
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		close(n.saved)
		n.saved = make(chan struct{})
	})
}

func (n *nativeSide) save(said nativeclient.SessionNews, stored func(error)) (told []news, err error) {
	n.mu.Lock()
	asking := n.asking
	n.mu.Unlock()
	confirmed := n.session.MailStatus().ListConfirmedAt
	n.saving.Lock()
	defer n.saving.Unlock()
	var made []nativeclient.TopicChange
	err = n.l.changeMail(func(a *asked, own *ownMail) {
		words := own.keep(said)
		if confirmed.After(own.ListConfirmedAt) {
			own.ListConfirmedAt = confirmed
		}
		if said.List != nil {
			a.Unread = false
		}
		words = append(words, a.takeOn(own, said.TakenOn)...)
		gone, ended := a.takeOff(own, said, asking)
		words, made = append(words, gone...), ended
		if said.FollowsGone {
			a.Topics = slices.DeleteFunc(a.Topics, func(topic string) bool { return !own.waitsFor(topic) })
			words = append(words, followsGone)
		}
		if said.Gap != nil {
			words = append(words, gapWords(*said.Gap, n.l.session, own.topics()))
		}
		for _, one := range said.Missing {
			words = append(words, missingWords(one))
		}
		for _, one := range said.Replaced {
			words = append(words, a.replacedWords(one))
		}
		for _, text := range words {
			if text != "" {
				told = append(told, news{ID: "envoy-news:" + id.New(), Text: text})
			}
		}
		a.News = append(a.News, told...)
	})
	if err == nil {
		n.session.Change(made...)
	}
	stored(err)
	return told, err
}

func (o *ownMail) keep(said nativeclient.SessionNews) (words []string) {
	o.Changes = slices.DeleteFunc(slices.Concat(said.Changes, o.Changes), func(c nativeclient.TopicChange) bool {
		return slices.Contains(said.Answered, c.ID) || !c.Ends && c.WasFollowed && slices.ContainsFunc(said.TakenOff, func(one nativeclient.TopicNotice) bool {
			return one.Topic == c.Topic && one.Reason != reasonElsewhere
		})
	})
	if said.List != nil {
		o.List = said.List
	}
	o.ListWasAsked = (o.ListWasAsked || said.ListWasAsked) && !said.ListAskIsOver
	o.PathChangeSaved = cmp.Or(said.PathChangeSaved, o.PathChangeSaved)
	o.ProjectRecord = cmp.Or(said.ProjectRecord, o.ProjectRecord)
	if said.FollowsGone && o.List != nil {
		o.List = &nativeclient.SavedList{At: o.List.At}
	}
	for _, one := range said.Replaced {
		o.replace(one)
	}
	if gap := said.Gap; gap != nil {
		o.replacedBack(gap.Gap)
	}
	if said.LeftOut != nil {
		o.LeftOut = *said.LeftOut
		words = append(words, leftOutWords(o.LeftOut))
	}
	return words
}

func (o *ownMail) replace(one nativeclient.ReplacedSession) {
	at := slices.IndexFunc(o.Replaced, func(r nativeclient.ReplacedSession) bool { return r.Session == one.Session })
	if at < 0 {
		o.Replaced = append(o.Replaced, one)
		return
	}
	o.Replaced[at] = one
}

func (o *ownMail) replacedBack(gap native.SessionMailPageGap) {
	if gap.Kind != native.SessionMailGapKindWentBack {
		return
	}
	for i := range o.Replaced {
		if o.Replaced[i].Session == gap.Session {
			o.Replaced[i] = nativeclient.ReplacedSession{Session: gap.Session, Answer: nativeclient.ReplacedWentBack}
		}
	}
}

func (a *asked) takeOn(own *ownMail, added []nativeclient.TopicNotice) (words []string) {
	var fresh []nativeclient.TopicNotice
	for _, one := range added {
		for i := range own.Changes {
			if c := &own.Changes[i]; c.Topic == one.Topic && !c.Ends {
				c.WasFollowed = false
			}
		}
		if slices.Contains(forms(a.Topics), one.Topic) || roleTopic(one.Topic) || strings.HasPrefix(one.Topic, contracts.AgentTopicPrefix) {
			continue
		}
		fresh = append(fresh, one)
		a.Topics = append(a.Topics, one.Topic)
		a.Refused = slices.DeleteFunc(a.Refused, func(r TopicRefusal) bool { return r.Topic == one.Topic })
	}
	all := slices.Clone(a.Topics)
	a.Topics = slices.DeleteFunc(a.Topics, func(topic string) bool {
		isFresh := slices.ContainsFunc(fresh, func(one nativeclient.TopicNotice) bool { return one.Topic == topic })
		return isFresh && slices.Contains(all, topic+".>")
	})
	return takenOnWords(fresh)
}

func (a *asked) takeOff(own *ownMail, said nativeclient.SessionNews, asking []string) (words []string, ended []nativeclient.TopicChange) {
	reasons := map[string]string{}
	var gone []string
	lose := func(topic, reason string) {
		if !own.waitsFor(topic) {
			gone, reasons[topic] = append(gone, topic), reason
		}
	}
	for _, one := range said.Refused {
		lose(one.Topic, refusedReason(one.Reason, one.Instead))
	}
	for _, one := range said.TakenOff {
		lose(one.Topic, worded(refusedBecause, one.Reason))
	}
	var rest []string
	for _, topic := range slices.Clone(a.Topics) {
		by := slices.IndexFunc(gone, func(each string) bool { return listedAs(topic, []string{each}) })
		if by < 0 {
			continue
		}
		reason := reasons[gone[by]]
		a.Topics = without(a.Topics, []string{topic})
		rest = append(rest, topic)
		shown := reason
		if reason == reasonElsewhere {
			shown = "another program of this session ended it"
		}
		a.Refused = append(slices.DeleteFunc(a.Refused, func(r TopicRefusal) bool { return r.Topic == topic }), TopicRefusal{topic, shown})
		if !slices.Contains(asking, topic) {
			words = append(words, goneWords(topic, reason))
		}
	}
	for _, topic := range without(forms(rest), slices.Concat(gone, forms(a.Topics))) {
		if own.waitsFor(topic) || slices.Contains(own.topics(), topic) {
			ended = append(ended, own.wish(topic, true, false))
		}
	}
	return words, ended
}
