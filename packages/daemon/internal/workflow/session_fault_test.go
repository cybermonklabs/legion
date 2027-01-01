package workflow

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

func seedTestingIssue(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: key, Project: "LEGION", Title: key, Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}, phase.Testing)
}

func TestALostSessionIsToldOnTheIssueAndToItsArchitectAlone(t *testing.T) {
	t.Parallel()
	const session = "01a1f5de-4835-7667-b005-e99e3e17edd3"
	for _, row := range []struct {
		name   string
		fact   intake.SessionLost
		kind   string
		says   []string
		denies []string
	}{
		{
			name: "gone",
			fact: intake.SessionLost{Issue: "LEGION-209", Role: claim.RoleTester, Cause: "gone", Session: "ses-abc",
				Detail: "the session ses-abc this claim recorded is in no session store the runtime could resume it from"},
			kind: "session-lost",
			says: []string{"ses-abc", "lost the session it recorded", "fresh agent"},
		},
		{
			name: "incompatible task model",
			fact: intake.SessionLost{Issue: "LEGION-209", Role: claim.RoleTester, Cause: supervise.SessionLossTaskModelChanged, Session: session,
				Detail: "the task needs model example/model-b and the recorded session used example/model-a"},
			kind:   "session-lost",
			says:   []string{session, "example/model-a", "example/model-b", "fresh agent"},
			denies: []string{"no session store", "lost the session it recorded"},
		},
		{
			name: "not-resumed-by-id",
			fact: intake.SessionLost{Issue: "LEGION-209", Role: claim.RoleTester, Cause: "not-resumed-by-id", Session: session,
				Detail: "the pod's launcher, which is older than this release, could not look the session " + session +
					" up by its id, and Oh My Pi did not resume it by that id, so this claim forgot it and runs a fresh agent"},
			kind: "session-forgotten",
			says: []string{
				session,
				"The tester of LEGION-209 forgot the session it recorded",
				"its pod's launcher is older than this release and could not look the session up by its id",
				"Oh My Pi did not resume it by that id",
				"The daemon deleted nothing of that session",
				"The tester is running a fresh agent",
			},
			denies: []string{"lost", "no session store"},
		},
		{
			name: "resume-directory-unknown",
			fact: intake.SessionLost{Issue: "LEGION-209", Role: claim.RoleTester, Cause: "resume-directory-unknown", Session: session,
				Detail: "the pod this claim runs in, which an earlier release made on another worker image, cannot show that its Oh My Pi takes --resume-in-cwd"},
			kind: "session-forgotten",
			says: []string{
				session,
				"The tester of LEGION-209 did not resume the session it recorded",
				"cannot show that its Oh My Pi takes --resume-in-cwd",
				"The daemon deleted nothing of that session or of the workspace",
				"any task the claim holds goes to that agent",
			},
			denies: []string{"lost", "no session store"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedTestingIssue(t, pool, "LEGION-209")

			if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "session-lost:legion-legion-209-tester:3", row.fact,
				testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("apply the forgotten session: %v", err)
			}

			posted := messageBodies(t, pool)
			if len(posted) != 1 {
				t.Fatalf("the issue was told %v, want one message", posted)
			}
			for _, want := range row.says {
				if !strings.Contains(posted[0], want) {
					t.Errorf("the issue was told %q, want it to say %q", posted[0], want)
				}
			}
			for _, banned := range row.denies {
				if strings.Contains(posted[0], banned) {
					t.Errorf("the issue was told %q, which says %q: the session was not lost and a store may still hold it", posted[0], banned)
				}
			}
			notices := noticeKindReasons(t, pool, "LEGION-209")
			if reason, told := notices[row.kind]; len(notices) != 1 || !told || reason != posted[0] {
				t.Errorf("the architect was told %v, want one %s notice with the same reason posted on the issue", notices, row.kind)
			}
			if got := controllerNoticesOn(t, pool, "LEGION-209"); len(got) != 0 {
				t.Errorf("the controller was told %v, want nothing: a %s notice is its architect's", got, row.kind)
			}
		})
	}
}

func TestASessionStoreFaultIsToldOnTheIssueAndToTheController(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedTestingIssue(t, pool, "LEGION-209")

	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "session-store-fault:legion-legion-209-tester:1", intake.SessionStoreFault{
		Issue: "LEGION-209", Role: claim.RoleTester, Detail: "dial tcp 10.0.0.3:5432: connection refused",
	}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the store fault: %v", err)
	}

	posted := messageBodies(t, pool)
	if len(posted) != 1 || !strings.Contains(posted[0], "connection refused") || !strings.Contains(posted[0], "every minute") {
		t.Fatalf("the issue was told %v, want one message naming the fault and the retry", posted)
	}
	if got := controllerNoticesOn(t, pool, "LEGION-209"); len(got) != 1 || got[0] != "session-store-fault" {
		t.Fatalf("the controller was told %v, want the store fault", got)
	}
	var got phase.Phase
	if err := pool.QueryRow(t.Context(), "select phase from issues where key = 'LEGION-209'").Scan(&got); err != nil {
		t.Fatalf("read the issue: %v", err)
	}
	if got != phase.Testing {
		t.Fatalf("the issue stands in %s, want testing: a store fault holds no phase", got)
	}
}
