//go:build natslive

package catchup_test

import (
	"encoding/json"
	"errors"
	"maps"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	secret        = "SECRET"
	privateKeys   = "$KV." + bus.PrivateProjectsBucket + "."
	privateStream = "KV_" + bus.PrivateProjectsBucket
	readingCounts = 61 * time.Second
)

var fromSlack = posted{subject: contracts.SlackSubject("T1", "C1", "message"), source: "slack", payload: secret}

var ofAFullMember = func() native.CanonicalScope {
	scope := fullScope
	scope.Member = native.TokenMemberFull
	return scope
}()

func issueEvent(project, payload string) posted { return eventOf(project, project+"-1", payload) }

func eventOf(project, issue, payload string) posted {
	return posted{
		subject: contracts.DispatchIssueSubject(project, issue, "issue.updated"), source: "dispatch",
		payload: `{"type":"issue.updated","issue_key":"` + issue + `","actor":{"kind":"user","id":"alice"},"payload":` + payload + `}`,
	}
}

func (h *mailHub) privateKey(name string) uint64 {
	h.t.Helper()
	return testnats.LastSequence(h.t, h.admin, bus.PrivateProjectsBucket, name)
}

func (h *mailHub) public(project string) {
	h.t.Helper()
	require.NoError(h.t, kvpublish.Delete(testnats.Context(h.t), h.admin, privateKeys+project, h.privateKey(project)))
}

func (p *program) hides(seq uint64) uint64 {
	p.hidden[seq] = true
	return seq
}

func (p *program) requireNoSecret(page native.SessionMailPage) {
	p.h.t.Helper()
	text, err := json.Marshal(page)
	require.NoError(p.h.t, err)
	require.NotContains(p.h.t, string(text), secret)
}

func (p *program) requireWaits(got ...uint64) {
	t := p.h.t
	t.Helper()
	p.connects()
	page := native.SessionMailPage{More: true}
	for page.More {
		var answered bool
		page, answered = p.asksOnce(0)
		require.True(t, answered)
	}
	require.Equal(t, append([]uint64{}, got...), append([]uint64{}, p.got[p.id]...))
	require.True(t, page.RetryAfterMs >= 5000 && page.RetryAfterMs <= 30_000, "%d", page.RetryAfterMs)
}

func (s *mailSession) beatsWithoutMail() {
	t := s.h.t
	t.Helper()
	record, id := presenceOf(sessionID(s.id), "instance-"+s.id), newRequestID()
	body, err := native.EncodeHeartbeatRequest(native.HeartbeatRequest{RequestID: id, Presence: &record})
	require.NoError(t, err)
	answer := s.beatsWith(id, body)
	require.Equal(t, native.HeartbeatPresenceStands, answer.Presence, "%+v", answer.Refusal)
	require.Nil(t, answer.Mail)
}

