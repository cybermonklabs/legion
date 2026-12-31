package main

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestAMissingOrRefusedBucketAfterAListingIsAFailedRead(t *testing.T) {
	t.Parallel()
	writerSeed, writerPublic := testnats.User(t)
	deniedSeed, deniedPublic := testnats.User(t)
	denied := natsgrant.Listener("private-reader", storeWords)
	_, uri := testnats.StartConfig(t, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: writerPublic, Publish: []string{">"}, Subscribe: []string{">"}},
		testnats.StaticUser{NKey: deniedPublic, Publish: denied.Publish, Subscribe: denied.Subscribe},
	), []string{"-js"}, false)
	connect := func(seed string) *natsgo.Conn {
		client, err := bus.Connect([]string{uri}, bus.WithEnvironment(func(key string) (string, bool) {
			if key == bus.NkeySeedEnvVar {
				return seed, true
			}
			return "", false
		}))
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)
		return client.Connection()
	}
	writer, refused := connect(writerSeed), connect(deniedSeed)
	js, err := writer.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	create := func() {
		t.Helper()
		bucket := createSyncedBucket(t, js)
		if _, err := bucket.Put("PRIV", []byte("private")); err != nil {
			t.Fatal(err)
		}
	}
	newCopy := func(on **natsgo.Conn, clock *time.Time) *privateProjects {
		copied := newPrivateProjects(func() *natsgo.Conn { return *on }, logging.New("test"))
		copied.now = func() time.Time { return *clock }
		return copied
	}
	requireList := func(what string, copied *privateProjects, want []string) {
		t.Helper()
		projects, ok := copied.current()
		if !ok || !slices.Equal(projects, want) {
			t.Errorf("%s: the copy holds %v (a list it may act on: %t), want %v", what, projects, ok, want)
		}
	}
	requireNoList := func(what string, copied *privateProjects) {
		t.Helper()
		if projects, ok := copied.current(); ok {
			t.Errorf("%s: the copy acts on %v, want no list", what, projects)
		}
	}
	requireUnknownGauge := func(what string, copied *privateProjects) {
		t.Helper()
		if got := copied.unknown(); got != 1 {
			t.Errorf("%s: envoy_private_projects_unknown reads %d, want 1", what, got)
		}
	}

	t.Run("a copy that never listed the bucket", func(t *testing.T) {
		clock := time.Now()
		on := writer
		logs := &logtest.Buffer{}
		copied := newCopy(&on, &clock)
		copied.logger = logging.NewWithWriter("test", logs)
		copied.refresh(t.Context())
		copied.refresh(t.Context())
		requireNoList("a missing bucket", copied)
		requireUnknownGauge("a missing bucket", copied)
		if got := unknownLines(t, logs.String()); got != 1 {
			t.Errorf("two reads of a missing bucket logged the unknown state %d times, want once", got)
		}
		on = refused
		copied.refresh(t.Context())
		requireNoList("a refused read after a missing bucket", copied)
		requireUnknownGauge("a refused read after a missing bucket", copied)
		var none *natsgo.Conn
		unconnected := newCopy(&none, &clock)
		unconnected.refresh(t.Context())
		requireNoList("a read with no connection", unconnected)
		requireUnknownGauge("a read with no connection", unconnected)
		on = writer
		copied.refresh(t.Context())
		requireNoList("a bucket still missing after a refused read", copied)
		if got := unknownLines(t, logs.String()); got != 1 {
			t.Errorf("read failures in one log interval logged the unknown state %d times, want once", got)
		}
		if _, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.PrivateProjectsBucket, Storage: natsgo.MemoryStorage}); err != nil {
			t.Fatalf("create %s: %v", bus.PrivateProjectsBucket, err)
		}
		copied.refresh(t.Context())
		requireNoList("a bucket with no completion marker", copied)
		requireUnknownGauge("a bucket with no completion marker", copied)
		if err := js.DeleteKeyValue(bus.PrivateProjectsBucket); err != nil {
			t.Fatal(err)
		}
		copied.refresh(t.Context())
		requireNoList("a bucket deleted before a synced listing", copied)
		requireUnknownGauge("a bucket deleted before a synced listing", copied)
		create()
		on = refused
		unlisted := newCopy(&on, &clock)
		unlisted.refresh(t.Context())
		requireNoList("a refused read", unlisted)
		clock = clock.Add(documentedStaleBound + time.Second)
		unlisted.refresh(t.Context())
		requireNoList("the refusal's backoff past the stale bound", unlisted)
	})
	t.Run("a refused read after a listing", func(t *testing.T) {
		clock := time.Now()
		on := writer
		copied := newCopy(&on, &clock)
		copied.refresh(t.Context())
		requireList("the listing", copied, []string{"PRIV"})
		on = refused
		copied.refresh(t.Context())
		requireNoList("a refused read after a synced listing", copied)
		requireUnknownGauge("a refused read after a synced listing", copied)
		clock = clock.Add(documentedStaleBound + time.Second)
		copied.refresh(t.Context())
		requireNoList("the refusal's backoff past the stale bound", copied)
	})
	t.Run("a missing bucket after a listing", func(t *testing.T) {
		clock := time.Now()
		on := writer
		copied := newCopy(&on, &clock)
		copied.refresh(t.Context())
		requireList("the listing", copied, []string{"PRIV"})
		if err := js.DeleteKeyValue(bus.PrivateProjectsBucket); err != nil {
			t.Fatal(err)
		}
		copied.refresh(t.Context())
		requireNoList("a missing bucket after a synced listing", copied)
		requireUnknownGauge("a missing bucket after a synced listing", copied)
		clock = clock.Add(documentedStaleBound + time.Second)
		copied.refresh(t.Context())
		requireNoList("a missing bucket past the stale bound", copied)
		create()
		copied.refresh(t.Context())
		requireList("the bucket created again", copied, []string{"PRIV"})
	})
}

