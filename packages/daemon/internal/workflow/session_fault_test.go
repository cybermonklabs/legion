package workflow

// A worker that lost its session, and a worker no start can reach because the session store
// cannot be asked, are both reported to the people who can act on them: dispatch://INFRA-714 R8.

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func seedTestingIssue(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	seedSessionIssue(t, pool, key, phase.Testing)
}

func seedSessionIssue(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase) {
	t.Helper()
	seedIssue(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: key, Project: "LEGION", Title: key, Phase: at, Generation: 1, Status: PhaseStatus(at), Rank: "U", HandedOver: true})
}

// seedSessionPlan assigns agent names by the same rule as the daemon's plan writer.
func seedSessionPlan(t *testing.T, pool *pgxpool.Pool, issue string, words ...string) {
	t.Helper()
	steps := make([]plan.Step, 0, len(words))
	for _, word := range words {
		role, key, _ := strings.Cut(word, ":")
		steps = append(steps, plan.Step{Role: role, Key: key})
	}
	seedPlanOfTheReleaseBefore(t, pool, issue, 1, record.PlanSourceOwner, "a", "Build the widget.", false, steps)
}

// A forgotten session is posted on the issue and told to its architect, and the controller is told
// nothing: the worker is running, so nothing is held, and the architect is the one who acts on the
// report. A copy to the controller would only tell it what the architect already hears (#4065).
// Its cause decides the words and the notice kind. A session no store holds is told as lost, as it
// always was. One the pod's launcher could not look up by its id, and Oh My Pi did not resume by
// that id, is told as forgotten, with that reason, and nothing says it was lost
// (dispatch://INFRA-4108 R3): the notice's kind is part of what the architect hears, since the
// outbox publishes each notice as `<kind> on <issue>`.
// The report names the keyed agent when the tester's role token runs its keyed step, and says that
// each later step of that agent runs in the fresh session; a claim of no key says nothing of one.
func TestALostSessionIsToldOnTheIssueAndToItsArchitectAlone(t *testing.T) {
	t.Parallel()
	const session = "01a1f5de-4835-7667-b005-e99e3e17edd3"
	for _, row := range []struct {
		name   string
		steps  []string
		at     phase.Phase
		fact   intake.SessionLost
		kind   string
		says   []string
		denies []string
	}{
		{
			name: "gone",
			fact: intake.SessionLost{Issue: "LEGION-209", Role: claim.RoleTester, Cause: "gone", Session: "ses-abc",
				Detail: "the session ses-abc this claim recorded is in no session store the runtime could resume it from"},
			kind:   "session-lost",
			says:   []string{"ses-abc", "The tester of LEGION-209 lost the session it recorded", "fresh agent"},
			denies: []string{"The agent ", "Each later step"},
		},
		{
			name:  "gone of a keyed tester",
			steps: []string{"implementer", "reviewer", "tester:a"},
			fact: intake.SessionLost{Issue: "LEGION-209", Role: claim.RoleTester, Cause: "gone", Session: "ses-abc",
				Detail: "the session ses-abc this claim recorded is in no session store the runtime could resume it from"},
			kind: "session-lost",
			says: []string{
				"ses-abc",
				"The agent tester of LEGION-209, on its tester step, lost the session it recorded",
				"It is running a fresh agent",
				"Each later step of that agent runs in the fresh session.",
			},
			denies: []string{"The tester of"},
		},
		{
			name:  "gone of a keyed implementer in retro",
			steps: []string{"implementer:a", "tester", "reviewer"},
			at:    phase.Retro,
			fact: intake.SessionLost{Issue: "LEGION-209", Role: claim.RoleImplementer, Cause: "gone", Session: "ses-abc",
				Detail: "the session ses-abc this claim recorded is in no session store the runtime could resume it from"},
			kind: "session-lost",
			says: []string{
				"ses-abc",
				"The agent implementer of LEGION-209 lost the session it recorded",
				"It is running a fresh agent",
				"Each later step of that agent runs in the fresh session.",
			},
			denies: []string{", on its", "The implementer of"},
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
			denies: []string{"lost", "no session store", "The agent ", "Each later step"},
		},
		{
			name:  "not-resumed-by-id of a keyed tester",
			steps: []string{"implementer", "reviewer", "tester:a"},
			fact: intake.SessionLost{Issue: "LEGION-209", Role: claim.RoleTester, Cause: "not-resumed-by-id", Session: session,
				Detail: "the pod's launcher could not look the session up by its id"},
			kind: "session-forgotten",
			says: []string{
				session,
				"The agent tester of LEGION-209, on its tester step, forgot the session it recorded",
				"The daemon deleted nothing of that session",
				"The agent tester is running a fresh agent",
				"Each later step of that agent runs in the fresh session.",
			},
			denies: []string{"lost", "The tester of"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool := migratedPool(t)
			at := row.at
			if at == "" {
				at = phase.Testing
			}
			seedSessionIssue(t, pool, row.fact.Issue, at)
			if len(row.steps) > 0 {
				seedSessionPlan(t, pool, row.fact.Issue, row.steps...)
			}

			if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "session-lost:"+string(row.fact.Role)+":3", row.fact,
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
					t.Errorf("the issue was told %q, which says %q, which this notice must not say", posted[0], banned)
				}
			}
			notices := noticeKindReasons(t, pool, "LEGION-209")
			if reason := notices[row.kind]; len(notices) != 1 || reason != posted[0] {
				t.Errorf("the architect was told %v, want one %s notice with the issue's message %q", notices, row.kind, posted[0])
			}
			if got := controllerNoticesOn(t, pool, "LEGION-209"); len(got) != 0 {
				t.Errorf("the controller was told %v, want nothing: a %s notice is its architect's", got, row.kind)
			}
		})
	}
}

