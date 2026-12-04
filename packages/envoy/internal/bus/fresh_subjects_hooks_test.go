//go:build testhooks

package bus

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A read of the deployed stream's subjects that started before another and ends after it keeps
// nothing over it. R1, the periodic read (followDeployedSubjects' readDeployedSubjects), reads the
// subjects and is held once it has them and before it keeps them (beforeSubjectsKept); a newer
// build adds its subject; R2, a judgement of a topic only that subject captures
// (SubjectsAsk.Uncaptured), reads the subjects again and keeps them; R1 then ends. The client
// keeps R2's read, with the newer build's subject, and judges the topic captured.
//
// Before a read kept its answer only over one that started before it (keepSubjects), each read
// kept its answer when it ended, so R1 put back the subjects as they stood before the newer
// build's start, and the client judged the topic uncaptured until its next read.
func TestASubjectsReadThatEndsAfterALaterOneKeepsTheLaterOnesSubjects(t *testing.T) {
	t.Parallel()
	const topic = newerTopic
	requireOnlyNewerCaptures(t)
	client, js, _ := freshSubjectsClient(t)
	conn := client.ConnectedConn()
	if conn == nil {
		t.Fatal("the client is not connected")
	}
	held, release := make(chan struct{}), make(chan struct{})
	releaseR1 := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseR1)
	var holding atomic.Bool
	holding.Store(true)
	client.seams.beforeSubjectsKept = func() {
		if holding.CompareAndSwap(true, false) {
			close(held)
			<-release
		}
	}
	r1 := make(chan struct{})
	go func() {
		defer close(r1)
		client.readDeployedSubjects(context.Background(), conn, streamSubjectsRead)
	}()
	select {
	case <-held:
	case <-time.After(10 * time.Second):
		t.Fatal("the periodic read of the stream's subjects did not reach the moment before it keeps them")
	}

	addNewerSubject(t, js)
	if client.AskDeployedSubjects().Uncaptured(context.Background(), topic) {
		t.Fatalf("Uncaptured(%s) = true after the newer build added notifications.x.>", topic)
	}
	r2 := client.deployedSubjects.Load()
	if !slices.Contains(r2.subjects, newerSubject) {
		t.Fatalf("the fresh read kept %v, without notifications.x.>", r2.subjects)
	}

	releaseR1()
	select {
	case <-r1:
	case <-time.After(10 * time.Second):
		t.Fatal("the periodic read did not end once released")
	}
	if kept := client.deployedSubjects.Load(); kept != r2 {
		t.Fatalf("after the periodic read that started first ended last, the client keeps %v (read %d), not the fresh read's %v (read %d)",
			kept.subjects, kept.seq, r2.subjects, r2.seq)
	}
	if !client.DeployedStreamCaptures(topic) {
		t.Fatalf("DeployedStreamCaptures(%s) = false after the periodic read that started first ended last", topic)
	}
}
