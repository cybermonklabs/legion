package intake

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestStreamInfoKeepsTheRequestedSubjectFilter(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js := testnats.InProcessJetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}})
	publish(t, js, "notifications.own.first", []byte("own"))
	publish(t, js, "notifications.foreign.first", []byte("foreign"))
	publish(t, js, "notifications.own.second", []byte("own"))
	info, err := readNotificationStreamInfo(ctx, stream, jetstream.WithSubjectFilter("notifications.own.>"))
	if err != nil {
		t.Fatal(err)
	}
	if len(info.State.Subjects) != 2 || info.State.Subjects["notifications.own.first"] != 1 || info.State.Subjects["notifications.own.second"] != 1 {
		t.Fatalf("the filtered read counted %v, want only the two own subjects", info.State.Subjects)
	}
	if err := holdsNone(ctx, stream, "notifications.absent.>"); err != nil {
		t.Fatalf("an empty filter counted another filter's messages: %v", err)
	}
	if err := holdsNone(ctx, stream, "notifications.own.>"); err == nil {
		t.Fatal("a nonempty filter was reported empty")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := readNotificationStreamInfo(cancelled, stream, jetstream.WithSubjectFilter("notifications.own.>")); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled read returned %v, want context.Canceled", err)
	}
}

func TestTaskStreamGapReadsKeepDeletedDetails(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js := testnats.InProcessJetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}})
	for range 4 {
		publish(t, js, "notifications.dispatch.issue.ACME-1.issue.updated", []byte("stored"))
	}
	consumers := &Consumers{js: js}
	if missing, err := consumers.taskStreamSequenceMissing(ctx, 1, 4); err != nil || missing {
		t.Fatalf("a retained range has a gap: %t, %v", missing, err)
	}
	if err := stream.DeleteMsg(ctx, 2); err != nil {
		t.Fatal(err)
	}
	info, err := readNotificationStreamInfo(ctx, stream, jetstream.WithDeletedDetails(true))
	if err != nil || info == nil || !slices.Equal(info.State.Deleted, []uint64{2}) {
		t.Fatalf("deleted details = %+v, %v; want the interior deletion at 2", info, err)
	}
	for _, tc := range []struct {
		first, last uint64
		want        bool
	}{
		{first: 1, last: 1},
		{first: 2, last: 2, want: true},
		{first: 3, last: 4},
		{first: 1, last: 3, want: true},
	} {
		if missing, err := consumers.taskStreamSequenceMissing(ctx, tc.first, tc.last); err != nil || missing != tc.want {
			t.Errorf("range %d through %d has a gap = %t, %v; want %t", tc.first, tc.last, missing, err, tc.want)
		}
	}
	if err := stream.DeleteMsg(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if missing, err := consumers.taskStreamSequenceMissing(ctx, 1, 1); err != nil || !missing {
		t.Fatalf("a removed prefix has a gap = %t, %v; want true", missing, err)
	}
}
