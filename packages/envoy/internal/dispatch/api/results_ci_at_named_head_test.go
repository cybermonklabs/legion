// results_ci_at_named_head_test.go holds GET /api/v1/issues/{key}/results?at= to the --at clause of
// R8 of dispatch://INFRA-4303/spec (approved v3): "Where `--at` names the head of an open or merged
// pull request of the issue, that head is the one whose CI run the check reads" (ciHeadsOf). The
// first cases are red at main ac9e87136e, where the read takes the open pull request of the
// highest number whatever commit the reader named. It also holds the heads both kinds of read
// take from one walk (headsOf), and the check's own read at a named commit that heads a pull
// request in each of two repositories (ownCI).
package api

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestCIResultAtANamedHeadIsReadAtThatHead: #70 is at H1, where go-checks passed, and #71 is open
// at H2, where it failed. A read with ?at=H1 names #70's head, so the check's own CI read is H1's
// and names the result H1's run derived, no result derived at H2 is the check's, and a pass
// stands. R8 names the head of a merged pull request as it names an open one's, so the case runs
// with #70 open and with #70 merged at its final head H1 beside the open #71.
func TestCIResultAtANamedHeadIsReadAtThatHead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		store func(rig ciRepositoryRig) func(repo string, number int, sha string)
	}{
		{"#70 open", func(rig ciRepositoryRig) func(string, int, string) { return rig.write }},
		{"#70 merged", func(rig ciRepositoryRig) func(string, int, string) { return rig.merged }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIRepositoryRig(t)
			row.store(rig)("acme/widgets", 70, ciEachHeadH1)
			rig.write("acme/widgets", 71, ciEachHeadH2)
			rig.github.set("acme/widgets", ciEachHeadH1, completedRun(63, "go-checks", "success"))
			rig.github.set("acme/widgets", ciEachHeadH2, completedRun(64, "go-checks", "failure"))
			read := rig.readAt(t, ciEachHeadH1)

			ciReadWants(t, row.name+": c1's own read at ?at=H1", read.CI,
				map[string]any{"state": "pass", "case": "success", "commit": ciEachHeadH1, "repo": "acme/widgets", "result": "ci-run:63"})
			for _, result := range read.Results {
				if strings.HasPrefix(result.ID, ciResultIDPrefix) && result.CommitSHA != ciEachHeadH1 {
					t.Errorf("%s: c1 read at ?at=H1 holds %s, derived at %s, a head the read did not name", row.name, result.ID, result.CommitSHA)
				}
			}
			if read.PassStands.Answer != "yes" {
				t.Errorf("%s: c1 read at ?at=H1: pass_stands %q (%q), want yes", row.name, read.PassStands.Answer, read.PassStands.Reason)
			}
		})
	}
}

// TestANamedHeadIsReadWhileAnotherOpenHeadIsAskedNothingOf: the clause of R8 that the named head
// is the only head read, over the route. #5 is open at H1, where go-checks passed, and #9, the
// open pull request of the higher number, is open at H2, where the run was cancelled. A read with
// ?at=H1 takes #5's head alone: c1 reads yes from #5's run, and GitHub is asked nothing about #9's
// head, whose cancelled run derives no result and would take the pass away.
func TestANamedHeadIsReadWhileAnotherOpenHeadIsAskedNothingOf(t *testing.T) {
	t.Parallel()
	rig := newCIRepositoryRig(t)
	rig.write("acme/widgets", 5, ciEachHeadH1)
	rig.write("acme/widgets", 9, ciEachHeadH2)
	rig.github.set("acme/widgets", ciEachHeadH1, completedRun(63, "go-checks", "success"))
	rig.github.set("acme/widgets", ciEachHeadH2, completedRun(64, "go-checks", "cancelled"))
	read := rig.readAt(t, ciEachHeadH1)

	ciReadWants(t, "c1's own read at ?at=H1, #5's head, beside #9's cancelled run at H2", read.CI,
		map[string]any{"state": "pass", "case": "success", "commit": ciEachHeadH1, "repo": "acme/widgets", "result": "ci-run:63"})
	if read.PassStands.Answer != "yes" {
		t.Errorf("?at=H1, #5's head whose run passed, beside #9 at H2 whose run was cancelled: pass_stands %q (%q), want yes",
			read.PassStands.Answer, read.PassStands.Reason)
	}
	if asked := rig.github.requests("acme/widgets", ciEachHeadH2); asked != 0 {
		t.Errorf("the read at ?at=H1 asked GitHub %d times about #9's head at H2, want nothing", asked)
	}
	if asked := rig.github.requests("acme/widgets", ciEachHeadH1); asked != 1 {
		t.Errorf("the read at ?at=H1 asked GitHub %d times about #5's head at H1, want once", asked)
	}
}

