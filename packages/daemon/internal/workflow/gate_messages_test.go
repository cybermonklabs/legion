package workflow

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A new version of an approved spec closes the tree's design gate under the workers already
// running on it, and its approval opens it again. The close sends one message naming the version
// to every worker holding a phase in the tree and to the root architect, so nobody goes on
// building to a design the person is being asked about again (dispatch://INFRA-714/spec R5). The
// opening reaches each of them once as well: here each took version 3 and is owed version 4, so
// each is told the opening by the task that carries that news, which leads with it. None is sent
// the opened message beside that task: each told row records the opening as owed, and the approval
// queues the reconcile that sends the news.
func TestEveryPhaseHolderAndTheRootArchitectAreToldTheGateClosedAndOpened(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 4, Status: "in_progress", Rank: "U"}, phase.Planning)
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "a child under test", Parent: new("LEGION-208"), Phase: phase.Testing,
		Generation: 4, Status: "testing", Rank: "V"}, phase.Testing)
	// A member waiting before its first phase holds none, so nobody is addressed for it.
	seedIssue(t, pool, record.Issue{Key: "LEGION-210", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "a child not started", Parent: new("LEGION-208"), Phase: phase.Admitted,
		Generation: 4, Status: "todo", Rank: "W"})
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3, ApprovedVersion: new(3), EverOpened: true})
	seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
	took3 := map[record.DesignStep]int{record.DesignStepSpec: 3}
	seedTold(t, pool, "LEGION-208", record.AudienceHolder, took3)
	seedTold(t, pool, "LEGION-209", record.AudienceHolder, took3)
	seedTold(t, pool, "LEGION-208", record.AudienceArchitect, took3)
	engine := testEngine(config.DesignGateRootIssues, nil)

	applyMirrored(t, pool, engine, "version-4", intake.DispatchArtifact{
		Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactVersion, Version: 4})
	assertOpeningsOwed(t, pool, "LEGION-208")
	applyMirrored(t, pool, engine, "approved-4", intake.DispatchArtifact{
		Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactApproved, Version: 4, Actor: askPerson})

	closed := gateMovedBody(record.DesignStepSpec, "artifact-208", 4, false)
	assertRoleMessages(t, pool, "LEGION-208", []record.RoleMessage{
		{Role: treeRoleToken(t, "LEGION-208", claim.RolePlanner), Body: closed},
		{Role: treeRoleToken(t, "LEGION-208", claim.RoleArchitect), Body: closed},
	})
	assertRoleMessages(t, pool, "LEGION-209", []record.RoleMessage{
		{Role: treeRoleToken(t, "LEGION-209", claim.RoleTester), Body: closed},
	})
	assertRoleMessages(t, pool, "LEGION-210", nil)
	assertOpeningsOwed(t, pool, "LEGION-208", "LEGION-208/architect", "LEGION-208/holder", "LEGION-209/holder")
	assertOutboxCount(t, pool, "design_changes", 1)
}

func seedTakenOverGateHolder(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "receiving root", Phase: phase.Planning, Generation: 4, Status: "in_progress"},
		phase.Planning)
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-209", Project: "LEGION", Title: "former root", Phase: phase.Testing, Generation: 4, Status: "testing",
		Parent: new("LEGION-208")}, phase.Testing)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutIssueManager(t.Context(), tx, "LEGION-209", record.Manager{
			Tree: "LEGION-208", ManagedAway: true, Operation: "2cbdbe6c-aaff-4bac-a6b6-8fa745edbb49",
		})
	})
	seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0})
}

func TestTakenOverFormerRootHearsOnlyItsGoverningDesignGate(t *testing.T) {
	t.Parallel()
	const receiving, former = "LEGION-208", "LEGION-209"
	pool := migratedPool(t)
	seedTakenOverGateHolder(t, pool)
	for _, entry := range []struct{ issue, doc string }{{receiving, "receiving-spec"}, {former, "old-spec"}} {
		seedGate(t, pool, record.DesignGate{
			Issue: entry.issue, ArtifactID: entry.doc, LatestVersion: 3, ApprovedVersion: new(3), EverOpened: true,
		})
	}
	took3 := map[record.DesignStep]int{record.DesignStepSpec: 3}
	seedTold(t, pool, former, record.AudienceHolder, took3)
	seedTold(t, pool, receiving, record.AudienceHolder, took3)
	seedTold(t, pool, receiving, record.AudienceArchitect, took3)
	engine := testEngine(config.DesignGateRootIssues, nil)
	applyMirrored(t, pool, engine, "receiving-4", intake.DispatchArtifact{
		Key: receiving, ArtifactID: "receiving-spec", Kind: intake.DispatchArtifactVersion, Version: 4,
	})
	applyMirrored(t, pool, engine, "receiving-approval-4", stepApproval(receiving, "receiving-spec", 4, record.EventMark{Seq: 11}))
	applyMirrored(t, pool, engine, "old-4", intake.DispatchArtifact{
		Key: former, ArtifactID: "old-spec", Kind: intake.DispatchArtifactVersion, Version: 4,
	})

	closed := gateMovedBody(record.DesignStepSpec, "receiving-spec", 4, false)
	assertRoleMessages(t, pool, former, []record.RoleMessage{
		{Role: treeRoleToken(t, former, claim.RoleTester), Body: closed},
	})
	assertRoleMessages(t, pool, receiving, []record.RoleMessage{
		{Role: treeRoleToken(t, receiving, claim.RolePlanner), Body: closed},
		{Role: treeRoleToken(t, receiving, claim.RoleArchitect), Body: closed},
	})
	assertOpeningsOwed(t, pool, receiving, receiving+"/architect", receiving+"/holder", former+"/holder")
}

