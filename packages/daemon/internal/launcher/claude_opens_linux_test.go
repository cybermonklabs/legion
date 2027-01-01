//go:build linux

package launcher

import (
	"context"
	"encoding/binary"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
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
