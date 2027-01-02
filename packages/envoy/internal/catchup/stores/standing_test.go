package stores

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	answersIn  = time.Millisecond
	heartbeats = 4 * time.Second

	lossOfTheMailboxes = "$KV.envoy_fanout.loss.mailboxes"
	lossOfTheLog       = "$KV.envoy_fanout.loss.log"
	stateOfFanout      = "KV_envoy_fanout"
	stateOfTheRecords  = "KV_envoy_session_records"
	stateOfTheMailbox  = "ENVOY_MAILBOXES"
	stateOfTheLog      = "ENVOY_NOTIFICATIONS"
)

var sharedQuestions = []string{lossOfTheMailboxes, lossOfTheLog, stateOfFanout, stateOfTheRecords, stateOfTheMailbox, stateOfTheLog}

type playedStores struct {
	t      *testing.T
	values map[string]string
	infos  map[string]string

	mu     sync.Mutex
	asked  []string
	played func(question string) (after time.Duration, answer string)
}

func playStores(t *testing.T) *playedStores {
	drawn := func(id string) string {
		return `{"value":"11111111111111111111111111111111","before":"","through":"0","at":"1798240800000","stream_id":"` + id + `"}`
	}
	return &playedStores{t: t, values: map[string]string{
		placeOf("ses_a"):                          `{"log_id":"log-a","log_seq":"10","log_at":"12","mailbox_id":"mail-a","mailbox_seq":"91","named_seq":"81","named_log_id":"log-a","named_at":"13","empty_at":"14"}`,
		rowOf("ses_a"):                            `{"copy":"0","mailbox_id":"mail-a","log_id":"log-a","list":{"log_seq":"9","first_seq":"8","write_id":"11111111111111111111111111111111","stored_at":"11","log_id":"log-a","records_id":"records-a"}}`,
		"$KV.envoy_session_records.list.ses_a":    `{"v":1,"records_id":"records-a","log_id":"log-a","last_count":7}`,
		"$KV.envoy_session_records.session.ses_a": smallSession,
		lossOfTheMailboxes:                        drawn("mail-a"),
		lossOfTheLog:                              drawn("log-a"),
	}, infos: map[string]string{
		stateOfFanout:     fanoutInfo,
		stateOfTheRecords: recordInfo,
		stateOfTheMailbox: string(snapshotInfo(native.MailboxStream, "mail-a", 9)),
		stateOfTheLog:     string(snapshotInfo(bus.Stream, "log-a", 9)),
	}}
}

func placeOf(session string) string {
	return "$KV.envoy_fanout.place." + strconv.Itoa(topology.FanoutSliceOf(session))
}

func rowOf(session string) string {
	return "$KV.envoy_fanout.newest." + strconv.Itoa(topology.FanoutSliceOf(session)) + "." + session
}

