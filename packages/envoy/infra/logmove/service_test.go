package logmove

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natslayout"
)

type servers struct {
	mu      sync.Mutex
	stores  map[string]*streamInfo
	readers []reader
	loses   string
	changes []string
}

func (s *servers) Fetch(context.Context, string, []byte, int) ([]*nats.Msg, error) {
	return nil, fmt.Errorf("the service reads no message")
}

func (s *servers) Ask(_ context.Context, subject string, body []byte) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	call := strings.TrimPrefix(subject, apiPrefix)
	parts := strings.SplitN(call, ".", 4)
	kind, stream := parts[0]+"."+parts[1], parts[2]
	store := s.stores[stream]
	no := func(code int) ([]byte, error) {
		return json.Marshal(map[string]any{"error": apiError{Code: http.StatusNotFound, ErrCode: code}})
	}
	switch kind {
	case "STREAM.INFO":
		if store == nil {
			return no(codeStreamNotFound)
		}
		return json.Marshal(store)
	case "CONSUMER.LIST":
		return json.Marshal(map[string]any{"total": len(s.readers), "consumers": s.readers})
	}
	s.changes = append(s.changes, call)
	switch kind {
	case "STREAM.CREATE", "STREAM.UPDATE":
		if store == nil {
			store = &streamInfo{}
			s.stores[stream] = store
		}
		store.Config = nil
		if err := json.Unmarshal(body, &store.Config); err != nil {
			return nil, err
		}
	case "STREAM.DELETE":
		delete(s.stores, stream)
	}
	if s.loses != "" && strings.HasPrefix(call, s.loses) {
		s.loses = ""
		return nil, nats.ErrTimeout
	}
	return []byte(`{}`), nil
}

const moved = "STORE"

type state struct {
	old, new, other settings
	oldLast         uint64
	newLast         uint64
	messages        uint64
	deleted         []uint64
}

func declared(stream string, more settings) settings {
	s := settings{"name": stream, "subjects": []string{stream + ".>"}, "retention": "limits", "storage": "file", "discard": "new", "num_replicas": 3, "max_msgs": -1, "max_bytes": 1 << 30, "sealed": false, "sources": nil}
	maps.Copy(s, more)
	return s
}

func must(s settings, err error) settings {
	if err != nil {
		panic(err)
	}
	return s
}

