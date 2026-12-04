//go:build twobuild

// The rule of a package whose tests run beside each other, held over the two-build suite's files
// alone: the package's files of other builds do not keep it, so Require, which reads them all,
// cannot run here.

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testparallel"
)

// TestEveryTwoBuildTestCallsParallelOrSaysWhyNot holds every top-level test of the twobuild files
// to the rule of a package whose tests run beside each other (testparallel.RequireTag;
// docs/testing.md, "A test in a package whose tests run beside each other"): each calls
// t.Parallel() as its first statement, or says on its first line, in a `// Not parallel:`
// comment, the call or bound that keeps it from running beside the others. It reads the files
// .github/scripts/go-tagged-tests.sh selects for the twobuild tag, and it is one of them, so that
// script puts it in the twobuild Go step of both dispatch-two-builds jobs, beside the rows it
// checks.
func TestEveryTwoBuildTestCallsParallelOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	testparallel.RequireTag(t, ".", "twobuild")
}

// TestTheStandbyWaitReadsTheLinesEachBuildWrites holds standingByOnEach, which the bus row of the
// messages file waits on beside a previous build that holds its durables' hold, to the lines two
// builds write: the files of testdata/twobuild-standby, which capture.sh there captured. Each is
// the delivery lines a process wrote on starting beside a process of this tree that held both
// delivery durables. previous-60de74e9deec.txt is the previous release,
// 60de74e9deec4bd95d3b11e6efc097ec19223efe, standing by beside this tree. same-f3f6e061f920.txt is
// this tree's own build at f3f6e061f920ef824361ed5f8a89dcd0a8d0f435 standing by beside itself,
// which is the same-build pairing of the merge group's dispatch-two-builds-same job (capture.sh
// writes that file as same.txt; the name here carries the commit it was captured at).
//
// Over each file's text the matcher answers true for deliveryDurables. It answers false over a copy
// with the delivery-events line removed, a copy whose lines name only legion-state-events, a copy
// whose message is the bound line in place of the standby message, a copy whose delivery-events
// line names delivery-events-other, and an empty output. It starts no process.
func TestTheStandbyWaitReadsTheLinesEachBuildWrites(t *testing.T) {
	t.Parallel()
	const bound = "dispatch delivery: NATS consumer bound"
	for _, fixture := range []string{"previous-60de74e9deec.txt", "same-f3f6e061f920.txt"} {
		t.Run(fixture, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("testdata", "twobuild-standby", fixture))
			if err != nil {
				t.Fatal(err)
			}
			captured := string(raw)
			keeping := func(keep func(line string) bool) string {
				var kept strings.Builder
				for line := range strings.Lines(captured) {
					if keep(line) {
						kept.WriteString(line)
					}
				}
				return kept.String()
			}
			if !standingByOnEach(captured, deliveryDurables) {
				t.Errorf("standingByOnEach is false over the lines the build wrote, which stand by for every delivery durable:\n%s", captured)
			}
			for _, copied := range []struct{ name, output string }{
				{"a copy without the delivery-events line", keeping(func(line string) bool { return !strings.Contains(line, "name=delivery-events") })},
				{"a copy naming only legion-state-events", keeping(func(line string) bool { return strings.Contains(line, "name=legion-state-events") })},
				{"a copy with the bound message in place of the standby message", strings.ReplaceAll(captured, standbyMessage, bound)},
				{"a copy naming delivery-events-other in place of delivery-events", strings.ReplaceAll(captured, "name=delivery-events", "name=delivery-events-other")},
				{"an empty output", ""},
			} {
				if standingByOnEach(copied.output, deliveryDurables) {
					t.Errorf("standingByOnEach is true over %s:\n%s", copied.name, copied.output)
				}
			}
		})
	}
}
