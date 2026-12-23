package admit

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// acmeProject is the Dispatch project the tests of this package that record their issues under a
// project of their own record them under.
const acmeProject = "ACME"

// ruleWith is record.MainRule under name with change applied to it: the one way a row builds its
// rule, so each rule is the daemon's own moved by exactly what its change says. The phases are a
// copy, so no change reaches record.MainRule's own.
func ruleWith(name string, change func(*record.SlotRule)) record.SlotRule {
	rule := record.MainRule
	rule.Name = name
	rule.KeepsSlotIn = slices.Clone(record.MainRule.KeepsSlotIn)
	change(&rule)
	return rule
}

// keepingSlotIn is record.MainRule with a slot kept in stands as well.
func keepingSlotIn(stands phase.Phase) record.SlotRule {
	return ruleWith("main with a slot in "+string(stands), func(rule *record.SlotRule) {
		rule.KeepsSlotIn = append(rule.KeepsSlotIn, stands)
	})
}

// keepingNoSlotIn is record.MainRule with no slot kept in stands.
func keepingNoSlotIn(stands phase.Phase) record.SlotRule {
	return ruleWith("main with no slot in "+string(stands), func(rule *record.SlotRule) {
		rule.KeepsSlotIn = slices.DeleteFunc(rule.KeepsSlotIn, func(kept phase.Phase) bool { return kept == stands })
	})
}

// flippingSlotIn is record.MainRule with the one choice of whether stands keeps a slot flipped.
func flippingSlotIn(stands phase.Phase) record.SlotRule {
	if slices.Contains(record.MainRule.KeepsSlotIn, stands) {
		return keepingNoSlotIn(stands)
	}
	return keepingSlotIn(stands)
}

// silent is a logger that writes nowhere, for the rows that read records and outbox rows alone.
func silent() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// ruledAdmission is an admission of cap over acmeProject whose engine runs rule, which the pass
// reads through it (workflow.Engine.SlotRule), as do the engine's table and the slot mark of each
// start it writes (workflow.Config.SlotRule). It is newAdmissionForProject with the rule given to
// the engine, on the same fixed clock, the same repositories and the deployment's single design
// step. log is where both write.
func ruledAdmission(t *testing.T, cap int, rule record.SlotRule, log *slog.Logger) *Admission {
	t.Helper()
	engine := workflow.New(record.NewStore(), workflow.Config{Project: acmeProject, Repositories: testRepositories,
		Steps: config.DesignGate("").Steps(), Clock: func() time.Time { return fixedNow }, SlotRule: rule}, log, workflowtest.Core)
	admission := New(record.NewStore(), engine, cap, acmeProject, log)
	admission.now = func() time.Time { return fixedNow }
	return admission
}

// applyThrough seeds the decision for the current line, then runs one pass through the daemon's
// mirror, workflow and admission handlers: the fact's own, or the one it owes
// (settleOwedPasses). No separate rank-reader pass runs.
func applyThrough(t *testing.T, pool *pgxpool.Pool, admission *Admission, source, id string, fact intake.Fact) {
	t.Helper()
	seedFixtureRank(t, pool, admission)
	result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), source, id, fact,
		Handlers(record.NewStore(), acmeProject, admission.engine, admission)...)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply %s = %+v, %v", id, result.Refusal, err)
	}
	settleOwedPasses(t, pool, admission)
}

// tickThrough is one controller tick through the daemon's own chain of handlers, which is one
// admission pass.
func tickThrough(t *testing.T, pool *pgxpool.Pool, admission *Admission, id string) {
	t.Helper()
	applyThrough(t, pool, admission, "controller", id, intake.ControllerTick{})
}

// acmeRoot records key as the root of a running tree of its own, standing in stands with the
// Dispatch status status: its record, its mirror row naming waits as the issues it is blocked by,
// and its tree lifecycle, open under the workflow. A root waiting on a person carries the ask it
// waits on, as the stored shape requires, and shape is where a row says what else the record
// carries. It is phases_up_to_review_test.go's rowRuleRoot under acmeProject, and like it writes no
// slot: a row that gives the root one takes it with takeSlot.
func acmeRoot(t *testing.T, pool *pgxpool.Pool, key string, stands phase.Phase, status, rank string, waits []string, shape func(*record.Issue)) {
	t.Helper()
	root := record.Issue{Key: key, Tree: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: acmeProject, Title: key, Phase: stands, Generation: 1, Status: status, DispatchStatus: status, Rank: rank,
		HandedOver: true, LastDispatchSeq: 1}
	if stands == phase.AwaitingPerson {
		root.Awaiting = &record.Awaiting{Ask: "ask-" + key, Since: record.EventMark{Seq: 5}}
	}
	if shape != nil {
		shape(&root)
	}
	putIssue(t, pool, root)
	seedMirrorIn(t, pool, acmeProject, key, status, waits...)
	seedLifecycleForProject(t, pool, acmeProject, key)
}