func (p *playedStores) RequestWithContext(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
	question, answer := "", ""
	if _, stream, state := strings.Cut(subject, ".STREAM.INFO."); state {
		question, answer = stream, p.infos[stream]
	} else {
		var key struct {
			Subject string `json:"last_by_subj"`
		}
		if err := json.Unmarshal(body, &key); err != nil {
			return nil, err
		}
		value, err := json.Marshal(map[string]any{"message": map[string]any{"subject": key.Subject, "seq": 7, "data": []byte(p.values[key.Subject])}})
		if err != nil {
			return nil, err
		}
		question, answer = key.Subject, string(value)
	}
	after := answersIn
	p.mu.Lock()
	p.asked = append(p.asked, question)
	if p.played != nil {
		if late, other := p.played(question); late != 0 {
			after = late
			if other != "" {
				answer = other
			}
		}
	}
	p.mu.Unlock()
	select {
	case <-time.After(after):
		return &nats.Msg{Data: bustest.NamedInfo(subject, []byte(answer))}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *playedStores) firstTime(of string, after time.Duration, answer string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.played = func(question string) (time.Duration, string) {
		if question != of {
			return 0, ""
		}
		p.played = nil
		return after, answer
	}
}

func (p *playedStores) silences(of string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.played = func(question string) (time.Duration, string) {
		if question != of {
			return 0, ""
		}
		return time.Hour, ""
	}
}

func (p *playedStores) call(places *Places, kind Kind) *Store {
	api := bus.JetStreamAPI{Requests: p}
	return &Store{places: places, kind: kind, api: api, infoAPI: api}
}

func (p *playedStores) warm(places *Places, kind Kind) {
	p.t.Helper()
	_, unread := p.call(places, kind).ReadStanding(p.t.Context(), "ses_a")
	require.Nil(p.t, unread)
	time.Sleep(readingEvery)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked = nil
}

type stood struct {
	at     Standing
	unread *Unread
	took   time.Duration
}

func (p *playedStores) heartbeat(places *Places, limit time.Duration) <-chan stood {
	ended := make(chan stood, 1)
	go func() {
		ctx, cancel := context.WithTimeout(p.t.Context(), limit)
		defer cancel()
		began := time.Now()
		at, unread := p.call(places, HeartbeatMail).ReadStanding(ctx, "ses_a")
		ended <- stood{at, unread, time.Since(began)}
	}()
	return ended
}

func (p *playedStores) times() map[string]int {
	p.mu.Lock()
	defer p.mu.Unlock()
	times := map[string]int{}
	for _, question := range p.asked {
		times[question]++
	}
	return times
}

func TestAStandingAsksForEachStateOnceAfterItsValuesAndWaitsForNobodyElse(t *testing.T) {
	t.Parallel()
	for name, kind := range map[string]Kind{"a heartbeat": HeartbeatMail, "a call for mail": Mail, "a sign-in": SignIn} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				p, places := playStores(t), NewPlaces()
				p.warm(places, kind)
				began := time.Now()
				at, unread := p.call(places, kind).ReadStanding(t.Context(), "ses_a")
				require.Nil(t, unread)
				require.Equal(t, 7*answersIn, time.Since(began))
				require.Equal(t, []string{placeOf("ses_a"), rowOf("ses_a"), "$KV.envoy_session_records.list.ses_a", "$KV.envoy_session_records.session.ses_a", lossOfTheMailboxes, lossOfTheLog}, p.asked[:6])
				require.ElementsMatch(t, sharedQuestions[2:], p.asked[6:])
				require.Equal(t, uint64(10), at.Place.LogSeq)
				require.Equal(t, uint64(9), at.Row.List.LogSeq)
				require.Equal(t, "records-a", at.CopyAt.StoreID)
				require.Equal(t, uint64(7), at.Copy.LastCount)
				require.Equal(t, "session.ses_a", at.RecordAt.Key)
				require.Equal(t, "mail-a."+strings.Repeat("1", 32), at.Mailboxes.Name)
				require.Equal(t, "log-a."+strings.Repeat("1", 32), at.Log.Name)
			})
		})
	}
}

func TestTwoHundredHeartbeatsOverASecondShareTheirReadings(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const calls = 200
		p, places := playStores(t), NewPlaces()
		p.warm(places, HeartbeatMail)
		ended := make([]<-chan stood, calls)
		for i := range ended {
			ended[i] = p.heartbeat(places, heartbeats)
			time.Sleep(time.Second / calls)
		}
		for _, each := range ended {
			got := <-each
			require.Nil(t, got.unread)
			require.LessOrEqual(t, got.took, readingEvery+10*answersIn)
		}
		times := p.times()
		for _, question := range sharedQuestions {
			require.LessOrEqual(t, times[question], int(time.Second/readingEvery)+1, question)
			delete(times, question)
		}
		for question, asked := range times {
			require.Equal(t, calls, asked, question)
		}
		require.Len(t, times, 4)
	})
}