// Each act against the states in which it may and may not be done. 409 is a refusal, 503 asks the command to ask
// again, and neither changes a thing. The stores hold ten messages, and the new one began after number 10.
func TestTheServiceChangesNothingThatWouldLoseAMessage(t *testing.T) {
	t.Parallel()
	was := declared(moved, nil)
	held := must(was.held())
	noted := must(held.noted(10))
	mirror := was.mirrored(natslayout.OldHubAPI, natslayout.MirrorDelivery(moved))
	full := maps.Clone(mirror)
	full["num_replicas"] = 3
	stands, standsHeld := declared("OTHER", nil), must(declared("OTHER", nil).held())
	foreign := maps.Clone(full)
	foreign["mirror"] = settings{"name": "ENVOY_MAILBOXES", "external": settings{"api": natslayout.OldHubAPI, "deliver": natslayout.MirrorDelivery(moved)}}
	republishes := must(declared(moved, settings{"republish": settings{"src": ">", "dest": "elsewhere.>"}}).held())
	const atOnce, waits, refused, sooner = 0, http.StatusServiceUnavailable, http.StatusConflict, -http.StatusServiceUnavailable
	for _, row := range []struct {
		name string
		state
		act  string
		want int
		does []string
	}{
		{"the first copy", state{old: was}, actMirror, atOnce, []string{"new STREAM.CREATE.STORE"}},
		{"a mirror that has everything gets its copies", state{old: was, new: mirror, oldLast: 10, newLast: 10, messages: 10}, actMirror, atOnce, []string{"new STREAM.UPDATE.STORE"}},
		{"a mirror that has them already", state{old: was, new: full, oldLast: 10, newLast: 10, messages: 10}, actMirror, atOnce, nil},
		{"a copy while the old store is held", state{old: held}, actMirror, refused, nil},
		{"a copy over a store", state{old: was, new: was}, actMirror, refused, nil},
		{"a copy of a store that sends its messages elsewhere", state{old: declared(moved, settings{"republish": settings{"src": ">"}})}, actMirror, refused, nil},
		{"a copy of a store that takes another one's messages", state{old: declared(moved, settings{"sources": []settings{{"name": "OTHER"}}})}, actMirror, refused, nil},

		{"readers of an open store", state{old: was, new: was}, actReaders, refused, nil},
		{"readers of a mirror", state{old: was, new: full}, actReaders, atOnce, []string{"new CONSUMER.CREATE.STORE.durable"}},

		{"a hold without a copy", state{old: was}, actOldHold, refused, nil},
		{"a hold beside an open store", state{old: was, new: was}, actOldHold, refused, nil},
		{"a hold beside a mirror", state{old: was, new: full}, actOldHold, atOnce, []string{"old STREAM.UPDATE.STORE"}},
		{"a hold beside another store's mirror", state{old: was, new: foreign}, actOldHold, refused, nil},
		{"a second hold", state{old: held, new: full}, actOldHold, atOnce, nil},

		{"the promotion while the old store is open", state{old: was, new: full, oldLast: 10, newLast: 10}, actPromote, refused, nil},
		{"the promotion of a mirror", state{old: held, new: full, oldLast: 10, newLast: 10, messages: 10}, actPromote, sooner, []string{"new STREAM.UPDATE.STORE", "old STREAM.UPDATE.STORE"}},
		{"the promotion of a mirror that is behind", state{old: held, new: full, oldLast: 10, newLast: 8, messages: 10, deleted: []uint64{3, 9}}, actPromote, waits, nil},
		{"the promotion where the numbers past the mirror are deleted", state{old: held, new: full, oldLast: 10, newLast: 8, messages: 8, deleted: []uint64{9, 10}}, actPromote, sooner, []string{"new STREAM.UPDATE.STORE", "old STREAM.UPDATE.STORE"}},
		{"the promotion of another store's mirror", state{old: held, new: foreign, oldLast: 10, newLast: 10}, actPromote, refused, nil},
		{"the promotion to a store that sends its messages elsewhere", state{old: republishes, new: full, oldLast: 10, newLast: 10}, actPromote, refused, nil},
		{"the number that a promotion before did not note", state{old: held, new: held, oldLast: 10, newLast: 10}, actPromote, atOnce, []string{"old STREAM.UPDATE.STORE"}},
		{"a second promotion", state{old: noted, new: held, oldLast: 10, newLast: 10}, actPromote, atOnce, nil},
		{"the promotion of an open store", state{old: noted, new: was, oldLast: 10, newLast: 10}, actPromote, atOnce, nil},
		{"the promotion of an open store that nobody noted", state{old: held, new: was, oldLast: 10, newLast: 10}, actPromote, refused, nil},

		{"the readers' places while the new store is open", state{old: noted, new: was, oldLast: 10, newLast: 10}, actPlace, refused, nil},
		{"the readers' places while the old store is open", state{old: was, new: held, oldLast: 10, newLast: 10}, actPlace, refused, nil},
		{"the readers' places", state{old: noted, new: held, oldLast: 10, newLast: 10}, actPlace, atOnce, []string{"new CONSUMER.CREATE.STORE.durable", "new CONSUMER.RESET.STORE.durable"}},

		{"opening beside an open old store", state{old: was, new: held}, actOpen, refused, nil},
		{"opening without a number", state{old: held, new: held}, actOpen, refused, nil},
		{"opening a mirror", state{old: noted, new: full}, actOpen, refused, nil},
		{"opening", state{old: noted, new: held, newLast: 10}, actOpen, atOnce, []string{"new STREAM.UPDATE.STORE"}},
		{"a second opening", state{old: noted, new: was, newLast: 12}, actOpen, atOnce, nil},

		{"a hold of a new store that has taken a message", state{old: noted, new: was, other: standsHeld, newLast: 11}, actHold, refused, nil},
		{"the same once a way back has begun", state{old: noted, new: was, other: stands, newLast: 11}, actHold, atOnce, []string{"new STREAM.UPDATE.STORE"}},
		{"a hold of a new store that has taken none", state{old: noted, new: was, other: standsHeld, newLast: 10}, actHold, atOnce, []string{"new STREAM.UPDATE.STORE"}},
		{"a hold of a new store that nobody noted", state{old: held, new: was, newLast: 10}, actHold, refused, nil},
		{"a hold of a mirror", state{old: held, new: full}, actHold, refused, nil},

		{"the old store beside an open new one", state{old: noted, new: was, newLast: 10}, actOldOpen, refused, nil},
		{"the old store before the promotion", state{old: held, new: full}, actOldOpen, atOnce, []string{"old STREAM.UPDATE.STORE"}},
		{"the old store while the new one was never open", state{old: noted, new: held, newLast: 10}, actOldOpen, atOnce, []string{"old STREAM.UPDATE.STORE"}},
		{"the old store while the new one is held again", state{old: noted, new: noted, other: standsHeld, newLast: 10}, actOldOpen, sooner, []string{"old STREAM.UPDATE.STORE"}},
		{"the old store while the new one is held again with a message", state{old: noted, new: noted, other: standsHeld, newLast: 11}, actOldOpen, refused, nil},
		{"the same once a way back has begun", state{old: noted, new: noted, other: stands, newLast: 11}, actOldOpen, atOnce, []string{"old STREAM.UPDATE.STORE"}},

		{"dropping the copy in a switch", state{old: held, new: full}, actDrop, refused, nil},
		{"dropping an open store", state{old: was, new: was}, actDrop, refused, nil},
		{"dropping a store with a message of its own", state{old: was, new: noted, newLast: 11}, actDrop, refused, nil},
		{"dropping what a way back left", state{old: was, new: noted, newLast: 10}, actDrop, sooner, []string{"new STREAM.DELETE.STORE"}},
		{"dropping a mirror", state{old: was, new: full}, actDrop, atOnce, []string{"new STREAM.DELETE.STORE"}},
		{"dropping nothing", state{old: was}, actDrop, atOnce, nil},

		{"the second reader of the old servers", state{old: was, new: full}, onOld + comparedBy + "2", refused, nil},
		{"a fourth reader", state{old: was, new: full}, comparedBy + "4", refused, nil},
		{"the first reader of the old servers", state{old: was, new: full}, onOld + comparedBy + "1", atOnce, []string{"old CONSUMER.DELETE.STORE.log-stores-compare-1", "old CONSUMER.CREATE.STORE.log-stores-compare-1"}},
		{"what is no act", state{old: was, new: full}, "purge", refused, nil},
	} {
		t.Run(row.act+"/"+row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				old, to := &servers{stores: map[string]*streamInfo{}, readers: durables()}, &servers{stores: map[string]*streamInfo{}}
				put := func(at *servers, config settings, messages, last uint64, deleted []uint64) {
					if config != nil {
						store := &streamInfo{Config: config}
						store.State.Messages, store.State.FirstSeq, store.State.LastSeq, store.State.Deleted = messages, 1, last, deleted
						at.stores[config.text("name")] = store
					}
				}
				put(old, row.old, row.messages, row.oldLast, row.deleted)
				put(old, row.other, 0, 0, nil)
				put(to, row.new, 0, row.newLast, nil)
				k := service(t, old, to)
				done := func() []string {
					var all []string
					for side, at := range map[string]*servers{"old ": old, "new ": to} {
						for _, change := range at.changes {
							all = append(all, side+change)
						}
					}
					return all
				}
				code := func() int {
					told := k.answer(t.Context(), row.act, until(askWait))
					if told.Error == nil {
						return 0
					}
					t.Log(told.Error)
					return told.Error.Code
				}
				require.Equal(t, waits, code(), "right after the service began")
				require.Empty(t, done())
				time.Sleep(slowRequest)
				want := row.want
				if want == sooner {
					require.Equal(t, waits, code(), "before the store was held for long enough")
					require.Empty(t, done())
					time.Sleep(slowWrite)
					want = atOnce
				}
				require.Equal(t, want, code())
				require.ElementsMatch(t, row.does, done())
				if want == waits {
					time.Sleep(slowWrite)
					require.Equal(t, want, code(), "once it is held for long enough")
					require.Empty(t, done())
				}
			})
		})
	}
}