func TestNoAnswerHoldsWhatTheSessionMayNotSee(t *testing.T) {
	const loses, limited, turned, entitled = "ses_loses", "ses_limited", "ses_turned", "ses_entitled"
	h := startMailHub(t, everyone)
	h.private("ALPHA", "PRIV")
	l := h.login(everyone)
	first := h.run(runsAs{old: h.box})
	wide := fullScope
	wide.Projects = []string{"ALPHA", "PRIV"}

	a := l.of(loses).with(wide)
	a.signIn(ownTopic)
	h.fanoutReads(loses)
	secretly := h.keeps(loses, issueEvent("PRIV", `{"title":"`+secret+`"}`)).Seq
	own := h.keeps(loses, issueEvent("ALPHA", `{"title":"open"}`)).Seq
	speaks := h.keeps(loses, issueEvent("ALPHA", `{"blocked_by":["PRIV-3","ALPHA-2"]}`)).Seq
	before := a.program(first)
	before.reads()
	require.Equal(t, []uint64{secretly, own, speaks}, before.got[loses], "with the right to the project")
	stood := h.lastEntry(loses)
	narrow := l.of(loses)
	narrow.insists(native.SessionListStatusStored, startOn(&native.SessionListBase{LogID: h.logName(), ListSeq: stood.seq, Write: stood.Write}), first)
	h.fanoutReads(loses)
	after := narrow.program(first)
	after.hides(secretly)
	page := after.reads()
	require.Equal(t, []uint64{own, speaks}, after.got[loses])
	after.requireNoSecret(page)
	require.NotContains(t, page.Copies[1].Body, "PRIV-3", "what a text says of the lost project is cut out")
	require.Contains(t, page.Copies[1].Body, "ALPHA-2")

	b := l.of(limited)
	b.signIn(ownTopic)
	h.fanoutReads(limited)
	p := b.program(first)
	var shown []uint64
	for _, each := range []struct {
		sees bool
		posted
	}{
		{true, posted{payload: "straight to the session"}},
		{false, fromSlack},
		{true, issueEvent("ALPHA", `{"title":"open"}`)},
		{false, issueEvent("BETA", `{"title":"`+secret+`"}`)},
		{false, issueEvent("PRIV", `{"title":"`+secret+`"}`)},
		{false, posted{subject: otherMail, source: "github", payload: `{"ref":"` + secret + `"}`}},
		{false, posted{subject: "notifications.team.standup", payload: secret}},
		{false, posted{subject: "notifications.ghostwispr.m1.text", payload: secret}},
	} {
		seq := h.keeps(limited, each.posted).Seq
		if each.sees {
			shown = append(shown, seq)
			continue
		}
		p.hides(seq)
	}
	page = p.reads()
	require.Equal(t, shown, p.got[limited], "an agent of a member who sees only some projects gets those and its direct mail alone")
	p.requireNoSecret(page)

	c := l.of(turned).with(ofAFullMember)
	c.signIn(ownTopic)
	withRight := ofAFullMember
	withRight.Projects = []string{"ALPHA", "LATER"}
	k := l.of(entitled).with(withRight)
	k.signIn(ownTopic)
	h.fanoutReads(turned, entitled)
	waits := h.keeps(turned, issueEvent("LATER", `{"title":"`+secret+`"}`)).Seq
	stays := h.keeps(entitled, issueEvent("LATER", `{"title":"open"}`)).Seq
	require.NoError(t, first.stop(t))
	full := h.run(runsAs{old: h.box})
	d := c.program(full)
	d.reads()
	require.Equal(t, []uint64{waits}, d.got[turned])
	h.private("LATER")
	full.knowsList(t, visible.ListWhole, "ALPHA", "LATER", "PRIV")
	d.connects()
	d.hides(waits)
	d.requireNoSecret(d.reads())
	require.Empty(t, d.got[turned], "the project has turned private while its copy waited")
	still := k.program(full)
	still.reads()
	require.Equal(t, []uint64{stays}, still.got[entitled], "with the right to the project its copy still comes")

	require.NoError(t, full.stop(t))
	h.public("LATER")
	network := testnats.StartProxy(t, h.store.URLs()[0])
	slow := h.run(runsAs{url: network.URL(), old: h.box})
	require.Equal(t, []uint64{waits}, numbersOf(c.mail(nil)))
	held := network.Withhold(mailboxRead, "")
	answer := c.asksForMail(native.SessionMailRequest{})
	testwait.Receive(t, "the page to stand still while it reads the copy", held.Held())
	h.private("LATER")
	slow.knowsList(t, visible.ListWhole, "ALPHA", "LATER", "PRIV")
	held.Release()
	got := answer()
	require.Nil(t, got.Refusal, "%+v", got.Refusal)
	require.Empty(t, numbersOf(*got.Result), "the project has turned private while the page was read")
	require.NoError(t, slow.stop(t))

	hasIt := h.keeps(limited, issueEvent("ALPHA", `{"title":"open"}`)).Seq
	p.hides(hasIt)
	closes := h.run(runsAs{old: h.box, mayFollow: []string{publicTopic}})
	narrow = l.of(limited)
	e := narrow.program(closes)
	e.hidden = maps.Clone(p.hidden)
	waitsAfterDirectMail := func(when string) {
		t.Helper()
		e.connects()
		e.after = map[string]uint64{limited: 0}
		page, answered := e.asksOnce(0)
		require.True(t, answered, when)
		e.requireNoSecret(page)
		require.Equal(t, shown[:1], e.got[limited], when)
		require.NotZero(t, page.RetryAfterMs, when)
	}
	waitsAfterDirectMail("the settings do not give a topic of the list")
	narrow.beatsWithoutMail()
	waitsAfterDirectMail("a heartbeat without mail leaves that topic on the list")
	stood = h.lastEntry(limited)
	narrow.insists(native.SessionListStatusStored, follows(&native.SessionListBase{LogID: h.logName(), ListSeq: stood.seq, Write: stood.Write}, publicTopic), closes)
	waitsAfterDirectMail("so does a change that adds another one")
	require.Equal(t, native.SessionRefuseStatusRefused, narrow.refuses(limited, hasIt), "a copy that the program has already needs no right any more")
	h.fanoutReads(limited)
	require.NoError(t, closes.stop(t))

	gives := h.run(runsAs{old: h.box})
	e = narrow.program(gives)
	e.hidden = maps.Clone(p.hidden)
	e.after = map[string]uint64{limited: 0}
	e.requireNoSecret(e.reads())
	require.Equal(t, shown, e.got[limited], "a replica whose settings give the topic gives the mail that waited")
	require.NoError(t, gives.stop(t))

	closes = h.run(runsAs{old: h.box, mayFollow: []string{publicTopic}})
	e = narrow.program(closes)
	e.hidden = maps.Clone(p.hidden)
	require.Equal(t, map[string][]string{native.SessionTopicReasonNoRight: {ownTopic}}, narrow.stands().TakenOff)
	e.connects()
	e.after = map[string]uint64{limited: 0}
	for _, seq := range h.box.numbers(limited)[1:] {
		e.hides(seq)
	}
	e.requireNoSecret(e.reads())
	require.Equal(t, shown[:1], e.got[limited], "the settings close each topic, and direct mail needs none")
}