func TestTakeoverDesignNewsUsesItsGoverningMembersAndToldRows(t *testing.T) {
	t.Parallel()
	const receiving, former = "LEGION-208", "LEGION-209"
	pool := migratedPool(t)
	seedTakenOverGateHolder(t, pool)
	seedGate(t, pool, record.DesignGate{Issue: receiving, ArtifactID: "receiving-spec", LatestVersion: 4, ApprovedVersion: new(4)})
	seedGate(t, pool, record.DesignGate{
		Issue: receiving, Step: record.DesignStepCriteria, ArtifactID: "receiving-criteria", LatestVersion: 2, ApprovedVersion: new(2),
	})
	seedGate(t, pool, record.DesignGate{Issue: former, ArtifactID: "old-spec", LatestVersion: 9, ApprovedVersion: new(9)})
	seedGate(t, pool, record.DesignGate{
		Issue: former, Step: record.DesignStepCriteria, ArtifactID: "old-criteria", LatestVersion: 1, ApprovedVersion: new(1),
	})
	seedTold(t, pool, former, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 3, record.DesignStepCriteria: 1})
	seedTold(t, pool, receiving, record.AudienceArchitect, map[record.DesignStep]int{record.DesignStepSpec: 4, record.DesignStepCriteria: 2})
	records := record.NewStore()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		for _, tree := range []string{former, receiving} {
			facts, err := record.TreeNewsFacts(t.Context(), records, tx, twoSteps(), tree)
			if err != nil {
				return err
			}
			news := record.OwedNews(facts)
			member, owed := news.Member(former)
			if tree == former {
				if owed {
					t.Errorf("the former root is still owed news of its old environment: %+v", member)
				}
				continue
			}
			if !owed || len(member.Items) != 1 || member.Items[0].ArtifactID != "receiving-spec" ||
				member.Items[0].From == nil || *member.Items[0].From != 3 || member.Items[0].To != 4 {
				t.Errorf("the former root's receiving-tree news = %+v (owed %v), want only receiving-spec from 3 to 4", member, owed)
			}
			if news.ArchitectOwed() {
				t.Errorf("the receiving architect already took both versions and is owed no news: %+v", news.Architect)
			}
		}
		root, err := records.Issue(t.Context(), tx, receiving)
		if err != nil {
			return err
		}
		member, err := record.NewNewsClaims(*root, nil).Member(t.Context(), tx, records, former)
		if err != nil || member.Tree != former || member.Phase != phase.Testing {
			t.Errorf("receiving-tree holder lookup has environment %q and phase %q, error %v; want an active tester in %s",
				member.Tree, member.Phase, err, former)
		}
		moved, err := records.Issue(t.Context(), tx, former)
		if err != nil {
			return err
		}
		engine := stepsEngine(twoSteps(), nil)
		if err := engine.queueMovedNews(t.Context(), tx, *moved); err != nil {
			return err
		}
		rows, err := tx.Query(t.Context(), `select issue from outbox where kind = 'design_changes' order by id`)
		if err != nil {
			return err
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if !slices.Equal(got, []string{receiving}) {
			t.Errorf("a phase move queues design news for %v; want only %s", got, receiving)
		}
		return nil
	})
}