type blockedPrivateLog struct {
	entered chan struct{}
	release chan struct{}
}

func (w *blockedPrivateLog) Write(p []byte) (int, error) {
	select {
	case w.entered <- struct{}{}:
	default:
	}
	<-w.release
	return len(p), nil
}

func TestAFailedSyncedReadInvalidatesBeforeLogging(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	if err := rig.harness.client.JS().DeleteKeyValue(bus.PrivateProjectsBucket); err != nil {
		t.Fatal(err)
	}
	log := &blockedPrivateLog{entered: make(chan struct{}, 1), release: make(chan struct{})}
	rig.private.logger = logging.NewWithWriter("test", log)
	released := false
	defer func() {
		if !released {
			close(log.release)
		}
	}()
	done := make(chan struct{})
	go func() {
		rig.private.refresh(t.Context())
		close(done)
	}()
	testwait.Receive(t, "the failed-read warning to start", log.entered)
	if got := rig.private.unknown(); got != 1 {
		t.Errorf("unknown while the failed-read warning is blocked = %d, want 1", got)
	}
	close(log.release)
	released = true
	testwait.Receive(t, "the failed read to finish", done)
}

// TestAListenerHoldsANewPrivateProjectWhereOnlyTheLeadersCopyIsUnread: the leader cannot read one key, and
// another copy of the stream can. Each list is whole. A WARN names the key when that starts, once, and a line
// says when it ends.
func TestAListenerHoldsANewPrivateProjectWhereOnlyTheLeadersCopyIsUnread(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	bucket := createSyncedBucket(t, js)
	unread := bustest.StartUnreadableKeys(t, url, bus.PrivateProjectsBucket)
	conn := testnats.Connect(t, unread.URL())
	logs := &logtest.Buffer{}
	copied := newPrivateProjects(func() *natsgo.Conn { return conn }, logging.NewWithWriter("test", logs))
	requireListWith := func(put string, want ...string) {
		t.Helper()
		if _, err := bucket.Put(put, []byte("private")); err != nil {
			t.Fatal(err)
		}
		copied.refresh(t.Context())
		if projects, ok := copied.current(); !ok || !slices.Equal(projects, want) {
			t.Errorf("after %s was put the copy holds %v (usable %t), want %v", put, projects, ok, want)
		}
	}
	requireLines := func(what string, warned, ended int) {
		t.Helper()
		said := logs.String()
		if got := strings.Count(said, "another copy of the stream gave them"); got != warned {
			t.Errorf("%s: %d WARN lines say that another copy answers, want %d:\n%s", what, got, warned, said)
		}
		if got := strings.Count(said, "gives the entry of every key that it lists again"); got != ended {
			t.Errorf("%s: %d lines say that the leader reads again, want %d:\n%s", what, got, ended, said)
		}
	}
	requireListWith("PRIV", "PRIV")
	requireLines("while the leader reads each key", 0, 0)
	unread.Fail(bustest.LastRead, testnats.KVSubject(bus.PrivateProjectsBucket, "PRIV"), -1)
	requireListWith("NEXT", "NEXT", "PRIV")
	requireListWith("THIRD", "NEXT", "PRIV", "THIRD")
	requireLines("while the leader cannot read PRIV", 1, 0)
	if said := logs.String(); !strings.Contains(said, `"keys":["PRIV"]`) {
		t.Errorf("the WARN does not name PRIV:\n%s", said)
	}
	unread.Heal()
	requireListWith("FOURTH", "FOURTH", "NEXT", "PRIV", "THIRD")
	requireLines("once the leader reads each key again", 1, 1)
}

