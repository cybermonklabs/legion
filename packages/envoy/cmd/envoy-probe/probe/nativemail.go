package probe

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

const topicPrefix = "notifications.team.envoy-probe."

const (
	// TopicFollowed and TopicMissing say whether the session of NativeSessionSetting follows its own
	// topic on the mail path that it is on, and TopicRefused that the read service refuses it.
	TopicFollowed = "followed"
	TopicMissing  = "missing"
	TopicRefused  = "refused"
)

// GapProject is the code of a gap for the time in which the session of NativeSessionSetting had no right
// to a project. The code of every other gap is the read service's own word.
const GapProject = "project"

func (n *nativeSession) saysTopics(mailPath string, topics []string, refusal string) {
	l := line{Event: "topics", Session: n.id, Topic: n.topic, Topics: slices.Sorted(slices.Values(topics)), MailPath: mailPath, Result: TopicMissing, Code: refusal}
	switch {
	case slices.Contains(topics, n.topic):
		l.Result = TopicFollowed
	case refusal != "":
		l.Result = TopicRefused
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	said := fmt.Sprint(l.MailPath, l.Result, l.Code, l.Topics)
	if n.over || said == n.topicsSaid {
		return
	}
	n.topicsSaid = said
	l.At = new(n.clock.Now())
	n.out.write(l)
}

type nativeMail struct {
	n         *nativeSession
	asksTopic bool
}

func (m *nativeMail) receives(body string, answer func(nativeclient.Answer) uint64) {
	m.n.receives(frame{data: []byte(body), mailPath: MailPathNative, reply: func(word string) error {
		if word == bus.RelayReplyDone {
			answer(nativeclient.Handled)
		}
		return nil
	}})
}

func (m *nativeMail) Give(_ context.Context, item nativeclient.Item, answer func(nativeclient.Answer) uint64) error {
	switch mail := item.Mail; {
	case item.RecordOnly:
		answer(nativeclient.Never)
	case mail == nil:
		m.giveRoleItem(item, answer)
	case mail.Message != nil:
		m.receives(mail.Message.Mail.Body, answer)
	case mail.Gap != nil:
		m.saysGap(mail.Gap.Gap)
		answer(nativeclient.Handled)
	case mail.Unreadable != nil:
		m.n.out.write(line{Event: "unreadable", Session: m.n.id, MailPath: MailPathNative, ID: mail.Unreadable.MessageID, At: new(m.n.clock.Now())})
		answer(nativeclient.Handled)
	}
	return nil
}

func (m *nativeMail) saysGap(gap native.SessionMailPageGap) {
	var since time.Time
	if gap.Since != 0 {
		since = time.UnixMilli(int64(gap.Since))
	}
	m.saysMissing(line{Code: gap.Kind}, since, time.Time{})
}

func (m *nativeMail) saysMissing(l line, since, until time.Time) {
	l.Event, l.Session, l.MailPath, l.At = "gap", m.n.id, MailPathNative, new(m.n.clock.Now())
	if !since.IsZero() {
		l.Since = new(since.UTC())
	}
	if !until.IsZero() {
		l.Until = new(until.UTC())
	}
	m.n.out.write(l)
}

func (m *nativeMail) Tell(word nativeclient.Word) {
	switch word.Kind {
	case nativeclient.WordRightsWanted:
		m.n.client.Wake()
	case nativeclient.WordMailStill, nativeclient.WordCallRefused:
		m.n.log.Warn("envoy-probe: the third session gets no mail on the native path now", "session", m.n.id, "word", word.Kind, "reason", word.Reason)
	case nativeclient.WordMailMoves:
		m.n.log.Info("envoy-probe: the third session gets its mail on the native path again", "session", m.n.id)
	case nativeclient.WordNotAllowed, nativeclient.WordNoRights, nativeclient.WordStill:
		m.n.hearsTrouble(word)
	case nativeclient.WordHeld, nativeclient.WordMoves:
		m.n.hearsTrouble(nativeclient.Word{})
	}
}

func (n *nativeSession) hearsTrouble(word nativeclient.Word) {
	trouble := string(word.Kind) + word.Reason
	n.mu.Lock()
	said := n.trouble == trouble
	n.trouble = trouble
	n.mu.Unlock()
	if said || trouble == "" {
		return
	}
	n.log.Warn("envoy-probe: the native path does not serve the third session or its role now", "session", n.id, "role", n.roleName, "word", word.Kind, "reason", word.Reason)
}

func (m *nativeMail) Save(_ context.Context, news nativeclient.SessionNews, stored func(error)) {
	defer stored(nil)
	if news.Gap != nil {
		m.saysGap(news.Gap.Gap)
	}
	for _, missing := range news.Missing {
		m.saysMissing(line{Code: GapProject, Project: missing.Project}, missing.Since, missing.Until)
	}
	isOurs := func(r nativeclient.TopicRefusal) bool { return r.Topic == m.n.topic }
	if i := slices.IndexFunc(news.Refused, isOurs); i >= 0 {
		m.n.saysTopics(MailPathNative, nil, news.Refused[i].Reason)
		return
	}
	if news.List == nil {
		return
	}
	m.n.saysTopics(MailPathNative, news.List.Topics, "")
	if !slices.Contains(news.List.Topics, m.n.topic) && !m.asksTopic {
		m.asksTopic = true
		m.n.change(nativeclient.TopicChange{ID: id.New(), Topic: m.n.topic})
	}
}

func (m *nativeMail) WholeList(_ context.Context, answer func([]nativeclient.TopicChange, bool, error)) {
	m.asksTopic = false
	answer(nil, false, nil)
}

func (n *nativeSession) change(change nativeclient.TopicChange) {
	n.mu.Lock()
	session := n.session
	n.mu.Unlock()
	if session != nil {
		session.Change(change)
	}
}

func (n *nativeSession) handlesPaths(ctx context.Context) {
	defer close(n.ended)
	leave := func() {}
	onListener := false
	for ctx.Err() == nil {
		n.mu.Lock()
		offer := n.offer
		n.mu.Unlock()
		switch {
		case offer == offerWithheld && !onListener:
			n.stop()
			leave, onListener = n.goesToListener(ctx), true
		case offer == offerMade:
			leave()
			leave, onListener = func() {}, false
			n.start()
		}
		select {
		case <-n.turn:
		case <-ctx.Done():
		}
	}
	n.mu.Lock()
	n.over = true
	n.mu.Unlock()
	leave()
	n.stop()
}

func (n *nativeSession) goesToListener(ctx context.Context) (leave func()) {
	n.mu.Lock()
	n.topicsSaid = ""
	n.mu.Unlock()
	stay, cancel := context.WithCancel(ctx)
	left := make(chan struct{})
	go func() {
		defer close(left)
		n.listens(stay)
	}()
	return func() {
		cancel()
		<-left
	}
}

func (n *nativeSession) start() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.session != nil || n.rights.Context == "" {
		return
	}
	session, err := nativeclient.Start(nativeclient.Config{
		Session: n.id, ClientInstanceID: n.instance, Host: &nativeMail{n: n}, Rights: n.rights, Dial: n.dial,
		Presence: func() native.Presence { return n.presence }, Clock: n.clock, Log: slog.New(slog.DiscardHandler),
		Mail: &nativeclient.SessionMail{ListConfirmedAt: n.clock.Now()},
	})
	if err != nil {
		n.say(NativeLost, codeSignIn, err.Error())
		return
	}
	n.session = session
	if n.roleName != "" {
		_ = session.Claim(n.role, true)
	}
}

func (n *nativeSession) stop() {
	n.mu.Lock()
	session := n.session
	n.session = nil
	n.mu.Unlock()
	if session == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer time.AfterFunc(requestTimeout, cancel).Stop()
	session.Stop(ctx)
}
