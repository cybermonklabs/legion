//go:build unix

package bus

import (
	"errors"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestAPrivacyAnswerIsAbsentOnlyWhereItsLeaderSaysSo: a server that still starts its copy of the stream answers a stream's
// info with "stream not found", after another one has read the stream. The hub here answers by hand.
// Control: let readPrivacyAnswer take that answer to its second request for LeaderAbsent.
func TestAPrivacyAnswerIsAbsentOnlyWhereItsLeaderSaysSo(t *testing.T) {
	t.Parallel()
	const noMessage = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
	const noStream = `{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":404,"err_code":10059,"description":"stream not found"}}`
	const named = `"config":{"name":"` + privacyAnswerStream + `"}`
	const leader = named + `,"cluster":{"name":"hub","leader":"one"}`
	for _, row := range []struct {
		name, get, info, refusal string
		wantErr                  error
	}{
		{"no bucket", noStream, noStream, "", nil},
		{"no such key", noMessage, InfoOf(privacyAnswerStream, `"total":0,"state":{"messages":1},`+leader), "", nil},
		{"no stream once the leader has answered", noMessage, noStream, "stream not found", nil},
		{"a copy that is not the leader", noMessage, InfoOf(privacyAnswerStream, `"total":0,"state":{"messages":0}`), "", ErrNoLeaderAnswer},
		{"a list shorter than its count", noMessage, InfoOf(privacyAnswerStream, `"total":1,"state":{"messages":1},`+leader), "lists 0 of the 1 subjects", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, url := testnats.StartConfig(t, "", nil, true)
			hub, err := nats.Connect(url)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(hub.Close)
			for call, answer := range map[string]string{"STREAM.MSG.GET": row.get, "STREAM.INFO": row.info} {
				if _, err := hub.Subscribe(jsAPI(call, privacyAnswerStream), func(request *nats.Msg) { _ = request.Respond([]byte(answer)) }); err != nil {
					t.Fatal(err)
				}
			}
			if err := hub.Flush(); err != nil {
				t.Fatal(err)
			}
			client, err := Connect([]string{url})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { closeClient(t, client) })
			entry, err := ReadPrivacyAnswer(testwait.Context(t), client)
			switch {
			case entry.Kind != LeaderAbsent:
				t.Fatalf("read %+v, %v; want an absent answer", entry, err)
			case row.wantErr != nil:
				if !errors.Is(err, row.wantErr) {
					t.Fatalf("read %+v, %v; want %v", entry, err, row.wantErr)
				}
			default:
				if (err == nil) != (row.refusal == "") || err != nil && !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("read %+v, %v; want an absent answer, or an error that says %q", entry, err, row.refusal)
				}
			}
		})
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