func TestAnUnreadableRightHoldsUpOneSession(t *testing.T) {
	const goesOn, needsIt = "ses_goes_on", "ses_needs_it"
	h := startMailHub(t, everyone)
	h.private("ALPHA")
	l := h.login(everyone)
	network := testnats.StartProxy(t, h.store.URLs()[0])
	r := h.run(runsAs{url: network.URL(), old: h.box})
	a, b := l.of(goesOn).with(ofAFullMember), l.of(needsIt).with(ofAFullMember)
	a.signIn(ownTopic)
	b.signIn(ownTopic)
	h.fanoutReads(goesOn, needsIt)
	p, q := a.program(r), b.program(r)
	own := []uint64{h.keeps(goesOn, issueEvent("ALPHA", `{"title":"open"}`)).Seq, h.keeps(goesOn, posted{}).Seq}
	first, waits, last := h.keeps(needsIt, posted{}).Seq, h.keeps(needsIt, issueEvent("LATER", `{"title":"open"}`)).Seq, h.keeps(needsIt, posted{}).Seq
	p.reads()

	r.knowsList(t, visible.ListWhole, "ALPHA")
	away := []*testnats.Withheld{network.Withhold(streamRead+privateStream, ""), network.Withhold(valueRead+privateStream, "")}
	r.list.Advance(50 * time.Second)
	q.reads()
	require.Equal(t, []uint64{first, waits, last}, q.got[needsIt], "for a minute all go on by the last reading")
	r.list.Advance(11 * time.Second)
	for range 2 {
		q.requireWaits(first)
		p.connects()
		p.reads()
		require.Equal(t, own, p.got[goesOn], "own projects and direct mail need no list")
		r.list.Advance(time.Minute)
	}
	for _, w := range away {
		w.Drop()
	}
	r.knowsList(t, visible.ListWhole, "ALPHA")
	q.connects()
	q.reads()
	require.Equal(t, []uint64{first, waits, last}, q.got[needsIt])
	require.NoError(t, r.stop(t))

	r = h.run(runsAs{url: network.URL(), old: h.box})
	q = b.program(r)
	q.reads()
	require.Equal(t, []uint64{first, waits, last}, q.got[needsIt], "a replica that has just signed in renews no login while the test cuts one")
	away = []*testnats.Withheld{network.Withhold(streamRead+privateStream, ""), network.Withhold(valueRead+privateStream, "")}
	connection := r.service.StorageLogin()
	reconnects := connection.Stats().Reconnects
	require.NoError(t, connection.ForceReconnect())
	testwait.Until(t, "the storage login to be connected again", func() (uint64, bool) {
		now := connection.Stats().Reconnects
		return now, now > reconnects && connection.IsConnected()
	})
	q.requireWaits(first)
	for _, w := range away {
		w.Drop()
	}
	r.knowsList(t, visible.ListWhole, "ALPHA")
	q.connects()
	q.reads()
	require.Equal(t, []uint64{first, waits, last}, q.got[needsIt])
	require.NoError(t, r.stop(t))

	unknown := h.run(runsAs{old: h.box, prepare: func(s *catchup.Service) {
		s.EndsBy(func() (time.Duration, error) { return 0, errors.New("the server does not say") })
	}})
	requireTryAgain(h, a.asksForMail(native.SessionMailRequest{})())
	require.Equal(t, native.HeartbeatMailStateKnown, a.stands().State)
	require.Contains(t, h.instances(t, goesOn), "instance-"+goesOn)
	require.EqualValues(t, 1, unknown.metric(t, calledWith(native.SessionCallVerbMail, "no_known_end")))
	require.NoError(t, unknown.stop(t))

	aLoginLosesItsRights(t, l, a, own, b, []uint64{first, waits, last})
}

