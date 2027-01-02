package daemon

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

var precedingReviewReference = regexp.MustCompile(`Preceding review report (\S+) \(attempt ([^,)\s]+)(?:, launch (\d+))?\)(?: at revision (\S+))?\.`)

// TestTheNextReviewRecoversTheRevisionTheReviewBeforeItReadFromThatReviewsDispatchReport runs one
// task and its review through the real Dispatch and the daemon: the review asks for changes at the
// first pushed revision, the implementer pushes a second, and the next review's request names the
// earlier report, which the test reads back from Dispatch by that reference alone.
func TestTheNextReviewRecoversTheRevisionTheReviewBeforeItReadFromThatReviewsDispatchReport(t *testing.T) {
	t.Parallel()
	r, client := newAttestationRig(t)
	block := "dispatch://" + r.key + "/artifact/plan-md#b-a"
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#a role="implementer" merges="false"}
Implement the change.
:::

:::plan_task{#review role="reviewer" needs=%[1]q attests=%[1]q}
Review the change.
:::
`, block))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)
	branch := claim.IssueBranch(r.key)
	clone := filepath.Join(t.TempDir(), "implementer")
	r.git.Run(filepath.Dir(clone), "git", "clone", "--quiet", r.repo.Dir(), clone)
	push := func(content string) string {
		t.Helper()
		r.git.Run(clone, "git", "fetch", "--quiet", "origin")
		from := r.repo.Head(t, "main")
		if _, err := r.git.Try(clone, "git", "rev-parse", "--verify", "--quiet", "origin/"+branch); err == nil {
			from = "origin/" + branch
		}
		r.git.Run(clone, "git", "checkout", "--quiet", "-B", branch, from)
		if err := os.WriteFile(filepath.Join(clone, "a.txt"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		r.git.Run(clone, "git", "add", "a.txt")
		r.git.Run(clone, "git", "commit", "--quiet", "-m", r.key+": the work of task a")
		r.git.Run(clone, "git", "push", "--quiet", "origin", "HEAD:refs/heads/"+branch)
		pushed := r.git.Run(clone, "git", "rev-parse", "HEAD")
		if head := r.repo.Head(t, branch); head != pushed {
			t.Fatalf("GitHub holds %s at %s after the implementer pushed %s", branch, head, pushed)
		}
		return pushed
	}

	work := takeAttestationTask(r, client, "a", claim.RoleImplementer, "", 0)
	reviewed := push("the first revision of task a\n")
	work.submit(t, client, report.Facts{Summary: "Implemented a.", Commit: reviewed, Body: "{}"})
	work.worker.endTurn()

	first := takeAttestationTask(r, client, "review", claim.RoleReviewer, reviewed, 0)
	if strings.Contains(first.message, "Preceding review report") || first.placement.Revision != reviewed {
		t.Fatalf("the first review of %s at %s carries a previous report reference or another revision (%s):\n%s",
			r.key, reviewed, first.placement.Revision, first.message)
	}
	asked := first.submit(t, client, report.Facts{Summary: "a must handle the empty input.", Commit: reviewed, Verdict: "fail",
		FailedTasks: []string{"a"}, Body: `{"finding":"Handle the empty input."}`})
	first.worker.endTurn()
	if outcome := attestationAttempt(t, readTypedPlan(t, client, r.key), first.start.Run); outcome.Decision != "fail" ||
		outcome.Report == nil || outcome.Report.ID != asked.ID || outcome.Report.Commit != reviewed {
		t.Fatalf("Dispatch did not record the review that asked for changes at %s: %+v", reviewed, outcome)
	}

	fix := takeAttestationTask(r, client, "a", claim.RoleImplementer, "", 0)
	if fix.start.Run == work.start.Run {
		t.Fatalf("the implementer's return reused its first attempt %s", work.start.Run)
	}
	current := push("the second revision of task a\n")
	fixed := fix.submit(t, client, report.Facts{Summary: "Handled the empty input.", Commit: current, Body: "{}"})
	fix.worker.endTurn()
	if current == reviewed || !r.ancestor(reviewed, current) {
		t.Fatalf("the second push %s does not follow the reviewed revision %s", current, reviewed)
	}

	next := takeAttestationTask(r, client, "review", claim.RoleReviewer, current, 0)
	attempt := attestationAttempt(t, readTypedPlan(t, client, r.key), next.start.Run)
	if next.start.Run == first.start.Run || attempt.Previous != first.start.Run ||
		!slices.Equal(attempt.Inputs, []dispatch.WorkflowInput{{Attempt: fixed.Run, Attests: true}}) {
		t.Fatalf("the next review %s does not start from the review that asked for changes (%s) and the implementer's new report %s: %+v",
			next.start.Run, first.start.Run, fixed.Run, attempt)
	}
	if !strings.Contains(next.message, "Use "+liveRepo+" at revision "+current+".") {
		t.Fatalf("the next review request does not name the pushed revision %s:\n%s", current, next.message)
	}
	reference := precedingReviewReference.FindStringSubmatch(next.message)
	if reference == nil {
		t.Fatalf("the next review request names no preceding review report, so its reviewer cannot recover the reviewed revision %s from it:\n%s",
			reviewed, next.message)
	}
	if reference[4] != reviewed {
		t.Fatalf("the next review request names the revision %q beside its preceding report, want %s, so its reviewer cannot recover the reviewed revision from it:\n%s", reference[4], reviewed, next.message)
	}
	read, err := client.RunReportReceipt(t.Context(), r.key, reference[2], reference[1])
	if err != nil || read.ID != asked.ID || !read.ForLaunch(r.key, first.start.Run, first.start.Launch, first.saved.Session) ||
		read.Verdict != "fail" || !slices.Equal(read.FailedTasks, []string{"a"}) {
		t.Fatalf("the preceding report reference %q reads %+v (%v) from Dispatch, want the report of the review that asked for changes, %s",
			reference[0], read, err, asked.ID)
	}
	if read.Commit != reviewed {
		t.Fatalf("the report read by the reference %q names the revision %q, want %s, the one the earlier review read before %s",
			reference[0], read.Commit, reviewed, current)
	}
}