// TestAListenerHoldsItsListBeforeItWritesTheCopyNote: the WARN that another copy answered blocks. The list
// that it speaks of already serves, so a list that waited for the log is never taken for a fresh one.
func TestAListenerHoldsItsListBeforeItWritesTheCopyNote(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	bucket := createSyncedBucket(t, js)
	if _, err := bucket.Put("PRIV", []byte("private")); err != nil {
		t.Fatal(err)
	}
	unread := bustest.StartUnreadableKeys(t, url, bus.PrivateProjectsBucket)
	conn := testnats.Connect(t, unread.URL())
	unread.Fail(bustest.LastRead, testnats.KVSubject(bus.PrivateProjectsBucket, "PRIV"), -1)
	log := &blockedPrivateLog{entered: make(chan struct{}, 1), release: make(chan struct{})}
	copied := newPrivateProjects(func() *natsgo.Conn { return conn }, logging.NewWithWriter("test", log))
	done := make(chan struct{})
	go func() {
		copied.refresh(t.Context())
		close(done)
	}()
	testwait.Receive(t, "the WARN to start", log.entered)
	if projects, ok := copied.current(); !ok || !slices.Equal(projects, []string{"PRIV"}) {
		t.Errorf("while the WARN is blocked the listener holds %v (usable %t), want PRIV", projects, ok)
	}
	close(log.release)
	testwait.Receive(t, "the read to finish", done)
}

// TestAListenerWithNoListTakesNoStartingMembersAnswerForAMissingBucket: a listener that has no list yet reads
// the bucket's state, so the bucket is there. A later question of the same read reaches a member that is still
// starting, which answers that it knows no such stream. No project may read as public for that. Another copy
// answers for a key that the leader listed. The state is asked for a second time where a server that knows no
// leader answered first.
func TestAListenerWithNoListTakesNoStartingMembersAnswerForAMissingBucket(t *testing.T) {
	t.Parallel()
	const (
		starting = "test.starting-member"
		missing  = `{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":404,"err_code":10059,"description":"stream not found"}}`
		leadless = `{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"num_replicas":3},"state":{"messages":1,"last_seq":1},"cluster":{"name":"hub"}}`
	)
	for _, question := range []struct {
		name, keys string
		want       []string
	}{{name: "the list of the keys", keys: ">"}, {name: "whether a key is listed still", keys: "PRIV", want: []string{"PRIV"}}, {name: "the state, asked for a second time"}} {
		t.Run(question.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			direct := testnats.Connect(t, url)
			js, err := direct.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := createSyncedBucket(t, js).Put("PRIV", []byte("private")); err != nil {
				t.Fatal(err)
			}
			unread := bustest.StartUnreadableKeys(t, url, bus.PrivateProjectsBucket)
			unread.Fail(bustest.LastRead, testnats.KVSubject(bus.PrivateProjectsBucket, "PRIV"), -1)
			stream := "KV_" + bus.PrivateProjectsBucket
			member := testnats.StartUnansweredRelayOn(t, unread.URL(), "$JS.API.STREAM.INFO."+stream)
			if question.keys != "" {
				member = testnats.StartUnansweredSubjectInfoRelayOn(t, unread.URL(), stream, testnats.KVSubject(bus.PrivateProjectsBucket, question.keys))
			}
			var asked atomic.Int32
			if _, err := direct.Subscribe(starting, func(request *natsgo.Msg) {
				answer := missing
				if asked.Add(1) == 1 && question.keys == "" {
					answer = leadless
				}
				_ = request.Respond([]byte(answer))
			}); err != nil {
				t.Fatal(err)
			}
			if err := direct.Flush(); err != nil {
				t.Fatal(err)
			}
			conn := testnats.Connect(t, member.URL())
			reads, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			copied := newPrivateProjects(func() *natsgo.Conn { return conn }, logging.New("test"))
			if copied.kv, err = bus.OpenKeyValue(testwait.Context(t), conn, reads, bus.PrivateProjectsBucket); err != nil {
				t.Fatal(err)
			}
			copied.kvConn = conn
			member.Misdirect(0, math.MaxInt, starting)
			copied.refresh(t.Context())
			if projects, ok := copied.current(); ok != (question.want != nil) || !slices.Equal(projects, question.want) {
				t.Errorf("the listener holds %v (usable %t), want %v", projects, ok, question.want)
			}
			if question.keys == "" && asked.Load() < 2 || asked.Load() == 0 {
				t.Errorf("the member was asked %d times, want each question of the row", asked.Load())
			}
			member.Misdirect(0, 0, "")
			copied.refresh(t.Context())
			if projects, ok := copied.current(); !ok || !slices.Equal(projects, []string{"PRIV"}) {
				t.Errorf("once the member serves the stream the listener holds %v (usable %t), want PRIV", projects, ok)
			}
		})
	}
}

