package workflow

// A worker that lost its session, and a worker no start can reach because the session store
// cannot be asked, are both reported to the people who can act on them: dispatch://INFRA-714 R8.

import (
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

// seedTestingIssue seeds key, a root, standing at testing (seedAt).
func seedTestingIssue(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: key, Project: "LEGION", Title: key, Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}, phase.Testing)
}

func seedSessionIssue(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase) {
	t.Helper()
	seedIssue(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: key, Project: "LEGION", Title: key, Phase: at, Generation: 1, Status: PhaseStatus(at), Rank: "U", HandedOver: true})
}

// seedSessionPlan names agents as the plan writer does and records the standing step's own run.
func seedSessionPlan(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase, words ...string) {
	t.Helper()
	var steps []record.PlanStep
	place := record.TaskPlace{Kind: record.PlaceRetro}
	for i, word := range words {
		role, agentKey, _ := strings.Cut(word, ":")
		steps = append(steps, record.PlanStep{Task: "a", Position: i + 1, Role: role, AgentKey: agentKey,
			Type: record.BuiltinDeployment.Roles[role].Type})
		if plan.RunsAs(role) == at {
			place = record.TaskPlace{Kind: record.PlaceStep, Position: i + 1}
		}
	}
	steps = record.NameAgents(nil, nil, nil, steps)
	var agents []claim.Agent
	for _, step := range steps {
		agents = append(agents, step.Agent)
	}
	seedTasks(t, pool, key, 1, planTask{id: "a", steps: words, agents: agents, state: record.TaskRunning, place: place})
	step, planned := record.StepOfPlace(steps, place)
	role := record.PlaceRole(place.Kind, step)
	token, err := record.StepRunClaim("legion", key, role, step, planned)
	if err != nil {
		t.Fatal(err)
	}
	seedRunAt(t, pool, key, 1, place.StepPlace("a"), token, record.RunEntry{}, stepClock, true)
}