func TestTakenOverFreshStepBaselinesTheGoverningDesign(t *testing.T) {
	t.Parallel()
	const receiving = "LEGION-278"
	pool := migratedPool(t)
	member := seedSilence(t, pool, aSilentTester())
	liveRootOf(t, pool, receiving, 1)
	seedGate(t, pool, record.DesignGate{Issue: member.Key, ArtifactID: "old-spec", LatestVersion: 9, ApprovedVersion: new(9)})
	seedGate(t, pool, record.DesignGate{Issue: receiving, ArtifactID: "receiving-spec", LatestVersion: 4, ApprovedVersion: new(4)})
	engine := testEngine(config.DesignGateRootIssues, nil)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		if err := records.PutIssueManager(ctx, tx, member.Key, record.Manager{
			Tree: receiving, ManagedAway: true, Operation: "31dde2ad-a269-429b-86cc-3307159bf0f8",
		}); err != nil {
			return err
		}
		moved, err := records.Issue(ctx, tx, member.Key)
		if err != nil {
			return err
		}
		if err := engine.baselineTold(ctx, tx, *moved, Walk{}, "fresh-agent", "", ""); err != nil {
			return err
		}
		var took int
		if err := tx.QueryRow(ctx, `select (versions->>'spec')::integer from design_news_told
			where issue = $1 and audience = 'holder' and agent = 'fresh-agent'`, member.Key).Scan(&took); err != nil {
			return err
		}
		if took != 4 {
			t.Errorf("the fresh step starts from spec version %d; want the governing gate's version 4", took)
		}
		return nil
	})
}

// The design-approved notice always tells the root architect it owns the work, both when
// approval opens the registered gate and when registration carries that approval.
func TestTheDesignApprovedNoticeTellsARebuiltArchitectItOwnsTheWork(t *testing.T) {
	t.Parallel()
	alice := dispatch.Actor{Kind: "user", ID: "alice"}
	for _, opening := range []struct {
		name  string
		facts []intake.Fact
	}{
		{name: "an approval of the registered version", facts: []intake.Fact{
			intake.GateRegistered{Issue: gatedRoot, ArtifactID: gateDoc, Version: 4},
			stepApproval(gatedRoot, gateDoc, 4, record.EventMark{Seq: 7}),
		}},
		{name: "a registration that carries the approval", facts: []intake.Fact{
			intake.GateRegistered{Issue: gatedRoot, ArtifactID: gateDoc, Version: 4, ApprovedVersion: 4, ReviewedBy: alice},
		}},
	} {
		t.Run(opening.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := testEngine(config.DesignGateRootIssues, nil)
			apply := applyFacts(t, pool, engine)
			seedGatedTree(t, pool)
			for i, fact := range opening.facts {
				apply(fmt.Sprintf("fact-%d", i), fact)
			}

			approved := noticesOfKind(t, pool, gatedRoot, "design-approved")
			if len(approved) != 1 || approved[0].Version != 4 || approved[0].Actor != "user:alice" || approved[0].Reason != ownsTheWork {
				t.Fatalf("design-approved notices = %#v, want one of version 4 by user:alice whose reason is %q", approved, ownsTheWork)
			}
		})
	}
}

