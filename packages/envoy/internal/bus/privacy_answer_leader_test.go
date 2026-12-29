//go:build unix

package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	noStoredMessage = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
	noStoredStream  = `{"error":{"code":404,"err_code":10059,"description":"stream not found"}}`
)

func privacyAnswerHub(t *testing.T, get, info func() string) (url string) {
	t.Helper()
	_, url = testnats.StartConfig(t, "", nil, true)
	hub, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.Close)
	for call, answer := range map[string]func() string{"STREAM.MSG.GET": get, "STREAM.INFO": info} {
		if _, err := hub.Subscribe(jsAPI(call, privacyAnswerStream), func(request *nats.Msg) { _ = request.Respond([]byte(answer())) }); err != nil {
			t.Fatal(err)
		}
	}
	if err := hub.Flush(); err != nil {
		t.Fatal(err)
	}
	return url
}

func always(answer string) func() string { return func() string { return answer } }

// TestAPrivacyAnswerIsAbsentOnlyWhereItsLeaderSaysSo: a server that still starts its copy of the stream answers a stream's
// info with "stream not found", after another one has read the stream. The hub here answers by hand.
// Control: let readPrivacyAnswer take that answer to its second request for LeaderAbsent.
func TestAPrivacyAnswerIsAbsentOnlyWhereItsLeaderSaysSo(t *testing.T) {
	t.Parallel()
	const leader = `"cluster":{"name":"hub","leader":"one"}`
	for _, row := range []struct {
		name, get, info string
		refusal         any
	}{
		{"no bucket", noStoredStream, noStoredStream, ""},
		{"no such key", noStoredMessage, `{"total":0,"state":{"messages":1},` + leader + `}`, ""},
		{"no stream once the leader has answered", noStoredMessage, noStoredStream, nats.ErrStreamNotFound},
		{"a copy that is not the leader", noStoredMessage, `{"total":0,"state":{"messages":0}}`, ErrKeyListBehind},
		{"a list shorter than its count", noStoredMessage, `{"total":1,"state":{"messages":1},` + leader + `}`, ErrIncompleteKeyList},
		{"a list longer than its count", noStoredMessage, `{"total":0,"state":{"messages":1,"subjects":{"` + privacyAnswerSubject + `":1}},` + leader + `}`, ErrIncompleteKeyList},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, err := Connect([]string{privacyAnswerHub(t, always(row.get), always(row.info))})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { closeClient(t, client) })
			entry, err := ReadPrivacyAnswer(testwait.Context(t), client)
			switch refusal := row.refusal.(type) {
			case error:
				if !errors.Is(err, refusal) {
					t.Fatalf("read %+v, %v; want %v", entry, err, refusal)
				}
			case string:
				if entry.Kind != LeaderAbsent || (err == nil) != (refusal == "") || err != nil && !strings.Contains(err.Error(), refusal) {
					t.Fatalf("read %+v, %v; want an absent answer, or an error that says %q", entry, err, refusal)
				}
			}
		})
	}
}

// TestAPrivacyAnswerListedAfterTheFirstMissIsReadAgain: a write can finish between the first message read and the list.
// Control: return the first miss without reading a listed answer.
func TestAPrivacyAnswerListedAfterTheFirstMissIsReadAgain(t *testing.T) {
	t.Parallel()
	var gets atomic.Int64
	get := func() string {
		if gets.Add(1) == 1 {
			return noStoredMessage
		}
		return `{"message":{"subject":"` + privacyAnswerSubject + `","seq":7,"data":"cmVzdHJpY3RlZA==","time":"2026-12-28T00:00:00Z"}}`
	}
	const listed = `{"total":1,"state":{"messages":1,"subjects":{"` + privacyAnswerSubject + `":1}},"cluster":{"leader":"n1"}}`
	client := serverClient(t, privacyAnswerHub(t, get, always(listed)))
	entry, err := ReadPrivacyAnswer(testwait.Context(t), client)
	if err != nil || entry.Kind != LeaderPut || entry.Revision != 7 || string(entry.Value) != PrivacyAnswerRestricted {
		t.Fatalf("read %+v, %v after the first miss; want restricted at revision 7", entry, err)
	}
}

