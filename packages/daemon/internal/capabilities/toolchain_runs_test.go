package capabilities

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/capabilities/capabilitiestest"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
)

// The toolchain check finds each name of its list on PATH, psql among them, and runs only go,
// which it finds by a lookup of its own: no other name of the list is a program it runs.
func TestTheToolchainCheckRunsOnlyGo(t *testing.T) {
	s := newStubs(t)
	ran := filepath.Join(t.TempDir(), "ran")
	entries, err := os.ReadDir(s.bin)
	if err != nil || len(entries) == 0 {
		t.Fatalf("the stub binaries are %v (%v), want every binary the image checks", entries, err)
	}
	for _, entry := range entries {
		s.install(entry.Name(), "#!/bin/sh\necho \"$0 $*\" >> '"+ran+"'\n"+strings.TrimPrefix(capabilitiestest.BinaryScript, "#!/bin/sh\n"))
	}

	detail, ok := toolchain(context.Background(), s.image())

	if !ok || !strings.Contains(detail, filepath.Join(s.bin, "psql")) {
		t.Fatalf("toolchain = %q, %t; want present, with psql found on PATH", detail, ok)
	}
	got, err := os.ReadFile(ran)
	if want := filepath.Join(s.bin, "go") + " version\n"; err != nil || string(got) != want {
		t.Errorf("the toolchain check ran %q (%v), want only %q", got, err, want)
	}
}

// recordingSwitch answers each run the pane user's helper is asked for as go version would, and
// keeps the argv of each.
type recordingSwitch struct{ asked *[][]string }

func (s recordingSwitch) Host(_ context.Context, op string, request any, answer func(line []byte) error) error {
	run, ok := request.(paneuser.RunRequest)
	if op != paneuser.OpRun || !ok {
		return fmt.Errorf("this stand-in helper takes the %s op with a run request, and was sent %s with %T", paneuser.OpRun, op, request)
	}
	*s.asked = append(*s.asked, slices.Clone(run.Argv))
	line, err := json.Marshal(paneuser.RunAnswer{Stdout: "go version go1.27.3 linux/amd64\n"})
	if err != nil {
		return err
	}
	return answer(line)
}

// As the pane user, the toolchain check asks the helper to run only go: the request's argv, which
// the helper runs as it is, names no other program of the list.
func TestTheToolchainCheckAsThePaneUserAsksToRunOnlyGo(t *testing.T) {
	s := newStubs(t)
	var asked [][]string
	pane, err := paneuser.NewDeployment(paneuser.Account{Name: "legion-pane", UID: os.Getuid(), GID: os.Getgid(), Home: t.TempDir()}, recordingSwitch{asked: &asked}, "")
	if err != nil {
		t.Fatal(err)
	}
	img := s.image()
	img.PaneUser = pane

	detail, ok := toolchain(context.Background(), img)

	if !ok {
		t.Fatalf("toolchain = %q, %t; want present", detail, ok)
	}
	if want := [][]string{{filepath.Join(s.bin, "go"), "version"}}; !slices.EqualFunc(asked, want, slices.Equal[[]string]) {
		t.Errorf("the toolchain check asked the pane user's helper to run %q, want only %q", asked, want)
	}
}
