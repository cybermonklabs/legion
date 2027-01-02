//go:build natslive

package catchup_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (h *mailHub) dutyOf(name string) stores.Duty {
	h.t.Helper()
	duty, err := stores.DecodeDuty(h.value("duty." + name))
	require.NoError(h.t, err)
	return duty
}

func (r *replica) holds(t *testing.T, duty string) bool {
	t.Helper()
	return r.metric(t, fmt.Sprintf("envoy_catchup_duty_held{duty=%q}", duty)) == 1
}

func within(t *testing.T, limit time.Duration, what string, is func() bool, replicas ...*replica) {
	t.Helper()
	const step = 250 * time.Millisecond
	for began := replicas[0].clock.Now(); !is(); {
		require.LessOrEqual(t, replicas[0].clock.Now().Sub(began), limit, what)
		for _, r := range replicas {
			r.clock.Advance(step)
		}
		testwait.Span(t, 25*time.Millisecond, "a replica acts on the time that its clock has reached")
	}
}

func (l *login) ofMany(sessions int) []*mailSession {
	l.h.t.Helper()
	programs := make([]*mailSession, sessions)
	for i := range programs {
		programs[i] = l.of(fmt.Sprintf("ses_%d", i))
	}
	return programs
}

func askForLists(some []*mailSession, request func(i int) native.SessionListRequest) []listed {
	waiting := make([]func() listed, len(some))
	for i, program := range some {
		waiting[i] = program.send(request(i), fullScope)
	}
	answers := make([]listed, len(some))
	for i, answer := range waiting {
		answers[i] = answer()
	}
	return answers
}

func signInAll(t *testing.T, some []*mailSession) []*native.SessionList {
	t.Helper()
	none := askForLists(some, func(int) native.SessionListRequest { return startOn(nil) })
	lists := make([]*native.SessionList, len(some))
	for i, answer := range askForLists(some, func(i int) native.SessionListRequest {
		require.NotNil(t, none[i].Result, "%+v", none[i].Refusal)
		request := wholeAfter(*none[i].Result, nil, ownTopic)
		request.NewSession = true
		return request
	}) {
		require.NotNil(t, answer.Result, "%+v", answer.Refusal)
		lists[i] = answer.Result.List
	}
	return lists
}

func (h *mailHub) rowWith(list *native.SessionList) native.FanoutRow {
	return native.FanoutRow{LogID: h.logName(), List: &native.FanoutListEntry{
		LogSeq: list.ListSeq, WriteID: list.Write, FirstSeq: list.ListSeq, StoredAt: 1, LogID: h.logName(), RecordsID: h.ids[recordsStream],
	}}
}