// unknownLines counts the log's WARN lines whose whole message is documentedUnknownLine, so a
// message that only contains it, or one at another level, is not counted.
func unknownLines(t *testing.T, logged string) int {
	t.Helper()
	n := 0
	for _, line := range logtest.JSONLines(t, logged) {
		if line["level"] == "WARN" && line["msg"] == documentedUnknownLine {
			n++
		}
	}
	return n
}

func TestAPrivateProjectTheLeaderDoesNotReadIsNoPublicOne(t *testing.T) {
	t.Parallel()
	for _, unreadKey := range []string{"PRIV", bus.PrivateProjectsSyncedKey} {
		t.Run(unreadKey, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			bucket := createSyncedBucket(t, js)
			put := func(key string) {
				t.Helper()
				if _, err := bucket.Put(key, []byte("private")); err != nil {
					t.Fatal(err)
				}
			}
			put("OTHER")
			put("PRIV")
			unread := bustest.StartUnreadableCopies(t, url, bus.PrivateProjectsBucket)
			conn := testnats.Connect(t, unread.URL())
			now := time.Now()
			logs := &logtest.Buffer{}
			newCopy := func() *privateProjects {
				copied := newPrivateProjects(func() *natsgo.Conn { return conn }, logging.NewWithWriter("test", logs))
				copied.now = func() time.Time { return now }
				copied.refresh(t.Context())
				return copied
			}
			requireList := func(what string, copied *privateProjects, asked time.Time, want ...string) {
				t.Helper()
				projects, ok := copied.current()
				if ok != (want != nil) || !slices.Equal(projects, want) {
					t.Errorf("%s: the copy holds %v (usable %t), want %v", what, projects, ok, want)
				}
				if view := copied.view.Load(); want != nil && !view.readAt.Equal(asked) {
					t.Errorf("%s: the list counts from %s, want %s", what, view.readAt, asked)
				}
			}
			listed := newCopy()
			requireList("the complete list", listed, now, "OTHER", "PRIV")
			reads := len(unread.Reads())
			unread.Fail(bustest.LastRead, testnats.KVSubject(bus.PrivateProjectsBucket, unreadKey), -1)
			now = now.Add(privateProjectsRefresh)
			listed.refresh(t.Context())
			if got := len(unread.Reads()); got != reads {
				t.Errorf("the 2-second shortcut read %d keys, want none", got-reads)
			}
			requireList("an unchanged stream", listed, now, "OTHER", "PRIV")
			said := logs.Len()
			for failed := time.Duration(0); failed <= 2*privateProjectsStale; failed += privateProjectsRefresh {
				now = now.Add(privateProjectsRefresh)
				reads := len(unread.Reads())
				listed.refresh(t.Context())
				if got := len(unread.Reads()); got <= reads {
					t.Fatalf("%s after the first failed listing the look read no key, want a full listing until one succeeds", failed)
				}
				requireList("an unchanged stream whose listing fails", listed, now, "OTHER", "PRIV")
			}
			if said := logs.String()[said:]; strings.Count(said, "listener could not read the private projects") != 3 || !strings.Contains(said, unreadKey) {
				t.Errorf("the failing listings of a minute wrote, want the WARN that names %s at its start and after each 30 seconds:\n%s", unreadKey, said)
			}
			confirmed := now
			put("OTHER")
			for now = now.Add(privateProjectsRefresh); now.Sub(confirmed) < privateProjectsStale; now = now.Add(privateProjectsRefresh) {
				listed.refresh(t.Context())
				requireList("a stream that moved, before the list's stale bound", listed, confirmed, "OTHER", "PRIV")
			}
			listed.refresh(t.Context())
			requireList("a stream that moved, past the list's stale bound", listed, confirmed)
			hold := &privateHold{allowed: []string{"OWN"}, source: listed}
			if _, err := hold.refuses("OTHER"); !errors.Is(err, errPrivateProjectsUnknown) {
				t.Errorf("the stale list allowed another project: %v", err)
			}
			if hidden, err := hold.refuses("OWN"); err != nil || hidden {
				t.Errorf("the named project lost its exemption: hidden=%t error=%v", hidden, err)
			}
			requireList("a copy that never completed a list", newCopy(), now)
			unread.Heal()
			listed.refresh(t.Context())
			requireList("the healed stream", listed, now, "OTHER", "PRIV")
		})
	}
}