func aLoginLosesItsRights(t *testing.T, l *login, a *mailSession, own []uint64, b *mailSession, all []uint64) {
	h := l.h
	users := func(store natsgrant.Permissions) string {
		return usersText(natsgrant.CatchupAnswer(), store, userEntry(everyone, "session", mailGrant(everyone)))
	}
	loses := func(t *testing.T, stream string) (givesBack func()) {
		t.Helper()
		narrow := natsgrant.CatchupStore()
		narrow.PublishDeny = append(narrow.PublishDeny, streamRead+stream, valueRead+stream, "$JS.API.DIRECT.GET."+stream, "$JS.API.DIRECT.GET."+stream+".>")
		require.NoError(t, h.store.ReloadMember(t, 0, users(narrow)))
		return func() {
			t.Helper()
			require.NoError(t, h.store.ReloadMember(t, 0, users(natsgrant.CatchupStore())))
		}
	}

	t.Run("a login loses the mailboxes in the middle of a page", func(t *testing.T) {
		network := testnats.StartProxy(t, h.store.URLs()[0])
		r := h.run(runsAs{url: network.URL(), old: h.box})
		a.program(r).reads()
		held := network.Withhold(valueRead+native.MailboxStream, "")
		answer := a.asksForMail(native.SessionMailRequest{})
		testwait.Receive(t, "the page to stand still at its first reading of a mailbox", held.Held())
		givesBack := loses(t, native.MailboxStream)
		held.Release()
		for range 2 {
			r.ticksWhile(t, func() { requireTryAgain(h, answer()) })
			answer = a.asksForMail(native.SessionMailRequest{})
		}
		r.ticksWhile(t, func() { requireTryAgain(h, answer()) })
		givesBack()
		p := a.program(r)
		p.reads()
		require.Equal(t, own, p.got[a.id])
		require.NoError(t, r.stop(t))
	})

	t.Run("a login loses the private projects", func(t *testing.T) {
		r := h.run(runsAs{old: h.box})
		p := b.program(r)
		p.reads()
		givesBack := loses(t, privateStream)
		r.list.Advance(readingCounts)
		p.requireWaits(all[0])
		givesBack()
		r.knowsList(t, visible.ListWhole, "ALPHA")
		p.connects()
		p.reads()
		require.Equal(t, all, p.got[b.id])
		require.NoError(t, r.stop(t))
	})
}

type listedMail struct {
	*mailHub
	r          *replica
	reads      *program
	direct     *program
	first, own uint64
	straight   uint64
	projects   []string
}

func startListedMail(t *testing.T) *listedMail {
	t.Helper()
	h := startMailHub(t, everyone)
	h.private("ALPHA", "PRIV")
	l := h.login(everyone)
	r := h.run(runsAs{old: h.box})
	a, b := l.of("ses_a").with(ofAFullMember), l.of("ses_b").with(ofAFullMember)
	a.signIn(ownTopic)
	b.signIn(ownTopic)
	h.fanoutReads(a.id, b.id)
	m := &listedMail{mailHub: h, r: r, projects: []string{"ALPHA", "PRIV"}, first: h.keeps(a.id, posted{}).Seq, own: h.keeps(a.id, issueEvent("ALPHA", `{"title":"open"}`)).Seq, straight: h.keeps(b.id, posted{}).Seq}
	m.reads, m.direct = a.program(r), b.program(r)
	m.comeOut(m.first, m.own)
	return m
}

