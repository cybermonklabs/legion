//go:build unix

package bus

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
