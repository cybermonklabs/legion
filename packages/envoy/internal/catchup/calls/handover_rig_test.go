//go:build natslive

package calls

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

type attendance struct {
	facts mailrules.PresenceFacts
	last  time.Time
}

func (r *rig) seen(_ context.Context, session string) (mailrules.PresenceFacts, time.Time) {
	r.moving.Lock()
	defer r.moving.Unlock()
	at := r.heard[session]
	if at.facts.Live {
		at.last = r.clock.Now()
	}
	return at.facts, at.last
}

func (r *rig) attends(at attendance, sessions []string) {
	r.moving.Lock()
	defer r.moving.Unlock()
	if r.heard == nil {
		r.heard = map[string]attendance{}
	}
	for _, session := range sessions {
		r.heard[session] = at
	}
}

func (r *rig) runs(sessions ...string) {
	r.attends(attendance{facts: mailrules.PresenceFacts{Live: true}}, sessions)
}

func (r *rig) leaves(sessions ...string) {
	r.advance(0)
	r.attends(attendance{last: r.clock.Now()}, sessions)
}

func (r *rig) cannotBeSeen(sessions ...string) {
	r.attends(attendance{facts: mailrules.PresenceFacts{Unread: true}}, sessions)
}

func startHandovers(t *testing.T) *stocked {
	t.Helper()
	s := stock(startRig(t))
	marks, err := topology.SessionMarks("marks-a", fullScope.Owner)
	require.NoError(t, err)
	s.createStream(marks.Config())
	complete, err := native.EncodeComplete(native.Complete{Store: "marks-a"})
	require.NoError(t, err)
	key, err := native.CompleteKey(fullScope.Owner)
	require.NoError(t, err)
	s.put("$KV."+native.MarksBucket+"."+key, complete)
	return s
}

func (r *rig) suspends(session string, body []byte) {
	r.t.Helper()
	key, err := native.MarkKey(fullScope.Owner, session)
	require.NoError(r.t, err)
	if body == nil {
		body, err = native.EncodeMark(native.Mark{State: native.MarkStateStands, ID: gapID, At: time.Unix(1798525300, 0).UTC(), Host: "host-a", Title: "suspended"})
		require.NoError(r.t, err)
	}
	r.put("$KV."+native.MarksBucket+"."+key, body)
}

func (r *rig) starts(sessions ...string) {
	r.t.Helper()
	for _, session := range sessions {
		r.signIn(session, ownTopic)
	}
	r.runs(sessions...)
}

func (r *rig) startsAndLeaves(sessions ...string) {
	r.t.Helper()
	r.starts(sessions...)
	r.leaves(sessions...)
}

func (r *rig) base(session string) *native.SessionListBase {
	r.t.Helper()
	return &r.ask(session, native.SessionListStatusChanged, startOn(nil)).List.SessionListBase
}

func (r *rig) naming(session string, names ...string) native.SessionListRequest {
	r.t.Helper()
	return native.SessionListRequest{Base: r.base(session), Replaces: names}
}

func (r *rig) asksFor(session string, names ...string) map[string]native.SessionReplaced {
	r.t.Helper()
	return r.ask(session, native.SessionListStatusStored, r.naming(session, names...)).Replaced
}

func (r *rig) takes(session string, names ...string) {
	r.t.Helper()
	for name, word := range r.asksFor(session, names...) {
		require.Equal(r.t, native.SessionReplaced{Status: native.SessionReplacedStatusTaken}, word, name)
	}
}

func (r *rig) hearsLater(session string, names ...string) {
	r.t.Helper()
	for name, word := range r.asksFor(session, names...) {
		require.Equal(r.t, native.SessionReplaced{Status: native.SessionReplacedStatusLater}, word, name)
	}
}

func (r *rig) leadsTo(session string) string {
	r.t.Helper()
	ctx := testnats.Context(r.t)
	from, err := r.calls.settings.Keeper.Finished(ctx, r.store, session, nil)
	require.NoError(r.t, err)
	_, end, err := r.calls.settings.Keeper.Way(ctx, r.store, from.State)
	require.NoError(r.t, err)
	return end.End
}

func (r *rig) replacedBy(session string) stores.Replaced {
	r.t.Helper()
	_, held, err := r.store.ReadReplaced(testnats.Context(r.t), session)
	require.NoError(r.t, err)
	return held
}

func (r *rig) namesOf(session string) []string {
	r.t.Helper()
	names := []string{}
	for _, name := range r.replacedBy(session).Sessions {
		names = append(names, name.Session)
	}
	return names
}