// The opening is decided for each holder in one place (openingDelivery): a holder owed news of the
// approved design is told the opening by the task that carries that news and is sent no role
// message, its told row recording the opening as owed; a holder owed nothing is sent the opened
// message with the clause that nothing its issue holds changed since the version its phase took.
// Here a new version of the Verification document is approved: its checks are the root's alone, so
// the root's reviewer and the root architect are owed it, and the child is not.
func TestAnOpeningGoesAsNewsToAnOwedReviewerAndAsTheMessageWithTheClauseToAnUnowedChild(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: gatedRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: gatedRoot, Project: "LEGION", Title: "root", Phase: phase.Reviewing, Generation: 4, Status: "needs_review", Rank: "U"}, phase.Reviewing)
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: gatedRoot, Project: "LEGION", Title: "a child at work", Parent: new(gatedRoot), Phase: phase.Implementing,
		Generation: 4, Status: "in_progress", Rank: "V"}, phase.Implementing)
	seedGate(t, pool, record.DesignGate{Issue: gatedRoot, Step: record.DesignStepCriteria, ArtifactID: criteriaDoc,
		LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true})
	seedGate(t, pool, record.DesignGate{Issue: gatedRoot, Step: record.DesignStepSpec, ArtifactID: "artifact-208",
		LatestVersion: 3, ApprovedVersion: new(3), EverOpened: true})
	seedSlot(t, pool, record.Slot{Issue: gatedRoot, Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
	took := map[record.DesignStep]int{record.DesignStepCriteria: 1, record.DesignStepSpec: 3}
	seedTold(t, pool, gatedRoot, record.AudienceHolder, took)
	seedTold(t, pool, "LEGION-209", record.AudienceHolder, took)
	seedTold(t, pool, gatedRoot, record.AudienceArchitect, took)
	engine := stepsEngine(twoSteps(), nil)

	applyMirrored(t, pool, engine, "criteria-2", intake.DispatchArtifact{
		Key: gatedRoot, ArtifactID: criteriaDoc, Kind: intake.DispatchArtifactVersion, Version: 2})
	applyMirrored(t, pool, engine, "criteria-approved-2", stepApproval(gatedRoot, criteriaDoc, 2, record.EventMark{Seq: 11}))

	closed := gateMovedBody(record.DesignStepCriteria, criteriaDoc, 2, false)
	opened := gateMovedBody(record.DesignStepCriteria, criteriaDoc, 2, true)
	assertRoleMessages(t, pool, gatedRoot, []record.RoleMessage{
		{Role: treeRoleToken(t, gatedRoot, claim.RoleReviewer), Body: closed},
		{Role: treeRoleToken(t, gatedRoot, claim.RoleArchitect), Body: closed},
	})
	assertRoleMessages(t, pool, "LEGION-209", []record.RoleMessage{
		{Role: treeRoleToken(t, "LEGION-209", claim.RoleImplementer), Body: closed},
		{Role: treeRoleToken(t, "LEGION-209", claim.RoleImplementer), Body: opened + " " + nothingChangedClause(1)},
	})
	assertOpeningsOwed(t, pool, gatedRoot, gatedRoot+"/architect", gatedRoot+"/holder")
}

// A member in accepting is held by the architect that owns it (the owner walk,
// record.OwningIssue), and the gate's opening reaches that architect with the member's news. A
// child whose own architect holds its role, and whose holder row is owed the approved version, has
// the opening settled as owed on that row, so the news-only start the reconcile queues for the
// child's architect leads with the opening. That architect is sent no role message, at the close
// or at the opening: a child's own architect is not told of the root's gate. The control is the
// same child with no architect of its own, which the tree root's architect holds: its row owes no
// opening, since the root's architect is told the opening once, on its own row.
func TestTheOpeningIsOwedToAnAcceptingChildsRowOnlyWhereAChildsArchitectHoldsIt(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-208", "LEGION-209"
	for _, tc := range []struct {
		name string
		own  bool
		owed []string
	}{
		{"the child's own architect holds its role", true, []string{root + "/architect", root + "/holder", child + "/holder"}},
		{"the child has no architect of its own", false, []string{root + "/architect", root + "/holder"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: root, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: root, Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 4, Status: "in_progress", Rank: "U"}, phase.Planning)
			seedAt(t, pool, record.Issue{Key: child, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: root, Project: "LEGION", Title: "a child waiting for its acceptance", Parent: new(root), Phase: phase.Accepting,
				Generation: 4, Status: "needs_review", Rank: "V"}, phase.Accepting)
			seedGate(t, pool, record.DesignGate{Issue: root, ArtifactID: "artifact-208", LatestVersion: 3, ApprovedVersion: new(3), EverOpened: true})
			seedSlot(t, pool, record.Slot{Issue: root, Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
			took3 := map[record.DesignStep]int{record.DesignStepSpec: 3}
			seedTold(t, pool, root, record.AudienceHolder, took3)
			seedTold(t, pool, child, record.AudienceHolder, took3)
			seedTold(t, pool, root, record.AudienceArchitect, took3)
			seedArchitectClaimIn(t, pool, root, root, 4, supervise.StateWorking, "")
			if tc.own {
				seedArchitectClaimIn(t, pool, root, child, 4, supervise.StateWorking, "")
			}
			engine := testEngine(config.DesignGateRootIssues, nil)

			applyMirrored(t, pool, engine, "version-4", intake.DispatchArtifact{
				Key: root, ArtifactID: "artifact-208", Kind: intake.DispatchArtifactVersion, Version: 4})
			applyMirrored(t, pool, engine, "approved-4", intake.DispatchArtifact{
				Key: root, ArtifactID: "artifact-208", Kind: intake.DispatchArtifactApproved, Version: 4, Actor: askPerson})

			closed := gateMovedBody(record.DesignStepSpec, "artifact-208", 4, false)
			assertRoleMessages(t, pool, root, []record.RoleMessage{
				{Role: treeRoleToken(t, root, claim.RolePlanner), Body: closed},
				{Role: treeRoleToken(t, root, claim.RoleArchitect), Body: closed},
			})
			assertRoleMessages(t, pool, child, nil)
			assertOpeningsOwed(t, pool, root, tc.owed...)
		})
	}
}

// A version whose only change is an answered ask block arrives as Dispatch writes it: the
// approval it carries forward first, then the version (docs/mutation.go appends the carried
// approval before the version), so the gate goes from open to open and never moves. Nothing is
// sent: no role message, and no opening is owed to anyone. The carried approval raises the gate's
// approved version, so it queues the reconcile, which finds the change ask-only and raises
// what each holder took without a task (the daemon's design_changes executor).
func TestADecisionOnlyCarryFromOpenToOpenSendsNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: gatedRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: gatedRoot, Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 4, Status: "in_progress", Rank: "U"}, phase.Implementing)
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: gatedRoot, Project: "LEGION", Title: "a child under test", Parent: new(gatedRoot), Phase: phase.Testing,
		Generation: 4, Status: "testing", Rank: "V"}, phase.Testing)
	seedGate(t, pool, record.DesignGate{Issue: gatedRoot, ArtifactID: "artifact-208", LatestVersion: 4, ApprovedVersion: new(4), EverOpened: true})
	seedSlot(t, pool, record.Slot{Issue: gatedRoot, Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
	took4 := map[record.DesignStep]int{record.DesignStepSpec: 4}
	seedTold(t, pool, gatedRoot, record.AudienceHolder, took4)
	seedTold(t, pool, "LEGION-209", record.AudienceHolder, took4)
	seedTold(t, pool, gatedRoot, record.AudienceArchitect, took4)
	engine := testEngine(config.DesignGateRootIssues, nil)

	// Dispatch's carry onto version 5 of the person's approval of version 4, told by its
	// carries_version and keeping the person's actor and kind.
	applyMirrored(t, pool, engine, "carried-5", intake.DispatchArtifact{Key: gatedRoot, ArtifactID: "artifact-208",
		Kind: intake.DispatchArtifactApproved, Version: 5, Reason: "Carried forward from the approval of version 4.", Mark: record.EventMark{Seq: 11},
		Actor: askPerson, ReviewKind: new("person"), CarriesVersion: new(4), CarryKnown: true})
	applyMirrored(t, pool, engine, "version-5", intake.DispatchArtifact{Key: gatedRoot, ArtifactID: "artifact-208",
		Kind: intake.DispatchArtifactVersion, Version: 5})

	if gate := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]; gate.LatestVersion != 5 || gate.ApprovedVersion == nil || *gate.ApprovedVersion != 5 {
		t.Fatalf("the spec gate = %+v, want it at version 5 and approved at 5: the carry this case reads never landed", gate)
	}
	assertOutboxCount(t, pool, "role_message", 0)
	assertOpeningsOwed(t, pool, gatedRoot)
	assertOutboxCount(t, pool, "design_changes", 1)
}

