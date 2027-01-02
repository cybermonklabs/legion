package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unsafe"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"golang.org/x/sys/unix"
)

func TestConfigViewReadsTheSettingsFileOnce(t *testing.T) {
	binary := cmdtest.Build(t, "envoy")
	path := filepath.Join(t.TempDir(), "envoy.json")
	if err := os.WriteFile(path, []byte(`{"envoy":{"enabled":true,"url":"http://listener.test:9020","token":"!echo bearer-token","natsSeed":"seed-literal"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args   []string
		stdout string
	}{
		{[]string{"--json"}, ""},
		{nil, ""},
		{[]string{"--fields", "path"}, path + "\n"},
		{[]string{"--fields", "bearer"}, "bearer\n"},
		{[]string{"--fields", "seed"}, "literal\n"},
		{[]string{"--fields", "seed,bearer"}, "seed: literal\nbearer: bearer\n"},
		{[]string{"--fields", "bearer", "--json"}, "{\"bearer\":\"bearer\"}\n"},
	} {
		name := strings.Join(tc.args, " ")
		if name == "" {
			name = "text"
		}
		t.Run(name, func(t *testing.T) {
			watch, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
			if err != nil {
				t.Fatal(err)
			}
			defer unix.Close(watch)
			if _, err := unix.InotifyAddWatch(watch, path, unix.IN_OPEN|unix.IN_CLOSE); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(binary, append([]string{"config", "view", "--config", path}, tc.args...)...)
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
			var stdout, stderr strings.Builder
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("config view %v: %v, stderr %q", tc.args, err, stderr.String())
			}
			if tc.stdout != "" && stdout.String() != tc.stdout {
				t.Errorf("stdout %q, want %q", stdout.String(), tc.stdout)
			}
			if opens := openEvents(t, watch); opens != 1 {
				t.Errorf("config view %v opened %s %d times, want once", tc.args, path, opens)
			}
		})
	}
}

func openEvents(t *testing.T, watch int) int {
	t.Helper()
	opens := 0
	buf := make([]byte, 64*unix.SizeofInotifyEvent)
	for {
		n, err := unix.Read(watch, buf)
		if errors.Is(err, unix.EAGAIN) {
			return opens
		}
		if err != nil {
			t.Fatal(err)
		}
		for offset := 0; offset+unix.SizeofInotifyEvent <= n; {
			event := (*unix.InotifyEvent)(unsafe.Pointer(&buf[offset]))
			if event.Mask&unix.IN_OPEN != 0 {
				opens++
			}
			offset += unix.SizeofInotifyEvent + int(event.Len)
		}
	}
}

func TestConfigViewColorsFieldLabelsOnATerminalWithoutNOCOLOR(t *testing.T) {
	binary := cmdtest.Build(t, "envoy")
	path := filepath.Join(t.TempDir(), "envoy.json")
	if err := os.WriteFile(path, []byte(`{"envoy":{"enabled":true,"url":"http://listener.test:9020"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bold := "\x1b[1mpath:\x1b[0m " + path
	for _, tc := range []struct {
		name     string
		terminal bool
		env      []string
		color    bool
	}{
		{"a terminal", true, nil, true},
		{"a terminal and an empty NO_COLOR", true, []string{"NO_COLOR="}, true},
		{"a terminal and NO_COLOR=1", true, []string{"NO_COLOR=1"}, false},
		{"a pipe", false, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(binary, "config", "view", "--config", path, "--fields", "path,url")
			cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, tc.env...)
			var stderr strings.Builder
			cmd.Stderr = &stderr
			var stdout string
			if tc.terminal {
				master, terminal := openTerminal(t)
				cmd.Stdout = terminal
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				terminal.Close()
				out, _ := io.ReadAll(master)
				if err := cmd.Wait(); err != nil {
					t.Fatalf("config view: %v, stderr %q", err, stderr.String())
				}
				stdout = strings.ReplaceAll(string(out), "\r\n", "\n")
			} else {
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("config view: %v, stderr %q", err, stderr.String())
				}
				stdout = string(out)
			}
			plain := "path: " + path + "\nurl: http://listener.test:9020\n"
			if tc.color && !strings.Contains(stdout, bold) {
				t.Errorf("stdout %q, want the label path: in bold", stdout)
			}
			if !tc.color && stdout != plain {
				t.Errorf("stdout %q, want %q with no color", stdout, plain)
			}
		})
	}
}

func openTerminal(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("UNKNOWN: no pseudo-terminal could be opened (%v)", err)
	}
	t.Cleanup(func() { master.Close() })
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	index, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	terminal, err := os.OpenFile("/dev/pts/"+strconv.Itoa(index), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { terminal.Close() })
	return master, terminal
}
