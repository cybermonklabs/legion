//go:build natslive

package calls

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	valueRead = "$JS.API.STREAM.MSG.GET."
	indexRead = "$JS.API.STREAM.INFO."
)

type asked struct {
	values  int
	numbers map[string]int
	indexes int
}

func (s *stocked) watch() func() asked {
	s.t.Helper()
	watcher := testnats.Connect(s.t, s.conn.Log.ConnectedUrl())
	s.t.Cleanup(watcher.Close)
	wire := make(chan *nats.Msg, 4096)
	for _, subject := range []string{valueRead + ">", indexRead + ">"} {
		_, err := watcher.ChanSubscribe(subject, wire)
		require.NoError(s.t, err)
	}
	flush := func(conn *nats.Conn) { require.NoError(s.t, conn.FlushWithContext(testnats.Context(s.t))) }
	flush(watcher)
	return func() asked {
		s.t.Helper()
		flush(s.conn.Log)
		flush(watcher)
		out := asked{numbers: map[string]int{}}
		for len(wire) != 0 {
			message := <-wire
			if stream, index := strings.CutPrefix(message.Subject, indexRead); index {
				if stream == native.MailboxStream {
					out.indexes++
				}
				continue
			}
			var get struct {
				Last string `json:"last_by_subj"`
			}
			require.NoError(s.t, json.Unmarshal(message.Data, &get))
			if get.Last != "" {
				out.values++
			} else {
				out.numbers[strings.TrimPrefix(message.Subject, valueRead)]++
			}
		}
		return out
	}
}

func TestAPageAsksForEachValueAndEachCopyOnce(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const quiet, one, many, successor = "ses_a", "ses_b", "ses_c", "ses_d"
	s.listsPrivate()
	s.advance(time.Minute + time.Second)
	for _, session := range []string{quiet, one, many, successor} {
		s.signIn(session, ownTopic)
	}
	s.holds(one, nil)
	for range 20 {
		s.holds(many, nil)
	}
	for _, session := range []string{quiet, one, many, successor} {
		s.fanoutReads(session, s.rowOf(session))
	}
	replaced := []string{"ses_e", "ses_f", "ses_g"}
	for _, session := range replaced {
		s.plant(session, s.handover(session, successor, 0))
		s.changeRecord(session, func(*stores.Session) {})
	}
	s.changeRecord(successor, func(record *stores.Session) { record.Unfinished = replaced })
	s.put(recordsBucket+"replaced."+successor, []byte(`{"v":1,"sessions":[{"session":"ses_e","since":1,"led":true},{"session":"ses_f","since":1,"led":true},{"session":"ses_g","since":1,"led":true}],"left_out":0}`))
	s.mail(quiet, nil)

	took := s.watch()
	written := s.last(recordsStream)
	took()
	for _, each := range []struct {
		name, session string
		copies        int
		want          asked
	}{
		{"no_new_copy", quiet, 0, asked{7, map[string]int{}, 2}},
		{"one_new_copy", one, 1, asked{8, map[string]int{native.MailboxStream: 1}, 2}},
		{"twenty_new_copies", many, 20, asked{8, map[string]int{native.MailboxStream: 20}, 2}},
		{"three_replaced_sessions", successor, 0, asked{24, map[string]int{bus.Stream: 3}, 2}},
		{"three_replaced_sessions_again", successor, 0, asked{24, map[string]int{}, 2}},
	} {
		page := s.mail(each.session, nil)
		require.Equal(t, each.want, took(), each.name)
		require.Len(t, page.Copies, each.copies, each.name)
		if each.session == successor {
			require.Equal(t, append([]string{successor}, replaced...), keysOf(page.Through), "fan-out has not passed their handovers, but their minute has")
		}
	}
	require.Equal(t, written, s.last(recordsStream), "no page writes that has found nothing")
}