// A changes request closes the gate on the version its holders took, and a person's approval of
// that same version opens it again. Nothing any holder took changed, so nobody is owed a news task:
// every holder told the gate closed is sent the opened message, with the clause that nothing its
// issue holds changed since that version, and the architect with the words for the tree.
func TestAChangesRequestThenARestoreTellsEveryHolderNothingChanged(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: gatedRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: gatedRoot, Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 4, Status: "in_progress", Rank: "U"}, phase.Implementing)
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: gatedRoot, Project: "LEGION", Title: "a child under test", Parent: new(gatedRoot), Phase: phase.Testing,
		Generation: 4, Status: "testing", Rank: "V"}, phase.Testing)
	seedGate(t, pool, record.DesignGate{Issue: gatedRoot, ArtifactID: "artifact-208", LatestVersion: 4, ApprovedVersion: new(4),
		ApprovedMark: record.EventMark{Seq: 9}, EverOpened: true})
	seedSlot(t, pool, record.Slot{Issue: gatedRoot, Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
	took4 := map[record.DesignStep]int{record.DesignStepSpec: 4}
	seedTold(t, pool, gatedRoot, record.AudienceHolder, took4)
	seedTold(t, pool, "LEGION-209", record.AudienceHolder, took4)
	seedTold(t, pool, gatedRoot, record.AudienceArchitect, took4)
	engine := testEngine(config.DesignGateRootIssues, nil)

	applyMirrored(t, pool, engine, "changes-4", intake.DispatchArtifact{Key: gatedRoot, ArtifactID: "artifact-208",
		Kind: intake.DispatchArtifactChangesRequested, Version: 4, Reason: "name the rollback path", Mark: record.EventMark{Seq: 11}})
	applyMirrored(t, pool, engine, "restored-4", stepApproval(gatedRoot, "artifact-208", 4, record.EventMark{Seq: 12}))

	closed := gateMovedBody(record.DesignStepSpec, "artifact-208", 4, false)
	opened := gateMovedBody(record.DesignStepSpec, "artifact-208", 4, true)
	assertRoleMessages(t, pool, gatedRoot, []record.RoleMessage{
		{Role: treeRoleToken(t, gatedRoot, claim.RoleImplementer), Body: closed},
		{Role: treeRoleToken(t, gatedRoot, claim.RoleArchitect), Body: closed},
		{Role: treeRoleToken(t, gatedRoot, claim.RoleImplementer), Body: opened + " " + nothingChangedClause(4)},
		{Role: treeRoleToken(t, gatedRoot, claim.RoleArchitect), Body: opened + " " + treeNothingChangedClause(4)},
	})
	assertRoleMessages(t, pool, "LEGION-209", []record.RoleMessage{
		{Role: treeRoleToken(t, "LEGION-209", claim.RoleTester), Body: closed},
		{Role: treeRoleToken(t, "LEGION-209", claim.RoleTester), Body: opened + " " + nothingChangedClause(4)},
	})
	assertOpeningsOwed(t, pool, gatedRoot)
}

// A gate event that moves nothing — an approval of a gate already open — tells nobody: the
// messages are of the two moves, not of every event of the document.
func TestAGateEventThatMovesNothingTellsNobody(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 4, Status: "in_progress", Rank: "U"}, phase.Planning)
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3, ApprovedVersion: new(3)})
	seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})

	applyMirrored(t, pool, testEngine(config.DesignGateRootIssues, nil), "approved-again", intake.DispatchArtifact{
		Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactApproved, Version: 3, Actor: askPerson})

	assertOutboxCount(t, pool, "role_message", 0)
}

