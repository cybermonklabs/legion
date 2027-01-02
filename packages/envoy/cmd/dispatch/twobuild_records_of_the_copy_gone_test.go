//go:build twobuild

package main

import (
	"regexp"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheBuildBeforeRunsWithoutTheRecordsOfTheCopy: the build before marks search windows and announces itself, each by a record
// that this tree's migrations drop. It serves beside them while a release rolls, and alone after a rollback.
func TestTheBuildBeforeRunsWithoutTheRecordsOfTheCopy(t *testing.T) {
	t.Parallel()
	build := openReleaseBeforeBuild(t)
	b := &twoBuilds{dispatchPair: newPair(t), build: build}
	before := b.startPrevious(t, map[string]string{"DISPATCH_TEST_LEASE_INTERVAL": "1s"})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the output of the build before:\n%s", before.Output.String())
		}
	})
	waitReadyz(t, before)
	tick := logLine("dispatch duty: leased pass ran", "lease", "moved-posts")
	testwait.Eventually(t, "two ticks that mark search windows", func() bool { return len(before.linesMatching(tick)) >= 2 })
	testwait.Eventually(t, "the build before to announce itself", func() bool {
		return migrateRead[bool](t, b.database, `select exists (select from server_build_announcements where commit = $1)`, build.commit)
	})
	gone := regexp.MustCompile(`42P01|42703|moved_posts_copy|comment_parties_cursor|reads_no_message_table`)
	for _, line := range before.serverLines() {
		if gone.MatchString(line.Raw) {
			t.Errorf("the build before logs: %s", line.Raw)
		}
	}
}