// A forgotten session is posted on the issue and told to its architect, and the controller is told
// nothing: the worker is running, so nothing is held, and the architect is the one who acts on the
// report. A copy to the controller would only tell it what the architect already hears (#4065).
// Its cause decides the words and the notice kind. A session no store holds is told as lost, as it
// always was. One the pod's launcher could not look up by its id, and Oh My Pi did not resume by
// that id, is told as forgotten, with that reason, and nothing says it was lost
// (dispatch://INFRA-4108 R3). One the runtime did not resume because its kept pod cannot show its
// Oh My Pi takes --resume-in-cwd is told as forgotten too, with that reason and that any task the
// claim holds goes to the fresh agent, and nothing says it was lost: the store still holds it. One
// the worker did not resume because its next step runs on another backend than the session ran on,
// or on Claude Code as another role than the session ran as, is told as forgotten too, with that
// reason, and nothing says it was lost: the daemon deleted nothing of it. The notice's kind is part
// of what the architect hears, since the outbox publishes each notice as `<kind> on <issue>`.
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
			kind: "session-lost",
			says: []string{"ses-abc", "lost the session it recorded", "fresh agent"},
		},
		{
			name:  "gone of a keyed tester",
			steps: []string{"implementer", "reviewer", "tester:a"},
			fact:  intake.SessionLost{Issue: "LEGION-209", Role: claim.RoleTester, Cause: "gone", Session: "ses-abc"},
			kind:  "session-lost",
			says: []string{"The agent tester of LEGION-209, on its tester step, lost the session it recorded",
				"Each later step of that agent runs in the fresh session."},
			denies: []string{"The tester of"},
		},
		{
			name:  "gone of a keyed implementer in retro",
			steps: []string{"implementer:a", "tester", "reviewer"},
			at:    phase.Retro,
			fact:  intake.SessionLost{Issue: "LEGION-209", Role: claim.RoleImplementer, Cause: "gone", Session: "ses-abc"},
			kind:  "session-lost",
			says: []string{"The agent implementer of LEGION-209 lost the session it recorded",
				"Each later step of that agent runs in the fresh session."},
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
			denies: []string{"lost", "no session store"},
		},
		{
			name:  "not-resumed-by-id of a keyed tester",
			steps: []string{"implementer", "reviewer", "tester:a"},
			fact:  intake.SessionLost{Issue: "LEGION-209", Role: claim.RoleTester, Cause: "not-resumed-by-id", Session: session},
			kind:  "session-forgotten",
			says: []string{"The agent tester of LEGION-209, on its tester step, forgot the session it recorded",
				"The agent tester is running a fresh agent", "Each later step of that agent runs in the fresh session."},
			denies: []string{"lost", "The tester of"},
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
		{
			name:  "resume-directory-unknown of a keyed tester",
			steps: []string{"implementer", "reviewer", "tester:a"},
			fact:  intake.SessionLost{Issue: "LEGION-209", Role: claim.RoleTester, Cause: "resume-directory-unknown", Session: session},
			kind:  "session-forgotten",
			says: []string{"The agent tester of LEGION-209, on its tester step, did not resume the session it recorded",
				"The agent tester is running a fresh agent in the workspace", "Each later step of that agent runs in the fresh session."},
			denies: []string{"lost", "The tester of"},
		},
		{
			name: "backend-changed",
			fact: intake.SessionLost{Issue: "LEGION-209", Role: claim.RoleTester, Cause: "backend-changed", Session: session,
				Detail: "the session " + session + " this claim recorded ran on another backend than its next step runs on"},
			kind: "session-forgotten",
			says: []string{
				session,
				"The tester of LEGION-209 did not resume the session it recorded",
				"its next step runs on another backend than that session ran on",
				"neither backend resumes a session the other wrote",
				"The daemon deleted nothing of that session",
				"The tester is running a fresh agent",
			},
			denies: []string{"lost", "no session store"},
		},
		{
			name:  "backend-changed of a keyed tester",
			steps: []string{"implementer", "reviewer", "tester:a"},
			fact:  intake.SessionLost{Issue: "LEGION-209", Role: claim.RoleTester, Cause: "backend-changed", Session: session},
			kind:  "session-forgotten",
			says: []string{"The agent tester of LEGION-209, on its tester step, did not resume the session it recorded",
				"The agent tester is running a fresh agent", "Each later step of that agent runs in the fresh session."},
			denies: []string{"lost", "The tester of"},
		},
		{
			name: "role-changed",
			fact: intake.SessionLost{Issue: "LEGION-209", Role: claim.RoleTester, Cause: "role-changed", Session: session,
				Detail: "the Claude Code session " + session + " this claim recorded ran as another role than its next step runs as"},
			kind: "session-forgotten",
			says: []string{
				session,
				"The tester of LEGION-209 did not resume the session it recorded",
				"its next step runs on Claude Code as another role than that session ran as",
				"a resumed Claude Code session keeps the system prompt of its earlier launch",
				"The daemon deleted nothing of that session",
				"The tester is running a fresh agent",
			},
			denies: []string{"lost", "no session store"},
		},
		{
			name:  "role-changed of a keyed tester",
			steps: []string{"implementer", "reviewer", "tester:a"},
			fact:  intake.SessionLost{Issue: "LEGION-209", Role: claim.RoleTester, Cause: "role-changed", Session: session},
			kind:  "session-forgotten",
			says: []string{"The agent tester of LEGION-209, on its tester step, did not resume the session it recorded",
				"The agent tester is running a fresh agent", "Each later step of that agent runs in the fresh session."},
			denies: []string{"lost", "The tester of"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool := migratedPool(t)
			if len(row.steps) > 0 {
				at := row.at
				if at == "" {
					at = phase.Testing
				}
				seedSessionIssue(t, pool, row.fact.Issue, at)
				seedSessionPlan(t, pool, row.fact.Issue, at, row.steps...)
			} else {
				seedTestingIssue(t, pool, row.fact.Issue)
			}

			if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "session-lost:legion-legion-209-tester:3", row.fact,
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
			if reason, told := notices[row.kind]; len(notices) != 1 || !told || !strings.Contains(reason, "fresh agent") {
				t.Errorf("the architect was told %v, want one %s notice saying a fresh agent runs", notices, row.kind)
			}
			if got := controllerNoticesOn(t, pool, "LEGION-209"); len(got) != 0 {
				t.Errorf("the controller was told %v, want nothing: a %s notice is its architect's", got, row.kind)
			}
		})
	}
}

func TestALostSessionOfAKeyedAgentOfSeveralTasksNamesThatAgent(t *testing.T) {
	t.Parallel()
	pool, engine, root := aWaitsWhileMWorks(t)
	named, err := record.SuperviseClaimNamed("legion", root.Key, claim.RoleImplementer, agentClaim(t, root.Key, "k"))
	if err != nil {
		t.Fatal(err)
	}
	mustTake(t, "the loss of k's session", applyFacts(t, pool, engine)("k-session-lost", intake.SessionLost{
		Issue: root.Key, Role: claim.RoleImplementer, Claim: named, Cause: "gone", Session: "ses-k"}))
	want := "The agent k of " + root.Key + ", on its implementer step, lost the session it recorded"
	for _, body := range messageBodies(t, pool) {
		if strings.Contains(body, want) && strings.Contains(body, "Each later step of that agent runs in the fresh session.") {
			return
		}
	}
	t.Fatalf("the issue was told %q, want %q and the fresh-session notice", messageBodies(t, pool), want)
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