// Under more than one gated step, the message is of the standing of every step the deployment
// gates, not of the one row the event names. The start of a merger that has not started is held
// while any required step is closed (the outbox's designGateClosed over classify.StandingGate), so
// an "opened" message sent while another document is still under review would say that a merge
// the closed gate held is released while the gate still holds it (dispatch://INFRA-714/spec R5,
// under the steps INFRA-1272 gates). The opening is told at the spec's own approval and at no
// earlier event: the merger and the architect each took the versions before the two new ones, so
// each is owed their news, and each is told the opening by the task that carries it, its told row
// recording the opening as owed once the spec's approval opens the gate, and not before. At the
// close the merger at work is told that its phase goes on, and the architect that a merger that
// has not started waits.
func TestTheGateMessageIsOfEveryGatedStepAndNotTheOneTheEventNames(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergingRoot(t, pool)
	seedGate(t, pool, record.DesignGate{Issue: gatedRoot, Step: record.DesignStepCriteria, ArtifactID: criteriaDoc,
		LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true})
	seedGate(t, pool, record.DesignGate{Issue: gatedRoot, Step: record.DesignStepSpec, ArtifactID: "artifact-208",
		LatestVersion: 3, ApprovedVersion: new(3), EverOpened: true})
	seedTreeLifecycle(t, pool, gatedRoot)
	took := map[record.DesignStep]int{record.DesignStepCriteria: 1, record.DesignStepSpec: 3}
	seedTold(t, pool, gatedRoot, record.AudienceHolder, took)
	seedTold(t, pool, gatedRoot, record.AudienceArchitect, took)
	engine := stepsEngine(twoSteps(), nil)

	// The spec's new version closes the standing gate; the Verification document's own new
	// version finds it closed already, and the approval of that document leaves the spec closed.
	// One message for the move, and none for the two events that move nothing.
	applyMirrored(t, pool, engine, "spec-4", intake.DispatchArtifact{
		Key: gatedRoot, ArtifactID: "artifact-208", Kind: intake.DispatchArtifactVersion, Version: 4})
	applyMirrored(t, pool, engine, "criteria-2", intake.DispatchArtifact{
		Key: gatedRoot, ArtifactID: criteriaDoc, Kind: intake.DispatchArtifactVersion, Version: 2})
	applyMirrored(t, pool, engine, "criteria-approved-2", stepApproval(gatedRoot, criteriaDoc, 2, record.EventMark{Seq: 11}))
	closed := gateMovedBody(record.DesignStepSpec, "artifact-208", 4, false)
	assertCloseLetsTheMergerGoOn(t, pool, closed)
	assertOpeningsOwed(t, pool, gatedRoot)

	// The spec's own approval is the one that opens every gated step, so it is the one told.
	applyMirrored(t, pool, engine, "spec-approved-4", stepApproval(gatedRoot, "artifact-208", 4, record.EventMark{Seq: 12}))
	assertCloseLetsTheMergerGoOn(t, pool, closed)
	assertOpeningsOwed(t, pool, gatedRoot, gatedRoot+"/architect", gatedRoot+"/holder")
}

// The message and the merger's start hold ask one question, so they read one predicate
// (classify.StandingGate, the outbox's designGateClosed). A step the deployment gates that
// nothing has registered names no document, so the hold passes it over; a message decided over a
// predicate that let such a step hold the work would say nothing at all while the hold moved,
// which is what a step list that grew left behind (dispatch://INFRA-714/spec R5).
func TestAnUnregisteredGatedStepLeavesTheMessageAndTheHoldAgreed(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergingRoot(t, pool)
	// The criteria step is gated and registered by nothing; the spec step is approved, so the
	// merger's hold lets it go and the tree's work stands released.
	seedGate(t, pool, record.DesignGate{Issue: gatedRoot, Step: record.DesignStepSpec, ArtifactID: "artifact-208",
		LatestVersion: 3, ApprovedVersion: new(3)})
	seedTreeLifecycle(t, pool, gatedRoot)
	engine := stepsEngine(twoSteps(), nil)

	applyMirrored(t, pool, engine, "spec-4", intake.DispatchArtifact{
		Key: gatedRoot, ArtifactID: "artifact-208", Kind: intake.DispatchArtifactVersion, Version: 4})

	assertCloseLetsTheMergerGoOn(t, pool, gateMovedBody(record.DesignStepSpec, "artifact-208", 4, false))
}