func TestAReadingWithoutAnAnswerHoldsUpNoLaterOne(t *testing.T) {
	t.Parallel()
	for _, question := range sharedQuestions {
		t.Run(question, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				p, places := playStores(t), NewPlaces()
				p.warm(places, HeartbeatMail)
				p.firstTime(question, time.Hour, "")
				lost := p.heartbeat(places, heartbeats)
				time.Sleep(10 * answersIn)
				next := <-p.heartbeat(places, heartbeats)
				require.Nil(t, next.unread)
				require.Less(t, next.took, 2*readingEvery)
				select {
				case <-lost:
					t.Fatal("the heartbeat whose answer is lost has ended before it asked again")
				default:
				}
				again := <-lost
				require.Nil(t, again.unread)
				require.Less(t, again.took, infoWait+2*readingEvery)
			})
		})
	}
}

func TestACallKeepsItsOwnLimitAndEndsTheReadingForNobody(t *testing.T) {
	t.Parallel()
	for question, part := range map[string]Part{lossOfTheMailboxes: MailboxesIdentityPart, lossOfTheLog: LogIdentityPart} {
		t.Run(question, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				p, places := playStores(t), NewPlaces()
				p.warm(places, HeartbeatMail)
				require.Nil(t, (<-p.heartbeat(places, heartbeats)).unread)
				before := p.times()[question]
				p.firstTime(question, time.Second, "")
				const own = 100 * time.Millisecond
				short := p.heartbeat(places, own)
				time.Sleep(answersIn)
				long := p.heartbeat(places, heartbeats)
				left := <-short
				require.NotNil(t, left.unread)
				require.Equal(t, part, left.unread.Part)
				require.ErrorIs(t, left.unread.Err, ErrLossUnread)
				require.ErrorIs(t, left.unread.Err, context.DeadlineExceeded)
				require.Equal(t, own, left.took)
				stays := <-long
				require.Nil(t, stays.unread)
				require.Less(t, stays.took, time.Second+2*readingEvery)
				require.Equal(t, before+1, p.times()[question])
			})
		})
	}
}

func TestAFailedReadingIsToldOnlyToThoseWhoWaitedForIt(t *testing.T) {
	t.Parallel()
	parts := map[string]Part{
		lossOfTheMailboxes: MailboxesIdentityPart, lossOfTheLog: LogIdentityPart, stateOfFanout: FanoutPlacePart,
		stateOfTheRecords: ListCopyPart, stateOfTheMailbox: MailboxesIdentityPart, stateOfTheLog: LogIdentityPart,
	}
	for _, question := range sharedQuestions {
		t.Run(question, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				p, places := playStores(t), NewPlaces()
				p.warm(places, HeartbeatMail)
				p.firstTime(question, answersIn, `{"error":{"code":500,"err_code":10077,"description":"a store that fails"}}`)
				waited := p.heartbeat(places, heartbeats)
				time.Sleep(10 * answersIn)
				next := p.heartbeat(places, heartbeats)
				got := <-waited
				require.NotNil(t, got.unread)
				require.Equal(t, parts[question], got.unread.Part)
				require.ErrorContains(t, got.unread.Err, "a store that fails")
				require.Nil(t, (<-next).unread)
			})
		})
	}
}

func TestAStoreThatIsSilentLeavesTheOthersAsTheyAre(t *testing.T) {
	t.Parallel()
	for question, part := range map[string]Part{
		stateOfFanout: FanoutPlacePart, stateOfTheRecords: ListCopyPart, stateOfTheMailbox: MailboxesIdentityPart, stateOfTheLog: LogIdentityPart,
	} {
		t.Run(question, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				p, places := playStores(t), NewPlaces()
				p.warm(places, HeartbeatMail)
				p.silences(question)
				const calls = 40
				ended := make([]<-chan stood, calls)
				for i := range ended {
					ended[i] = p.heartbeat(places, heartbeats)
					time.Sleep(readingEvery)
				}
				for _, each := range ended {
					got := <-each
					require.NotNil(t, got.unread)
					require.Equal(t, part, got.unread.Part)
					require.ErrorIs(t, got.unread.Err, context.DeadlineExceeded)
					require.Equal(t, heartbeats, got.took)
				}
				times := p.times()
				for _, other := range sharedQuestions {
					if other != question {
						require.Equal(t, calls, times[other], other)
					}
				}
			})
		})
	}
}