// TestAListenerKeepsItsListOnlyOnTheLeadersWord: nothing is written after a complete list, and each full reading
// fails. A server that knows no leader answers for the stream's state. Where the questions that are asked again
// reach the leader, the list goes on, counted from before the question. Where they do not, it ends after 30
// seconds, also where that server's copy holds each write.
func TestAListenerKeepsItsListOnlyOnTheLeadersWord(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		states testnats.Answering
		newest bool
		goesOn bool
	}{
		{name: "the leader answers the second question", states: testnats.AnswersFirst, goesOn: true},
		{name: "no leader answers, and the copy lacks a write", states: testnats.AnswersAlone},
		{name: "no leader answers, and the copy holds each write", states: testnats.AnswersAlone, newest: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := createSyncedBucket(t, js).Put("PRIV", []byte("private")); err != nil {
				t.Fatal(err)
			}
			unread := bustest.StartUnreadableCopies(t, url, bus.PrivateProjectsBucket)
			member := testnats.StartLeaderlessMember(t, unread.URL(), "KV_"+bus.PrivateProjectsBucket)
			if row.newest {
				member.HoldsNewest()
			}
			conn := testnats.Connect(t, member.URL())
			var elapsed atomic.Int64
			start := time.Now()
			copied := newPrivateProjects(func() *natsgo.Conn { return conn }, logging.New("test"))
			copied.now = func() time.Time { return start.Add(time.Duration(elapsed.Load())) }
			member.Before(func() { elapsed.Store(int64(time.Second)) })
			copied.refresh(t.Context())
			if view := copied.view.Load(); view == nil || !view.readAt.Equal(start) {
				t.Fatalf("the complete list is %+v, want one that counts from before its first question", view)
			}
			unread.Fail(bustest.LastRead, testnats.KVSubject(bus.PrivateProjectsBucket, "PRIV"), -1)
			member.Answers(row.states, testnats.AnswersNever)
			asked := privateProjectsStale + privateProjectsRefresh
			elapsed.Store(int64(asked))
			member.Before(func() { elapsed.Store(int64(asked + time.Second)) })
			copied.refresh(t.Context())
			projects, ok := copied.current()
			if ok != row.goesOn || ok && !slices.Equal(projects, []string{"PRIV"}) {
				t.Errorf("33 seconds after the list the listener holds %v (usable %t), want its list %t", projects, ok, row.goesOn)
			}
			if view := copied.view.Load(); row.goesOn && !view.readAt.Equal(start.Add(asked)) {
				t.Errorf("the list counts from %s, want %s, when the listener asked", view.readAt, start.Add(asked))
			}
		})
	}
}