// A registration writes a gate row as much as an artifact event does, and under more than one
// gated step it can close the standing gate by itself: the architect registers its spec anew at a
// version nobody has approved. Every phase holder is told of the close, the merger among them: a
// merger at work goes on, and a registration that told nobody would leave it merging under a
// document that is with its reviewer without its knowing.
func TestARegistrationThatClosesTheStandingGateTellsTheMerger(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergingRoot(t, pool)
	seedGate(t, pool, record.DesignGate{Issue: gatedRoot, Step: record.DesignStepCriteria, ArtifactID: criteriaDoc,
		LatestVersion: 1, ApprovedVersion: new(1)})
	seedGate(t, pool, record.DesignGate{Issue: gatedRoot, Step: record.DesignStepSpec, ArtifactID: "artifact-208",
		LatestVersion: 3, ApprovedVersion: new(3)})
	seedTreeLifecycle(t, pool, gatedRoot)
	engine := stepsEngine(twoSteps(), nil)

	applyMirrored(t, pool, engine, "register-spec-4", intake.GateRegistered{Issue: gatedRoot, Step: record.DesignStepSpec,
		ArtifactID: "artifact-208", Version: 4, DispatchVersion: 4, Since: record.EventMark{Seq: 11}})

	assertCloseLetsTheMergerGoOn(t, pool, gateMovedBody(record.DesignStepSpec, "artifact-208", 4, false))
}

// The other half of the same hole: a registration whose read of Dispatch carries the person's
// approval opens the standing gate, and a merger told the gate closed is told that it opened
// again. Without it that merger would hear of no opening, since the approval the registration
// carries moves no gate afterwards. The merger and the architect took the
// version the registration finds approved (a changes request had closed the gate on it), so each
// is owed no news, and each is sent the opened message with the words that nothing changed since.
func TestARegistrationThatOpensTheStandingGateTellsTheMerger(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergingRoot(t, pool)
	seedGate(t, pool, record.DesignGate{Issue: gatedRoot, Step: record.DesignStepCriteria, ArtifactID: criteriaDoc,
		LatestVersion: 1, ApprovedVersion: new(1)})
	// The spec step stands at a version with its reviewer, so the merger's hold holds it.
	seedGate(t, pool, record.DesignGate{Issue: gatedRoot, Step: record.DesignStepSpec, ArtifactID: "artifact-208",
		LatestVersion: 4})
	seedTreeLifecycle(t, pool, gatedRoot)
	took := map[record.DesignStep]int{record.DesignStepCriteria: 1, record.DesignStepSpec: 4}
	seedTold(t, pool, gatedRoot, record.AudienceHolder, took)
	seedTold(t, pool, gatedRoot, record.AudienceArchitect, took)
	engine := stepsEngine(twoSteps(), nil)

	applyMirrored(t, pool, engine, "register-approved-4", intake.GateRegistered{Issue: gatedRoot, Step: record.DesignStepSpec,
		ArtifactID: "artifact-208", Version: 4, DispatchVersion: 4, ApprovedVersion: 4,
		ApprovedMark: record.EventMark{Seq: 12}, Since: record.EventMark{Seq: 13}})

	opened := gateMovedBody(record.DesignStepSpec, "artifact-208", 4, true)
	assertRoleMessages(t, pool, gatedRoot, []record.RoleMessage{
		{Role: treeRoleToken(t, gatedRoot, claim.RoleMerger), Body: opened + " " + nothingChangedClause(4)},
		{Role: treeRoleToken(t, gatedRoot, claim.RoleArchitect), Body: opened + " " + treeNothingChangedClause(4)},
	})
	assertOpeningsOwed(t, pool, gatedRoot)
}

// seedMergingRoot records the gated tree's root in merging, where its merger holds the phase: a
// merger at work, which merges a head while a new version of the design is with its reviewer,
// since the design gate holds only a merger that has not started.
func seedMergingRoot(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: gatedRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: gatedRoot, Project: "LEGION", Title: "root", Phase: phase.Merging, Generation: 4, Status: "retro", Rank: "U"}, phase.Merging)
}

// gateMovedBody is the whole message a role but a merger at work is sent for one move of
// LEGION-208's design gate (workflow's tellGateMoved).
func gateMovedBody(step record.DesignStep, document string, version int, open bool) string {
	if open {
		return fmt.Sprintf("The design gate of LEGION-208 opened: a person approved version %d of its %s document (%s), "+
			"and every step the deployment gates now stands open, so the design you are working to is the approved one. "+
			"A merge the closed gate held is released.", version, step, document)
	}
	return fmt.Sprintf("The design gate of LEGION-208 closed: version %d of its %s document (%s) is with its reviewer, "+
		"so the design you are working to may change. Your phase goes on; a merger that has not started waits until "+
		"every gated step stands open again.", version, step, document)
}

