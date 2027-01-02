package beside

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

var errLeaving = errors.New("this program takes no mail any more")

type source struct{ putOffs uint64 }

type given struct {
	item   nativeclient.Item
	word   *nativeclient.Word
	answer func(nativeclient.Answer) (putOffs uint64)
	source *source
	shown  string
	said   bool
}

func (g *given) isOf(project string) bool {
	switch item := g.item; {
	case item.Role.Project == project:
		return true
	case item.Copy != nil:
		return item.Copy.OriginProject == project
	case item.Mail != nil && item.Mail.Message != nil:
		return item.Mail.Message.Mail.OriginProject == project
	}
	return false
}

func (n *nativeSide) Give(_ context.Context, item nativeclient.Item, answer func(nativeclient.Answer) (putOffs uint64)) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.leaving {
		return errLeaving
	}
	g := &given{item: item, answer: answer, source: n.sourceOf(item)}
	n.open = append(n.open, g)
	n.enqueue(g)
	return nil
}

func (n *nativeSide) sourceOf(item nativeclient.Item) *source {
	if item.Mail != nil && item.Mail.Message != nil && item.Mail.Message.GivenAt != 0 {
		return &source{}
	}
	if n.sources[item.Role] == nil {
		n.sources[item.Role] = &source{}
	}
	return n.sources[item.Role]
}

func (n *nativeSide) enqueue(g *given) {
	n.queue = append(n.queue, g)
	select {
	case n.more <- struct{}{}:
	default:
	}
}

func (n *nativeSide) work(ctx context.Context) {
	for {
		n.mu.Lock()
		var next *given
		if len(n.queue) > 0 {
			next, n.queue = n.queue[0], n.queue[1:]
		}
		n.mu.Unlock()
		switch {
		case next == nil:
			select {
			case <-ctx.Done():
				return
			case <-n.more:
			}
		case next.word != nil:
			n.hear(*next.word)
		default:
			n.take(next)
		}
	}
}

func (n *nativeSide) say(g *given, answer nativeclient.Answer) {
	if g.said {
		return
	}
	g.said = true
	n.open = slices.DeleteFunc(n.open, func(each *given) bool { return each == g })
	g.source.putOffs = max(g.source.putOffs, g.answer(answer))
}

func (n *nativeSide) says(g *given, answer nativeclient.Answer) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.say(g, answer)
}

func (n *nativeSide) isPutOff(g *given) bool {
	if !g.said && g.item.PutOffs < g.source.putOffs {
		n.say(g, nativeclient.NotNow)
	}
	return g.said
}

func (n *nativeSide) withdraw(g *given) bool {
	if g.shown == "" {
		return true
	}
	if !n.l.withdraw(g.shown) {
		return false
	}
	n.l.mail.withdrawn(g.shown)
	return true
}

func (n *nativeSide) takeBack(of func(*given) bool) {
	for _, g := range slices.Backward(slices.Clone(n.open)) {
		if !of(g) {
			continue
		}
		if !n.withdraw(g) {
			return
		}
		n.say(g, nativeclient.NotNow)
	}
}

func (n *nativeSide) losesProject(project string) {
	open := slices.Clone(n.open)
	oldest := map[*source]int{}
	for i, g := range slices.Backward(open) {
		if g.isOf(project) {
			oldest[g.source] = i
		}
	}
	stuck := map[*source]bool{}
	for i, g := range slices.Backward(open) {
		first, is := oldest[g.source]
		if !is || i < first || stuck[g.source] && !g.isOf(project) {
			continue
		}
		if !n.withdraw(g) {
			stuck[g.source] = true
			continue
		}
		n.say(g, nativeclient.NotNow)
	}
}

