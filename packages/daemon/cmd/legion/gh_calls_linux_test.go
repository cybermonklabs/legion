package main

import (
	"bufio"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// ghOpenPty opens a pseudo-terminal and returns its master and the path of its slave, which Linux
// numbers under /dev/pts.
func ghOpenPty(t *testing.T) (*os.File, string) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open a pseudo-terminal: %v", err)
	}
	t.Cleanup(func() { _ = master.Close() })
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatalf("unlock the pseudo-terminal: %v", err)
	}
	n, err := unix.IoctlGetUint32(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatalf("name the pseudo-terminal: %v", err)
	}
	return master, "/dev/pts/" + strconv.FormatUint(uint64(n), 10)
}

// A caller whose standard error is a terminal gets gh's standard error as it is, a terminal gh
// reads its spinner and colour from: gh is handed no GH_DEBUG, and the call's line says its count
// is missing and why, and carries no count.
func TestALegionGhCallWithATerminalForStandardErrorIsNotCounted(t *testing.T) {
	t.Parallel()
	master, slave := ghOpenPty(t)
	go func() { _, _ = io.Copy(io.Discard, master) }()
	env, seen := ghCountRig(t, ghCheckAt(t, ghCheckPasses))
	_, wait := ghShim(t, t.TempDir(), slave, env, "", "pr", "view", "1", "-R", "acme/widgets")
	run := wait()
	if run.code != 7 {
		t.Fatalf("legion gh = exit %d; want gh's exit 7", run.code)
	}
	if got := strings.TrimSpace(readRecord(t, seen)); got != "unset" {
		t.Errorf("gh was handed GH_DEBUG=%q under a terminal, want none", got)
	}
	line := ghOneCallLine(t, run)
	if line["counted"] != false || line["uncounted"] != ghUncountedTerminal || line["rest"] != nil {
		t.Errorf("the line of a call under a terminal is %v, want counted false, uncounted %q, and no count", line, ghUncountedTerminal)
	}
}

// ghOpenPipe, the open of the shim's standard error, opens a pipe and writes to it, and opens no
// terminal.
func TestOnlyAPipeIsOpenedAsTheContainersLog(t *testing.T) {
	t.Parallel()
	_, slave := ghOpenPty(t)
	if file := ghOpenPipe(slave); file != nil {
		_ = file.Close()
		t.Fatalf("ghOpenPipe opened the terminal %s", slave)
	}
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	defer write.Close()
	file := ghOpenPipe("/proc/self/fd/" + strconv.Itoa(int(write.Fd())))
	if file == nil {
		t.Fatal("ghOpenPipe opened no pipe")
	}
	defer file.Close()
	if _, err := file.Write([]byte("line\n")); err != nil {
		t.Fatal(err)
	}
	if got, err := bufio.NewReader(read).ReadString('\n'); err != nil || got != "line\n" {
		t.Fatalf("the pipe read %q, %v; want the line", got, err)
	}
}

// ghStreamsOf reads gh's standard error under GH_DEBUG, or `gh api --verbose`'s standard output,
// and neither, naming why, where that stream is a terminal, or where it is `gh attestation` with a
// terminal standard output.
func TestGhStreamsOfNamesWhyACallIsNotCounted(t *testing.T) {
	t.Parallel()
	_, slave := ghOpenPty(t)
	terminal, err := os.OpenFile(slave, os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer terminal.Close()
	read, pipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	defer pipe.Close()
	for _, tc := range []struct {
		name           string
		command        []string
		verbose        bool
		stdout, stderr *os.File
		streams        ghStreams
		why            string
	}{
		{"a call on pipes", []string{"pr", "view"}, false, pipe, pipe, ghStreamsDebug, ""},
		{"a call with a terminal standard output", []string{"pr", "view"}, false, terminal, pipe, ghStreamsDebug, ""},
		{"a call with a terminal standard error", []string{"pr", "view"}, false, pipe, terminal, ghStreamsDirect, ghUncountedTerminal},
		{"gh attestation with a terminal standard output", []string{"attestation", "verify"}, false, terminal, pipe, ghStreamsDirect, ghUncountedAttestation},
		{"gh attestation on pipes", []string{"attestation", "verify"}, false, pipe, pipe, ghStreamsDebug, ""},
		{"gh api --verbose on pipes", []string{"api"}, true, pipe, pipe, ghStreamsVerbose, ""},
		{"gh api --verbose with a terminal standard error", []string{"api"}, true, pipe, terminal, ghStreamsVerbose, ""},
		{"gh api --verbose with a terminal standard output", []string{"api"}, true, terminal, pipe, ghStreamsDirect, ghUncountedVerboseTerminal},
	} {
		if streams, why := ghStreamsOf(tc.command, tc.verbose, tc.stdout, tc.stderr); streams != tc.streams || why != tc.why {
			t.Errorf("%s: ghStreamsOf = %d, %q; want %d, %q", tc.name, streams, why, tc.streams, tc.why)
		}
	}
}