// acmeQueuedRoot records key as a root handed to Legion that has never run, waiting at todo for
// its tree to be opened, with its mirror row.
func acmeQueuedRoot(t *testing.T, pool *pgxpool.Pool, key, rank string) {
	t.Helper()
	seedWaitingForProject(t, pool, acmeProject, key, rank)
	seedMirrorIn(t, pool, acmeProject, key, "todo")
}

// acmeProjectToken is acmeProject as the claim-keyed tables spell it (claim.ProjectToken).
func acmeProjectToken(t *testing.T) string {
	t.Helper()
	project, err := claim.ProjectToken(acmeProject)
	if err != nil {
		t.Fatalf("project token of %s: %v", acmeProject, err)
	}
	return project
}

// acmeToken is the claim token of key's role under acmeProject.
func acmeToken(t *testing.T, key string, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.NewToken(acmeProjectToken(t), key, role)
	if err != nil {
		t.Fatalf("the %s token of %s: %v", role, key, err)
	}
	return token
}

// approvedGate registers root's design gate with a person's approval on its document's current
// version, so the gate stands open and has opened (record.TreeGate.EverOpened).
func approvedGate(t *testing.T, pool *pgxpool.Pool, root string) {
	t.Helper()
	seedGate(t, pool, record.DesignGate{Issue: root, ArtifactID: "spec-" + root, LatestVersion: 1, ApprovedVersion: new(1)})
}

// openChild writes what Dispatch says of a child of parent that the daemon has never recorded:
// filed in backlog and not released, which is work of the parent's still to happen
// (record.ChildOpen).
func openChild(t *testing.T, pool *pgxpool.Pool, key, parent string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		reading := record.DispatchReading{Key: key, Project: acmeProject, Seq: 1, Status: record.Carry("backlog"),
			Parent: record.Carry(parent), Blockers: record.Carry([]string(nil))}
		if err := record.NewStore().PutDispatchIssue(context.Background(), tx, reading); err != nil {
			t.Fatalf("seed the mirror of %s: %v", key, err)
		}
	})
}

// prioritized is the daemon's own store with each issue's own Dispatch priority set as of names it
// on every record the store reads of a project's live issues (record.Store.LiveIssues, the read the
// admission pass and the line take their records from), and none where of names none. The
// fixtures of this file write no priority, so a row whose rule reads one hands its pass the
// records with the priorities it names here, as the daemon's store reads them back from Dispatch's
// level (record.Issue.Priority).
type prioritized struct {
	record.Store
	of map[string]record.Priority
}

func (s prioritized) LiveIssues(ctx context.Context, tx pgx.Tx, project string) ([]record.Issue, error) {
	issues, err := s.Store.LiveIssues(ctx, tx, project)
	for i := range issues {
		issues[i].Priority = s.of[issues[i].Key]
	}
	return issues, err
}

func (s prioritized) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	issue, err := s.Store.Issue(ctx, tx, key)
	if issue != nil {
		issue.Priority = s.of[key]
	}
	return issue, err
}

// prioritizedAdmission is ruledAdmission over a store that reads each issue's priority as
// priorities names it (prioritized).
func prioritizedAdmission(t *testing.T, cap int, rule record.SlotRule, priorities map[string]record.Priority) *Admission {
	t.Helper()
	admission := ruledAdmission(t, cap, rule, silent())
	admission.store = prioritized{Store: admission.store, of: priorities}
	return admission
}

// slotWord says whether key holds one of the cap's slots.
func slotWord(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	if holdsSlot(t, pool, key) {
		return key + " holds a slot"
	}
	return key + " holds no slot"
}

// phaseWord is the phase key's record stands in.
func phaseWord(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	return key + " stands in " + string(issue(t, pool, key).Phase)
}

// openedWord is which of keys have a tree standing open.
func openedWord(t *testing.T, pool *pgxpool.Pool, keys ...string) string {
	t.Helper()
	var open []string
	for _, key := range keys {
		if treeOpenForProject(t, pool, acmeProject, key) {
			open = append(open, key)
		}
	}
	return "the trees open of [" + strings.Join(keys, " ") + "] are [" + strings.Join(open, " ") + "]"
}

// lineKeys is the key of each member of line, in its order.
func lineKeys(line []record.LineEntry) []string {
	keys := make([]string, len(line))
	for i, entry := range line {
		keys[i] = entry.Issue.Key
	}
	return keys
}
