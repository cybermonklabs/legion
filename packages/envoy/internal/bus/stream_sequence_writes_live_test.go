//go:build natslive

// The writes conditional on a stream's last sequence beside the last sequence of their own subject
// (CreateKeyAtStreamSequence in kv_keys.go, PublishIfLastSubjectAndStreamSequence in
// subject_messages.go), made by a Client on its connection against the in-process nats-server
// v2.15.1 packages/envoy/go.mod links, a lone server for the conditions themselves and a
// three-member cluster for a write still in process at the leader. The catch-up service stores the
// keys of a context and deletes its head key through them, and Verification checks of that service
// rely on them, so the file sits behind the natslive tag, as subject_messages_live_test.go does.

package bus

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A deletion marker written by PublishIfLastSubjectAndStreamSequence is stored only while its key's
// last sequence and the stream's last sequence are both the ones it names, on the one append: a
// write of another key since the stream's sequence refuses it though its own key did not move, so
// does a key revision a later write replaced, and neither stores anything. The stored marker keeps
// its own headers, Nats-TTL among them, and expires at it; an Expected-Last-Sequence the caller's
// headers carry gives way to the argument's; it carries no Nats-Msg-Id, and headers that carry one
// are refused before anything is sent.
func TestPublishIfLastSubjectAndStreamSequenceHoldsTheSubjectsAndTheStreamsLastSequence(t *testing.T) {
	t.Parallel()
	const bucket = "markers_global"
	stream, subject := "KV_"+bucket, "$KV."+bucket+".h.a"
	client, _ := keyBucket(t, bucket)
	ctx := testwait.Context(t)
	last := func() uint64 {
		t.Helper()
		status, err := client.StreamStatus(ctx, stream, "")
		if err != nil {
			t.Fatalf("read %s's last sequence: %v", stream, err)
		}
		return status.LastSequence
	}
	revision, err := client.UpdateKey(ctx, bucket, "h.a", []byte("collection record"), 0)
	if err != nil {
		t.Fatalf("the head's write: %v", err)
	}
	marker := func() SubjectWrite {
		return SubjectWrite{Subject: subject, Header: map[string][]string{
			"KV-Operation":         {"DEL"},
			jetstream.MsgTTLHeader: {"1s"},
			// A condition the caller's message carries gives way to the one the arguments name.
			jetstream.ExpectedLastSeqHeader: {"99"},
		}}
	}
	g := last()
	if _, err := client.UpdateKey(ctx, bucket, "c.topic.t", []byte("a key written after G"), 0); err != nil {
		t.Fatalf("another key's write: %v", err)
	}
	if _, err := client.PublishIfLastSubjectAndStreamSequence(ctx, stream, marker(), revision, g); !errors.Is(err, ErrWrongLastSequence) {
		t.Fatalf("the marker at the stream's stale last sequence %d = %v, want ErrWrongLastSequence", g, err)
	}
	g = last()
	if _, err := client.PublishIfLastSubjectAndStreamSequence(ctx, stream, marker(), revision+1, g); !errors.Is(err, ErrWrongLastSequence) {
		t.Fatalf("the marker at a revision %d its key does not hold = %v, want ErrWrongLastSequence", revision+1, err)
	}
	if got := last(); got != g {
		t.Fatalf("the refused markers moved %s's last sequence from %d to %d", stream, g, got)
	}
	withID := marker()
	withID.Header[jetstream.MsgIDHeader] = []string{"taken"}
	writes := watchSubject(t, client.Connection(), "$KV."+bucket+".>")
	if _, err := client.PublishIfLastSubjectAndStreamSequence(ctx, stream, withID, revision, g); !errors.Is(err, ErrPublishCarriesMsgID) {
		t.Fatalf("the marker whose headers carry %s = %v, want ErrPublishCarriesMsgID", jetstream.MsgIDHeader, err)
	}
	if sent := heldBefore(t, client.Connection(), writes); len(sent) != 0 {
		t.Errorf("the refused marker sent %d messages, want none", len(sent))
	}

	stored, err := client.PublishIfLastSubjectAndStreamSequence(ctx, stream, marker(), revision, g)
	if err != nil {
		t.Fatalf("the marker at the key's revision %d and the stream's last sequence %d: %v", revision, g, err)
	}
	held, err := client.LastBySubject(ctx, stream, subject)
	if err != nil || held.Sequence != stored || stored != g+1 {
		t.Fatalf("h.a holds %+v, %v; want the marker at %d", held, err, g+1)
	}
	for name, want := range map[string]string{
		"KV-Operation":                      "DEL",
		jetstream.MsgTTLHeader:              "1s",
		jetstream.ExpectedLastSeqHeader:     strconv.FormatUint(g, 10),
		jetstream.ExpectedLastSubjSeqHeader: strconv.FormatUint(revision, 10),
		jetstream.ExpectedStreamHeader:      stream,
	} {
		if got := held.Header[name]; !slices.Equal(got, []string{want}) {
			t.Errorf("the stored marker carries %s %q, want %q", name, got, want)
		}
	}
	if ids, ok := held.Header[jetstream.MsgIDHeader]; ok {
		t.Errorf("the stored marker carries %s %q, want none", jetstream.MsgIDHeader, ids)
	}
	testwait.Until(t, "the stream to expire the marker at its Nats-TTL", func() (error, bool) {
		_, err := client.LastBySubject(ctx, stream, subject)
		return err, errors.Is(err, ErrNoMessage)
	})
}

