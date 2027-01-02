package clikit_test

import (
	"io"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"golang.org/x/sys/unix"
)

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

func TestColorNeedsATerminalAndNoNOCOLOR(t *testing.T) {
	_, terminal := openTerminal(t)
	reader, pipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer pipe.Close()
	for _, tc := range []struct {
		name    string
		w       any
		noColor string
		want    bool
	}{
		{"a terminal", terminal, "", true},
		{"a terminal and NO_COLOR=1", terminal, "1", false},
		{"a terminal and NO_COLOR=0", terminal, "0", false},
		{"a pipe", pipe, "", false},
		{"a buffer", &strings.Builder{}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := clikit.Color(tc.w.(io.Writer), tc.noColor); got != tc.want {
				t.Errorf("Color = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestOutputWriteColorsOnlyTheLabelsOfSelectedFields(t *testing.T) {
	body := []byte(`{"id":"a","name":"Ann"}`)
	for _, tc := range []struct {
		name string
		out  clikit.Output
		want string
	}{
		{"labels of several fields", clikit.Output{Fields: "id,name", Color: true}, "\x1b[1mid:\x1b[0m a\n\x1b[1mname:\x1b[0m Ann\n"},
		{"no color", clikit.Output{Fields: "id,name"}, "id: a\nname: Ann\n"},
		{"one field has no label", clikit.Output{Fields: "name", Color: true}, "Ann\n"},
		{"JSON has no color", clikit.Output{JSON: true, Fields: "id,name", Color: true}, `{"id":"a","name":"Ann"}` + "\n"},
		{"the command's text has no color", clikit.Output{Color: true}, "text form\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got strings.Builder
			if err := tc.out.Write(&got, clikit.Resource, body, "text form\n"); err != nil {
				t.Fatal(err)
			}
			if got.String() != tc.want {
				t.Errorf("Write = %q, want %q", got.String(), tc.want)
			}
		})
	}
}