// TestAFinishedListThatNamesNoProjectStandsOnTheLeadersWord: Dispatch finished a list that names no private
// project (bus.PrivateProjects.Sync), and each later full reading fails. Where the stream's leader answers that
// nothing was written, the empty list goes on, and a project the caller does not name is still public. Where no
// leader answers, the list ends 30 seconds after it was read, and that project waits for a list.
func TestAFinishedListThatNamesNoProjectStandsOnTheLeadersWord(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		states testnats.Answering
		goesOn bool
	}{
		{name: "the leader answers the second question", states: testnats.AnswersFirst, goesOn: true},
		{name: "no leader answers", states: testnats.AnswersAlone},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			bustest.FinishPrivateProjects(t, url)
			unread := bustest.StartUnreadableCopies(t, url, bus.PrivateProjectsBucket)
			member := testnats.StartLeaderlessMember(t, unread.URL(), "KV_"+bus.PrivateProjectsBucket)
			conn := testnats.Connect(t, member.URL())
			var elapsed atomic.Int64
			start := time.Now()
			copied := newPrivateProjects(func() *natsgo.Conn { return conn }, logging.New("test"))
			copied.now = func() time.Time { return start.Add(time.Duration(elapsed.Load())) }
			member.Before(func() { elapsed.Store(int64(time.Second)) })
			copied.refresh(t.Context())
			if projects, ok := copied.current(); !ok || len(projects) != 0 {
				t.Fatalf("the finished list is %v (usable %t), want an empty one", projects, ok)
			}
			unread.Fail(bustest.LastRead, testnats.KVSubject(bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey), -1)
			member.Answers(row.states, testnats.AnswersNever)
			asked := privateProjectsStale + privateProjectsRefresh
			elapsed.Store(int64(asked))
			member.Before(func() { elapsed.Store(int64(asked + time.Second)) })
			copied.refresh(t.Context())
			if projects, ok := copied.current(); ok != row.goesOn || ok && len(projects) != 0 {
				t.Errorf("33 seconds after the empty list the listener holds %v (usable %t), want the empty list %t", projects, ok, row.goesOn)
			}
			hold := &privateHold{source: copied}
			hidden, err := hold.refuses("PUB")
			switch {
			case row.goesOn && (err != nil || hidden):
				t.Errorf("under the empty list a project the caller does not name is hidden=%t error=%v, want public", hidden, err)
			case !row.goesOn && !errors.Is(err, errPrivateProjectsUnknown):
				t.Errorf("past the empty list's 30 seconds a project the caller does not name is hidden=%t error=%v, want %v", hidden, err, errPrivateProjectsUnknown)
			}
		})
	}
}