// TestANamedHeadIsDecidedByItsOwnCIRead: with ?at= there are no subjects, so the gate's answer
// turns on the check's own CI read (ownCI). That read must be the named head's, never the read of
// the open pull request of the highest number.
func TestANamedHeadIsDecidedByItsOwnCIRead(t *testing.T) {
	t.Parallel()
	t.Run("another head unread", func(t *testing.T) {
		t.Parallel()
		rig := newCIRepositoryRig(t)
		rig.write("acme/widgets", 70, ciEachHeadH1)
		rig.write("acme/widgets", 71, ciEachHeadH2)
		rig.github.set("acme/widgets", ciEachHeadH1, completedRun(63, "go-checks", "success"))
		// H2 holds no runs: the stand-in answers 422, so #71's read is unread.
		read := rig.readAt(t, ciEachHeadH1)
		if read.PassStands.Answer != "yes" {
			t.Errorf("?at=H1, whose run passed, while #71's read failed: pass_stands %q (%q), want yes",
				read.PassStands.Answer, read.PassStands.Reason)
		}
	})
	t.Run("the named head unread", func(t *testing.T) {
		t.Parallel()
		rig := newCIRepositoryRig(t)
		rig.write("acme/widgets", 70, ciEachHeadH1)
		rig.write("acme/widgets", 71, ciEachHeadH2)
		// H1 holds no runs: the stand-in answers 422, so #70's read is unread.
		rig.github.set("acme/widgets", ciEachHeadH2, completedRun(64, "go-checks", "success"))
		read := rig.readAt(t, ciEachHeadH1)
		if read.PassStands.Answer != "unknown" {
			t.Errorf("?at=H1, whose run GitHub could not be read for: pass_stands %q (%q), want unknown",
				read.PassStands.Answer, read.PassStands.Reason)
		}
	})
}

// TestANamedCommitOfTwoRepositoriesIsDecidedByTheReadOfEach: R8 where the named commit is the head
// of acme/widgets#70 and of a pull request of acme/infra. Each head is read in its own repository,
// and go-checks passed at acme/widgets'. Where GitHub cannot be read for acme/infra's, a pass at
// the named commit does not stand, whichever pull request's number is higher: ?at= and the read
// that names no commit both read unknown, and ?at= says why, for read_failed, with the check's own
// read naming acme/infra's head, which has no subject to name it in. The control: where
// acme/infra's head holds no run of go-checks, its read derives nothing, both reads read yes, and
// the check's own read is acme/widgets' pass.
func TestANamedCommitOfTwoRepositoriesIsDecidedByTheReadOfEach(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                   string
		infraNumber            int
		infraRuns              []map[string]any
		wantAnswer, wantReason string
		wantCI                 map[string]any
	}{
		{"acme/infra#9 unread beside acme/widgets#70's pass", 9, nil, "unknown", "read_failed",
			map[string]any{"state": "unread", "case": "github_unreadable", "commit": ciRepositoryShared, "repo": "acme/infra", "result": nil}},
		{"acme/infra#90 unread beside acme/widgets#70's pass", 90, nil, "unknown", "read_failed",
			map[string]any{"state": "unread", "case": "github_unreadable", "commit": ciRepositoryShared, "repo": "acme/infra", "result": nil}},
		{"the control: acme/infra#9 holds no run of go-checks", 9, []map[string]any{completedRun(65, "lint", "success")}, "yes", "",
			map[string]any{"state": "pass", "case": "success", "commit": ciRepositoryShared, "repo": "acme/widgets", "result": "ci-run:63"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIRepositoryRig(t)
			rig.write("acme/widgets", 70, ciRepositoryShared)
			rig.write("acme/infra", row.infraNumber, ciRepositoryShared)
			rig.github.set("acme/widgets", ciRepositoryShared, completedRun(63, "go-checks", "success"))
			if row.infraRuns != nil {
				rig.github.set("acme/infra", ciRepositoryShared, row.infraRuns...)
			}
			named := rig.readAt(t, ciRepositoryShared)
			if named.PassStands.Answer != row.wantAnswer || named.PassStands.Reason != row.wantReason {
				t.Errorf("%s: ?at= the shared head reads %q (%q), want %q (%q)",
					row.name, named.PassStands.Answer, named.PassStands.Reason, row.wantAnswer, row.wantReason)
			}
			ciReadWants(t, row.name+": c1's own read at ?at= the shared head", named.CI, row.wantCI)
			if unnamed := rig.read(t); unnamed.PassStands.Answer != row.wantAnswer {
				t.Errorf("%s: the read that names no commit reads %q (%q), want %q",
					row.name, unnamed.PassStands.Answer, unnamed.PassStands.Reason, row.wantAnswer)
			}
		})
	}
}