func durables() []reader {
	r := reader{Name: "durable", Config: settings{"durable_name": "durable", "deliver_policy": "all", "ack_policy": "explicit"}}
	return []reader{r}
}

func service(t *testing.T, old, to Asker) *keeper {
	s := &Service{
		Old: old, Stores: []Store{{Stream: moved, To: to}, {Stream: "OTHER", To: to}}, API: natslayout.OldHubAPI, Deliver: natslayout.MirrorDelivery,
		SlowWrite: slowWrite, SlowRequest: slowRequest, Say: t.Logf,
	}
	return s.keeper(s.Stores[0])
}

func until(wait time.Duration) []byte {
	raw, err := json.Marshal(request{Until: time.Now().Add(wait)})
	if err != nil {
		panic(err)
	}
	return raw
}

// A change whose answer is lost can still be carried out. So the service leaves that store alone for a while, and then
// looks at it again. It sends nothing for a request whose time is over.
func TestTheServiceTriesEachChangeOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		was := declared(moved, nil)
		old := &servers{stores: map[string]*streamInfo{moved: {Config: was}}, loses: "STREAM.UPDATE"}
		to := &servers{stores: map[string]*streamInfo{moved: {Config: was.mirrored(natslayout.OldHubAPI, natslayout.MirrorDelivery(moved))}}}
		k := service(t, old, to)
		time.Sleep(slowRequest)
		ask := func(wait time.Duration) int {
			if told := k.answer(t.Context(), actOldHold, until(wait)); told.Error != nil {
				return told.Error.Code
			}
			return 0
		}
		require.Equal(t, http.StatusServiceUnavailable, ask(-time.Millisecond))
		require.Empty(t, old.changes, "a request whose time is over")
		require.Equal(t, http.StatusServiceUnavailable, ask(askWait), "the answer is lost")
		require.Equal(t, http.StatusServiceUnavailable, ask(askWait), "and nothing is changed until the change is surely over")
		require.Len(t, old.changes, 1)
		time.Sleep(slowRequest)
		require.Zero(t, ask(askWait))
		require.Len(t, old.changes, 1, "the first one was carried out")
	})
}

// Only a listener's own durable is pushed, to an inbox. Anything else would send the log's messages to where its
// maker wants them, with the right of the service.
func TestTheServiceMakesNoReaderThatSendsElsewhere(t *testing.T) {
	t.Parallel()
	for to, permitted := range map[string]bool{"_INBOX.abc": true, "_INBOX_envoy.listener.one.abc": true, "_INBOX.>": false, "_INBOX_envoy._log_move.abc": false, "notifications.agent.one": false, "$JS.API.STREAM.DELETE.STORE": false} {
		for name, listeners := range map[string]bool{"listener-one": true, "dispatch": false} {
			err := settings{"durable_name": name, "deliver_subject": to}.permittedReader(name)
			require.Equal(t, permitted && listeners, err == nil, "%s to %s: %v", name, to, err)
		}
	}
	require.Error(t, settings{"durable_name": "x", "direct": true}.permittedReader("x"))
	require.True(t, slices.Contains(readerTerms, "deliver_policy"))
}