// TestAFailedFullReadingIsFollowedByAnother: the stream moved right after a complete list, and the full reading
// fails. The next look comes a second later, within the 3 seconds in which a full reading stands. A former leader
// answers it with the state of that complete list. The look reads every key all the same.
func TestAFailedFullReadingIsFollowedByAnother(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	direct := testnats.Connect(t, url)
	js, err := direct.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	bucket, state := createSyncedBucket(t, js), "$JS.API.STREAM.INFO.KV_"+bus.PrivateProjectsBucket
	if _, err := bucket.Put("PRIV", []byte("private")); err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	former, err := direct.RequestWithContext(ctx, state, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := direct.Subscribe("test.former-leader", func(question *natsgo.Msg) {
		answer := former
		if strings.Contains(string(question.Data), "subjects_filter") {
			listed, err := direct.RequestWithContext(ctx, state, question.Data)
			if err != nil {
				return
			}
			answer = listed
		}
		_ = question.Respond(answer.Data)
	}); err != nil {
		t.Fatal(err)
	}
	if err := direct.Flush(); err != nil {
		t.Fatal(err)
	}
	unread := bustest.StartUnreadableCopies(t, url, bus.PrivateProjectsBucket)
	states := testnats.StartUnansweredRelayOn(t, unread.URL(), state)
	conn := testnats.Connect(t, states.URL())
	now := time.Now()
	copied := newPrivateProjects(func() *natsgo.Conn { return conn }, logging.New("test"))
	copied.now = func() time.Time { return now }
	look := func(what string, reads bool) {
		t.Helper()
		before := len(unread.Reads())
		copied.refresh(t.Context())
		if got := len(unread.Reads()) > before; got != reads {
			t.Errorf("%s: the look read the keys %t, want %t", what, got, reads)
		}
	}
	look("the first list", true)
	now = now.Add(time.Second)
	look("a second later, with nothing written", false)
	unread.Fail(bustest.LastRead, testnats.KVSubject(bus.PrivateProjectsBucket, "PRIV"), -1)
	if _, err := bucket.Put("NEXT", []byte("private")); err != nil {
		t.Fatal(err)
	}
	look("the stream moved, and PRIV is unread", true)
	states.Misdirect(0, math.MaxInt, "test.former-leader")
	now = now.Add(time.Second)
	look("a former leader gives the listed state after the failed reading", true)
}

type olderCopy struct {
	jetstream.KeyValue
	held    []jetstream.KeyValueEntry
	watches atomic.Int32
}

func (c *olderCopy) Watch(context.Context, string, ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	c.watches.Add(1)
	updates := make(chan jetstream.KeyValueEntry, len(c.held)+1)
	for _, entry := range c.held {
		updates <- entry
	}
	updates <- nil
	return &olderWatch{updates: updates}, nil
}

type olderWatch struct {
	updates chan jetstream.KeyValueEntry
	stop    sync.Once
}

func (w *olderWatch) Updates() <-chan jetstream.KeyValueEntry { return w.updates }

func (w *olderWatch) Stop() error {
	w.stop.Do(func() { close(w.updates) })
	return nil
}

func (w *olderWatch) Error() <-chan error { return nil }

// TestAListFromACopyThatLacksAStoredProjectNeverCounts: NEXT is stored after a complete list. The leader gives the
// state and lists NEXT, and cannot give its entry. Each other copy answers as it stood before NEXT was stored.
// No list without NEXT counts as complete, and the list from before NEXT ends 30 seconds after it was asked for.
func TestAListFromACopyThatLacksAStoredProjectNeverCounts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		deleted bool
	}{{name: "the copy never held it"}, {name: "the copy holds its earlier deletion", deleted: true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			bucket := createSyncedBucket(t, js)
			put := func(key string) {
				t.Helper()
				if _, err := bucket.Put(key, []byte("private")); err != nil {
					t.Fatal(err)
				}
			}
			if row.deleted {
				put("NEXT")
				if err := bucket.Delete("NEXT"); err != nil {
					t.Fatal(err)
				}
			}
			put("PRIV")
			unread := bustest.StartUnreadableKeys(t, url, bus.PrivateProjectsBucket)
			conn := testnats.Connect(t, unread.URL())
			reads, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			opened, err := bus.OpenKeyValue(testwait.Context(t), conn, reads, bus.PrivateProjectsBucket)
			if err != nil {
				t.Fatal(err)
			}
			watcher, err := opened.WatchHandle().Watch(testwait.Context(t), ">")
			if err != nil {
				t.Fatal(err)
			}
			older := &olderCopy{KeyValue: opened.WatchHandle()}
			for entry := testwait.Receive(t, "what the copy holds", watcher.Updates()); entry != nil; entry = testwait.Receive(t, "what the copy holds", watcher.Updates()) {
				older.held = append(older.held, entry)
			}
			if err := watcher.Stop(); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			copied := newPrivateProjects(func() *natsgo.Conn { return conn }, logging.New("test"))
			copied.now = func() time.Time { return now }
			copied.kv, copied.kvConn = bus.NewKeyValue(opened.Legacy(), older, opened.Streams()), conn
			copied.refresh(t.Context())
			listedAt := now
			put("NEXT")
			unread.Fail(bustest.LastRead, testnats.KVSubject(bus.PrivateProjectsBucket, "NEXT"), -1)
			for now = now.Add(privateProjectsRefresh); now.Sub(listedAt) < privateProjectsStale; now = now.Add(privateProjectsRefresh) {
				copied.refresh(t.Context())
				if projects, ok := copied.current(); !ok || !slices.Equal(projects, []string{"PRIV"}) || !copied.view.Load().readAt.Equal(listedAt) {
					t.Fatalf("%s after the list the listener holds %v (usable %t) of %s, want PRIV of %s", now.Sub(listedAt), projects, ok, copied.view.Load().readAt, listedAt)
				}
			}
			copied.refresh(t.Context())
			if projects, ok := copied.current(); ok {
				t.Errorf("%s after the list the listener still holds %v, want no list", now.Sub(listedAt), projects)
			}
			if older.watches.Load() == 0 {
				t.Error("no listing asked another copy for NEXT")
			}
			unread.Heal()
			copied.refresh(t.Context())
			if projects, ok := copied.current(); !ok || !slices.Equal(projects, []string{"NEXT", "PRIV"}) {
				t.Errorf("once the leader gives each entry the listener holds %v (usable %t), want NEXT and PRIV", projects, ok)
			}
		})
	}
}

