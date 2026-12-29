package dispatchlogtest_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchlog"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchlog/dispatchlogtest"
)

func readFixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// CloudLines reads a log of logging.NewCloudHandler's lines in order, and fails the test, naming
// the line, and stops it on a log that holds a line not in the form or whose last line does not end.
func TestCloudLinesStopsTheTestAtALineNotInTheForm(t *testing.T) {
	t.Parallel()
	cloud := readFixture(t, "json.stderr")
	lines := dispatchlogtest.CloudLines(t, cloud)
	if want := strings.Count(cloud, "\n"); len(lines) != want {
		t.Fatalf("read %d lines of the Cloud form's log, want %d", len(lines), want)
	}
	if got := dispatchlog.MemberText(lines[3]["message"]); got != "dispatch: listening" {
		t.Errorf("the fourth line reads as %q, want the listening line", got)
	}
	for _, row := range []struct{ what, log, names string }{
		{"a line of slog's text form", cloud + strings.SplitAfter(readFixture(t, "text.stderr"), "\n")[0], "line 11 "},
		{"a last line that does not end", strings.TrimSuffix(cloud, "\n"), "line 10 "},
	} {
		recorder := &stoppingTB{TB: t}
		done := make(chan struct{})
		go func() {
			defer close(done)
			dispatchlogtest.CloudLines(recorder, row.log)
		}()
		<-done
		if !recorder.stopped || len(recorder.errors) != 1 || !strings.Contains(recorder.errors[0], row.names) {
			t.Errorf("%s: CloudLines stopped %t with %q, want it stopped naming %q", row.what, recorder.stopped, recorder.errors, row.names)
		}
	}
}

type stoppingTB struct {
	testing.TB
	errors  []string
	stopped bool
}

func (s *stoppingTB) Helper() {}

func (s *stoppingTB) Errorf(format string, args ...any) {
	s.errors = append(s.errors, fmt.Sprintf(format, args...))
}

func (s *stoppingTB) FailNow() {
	s.stopped = true
	runtime.Goexit()
}