func TestTheReaderAndEachDutyMoveWithin15Seconds(t *testing.T) {
	t.Parallel()
	dutyNames := []string{"renewal", "lists", "backlog"}
	for _, loss := range []struct {
		name   string
		killed bool
	}{{"the replica with the duties is killed", true}, {"the replica with the duties stands still", false}} {
		t.Run(loss.name, func(t *testing.T) {
			const quiet, arrives = "ses_a", "ses_b"
			h := startMailHub(t, quiet, arrives)
			network := testnats.StartProxy(t, h.store.URLs()[0])
			holder := h.run(runsAs{url: network.URL(), duties: true})
			h.comes("the first replica to hold each duty", holder, func() bool {
				return holder.holds(t, "renewal") && holder.holds(t, "lists") && holder.holds(t, "backlog") &&
					holder.metric(t, `envoy_catchup_duty_last_run_timestamp_seconds{duty="renewal"}`) != 0
			})
			program := h.session(quiet)
			list := program.signIn(ownTopic)
			program.beats(native.HeartbeatMailRequest{})
			h.fanoutReads(quiet)
			ahead := time.Until(holder.clock.Now().Add(6*time.Hour - 5*time.Second))
			others := []*replica{h.run(runsAs{duties: true, ahead: ahead}), h.run(runsAs{duties: true, ahead: ahead})}
			before := map[string]string{}
			for _, duty := range dutyNames {
				before[duty] = h.dutyOf(duty).Holder
			}

			if loss.killed {
				network.Cut()
			} else {
				network.Freeze()
			}
			within(t, 15*time.Second, "each duty moves and the list is renewed", func() bool {
				for _, duty := range dutyNames {
					if !others[0].holds(t, duty) && !others[1].holds(t, duty) {
						return false
					}
				}
				return h.lastEntry(quiet).seq > list.ListSeq
			}, others...)
			renewed := h.lastEntry(quiet)
			require.Equal(t, list.ListSeq, *renewed.List.FirstSeq)
			require.Equal(t, []string{ownTopic}, renewed.List.Topics)
			now := map[string]string{}
			for _, duty := range dutyNames {
				now[duty] = h.dutyOf(duty).Holder
				require.NotEqual(t, before[duty], now[duty], duty)
			}
			if loss.killed {
				h.session(arrives).signIn(ownTopic)
				return
			}
			holder.clock.Advance(20 * time.Second)
			network.Restore()
			h.comes("the replica that goes on to see that its right has ended", holder, func() bool {
				return !holder.holds(t, "renewal") && !holder.holds(t, "lists") && !holder.holds(t, "backlog")
			})
			for _, duty := range dutyNames {
				require.Equal(t, now[duty], h.dutyOf(duty).Holder, "the replica that goes on takes nothing back")
			}
			require.Equal(t, renewed.seq, h.lastEntry(quiet).seq)
		})
	}

	t.Run("the records and fan-out's bucket come back from a backup", func(t *testing.T) {
		const sessions = 200
		h := startMailHub(t, everyone)
		l := h.login(everyone)
		first := h.run(runsAs{})
		programs := l.ofMany(sessions)
		older := signInAll(t, programs[:sessions/2])
		records, rows := h.backup(recordsStream), h.backup(fanoutStream)
		for i, answer := range askForLists(programs[:sessions/4], func(i int) native.SessionListRequest { return follows(baseOf(older[i]), otherTopic) }) {
			require.NotNil(t, answer.Result, "%+v", answer.Refusal)
			older[i] = answer.Result.List
		}
		newest := append(older, signInAll(t, programs[sessions/2:])...)
		require.NoError(t, first.stop(t))
		h.restores(records, "records-b")
		h.restores(rows, "fanout-b")
		for i, list := range newest {
			h.putRow(programs[i].id, h.rowWith(list))
		}
		h.fanoutPassesAll()

		r := h.run(runsAs{duties: true})
		began := r.clock.Now()
		left := programs
		for len(left) > 0 {
			var waits []*mailSession
			for i, answer := range askForLists(left, func(int) native.SessionListRequest { return startOn(nil) }) {
				if answer.Refusal != nil {
					require.Equal(t, native.SessionCallRefusalUnavailable, answer.Refusal.Code)
					waits = append(waits, left[i])
				}
			}
			left = waits
			require.Less(t, r.clock.Now().Sub(began), 2*time.Minute, "%d sessions still hear 'try again'", len(left))
			r.clock.Advance(time.Second)
		}
		answers := askForLists(programs, func(int) native.SessionListRequest { return startOn(nil) })
		beats := make([]func() native.HeartbeatMail, sessions)
		for i, program := range programs {
			beats[i] = program.sendBeat(native.HeartbeatMailRequest{})
		}
		for i, answer := range answers {
			require.NotNil(t, answer.Result, "%+v", answer.Refusal)
			require.Equal(t, newest[i].SessionListBase, answer.Result.List.SessionListBase, "no answer goes by an older list of the backup")
			mail := beats[i]()
			require.Equal(t, native.HeartbeatMailStateKnown, mail.State)
			require.Equal(t, newest[i].ListSeq, *mail.ListSeq)
		}
	})
}