func (m *listedMail) comeOut(want ...uint64) {
	m.t.Helper()
	m.r.knowsList(m.t, visible.ListWhole, m.projects...)
	m.reads.connects()
	m.reads.reads()
	require.Equal(m.t, want, m.reads.got[m.reads.id])
}

func (m *listedMail) onlyDirectMailGoesOut() {
	m.t.Helper()
	m.r.knowsList(m.t, visible.ListPartial)
	m.direct.connects()
	m.direct.reads()
	require.Equal(m.t, []uint64{m.straight}, m.direct.got[m.direct.id], "direct mail speaks of no project")
	m.reads.requireWaits(m.first)
}

func aServerIsBehind(t *testing.T) {
	h := startMailHubWith(t, storeWithOtherLeader(), nil, everyone)
	h.private("ALPHA")
	behind, last := new(atomic.Bool), map[string][]byte{}
	url := h.startOtherLeader(privateStream, behind, func(read, request string, answer []byte) []byte {
		if !behind.Load() {
			last[read+request] = answer
		}
		return changedAnswer(t, last[read+request], func(said map[string]any) {
			if cluster, led := said["cluster"].(map[string]any); led {
				replicas, _ := cluster["replicas"].([]any)
				cluster["replicas"] = append(replicas, map[string]any{"name": cluster["leader"], "current": true})
				delete(cluster, "leader_since")
			}
		})
	})
	r := h.run(runsAs{url: url, old: h.box})
	s := h.login(everyone).of("ses_a").with(ofAFullMember)
	s.signIn(ownTopic)
	h.fanoutReads(s.id)
	first, turned := h.keeps(s.id, posted{}).Seq, h.keeps(s.id, issueEvent("LATER", `{"title":"`+secret+`"}`)).Seq
	p := s.program(r)
	p.reads()
	require.Equal(t, []uint64{first, turned}, p.got[s.id])

	behind.Store(true)
	h.private("LATER")
	r.list.Advance(readingCounts)
	p.requireWaits(first)

	behind.Store(false)
	r.knowsList(t, visible.ListWhole, "ALPHA", "LATER")
	p.hides(turned)
	p.connects()
	p.requireNoSecret(p.reads())
	require.Equal(t, []uint64{first}, p.got[s.id])
}

func TestTheListOfPrivateProjectsIsWholeOrNothingGoesOut(t *testing.T) {
	t.Parallel()
	t.Run("without the key synced", func(t *testing.T) {
		m := startListedMail(t)
		m.public(bus.PrivateProjectsSyncedKey)
		m.onlyDirectMailGoesOut()
		m.private()
		m.comeOut(m.first, m.own)
	})
	t.Run("a key synced that Dispatch did not write", func(t *testing.T) {
		m := startListedMail(t)
		_, err := kvpublish.Put(testnats.Context(t), m.admin, privateKeys+bus.PrivateProjectsSyncedKey, []byte("2026-12-30T00:00:00Z"))
		require.NoError(t, err)
		m.onlyDirectMailGoesOut()
		m.private()
		m.comeOut(m.first, m.own)
	})
	t.Run("a delete that Dispatch did not write", func(t *testing.T) {
		m := startListedMail(t)
		event := m.keeps(m.reads.id, issueEvent("PRIV", `{"title":"open"}`)).Seq
		m.reads.hides(event)
		m.comeOut(m.first, m.own)
		require.NoError(t, kvpublish.Remove(testnats.Context(t), m.admin, privateKeys+"PRIV"))
		m.onlyDirectMailGoesOut()
		_, err := kvpublish.Update(testnats.Context(t), m.admin, privateKeys+"PRIV", []byte("127 committed"), m.privateKey("PRIV"))
		require.NoError(t, err)
		m.public("PRIV")
		m.projects = []string{"ALPHA"}
		delete(m.reads.hidden, event)
		m.comeOut(m.first, m.own, event)
	})
	t.Run("a server that is behind shows a project as public", aServerIsBehind)
}