// On a stream of three copies, each write conditional on the stream's last sequence is refused
// while a write of another key that came after the caller read that sequence is still in process
// at the leader (testnats.Cluster.HoldReplicatingWrite): the leader judges the condition against
// every write it has proposed, applied or not (nats-server v2.15.1
// checkMsgHeadersPreClusteredProposal, clseq), so a pending proposal invalidates the comparison as
// a landed write does. Neither refused write stores anything, and once the held write has landed
// each succeeds at the stream's new last sequence.
func TestTheStreamSequenceConditionsAreRefusedWhileAnotherKeysWriteIsInProcess(t *testing.T) {
	t.Parallel()
	const bucket = "pending_global"
	stream := "KV_" + bucket
	cluster := testnats.StartCluster(t, 3)
	cluster.CreateStream(t, nats.StreamConfig{
		Name: stream, Subjects: []string{"$KV." + bucket + ".>"}, MaxMsgsPerSubject: 1,
		Storage: nats.FileStorage, Replicas: 3, AllowMsgTTL: true, DenyDelete: true, AllowRollup: true,
	})
	cluster.MoveStreamLeader(t, stream, 0)
	client := serverClient(t, cluster.Servers[0].URL())
	ctx := testwait.Context(t)
	head, err := client.UpdateKey(ctx, bucket, "h.a", []byte("collection record"), 0)
	if err != nil {
		t.Fatalf("the head's write: %v", err)
	}
	if _, err := client.UpdateKey(ctx, bucket, "h.b", []byte("another head"), 0); err != nil {
		t.Fatalf("another head's write: %v", err)
	}
	status, err := client.StreamStatus(ctx, stream, "")
	if err != nil {
		t.Fatalf("read %s's last sequence: %v", stream, err)
	}
	g := status.LastSequence
	marker := SubjectWrite{Subject: "$KV." + bucket + ".h.a", Header: map[string][]string{"KV-Operation": {"DEL"}, jetstream.MsgTTLHeader: {"72h"}}}

	release := cluster.HoldReplicatingWrite(t, stream, "$KV."+bucket+".h.b")
	// The leader refuses each write before it proposes it; a write it proposed instead would wait on
	// the routes the hold freezes, so its own bound ends it.
	held, cancel := context.WithTimeout(ctx, 5*time.Second)
	_, createErr := client.CreateKeyAtStreamSequence(held, bucket, "c.topic.t", []byte("text"), g)
	_, markerErr := client.PublishIfLastSubjectAndStreamSequence(held, stream, marker, head, g)
	cancel()
	release()
	if !errors.Is(createErr, ErrWrongLastSequence) {
		t.Fatalf("the create at %d beside another key's write in process = %v, want ErrWrongLastSequence", g, createErr)
	}
	if !errors.Is(markerErr, ErrWrongLastSequence) {
		t.Fatalf("the marker at %d beside another key's write in process = %v, want ErrWrongLastSequence", g, markerErr)
	}
	cluster.AwaitReplicated(t, stream)
	if held, err := client.LastBySubject(ctx, stream, "$KV."+bucket+".c.topic.t"); !errors.Is(err, ErrNoMessage) {
		t.Fatalf("the refused create stored %+v, %v; want nothing", held, err)
	}
	if held, err := client.LastBySubject(ctx, stream, "$KV."+bucket+".h.a"); err != nil || held.Sequence != head {
		t.Fatalf("the refused marker left h.a as %+v, %v; want the head at %d", held, err, head)
	}

	if status, err = client.StreamStatus(ctx, stream, ""); err != nil {
		t.Fatalf("read %s's last sequence: %v", stream, err)
	}
	created, err := client.CreateKeyAtStreamSequence(ctx, bucket, "c.topic.t", []byte("text"), status.LastSequence)
	if err != nil {
		t.Fatalf("the create at the stream's last sequence %d once the held write landed: %v", status.LastSequence, err)
	}
	if _, err := client.PublishIfLastSubjectAndStreamSequence(ctx, stream, marker, head, created); err != nil {
		t.Fatalf("the marker at the stream's last sequence %d: %v", created, err)
	}
}