func (n *nativeSide) take(g *given) {
	switch item := g.item; {
	case !item.Gap.IsZero():
		n.note(g, fmt.Sprint("envoy-gap:", item.Role, ":", item.Gap.UnixMilli()), roleGapWords(item.Role.Name, item.Gap))
	case item.Unreadable != nil:
		n.note(g, "envoy-unreadable:"+item.Unreadable.MessageID, unreadableWords(item.Unreadable.MessageID+" to role "+item.Role.Name, false, 0))
	case item.Copy != nil:
		d := &delivery{key: item.Copy.ID, topic: contracts.AgentTopicPrefix + n.l.session, envelope: item.Copy.Envelope, role: contracts.RoleClaimKey(item.Role.Project, item.Role.Name)}
		d.digest = item.Copy.Digest
		mode, err := native.DeliveryMode(item.Copy.Envelope.Payload)
		n.show(g, d, 0, item.RecordOnly || err != nil || mode != "" && !slices.Contains(n.l.capabilities(), mode), func(m *Message) {
			if item.Copy.Repeat {
				m.add(mayBeARepeat)
			}
		})
	case item.Mail != nil && item.Mail.Gap != nil:
		n.note(g, "envoy-gap:"+item.Mail.Gap.Gap.GapID, gapWords(*item.Mail.Gap, n.l.session, n.l.wants().Mail[n.l.session].topics()))
	case item.Mail != nil && item.Mail.Unreadable != nil:
		one := item.Mail.Unreadable
		n.note(g, "envoy-unreadable:"+firstOf(one.MessageID, fmt.Sprint(one.Mail.Session, ":", one.Mail.Seq)), unreadableWords(one.MessageID, one.NewerFormat, one.Format))
	case item.Mail != nil && item.Mail.Message != nil:
		one := item.Mail.Message
		d := &delivery{key: one.Mail.MessageID, topic: one.Mail.OriginSubject, envelope: one.Envelope, inherits: one.Mail.Session != "" && one.Mail.Session != n.l.session}
		d.digest = one.Mail.PublicationDigest
		n.show(g, d, one.GivenAt, item.RecordOnly, func(m *Message) {
			if one.CIEvent != nil {
				m.add(ciEventWords(*one.CIEvent))
			}
			isElsewhere := one.Mail.HandledElsewhere == native.SessionHandledElsewhereYes
			m.Quiet = m.Quiet || isElsewhere
			switch {
			case one.GivenAt != 0:
				m.add(givenAgain)
			case isElsewhere:
				m.add(handledElsewhere)
			case one.Mail.HandledElsewhere == native.SessionHandledElsewhereMaybe:
				m.add(mayBeARepeat)
			}
		})
	default:
		n.says(g, nativeclient.NotNow)
	}
}

func (m *Message) add(line string) { m.Blocks = append(m.Blocks, textBlocks(line)...) }

func (n *nativeSide) show(g *given, d *delivery, givenAt uint64, recordOnly bool, edit func(*Message)) {
	mail := n.l.mail
	if !mail.wants(d) {
		n.says(g, nativeclient.Handled)
		return
	}
	id, err := mail.idOf(d)
	if err != nil {
		n.says(g, nativeclient.NotNow)
		return
	}
	if givenAt != 0 {
		id += "#" + strconv.FormatUint(givenAt, 10)
	}
	record := mail.cfg.handled
	if answer, is := record.answer(id); is {
		n.says(g, answer)
		return
	}
	n.mu.Lock()
	putOff := n.isPutOff(g)
	n.mu.Unlock()
	if putOff {
		return
	}
	if recordOnly {
		answer := nativeclient.Never
		if err := record.add(id, true); err != nil {
			n.l.Log.Error("that a message is refused is not on the disk", "message", id, "error", err)
			answer = nativeclient.NotNow
		}
		n.says(g, answer)
		return
	}
	mail.unfollows(d)
	d.done = func(err error) {
		if err != nil {
			n.says(g, nativeclient.NotNow)
			return
		}
		n.says(g, nativeclient.Handled)
	}
	if errand, is := mail.errandOf(d); is {
		mail.run(d, id, errand)
		return
	}
	message := mail.message(d, id)
	edit(&message)
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.isPutOff(g) {
		return
	}
	g.shown = id
	mail.mu.Lock()
	defer mail.mu.Unlock()
	mail.put(d, message)
}

func (n *nativeSide) note(g *given, id, text string) {
	record := n.l.mail.cfg.handled
	if answer, is := record.answer(id); is {
		n.says(g, answer)
		return
	}
	n.mu.Lock()
	putOff := n.isPutOff(g)
	if !putOff && n.l.terminal != nil {
		g.shown = id
		n.l.terminal.tell(Message{ID: id, Blocks: textBlocks(text), Quiet: true}, func(refused string) {
			answer := nativeclient.NotNow
			if refused == "" && record.add(id, false) == nil {
				answer = nativeclient.Handled
			}
			n.says(g, answer)
		})
		n.mu.Unlock()
		return
	}
	n.mu.Unlock()
	if putOff {
		return
	}
	one := news{ID: id, Text: text}
	err := n.l.change(func(a *asked) {
		if !slices.ContainsFunc(a.News, func(each news) bool { return each.ID == id }) {
			a.News = append(a.News, one)
		}
	})
	if err == nil {
		n.l.say(one)
		err = record.add(id, false)
	}
	if err != nil {
		n.l.Log.Error("a word of Envoy about the agent's mail is not on the disk", "about", id, "error", err)
		n.says(g, nativeclient.NotNow)
		return
	}
	n.says(g, nativeclient.Handled)
}