// TestOwnCIIsTheFirstUnreadReadOnlyAtANamedCommit: ownCI alone, over the reads deriveCIResults
// hands it, of which it reads only the state. At a named commit that heads acme/widgets#70, whose
// run passed, and acme/infra#9, the check's own read is acme/infra's where it did not answer, and
// acme/widgets' where acme/infra's answered no result. With a third head, acme/tools#4, also
// unread, it is the first unread read in the heads' order, acme/infra's, and not the last. A read
// that names no commit keeps the read of the first head whatever another head read, since each
// head is a subject that carries its own; no route test holds that row.
func TestOwnCIIsTheFirstUnreadReadOnlyAtANamedCommit(t *testing.T) {
	t.Parallel()
	read := func(repo, state string) *model.CheckCI {
		return &model.CheckCI{Run: "go-checks", State: state, Commit: ciRepositoryShared, Repo: repo}
	}
	for _, row := range []struct {
		name     string
		reads    []*model.CheckCI
		named    bool
		wantRepo string
	}{
		{"named, acme/infra unread", []*model.CheckCI{read("acme/widgets", model.CIStatePass), read("acme/infra", model.CIStateUnread)}, true, "acme/infra"},
		{"named, acme/infra no result", []*model.CheckCI{read("acme/widgets", model.CIStatePass), read("acme/infra", model.CIStateNoResult)}, true, "acme/widgets"},
		{"named, acme/infra and acme/tools unread", []*model.CheckCI{read("acme/widgets", model.CIStatePass), read("acme/infra", model.CIStateUnread), read("acme/tools", model.CIStateUnread)}, true, "acme/infra"},
		{"no commit named, acme/infra unread", []*model.CheckCI{read("acme/widgets", model.CIStatePass), read("acme/infra", model.CIStateUnread)}, false, "acme/widgets"},
	} {
		heads := make([]delivery.NewestHead, len(row.reads))
		atHead := make(map[ciHeadKey]*model.CheckCI, len(row.reads))
		for index, ci := range row.reads {
			heads[index] = delivery.NewestHead{Repo: ci.Repo, Number: 70 - index, HeadSHA: ciRepositoryShared}
			atHead[ciHeadKeyOf(ci.Repo, ciRepositoryShared)] = ci
		}
		if got := ownCI(atHead, heads, row.named); got.Repo != row.wantRepo {
			t.Errorf("%s: the check's own read is %s's, want %s's", row.name, got.Repo, row.wantRepo)
		}
	}
}

// TestTwoPullRequestsOfOneRepositoryAtOneHeadReadAsTheHigherNumber: #72 and #71 of acme/widgets
// are open at H1, where go-checks passed, and Dispatch learned #71 last, so it lists #71 first
// (delivery.Attributor.HeadsAttributedTo). One commit of one repository is read once, as the head
// of the pull request of the higher number, whether the read names that commit or none (headsOf):
// the check's `ci` names acme/widgets#72 both ways.
func TestTwoPullRequestsOfOneRepositoryAtOneHeadReadAsTheHigherNumber(t *testing.T) {
	t.Parallel()
	rig := newCIRepositoryRig(t)
	rig.write("acme/widgets", 72, ciEachHeadH1)
	rig.write("acme/widgets", 71, ciEachHeadH1)
	rig.learned("acme/widgets", 71, 72)
	rig.github.set("acme/widgets", ciEachHeadH1, completedRun(63, "go-checks", "success"))
	want := fmt.Sprintf("CI run go-checks concluded success at %s, the head of acme/widgets#72.", ciEachHeadH1)
	for _, each := range []struct {
		what string
		read ciRepositoryRead
	}{
		{"the read that names no commit", rig.read(t)},
		{"?at=H1", rig.readAt(t, ciEachHeadH1)},
	} {
		if detail := each.read.CI["detail"]; detail != want {
			t.Errorf("%s: c1's own read says %q, want %q", each.what, detail, want)
		}
	}
}

// TestANamedCommitThatIsNoHeadReadsAsBefore: where ?at= names a commit no pull request of the issue
// has as its head, R8 leaves the read as it is: the check's own CI read is the open pull request
// of the highest number, #71 at H2.
func TestANamedCommitThatIsNoHeadReadsAsBefore(t *testing.T) {
	t.Parallel()
	rig := newCIRepositoryRig(t)
	rig.write("acme/widgets", 70, ciEachHeadH1)
	rig.write("acme/widgets", 71, ciEachHeadH2)
	rig.github.set("acme/widgets", ciEachHeadH1, completedRun(63, "go-checks", "success"))
	rig.github.set("acme/widgets", ciEachHeadH2, completedRun(64, "go-checks", "failure"))
	read := rig.readAt(t, ciEachHeadH3)

	ciReadWants(t, "c1's own read at ?at=H3, no head of the issue", read.CI,
		map[string]any{"state": "fail", "case": "failure", "commit": ciEachHeadH2, "repo": "acme/widgets", "result": "ci-run:64"})
}