func (r *rig) keepsNames(session string, change func(*stores.Replaced), names ...string) {
	r.t.Helper()
	value := stores.Replaced{Sessions: []stores.ReplacedName{}}
	for i, name := range names {
		value.Sessions = append(value.Sessions, stores.ReplacedName{Session: name, Since: int64(len(names) - i)})
	}
	if change != nil {
		change(&value)
	}
	body, err := stores.EncodeReplaced(value)
	require.NoError(r.t, err)
	r.put(recordsBucket+"replaced."+session, body)
}

func (r *rig) look(session string) (uint64, *stores.Look) {
	r.t.Helper()
	at, look, err := r.store.ReadLook(testnats.Context(r.t), session)
	require.NoError(r.t, err)
	if at.Value.Data == nil {
		return 0, nil
	}
	return at.Value.Seq, &look
}

func (r *rig) isLookedFor(session string, askers ...string) stores.Look {
	r.t.Helper()
	_, look := r.look(session)
	require.NotNil(r.t, look, session)
	require.Equal(r.t, askers, append([]string{look.For}, look.Also...))
	return *look
}

func (r *rig) isNotLookedFor(sessions ...string) {
	r.t.Helper()
	for _, session := range sessions {
		_, look := r.look(session)
		require.Nil(r.t, look, session)
	}
}

func (p *replica) goesThrough(session string) error {
	p.rig.t.Helper()
	return p.calls.GoThrough(p.rig.context(), p.store, session)
}

func (r *rig) isGoneThrough(sessions ...string) {
	r.t.Helper()
	for _, session := range sessions {
		require.NoError(r.t, r.goesThrough(session), session)
	}
}

func (r *rig) isRenewed(session string) {
	r.t.Helper()
	require.NoError(r.t, r.calls.NamesStand(r.context(), r.store, session))
}

func (r *rig) handsOver(session, to string) uint64 {
	r.t.Helper()
	keeper := r.calls.settings.Keeper
	at, err := keeper.Settle(r.context(), r.store, session, lists.Ask{})
	require.NoError(r.t, err)
	at, err = keeper.HandOver(r.context(), r.store, at, to)
	require.NoError(r.t, err)
	return at.Newest.Number
}

func (r *rig) belongsToAnother(session string) {
	r.t.Helper()
	scope := fullScope
	scope.OnBehalfOf = "person:another@example.com"
	list := r.handover(session, "", 0)
	list.Handover, list.Scope = nil, textOf(r.t, scope)
	r.plant(session, list)
}

func (r *rig) lastEntry(session string) listentry.List {
	r.t.Helper()
	_, entry := r.entry(session)
	return entry.List
}

func (r *rig) entries(session string) (found []listentry.List) {
	r.t.Helper()
	stored, err := testnats.StoredMessages(r.js, bus.Stream)
	require.NoError(r.t, err)
	for _, message := range stored {
		if message.Subject != native.SessionListPrefix+session {
			continue
		}
		entry, err := listentry.Decode(message.Header, message.Data)
		require.NoError(r.t, err)
		found = append(found, entry.List)
	}
	return found
}

func (r *rig) wayGaps(session string) []stores.StoredGap {
	r.t.Helper()
	found := []stores.StoredGap{}
	for _, gap := range r.gaps(session) {
		if gap.Kind != native.SessionMailGapKindLost {
			found = append(found, gap)
		}
	}
	return found
}

func (r *rig) hearsWentTo(session, replaced, to string) {
	r.t.Helper()
	gaps := r.wayGaps(session)
	require.Len(r.t, gaps, 1)
	require.Equal(r.t, native.SessionMailGapKindWentTo, gaps[0].Kind)
	require.Equal(r.t, replaced, gaps[0].Session)
	require.Equal(r.t, to, gaps[0].To)
	require.NotZero(r.t, gaps[0].Since)
}

func (s *stocked) stopsAt(subject string, pass int) *replica {
	s.t.Helper()
	relay := testnats.StartUnansweredRelayOn(s.t, s.cluster.URLs()[0], subject)
	p := s.equips(s.startReplica(relay.URL()))
	relay.PassThenDrop(pass, 1000)
	return p
}

func (s *stocked) isStopped(p *replica, session string, request native.SessionListRequest) {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(s.context(), 4*time.Second)
	defer cancel()
	_, err := p.calls.List(ctx, p.conn, callerOf(s.t, session, fullScope), request, noPresence)
	require.Error(s.t, err)
}
