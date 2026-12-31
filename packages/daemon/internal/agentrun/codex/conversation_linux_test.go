package codex_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentrun/codex"
	"golang.org/x/sys/unix"
)

// A start takes each file of the conversation's name for the conversation, and the launcher can end at any moment.
func TestACopiedConversationGetsItsNameOnceItIsWhole(t *testing.T) {
	t.Parallel()
	const day, name = "sessions/2026/12/31", "rollout-2026-12-31T00-41-25-" + conversation + ".jsonl"
	_, settings := prepare(t)
	settings.Conversation = conversation
	settings.ConversationFile = filepath.Join(t.TempDir(), day, name)
	to := filepath.Join(settings.Home, day)
	whole := bytes.Repeat([]byte("{}\n"), 1<<20)
	if err := errors.Join(os.MkdirAll(filepath.Dir(settings.ConversationFile), 0o700), os.MkdirAll(to, 0o700),
		os.WriteFile(settings.ConversationFile, whole, 0o600)); err != nil {
		t.Fatal(err)
	}
	watch, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(watch) })
	if _, err := unix.InotifyAddWatch(watch, to, unix.IN_CREATE|unix.IN_MODIFY|unix.IN_MOVED_TO); err != nil {
		t.Fatal(err)
	}
	if _, err := codex.Prepare(settings); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(to, name)); err != nil || !bytes.Equal(got, whole) {
		t.Fatalf("the home holds %d bytes of the conversation (%v), want %d", len(got), err, len(whole))
	}
	events := make([]byte, 1<<16)
	n, err := unix.Read(watch, events)
	if err != nil {
		t.Fatal(err)
	}
	renamed := false
	for events = events[:n]; len(events) > 0; {
		mask, length := binary.NativeEndian.Uint32(events[4:]), binary.NativeEndian.Uint32(events[12:])
		end := unix.SizeofInotifyEvent + int(length)
		of := string(bytes.TrimRight(events[unix.SizeofInotifyEvent:end], "\x00"))
		events = events[end:]
		switch {
		case of != name:
		case mask&unix.IN_MOVED_TO != 0:
			renamed = true
		default:
			t.Fatalf("the copy was made or written under the name of the conversation (event %#x)", mask)
		}
	}
	if !renamed {
		t.Error("no file was renamed to the name of the conversation")
	}
}
