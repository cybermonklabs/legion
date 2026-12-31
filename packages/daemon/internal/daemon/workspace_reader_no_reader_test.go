package daemon

import (
	"errors"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

func TestProjectReleaseMissingReaderKeepsOnlyObservedWorkEvidence(t *testing.T) {
	t.Parallel()
	unread := errors.New("the pod's launcher did not advertise a workspace reader")
	for _, tc := range []struct {
		name    string
		answer  launcherAnswer
		outcome api.ReleaseOutcome
		commits *int
		changed bool
	}{
		{name: "a known commit", outcome: api.ReleaseDeletedLost, commits: new(1),
			answer: launcherAnswer{work: runtime.WorkspaceWork{Head: passedOverHead, Commits: []string{passedOverCommit}, Count: 1}}},
		{name: "known working-copy changes", outcome: api.ReleaseDeletedClean, commits: new(0), changed: true,
			answer: launcherAnswer{work: runtime.WorkspaceWork{Head: passedOverHead, Changed: true}}},
		{name: "a clean read with a working-copy head", outcome: api.ReleaseDeletedClean, commits: new(0),
			answer: launcherAnswer{work: runtime.WorkspaceWork{Head: passedOverHead}}},
		{name: "no reader and no prior work evidence", outcome: api.ReleaseDeletedUnread, answer: launcherAnswer{err: unread}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pods := &releasePods{launcherAnswers: []launcherAnswer{tc.answer}}
			line := launcherReadRelease(t, pods, true)
			if line.Outcome != tc.outcome {
				t.Fatalf("the observation reported %s, want %s", lineJSON(line), tc.outcome)
			}
			writeDeleted(&line, releaseRead{launcher: true, refusal: unread.Error()})
			if tc.commits == nil {
				if line.Outcome != api.ReleaseDeletedUnread || line.Commits != nil || line.WorkingCopyChanged != nil || !strings.Contains(line.Reason, unread.Error()) {
					t.Fatalf("the unread launcher invented a read or lost its error: %s", lineJSON(line))
				}
			} else if line.Outcome != api.ReleaseDeletedReadRefused || line.Reason != releaseNoRoleAtLastRead ||
				line.Commits == nil || *line.Commits != *tc.commits || line.WorkingCopyChanged == nil || *line.WorkingCopyChanged != tc.changed {
				t.Fatalf("the last unread result changed earlier evidence: %s, want %d commits and changes=%t", lineJSON(line), *tc.commits, tc.changed)
			}
			if text := lineJSON(line); strings.Contains(text, passedOverHead) || strings.Contains(text, passedOverCommit) {
				t.Errorf("the release result included a raw workspace head or commit: %s", text)
			}
		})
	}
}