// assertCloseLetsTheMergerGoOn holds the close's role messages of gatedRoot: one to its merger,
// then one to its architect, which is closed, the close every holder but a merger at work is
// told. The merger's opens with the same sentence of the closed gate and tells it to wait for
// nothing: the merger the close reaches is at work, and the gate holds only a merger that has not
// started.
func assertCloseLetsTheMergerGoOn(t *testing.T, pool *pgxpool.Pool, closed string) {
	t.Helper()
	got := roleMessagesOf(t, pool, gatedRoot)
	merger, architect := treeRoleToken(t, gatedRoot, claim.RoleMerger), treeRoleToken(t, gatedRoot, claim.RoleArchitect)
	if len(got) != 2 || got[0].Role != merger || got[1].Role != architect {
		t.Fatalf("role messages %+v, want one to the merger, then one to the architect", got)
	}
	if got[1].Body != closed {
		t.Fatalf("the architect's close = %q, want %q", got[1].Body, closed)
	}
	gate, _, _ := strings.Cut(closed, ". ")
	if body := got[0].Body; !strings.HasPrefix(body, gate+".") || strings.Contains(body, "wait") {
		t.Fatalf("the merger's close = %q, want it to open with %q and tell it to wait for nothing: a merger at work goes on", body, gate+".")
	}
}

// treeRoleToken is the Envoy role token of one issue's role, the address a role message carries.
func treeRoleToken(t *testing.T, issue string, role claim.Role) string {
	t.Helper()
	token, err := claim.NewToken("legion", issue, role)
	if err != nil {
		t.Fatalf("role token of %s's %s: %v", issue, role, err)
	}
	return string(token)
}

// nothingChangedClause is the clause the opened message carries to a holder owed no news, whose
// phase took version of the step's document (openingDelivery).
func nothingChangedClause(version int) string {
	return fmt.Sprintf("Nothing your issue holds changed since version %d, which your phase took.", version)
}

// treeNothingChangedClause is the same clause in the words the root architect is sent, which took
// version for the tree.
func treeNothingChangedClause(version int) string {
	return fmt.Sprintf("Nothing the tree holds changed since version %d, which you took.", version)
}

// seedTold records what issue's audience took of its tree's approved design: each step of versions
// raised to its version from whatever the row took. For the holder audience the row is the issue's
// own record (agent ""), which an agent with no record of its own reads.
func seedTold(t *testing.T, pool *pgxpool.Pool, issue string, audience record.DesignAudience, versions map[record.DesignStep]int) {
	t.Helper()
	seedAgentTold(t, pool, issue, audience, "", versions)
}

// seedAgentTold is seedTold on the record of agent (record.Store.RaiseTold): the agent's own
// record where it has one, and the issue's own where it has none (design_news_recipient).
func seedAgentTold(t *testing.T, pool *pgxpool.Pool, issue string, audience record.DesignAudience, agent claim.Agent,
	versions map[record.DesignStep]int) {
	t.Helper()
	records := record.NewStore()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		member, err := records.Issue(t.Context(), tx, issue)
		if err != nil {
			return err
		}
		if member == nil {
			t.Fatalf("seed what %s took: issue not found", issue)
		}
		gates, err := records.GatesOf(t.Context(), tx, member.LifecycleTree())
		if err != nil {
			return err
		}
		items := make([]record.NewsItem, 0, len(versions))
		for step, version := range versions {
			gate, ok := gates[step]
			if !ok {
				t.Fatalf("seed what %s took: no gate for %s", issue, step)
			}
			items = append(items, record.NewsItem{Step: step, ArtifactID: gate.ArtifactID, To: version})
		}
		return records.RaiseTold(t.Context(), tx, issue, audience, agent, items, time.Date(2026, 9, 22, 0, 0, 0, 0, time.UTC))
	})
}

// assertOpeningsOwed holds the told rows of tree that owe the opening, each `<issue>/<audience>`,
// to want, in any order.
func assertOpeningsOwed(t *testing.T, pool *pgxpool.Pool, tree string, want ...string) {
	t.Helper()
	var owed []string
	seedRecord(t, pool, func(tx pgx.Tx) error {
		rows, err := record.NewStore().TreeTold(t.Context(), tx, tree)
		for _, row := range rows {
			if row.OpeningOwed {
				owed = append(owed, row.Issue+"/"+string(row.Audience))
			}
		}
		return err
	})
	slices.Sort(owed)
	want = slices.Sorted(slices.Values(want))
	if !slices.Equal(owed, want) {
		t.Fatalf("the told rows of %s owing the opening = %v, want %v", tree, owed, want)
	}
}