func cutOff(t *testing.T, cluster *testnats.Cluster, member int) func() {
	t.Helper()
	answer, err := http.Get(cluster.Servers[member].MonitorURL() + "/varz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = answer.Body.Close() }()
	var server struct {
		Cluster struct {
			Name string `json:"name"`
			Host string `json:"addr"`
		} `json:"cluster"`
	}
	if err := json.NewDecoder(answer.Body).Decode(&server); err != nil {
		t.Fatal(err)
	}
	apart := fmt.Sprintf(`cluster {
  name: %q
  listen: "%s:-1"
  no_advertise: true
  compression: s2_fast
  routes: [ "nats-route://127.0.0.1:1" ]
  authorization { user: apart, password: apart }
}
`, server.Cluster.Name, server.Cluster.Host)
	if err := cluster.ReloadMember(t, member, apart); err != nil {
		t.Fatal(err)
	}
	rejoin := sync.OnceFunc(func() {
		if err := cluster.ReloadMember(t, member, ""); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(rejoin)
	return rejoin
}

// TestAPrivacyAnswerReadAfterTheFormerLeaderRejoinsFindsRestricted cuts the stream's leader off from the other servers.
// Meanwhile it can answer an old empty list or stop answering; neither establishes current-leader authority.
func TestAPrivacyAnswerReadAfterTheFormerLeaderRejoinsFindsRestricted(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	former := cluster.MetaLeader()
	conn := testnats.Connect(t, cluster.Servers[former].URL())
	t.Cleanup(conn.Close)
	cluster.CreateKeyValue(t, conn, guardBucket(PrivacyAnswerBucket, 3))
	cluster.MoveStreamLeader(t, privacyAnswerStream, former)
	beside := func(member int) *Client {
		client, err := Connect([]string{cluster.Servers[member].URL()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { closeClient(t, client) })
		return client
	}
	reader, writer := beside(former), beside((former+1)%len(cluster.Servers))
	ctx := testwait.Context(t)
	entry, err := ReadPrivacyAnswer(ctx, reader)
	if err != nil || entry.Kind != LeaderAbsent {
		t.Fatalf("beside a leader that the others follow: read %+v, %v; want an absent answer", entry, err)
	}

	rejoin := cutOff(t, cluster, former)
	var stored uint64
	testwait.Until(t, "the servers left to store restricted", func() (error, bool) {
		try, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		var err error
		stored, err = WritePrivacyAnswer(try, writer, PrivacyAnswerRestricted, nil)
		return err, err == nil
	})
	try, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	entry, err = ReadPrivacyAnswer(try, reader)
	if err == nil && entry.Kind != LeaderAbsent {
		t.Fatalf("the isolated former leader read %+v; want its old empty bucket or an error", entry)
	}
	t.Logf("beside the former leader: entry %+v, error %v", entry, err)
	rejoin()
	cluster.AwaitReady(t)
	cluster.AwaitStreamStored(t, "$G", privacyAnswerStream, 3, stored)
	cluster.AwaitAgreedStreamLeader(t, privacyAnswerStream)
	entry, err = ReadPrivacyAnswer(ctx, reader)
	if err != nil || entry.Kind != LeaderPut || entry.Revision < stored || string(entry.Value) != PrivacyAnswerRestricted {
		t.Fatalf("after the former leader rejoins: read %+v, %v; want restricted at or after revision %d", entry, err, stored)
	}
}

// TestEachJetStreamErrorOfThePrivacyAnswersReadsWritesItsLine: controls: take each eventline call out of privacy_answer.go
// and stream_values.go.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's one event log.
func TestEachJetStreamErrorOfThePrivacyAnswersReadsWritesItsLine(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "privacy-answer", time.Hour)
	client := serverClient(t, privacyAnswerHub(t, always(noStoredMessage), always(noStoredStream)))
	if entry, err := ReadPrivacyAnswer(testwait.Context(t), client); err == nil {
		t.Fatalf("read %+v beside a stream that is not found, want an error", entry)
	}
	const listed = `{"total":1,"state":{"messages":1,"subjects":{"` + privacyAnswerSubject + `":1}},"cluster":{"leader":"n1"}}`
	for _, answers := range [][]string{{noStoredStream}, {listed, noStoredStream}} {
		api := JetStreamAPI{Requests: &scriptedRequests{answers: answers}}
		if read, err := ReadSubject(testwait.Context(t), api, privacyAnswerStream, privacyAnswerSubject, guardWriter); err == nil {
			t.Fatalf("ReadSubject read %+v from the answers %v, want an error", read, answers)
		}
	}
	want := []eventlinetest.APIError{
		{Family: "STREAM.MSG.GET", Caller: "readPrivacyAnswerOnce", Code: 10037},
		{Family: "STREAM.INFO", Caller: "privacyAnswerListed", Code: 10059},
		{Family: "STREAM.INFO", Caller: "leaderInfo", Code: 10059},
		{Family: "STREAM.MSG.GET", Caller: "storedValue", Code: 10059},
	}
	if got := lines.APIErrors(t); !slices.Equal(got, want) {
		t.Errorf("the reads wrote the lines %+v, want %+v", got, want)
	}
}

// TestAStoredPrivacyAnswerThatItsLeaderCannotOpenIsNoAbsentOne: a listener takes an answer that was never stored for
// PrivacyAnswerOpen. Control: let readPrivacyAnswer answer LeaderAbsent at the leader's first "message not found".
func TestAStoredPrivacyAnswerThatItsLeaderCannotOpenIsNoAbsentOne(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	const damaged = 2
	stream := "KV_" + PrivacyAnswerBucket
	cluster := testnats.StartCluster(t, 3)
	conn, _ := guardMember(t, cluster)
	kv := cluster.CreateKeyValue(t, conn, guardBucket(PrivacyAnswerBucket, 3))
	stored, err := kv.Put(PrivacyAnswerKey, []byte(PrivacyAnswerRestricted))
	if err != nil {
		t.Fatal(err)
	}
	last := rollPastFirstBlock(t, kv)
	cluster.AwaitStreamStored(t, "$G", stream, 3, last)
	block := firstBlock(t, cluster.Servers[damaged], stream)
	cluster.Servers[damaged].Stop(t)
	makeUnopenable(t, block)
	cluster.Servers[damaged].Start(t)
	cluster.AwaitReady(t)
	cluster.AwaitStreamStored(t, "$G", stream, 3, last)
	cluster.MoveStreamLeader(t, stream, damaged)
	client, err := Connect([]string{cluster.Servers[0].URL()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeClient(t, client) })

	entry, err := ReadPrivacyAnswer(testwait.Context(t), client)
	if !errors.Is(err, ErrUnreadableSubject) {
		t.Fatalf("restricted is stored and its leader cannot open it: read %+v, %v; want ErrUnreadableSubject", entry, err)
	}
	restorePermissions(t, block)
	entry, err = ReadPrivacyAnswer(testwait.Context(t), client)
	if err != nil || entry.Kind != LeaderPut || entry.Revision != stored || string(entry.Value) != PrivacyAnswerRestricted {
		t.Fatalf("once the leader can open it: read %+v, %v; want restricted at revision %d", entry, err, stored)
	}
}
