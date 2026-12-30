//go:build linux

package launcher

import (
	"context"
	"encoding/binary"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

func TestClaudeKeeperOpensTheTranscriptAsOftenForManyRowsAsForOne(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_opens")
	c := newKeeperRig(t, dsnFile)
	request := c.savedRows(t, 128)
	watch, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(watch) })
	if _, err := unix.InotifyAddWatch(watch, c.transcript, unix.IN_OPEN|unix.IN_CLOSE_NOWRITE); err != nil {
		t.Fatal(err)
	}
	for _, rows := range []int{1, 32, 128} {
		asked := request
		asked.Rows = request.Rows[:rows]
		if reply := c.k.answer(context.Background(), asked); reply.Kind != keeperCommitted || len(reply.Receipts) != rows {
			t.Fatalf("%d saved rows = %+v, want a receipt for each", rows, reply)
		}
		events := make([]byte, 64<<10)
		n, err := unix.Read(watch, events)
		if err != nil {
			t.Fatal(err)
		}
		opens := 0
		for at := 0; at < n; at += unix.SizeofInotifyEvent {
			if binary.NativeEndian.Uint32(events[at+4:])&unix.IN_OPEN != 0 {
				opens++
			}
		}
		if opens != 2 {
			t.Errorf("the check of %d rows opened the transcript %d times, want 2: before the table's bytes are read and after", rows, opens)
		}
	}
}

func TestASourceThatThePluginWritesWhileTheKeeperReadsTheTranscriptKeepsItsPlace(t *testing.T) {
	t.Parallel()
	known, missing, added := keeperOrderSourceLine(1), keeperOrderSourceLine(2), keeperOrderSourceLine(3)
	r := newRunKeeperRig(t)
	first := r.keptEarlier("role-m", known+missing)
	list := ompsessions.KeeperSourcesPath(first)
	write(t, list, known, time.Now())
	appendTo(t, first, strings.Repeat("\n", 32<<20))
	k := r.claimedKeeper("", "role-m", 2)

	descriptor, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	watch := os.NewFile(uintptr(descriptor), "inotify")
	t.Cleanup(func() { _ = watch.Close() })
	if _, err := unix.InotifyAddWatch(descriptor, first, unix.IN_OPEN); err != nil {
		t.Fatal(err)
	}
	wrote := make(chan error, 1)
	go func() {
		if _, err := watch.Read(make([]byte, 4<<10)); err != nil {
			wrote <- err
			return
		}
		wrote <- pluginWrites(list, added)
	}()
	r.opens(k)(claudeSession)
	r.save(k)
	if err := testwait.Receive(t, "the plugin's entry", wrote); err != nil {
		t.Fatal(err)
	}
	got := local(t, list)
	if place := strings.Index(got, added); place < 0 || strings.Index(got, missing) > place {
		t.Errorf("the list on the disk is %q, want the entry that the plugin wrote during the read, and none of the saved ones behind it", got)
	}
}
