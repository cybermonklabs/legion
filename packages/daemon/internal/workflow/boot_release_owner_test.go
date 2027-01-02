package workflow

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestTheBootStartsAPhaseOwnerAProjectReleaseStoppedWithItsResumeTaskOrTheWorkOfTheEntryItStandsBehind(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := "LEGION-208"
	seedAt(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: root, Index: 0})
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Parent: &root, Project: "LEGION", Title: "LEGION-209", Phase: phase.Testing, Generation: 1, Status: "in_progress", Rank: "V"}, phase.Testing)

	level := seedReleaseStopped(t, pool, root, claim.RoleImplementer, seededEntry)
	seedPhase(t, pool, record.PhaseRow{Issue: root, Role: claim.RoleImplementer, Claim: level})
	seedEntry(t, pool, root, claim.RoleImplementer, record.RunEntry{Entry: seededEntry, Task: "Implement the root."}, seededRaisedAt)
	behind := seedReleaseStopped(t, pool, "LEGION-209", claim.RoleTester, seededEntry-1)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleTester, Claim: behind})
	seedEntry(t, pool, "LEGION-209", claim.RoleTester, record.RunEntry{Entry: seededEntry, Task: "Test LEGION-209 again: the implementer pushed a fix."},
		seededRaisedAt)

	engine, logged := loggingEngine()
	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine,
		admissionStub{}); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}

	if starts := roleStartsOf(t, pool, root, claim.RoleImplementer); len(starts) != 1 ||
		!strings.Contains(starts[0].Task, "\nContinue root. Issue: LEGION-208. Phase: implementing. Resume the existing phase work.") ||
		!starts[0].ResumeTask || starts[0].Entry != 4 || starts[0].Phase != phase.Implementing || !starts[0].RuleResume {
		t.Fatalf("the boot's starts of the implementer level with its entry = %+v, want one of entry 4 in implementing, marked ruleResume, "+
			"with its phase's resume task, which continues root in implementing", starts)
	}
	if starts := roleStartsOf(t, pool, "LEGION-209", claim.RoleTester); len(starts) != 1 ||
		starts[0].Task != "Test LEGION-209 again: the implementer pushed a fix." || starts[0].Entry != 4 || starts[0].Phase != phase.Testing ||
		!starts[0].RuleResume {
		t.Fatalf("the boot's starts of the tester behind its entry = %+v, want one with entry 4's work in testing, marked ruleResume", starts)
	}
	for _, want := range []struct{ msg, issue string }{
		{"workflow: the boot starts a claim the project release stopped that owns its issue's phase, with that phase's resume task", root},
		{"workflow: the boot starts a claim the project release stopped that owns its issue's phase and stands behind its entry, with that entry's work",
			"LEGION-209"},
	} {
		if got := loggedIssues(t, logged, want.msg); len(got) != 1 || got[0] != want.issue {
			t.Errorf("the boot logged %q for %v, want once, for %s", want.msg, got, want.issue)
		}
	}
}

func loggedIssues(t *testing.T, logged *testlog.Buffer, msg string) []string {
	t.Helper()
	var issues []string
	for line := range strings.SplitSeq(logged.String(), "\n") {
		if line == "" {
			continue
		}
		var entry struct {
			Msg   string `json:"msg"`
			Issue string `json:"issue"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("read the log line %q: %v", line, err)
		}
		if entry.Msg == msg {
			issues = append(issues, entry.Issue)
		}
	}
	return issues
}
