//go:build linux

package testnats

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A memory root with fewer free bytes than its stores need is refused, naming the root, its free
// bytes and the need; one with the room is taken, and answers the free bytes it read.
func TestAMemoryRootWithLessRoomThanItsStoresNeedIsRefused(t *testing.T) {
	t.Parallel()
	requireMemoryFilesystem(t, memoryRoot)
	free, err := memoryRoom(memoryRoot, 1)
	if err != nil {
		t.Fatalf("a need of 1 byte at %s was refused: %v", memoryRoot, err)
	}
	if free == 0 {
		t.Fatalf("%s answered 0 bytes free, yet met a need of 1", memoryRoot)
	}
	need := free + 1<<40
	_, err = memoryRoom(memoryRoot, need)
	if err == nil {
		t.Fatalf("a need of %d bytes at %s, which had %d free, was met", need, memoryRoot, free)
	}
	for _, want := range []string{memoryRoot, " bytes free", strconv.FormatUint(need, 10)} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not name %q", err, want)
		}
	}
}

// A catch-up cluster whose stated StoreRoom is more than /dev/shm has free fails its test, naming
// /dev/shm, its free bytes and the room, before it starts any member: no server of this package
// starts in the refused call (servers). The test does not run in parallel, so no other test starts
// a server while it compares the servers running before and after the call.
func TestACatchupClusterThatDoesNotFitInDevShmIsRefusedBeforeAnyMemberStarts(t *testing.T) {
	requireMemoryFilesystem(t, memoryRoot)
	free, err := memoryFree(memoryRoot)
	if err != nil {
		t.Fatalf("read the free bytes of %s: %v", memoryRoot, err)
	}
	room := free + 1<<40
	before := serverAddresses()
	refused := &fatalRecorder{TB: t}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		StartCatchupCluster(refused, CatchupClusterConfig{ResponseThreshold: time.Minute, StoreRoom: room})
	}()
	testwait.Receive(t, "the start of a catch-up cluster that does not fit to end", ended)
	if refused.message == "" {
		t.Fatalf("a catch-up cluster whose stores need %d bytes started at %s, which had %d free", room, memoryRoot, free)
	}
	for _, want := range []string{memoryRoot, " bytes free", strconv.FormatUint(room, 10)} {
		if !strings.Contains(refused.message, want) {
			t.Errorf("the refusal %q does not name %q", refused.message, want)
		}
	}
	var started []string
	for address := range serverAddresses() {
		if !before[address] {
			started = append(started, address)
		}
	}
	if len(started) != 0 {
		t.Errorf("the catch-up cluster whose stores need %d bytes, more than %s's %d free, started %d members before its refusal (%v): %s", room, memoryRoot, free, len(started), started, refused.message)
	}
}

// A catch-up cluster whose test states no StoreRoom, as a test the sampling did not measure,
// checks the largest measured room (largestCatchupStoreRoom) before it starts a member: what the
// check says, its log line where /dev/shm has that room free and its refusal where it has less,
// names /dev/shm and that room.
func TestACatchupClusterThatStatesNoRoomChecksTheLargestMeasuredRoom(t *testing.T) {
	t.Parallel()
	requireMemoryFilesystem(t, memoryRoot)
	checked := &logRecorder{fatalRecorder: &fatalRecorder{TB: t}}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		StartCatchupCluster(checked, CatchupClusterConfig{ResponseThreshold: time.Minute})
	}()
	testwait.Receive(t, "the start of a catch-up cluster that states no room to end", ended)
	room := strconv.FormatUint(largestCatchupStoreRoom, 10)
	said := append(checked.logged(), checked.message)
	for _, line := range said {
		if strings.Contains(line, memoryRoot) && strings.Contains(line, room) {
			return
		}
	}
	t.Fatalf("the start of a catch-up cluster whose test states no room checked no room of %s bytes at %s; it said %q", room, memoryRoot, said)
}

// logRecorder is fatalRecorder with each line logged through it recorded too.
type logRecorder struct {
	*fatalRecorder
	mu    sync.Mutex
	lines []string
}

func (l *logRecorder) Logf(format string, args ...any) {
	l.mu.Lock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
	l.mu.Unlock()
	l.fatalRecorder.Logf(format, args...)
}

// logged is every line logged through l so far.
func (l *logRecorder) logged() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

// serverAddresses is the relay address of each server this package started that has not stopped
// (servers).
func serverAddresses() map[string]bool {
	serversMu.Lock()
	defer serversMu.Unlock()
	addresses := make(map[string]bool, len(servers))
	for address := range servers {
		addresses[address] = true
	}
	return addresses
}