// TestAProjectStoredDuringAListingIsReadAtTheNextLook: NEXT is stored after the leader listed the keys and before
// the listener read them all, so the list lacks it. That list stands for the state from before it, so the next
// look, within the 3 seconds in which a full reading stands, finds that the stream moved and reads every key.
func TestAProjectStoredDuringAListingIsReadAtTheNextLook(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	bucket := createSyncedBucket(t, js)
	if _, err := bucket.Put("PRIV", []byte("private")); err != nil {
		t.Fatal(err)
	}
	reads := bustest.StartUnreadableKeys(t, url, bus.PrivateProjectsBucket)
	conn := testnats.Connect(t, reads.URL())
	var stored sync.Once
	reads.Before(func(bustest.StoredRead) {
		stored.Do(func() {
			if _, err := bucket.Put("NEXT", []byte("private")); err != nil {
				t.Errorf("store NEXT during the listing: %v", err)
			}
		})
	})
	now := time.Now()
	copied := newPrivateProjects(func() *natsgo.Conn { return conn }, logging.New("test"))
	copied.now = func() time.Time { return now }
	copied.refresh(t.Context())
	if projects, ok := copied.current(); !ok || !slices.Equal(projects, []string{"PRIV"}) {
		t.Fatalf("control: the first list is %v (usable %t), want PRIV, from before NEXT was stored", projects, ok)
	}
	now = now.Add(privateProjectsRefresh)
	copied.refresh(t.Context())
	if projects, ok := copied.current(); !ok || !slices.Equal(projects, []string{"NEXT", "PRIV"}) {
		t.Errorf("at the next look the listener holds %v (usable %t), want NEXT and PRIV", projects, ok)
	}
}

// TestAListFromBeforeTheStateExtendsNothing: the leader's state holds a write that the listener's list lacks. A
// former leader, which does not know it yet, answers each question for the keys with the list from before that
// write. The full readings fail, and the list ends after 30 seconds.
func TestAListFromBeforeTheStateExtendsNothing(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	direct := testnats.Connect(t, url)
	js, err := direct.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	bucket, stream := createSyncedBucket(t, js), "KV_"+bus.PrivateProjectsBucket
	if _, err := bucket.Put("PRIV", []byte("private")); err != nil {
		t.Fatal(err)
	}
	lists := testnats.StartUnansweredSubjectInfoRelayOn(t, url, stream, testnats.KVSubject(bus.PrivateProjectsBucket, ">"))
	conn := testnats.Connect(t, lists.URL())
	now := time.Now()
	copied := newPrivateProjects(func() *natsgo.Conn { return conn }, logging.New("test"))
	copied.now = func() time.Time { return now }
	copied.refresh(t.Context())
	listedAt := now
	request, err := json.Marshal(map[string]string{"subjects_filter": testnats.KVSubject(bus.PrivateProjectsBucket, ">")})
	if err != nil {
		t.Fatal(err)
	}
	former, err := direct.RequestWithContext(testwait.Context(t), "$JS.API.STREAM.INFO."+stream, request)
	if err != nil {
		t.Fatal(err)
	}
	testnats.RespondOn(t, direct, "test.former-leader", string(former.Data))
	if _, err := bucket.Put("NEXT", []byte("private")); err != nil {
		t.Fatal(err)
	}
	lists.Misdirect(0, math.MaxInt, "test.former-leader")
	for now = now.Add(privateProjectsRefresh); now.Sub(listedAt) < privateProjectsStale; now = now.Add(privateProjectsRefresh) {
		copied.refresh(t.Context())
		if projects, ok := copied.current(); !ok || !slices.Equal(projects, []string{"PRIV"}) {
			t.Fatalf("%s after the list the listener holds %v (usable %t), want PRIV", now.Sub(listedAt), projects, ok)
		}
	}
	copied.refresh(t.Context())
	if projects, ok := copied.current(); ok {
		t.Errorf("%s after the list the listener still holds %v, want no list", now.Sub(listedAt), projects)
	}
	lists.Misdirect(0, 0, "")
	copied.refresh(t.Context())
	if projects, ok := copied.current(); !ok || !slices.Equal(projects, []string{"NEXT", "PRIV"}) {
		t.Errorf("once the leader lists the keys the listener holds %v (usable %t), want NEXT and PRIV", projects, ok)
	}
}