// A keyed agent of a plan of several tasks runs on its own claim, as it does in any plan, and the
// notice of that claim's lost session names the agent and its step, as the notice of a keyed agent
// named for its role does on a plan of one task (TestALostSessionIsToldOnTheIssueAndToItsArchitectAlone):
// of aWaitsWhileMWorks, task m runs its implementer step of key k on k's claim, which loses its
// session, and the issue is told that the agent k, on its implementer step, lost it.
//
// The fault it catches is a lost session read as a keyed agent's only where the agent is named for
// its role (its control: Walk.keyedAgent comparing agent with claim.RoleAgentName of each step's
// role in place of its stored name, under which the issue is told that the implementer lost it).
func TestALostSessionOfAKeyedAgentOfSeveralTasksNamesThatAgent(t *testing.T) {
	t.Parallel()
	pool, engine, root := aWaitsWhileMWorks(t)
	named, err := record.SuperviseClaimNamed("legion", root.Key, claim.RoleImplementer, agentClaim(t, root.Key, "k"))
	if err != nil {
		t.Fatalf("the claim of k on %s as the daemon names it: %v", root.Key, err)
	}
	lost := intake.SessionLost{Issue: root.Key, Role: claim.RoleImplementer, Claim: named, Cause: "gone", Session: "ses-k",
		Detail: "the session ses-k this claim recorded is in no session store the runtime could resume it from"}

	mustTake(t, "the loss of k's session", applyFacts(t, pool, engine)("k-session-lost", lost))

	want := "The agent k of " + root.Key + ", on its implementer step, lost the session it recorded"
	if posted := messageBodies(t, pool); !slices.ContainsFunc(posted, func(body string) bool { return strings.Contains(body, want) }) {
		t.Fatalf("the issue was told %q, want a message saying %q", posted, want)
	}
}

// A session store that cannot be asked is posted on the issue and told to the controller, which
// opens a finding ask for the operator who owns the store, and it holds no phase: the claim keeps
// its session and the daemon keeps trying.
func TestASessionStoreFaultIsToldOnTheIssueAndToTheController(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedTestingIssue(t, pool, "LEGION-209")

	if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "session-store-fault:legion-legion-209-tester:1", intake.SessionStoreFault{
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
