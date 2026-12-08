package admit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// acmeProject is the Dispatch project the tests of this package that record their issues under a
// project of their own record them under.
const acmeProject = "ACME"

// slotRuleReader is one row of TestEveryReaderOfTheSlotRuleTakesTheRule: one reader of the slot
// rule, the choice of the rule it reads, and the outcome that choice decides.
type slotRuleReader struct {
	// reader names the reader and, where it reads more than one, the choice this row is about.
	reader string
	// changes is the fields of record.SlotRule that rule moves off record.MainRule, by name, which
	// TestTheChoicesOfARuleAreTheReadersRows reads.
	changes []string
	// rule is record.MainRule with this row's choice changed and nothing else.
	rule record.SlotRule
	// outcome seeds one store of its own, runs the admission pass under the rule it is handed
	// through the daemon's own chain of handlers (Handlers), and reads back what the row's choice
	// decides, as a sentence.
	outcome func(t *testing.T, rule record.SlotRule) string
	// main and changed are the sentences outcome gives under record.MainRule and under rule.
	main, changed string
	// why is what the choice decides, which a failure names.
	why string
}

// Every reader of the slot rule reads the rule its pass was built with, and none reads the
// daemon's own in its place. The table holds one row for each reader: each row seeds a store
// through this package's fixtures, runs one admission pass through intake.ApplyFact with the
// daemon's own chain of handlers (Handlers) — once under record.MainRule and once under a rule
// that changes that row's choice alone, given to the engine (workflow.Config.SlotRule), whose rule
// the admission pass reads — and reads back the outcome the choice decides: a slot held or given
// back, a start written or owed, a place in the line, a start the cap lets through, a phase moved
// or kept. A reader that read the daemon's rule in place of its pass's would give the main
// outcome under both rules, and its row fails.
//
// The choice of which phases keep a slot is read once for each phase of phase.All, taken as data,
// each row under a rule that flips the phase's membership in KeepsSlotIn alone. Its outcome is
// whether the seeded issue keeps its slot (KeepsSlotAt), provided it is in the workflow
// (record.InWorkflow). The three phases past the review start with a live approval binding so
// the list decides whether the issue keeps its slot; a done issue is out of the workflow either way.
func TestEveryReaderOfTheSlotRuleTakesTheRule(t *testing.T) {
	t.Parallel()
	for _, row := range slotRuleReaders() {
		t.Run(row.reader, func(t *testing.T) {
			for _, run := range []struct {
				rule record.SlotRule
				want string
			}{{record.MainRule, row.main}, {row.rule, row.changed}} {
				t.Run(run.rule.Name, func(t *testing.T) {
					if got := row.outcome(t, run.rule); got != run.want {
						t.Fatalf("under the rule %q: %s\nwant %s\n(%s)", run.rule.Name, got, run.want, row.why)
					}
				})
			}
		})
	}
}

// Each choice of a slot rule has a reader whose outcome it moves: for every field of
// record.SlotRule but its name and its commit, some row of the table above changes that field and
// gives another outcome under its rule than under the
// same rule with that field set back to the daemon's own. So a choice added to the rule later fails
// here until a row reads it, and a row whose reader ignores its choice moves nothing and covers
// nothing.
//
// Each row names the fields its rule changes, as data, and the names are held to the rule itself:
// a row's rule differs from record.MainRule in exactly the fields it names.
func TestTheChoicesOfARuleAreTheReadersRows(t *testing.T) {
	t.Parallel()
	rows := slotRuleReaders()
	for _, row := range rows {
		named := slices.Sorted(slices.Values(row.changes))
		if moved := choicesMoved(row.rule); !slices.Equal(moved, named) {
			t.Errorf("the row %q names the choices %v, and its rule %q moves %v off record.MainRule", row.reader, named, row.rule.Name, moved)
		}
	}
	for _, choice := range slotRuleChoices() {
		moved := false
		for _, row := range rows {
			if !slices.Contains(row.changes, choice) {
				continue
			}
			without := withMainChoice(row.rule, choice)
			var under, back string
			t.Run(row.reader+"/"+row.rule.Name, func(t *testing.T) { under = row.outcome(t, row.rule) })
			t.Run(row.reader+"/"+without.Name, func(t *testing.T) { back = row.outcome(t, without) })
			if under != "" && under != back {
				moved = true
				break
			}
		}
		if !moved {
			t.Errorf("record.SlotRule.%s is a choice no row of TestEveryReaderOfTheSlotRuleTakesTheRule moves the outcome of: "+
				"each row that changes it gives the same outcome with it set back to record.MainRule's, so no reader takes it", choice)
		}
	}
}

// slotRuleChoices is every field of record.SlotRule that is a choice of the rule, by name: each
// field but the rule's name, in the order the type declares them.
func slotRuleChoices() []string {
	var choices []string
	for field := range reflect.TypeFor[record.SlotRule]().Fields() {
		if field.Name != "Name" {
			choices = append(choices, field.Name)
		}
	}
	return choices
}

// choicesMoved is the choices of rule that differ from record.MainRule's, sorted by name.
func choicesMoved(rule record.SlotRule) []string {
	value, daemon := reflect.ValueOf(rule), reflect.ValueOf(record.MainRule)
	var moved []string
	for _, choice := range slotRuleChoices() {
		if !reflect.DeepEqual(value.FieldByName(choice).Interface(), daemon.FieldByName(choice).Interface()) {
			moved = append(moved, choice)
		}
	}
	slices.Sort(moved)
	return moved
}

// withMainChoice is rule with its choice set back to record.MainRule's, under a name of its own.
func withMainChoice(rule record.SlotRule, choice string) record.SlotRule {
	value := reflect.ValueOf(&rule).Elem()
	value.FieldByName(choice).Set(reflect.ValueOf(record.MainRule).FieldByName(choice))
	rule.Name += ", " + choice + " as main's"
	return rule
}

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

// statusIn is the Dispatch status an issue standing in stands shows, as the rows of
// phases_up_to_review_test.go give it.
func statusIn(stands phase.Phase) string {
	switch stands {
	case phase.Testing, phase.Verifying:
		return "testing"
	case phase.Reviewing, phase.Accepting:
		return "needs_review"
	case phase.Retro, phase.Merging:
		return "retro"
	case phase.Done:
		return "done"
	default:
		return "in_progress"
	}
}

// slotRuleReaders is the table of the readers of the slot rule, one row for each.
//
// "Holds no slot where it stands" is the rule's complement over the working phases
// (record.SlotRule.InSlotlessPhase), and its two readers are rows here: under main every phase
// past the review keeps a slot by the phase alone, so a phase the rule leaves out of its list is
// what such a row flips.
//
// The readers of that complement and the workflow questions next to them are:
//
//   - admit's readSlotHolders reaches an issue that needs no slot where it stands because such
//     an issue holds no row to be found by. An issue that needs a slot is reached through its
//     row or waits in the line for one. The per-phase rows flip what it reaches. No row of its own.
//   - projection's atWorkInSlotlessPhase (why.go) finds the issue at work that `admission.active`
//     does not name because it needs no slot, and serves it no answer. No row of its own.
//   - classify.MergeComesNext reads "the merge is the next step on the task's own line": the line
//     of the issue's plan says it, whatever slot the issue holds. No row.
//   - The workflow starts a held retro when no hold on the parent's acceptance remains
//     (workflow.StartHeldRetro). Under main the hold keeps no slot (KeepsSlotAt); when the hold
//     ends the retro takes its row back by its permit (record.Continues).
//     TestAHoldBeforeTheRetroTakesASlotOnlyWhereTheRetroMayStart covers those two passes.
//
// The return of a re-admitted tree's members adds or changes readers beside the rule that read
// none of its choices, so none of them is a row:
//
//   - record.Waiting's hold of the members of a tree whose root waits for the promotion that opens
//     it (record.AwaitsPromotion, read once for the line and its starting part's holds), and
//     of a root whose label a person took off while its members are still owed
//     (record.Issue.MembersOwed): the root's design gate, its tree's lifecycle and the mark decide
//     it, and the slot row it reads says only whether the root was promoted already, whichever
//     phases a rule keeps a slot in. No row.
//   - record.HeldReasonOf's tree_closed word for those members (reopensAtPromotion) reads the same
//     gate and lifecycle with no slot term. No row.
//   - blockers.waitsOf and the stalled-tree measure (lineHolds.waitsByDesign) read the queued-root
//     rule over the root's tree lifecycle beside its gate (record.QueuedRoot): which roots wait for
//     their tree to be opened, not which phases keep a slot. No row.
//   - admit's releaseTreeSlots frees every row of a re-admitted root's tree and clears each mark
//     of a release for a wait: the rows releaseSlots frees for a tree that lingers under every
//     rule, since record.LineFacts.NeedsSlot answers false under a root that lingers whatever
//     phases the rule keeps a slot in. No row.
//   - admit's returnMembersOfRunningTrees and promotedByEarlierRelease read the mark, the tree's
//     lifecycle and gate (record.MembersReturnOwed), a slot row, the mark of a release for a wait
//     and whether the root stands past admitted, which every phase past admitted answers alike
//     under every rule; the earlier release it names ran the daemon's own. No row.
//
// The order of the line (record.SlotRule.Order) is read by record.Waiting's sort of the returned
// part: oldest first under the daemon's own, and by the board's rank under LineReturnedByRank. A
// row. The band by priority is no choice of the rule: the line bands every entry by the priority
// that places it.
//
// No priority level is a choice of the rule: the ceiling counts every holder alike, and no level
// starts a run outside it (dispatch://INFRA-8575). The intake's decode, admit's record of each
// observation and the engine's write of a fact carry the priority to the record and read no rule.
// No row.
func slotRuleReaders() []slotRuleReader {
	var rows []slotRuleReader
	for _, stands := range phase.All {
		rule := flippingSlotIn(stands)
		const key = "ACME-10"
		seed := slotPhaseIssue(key, stands)
		keeps := func(rule record.SlotRule) string {
			if rule.KeepsSlotAt(seed, stands) && record.InWorkflow(seed) {
				return key + " holds a slot"
			}
			return key + " holds no slot"
		}
		rows = append(rows, slotRuleReader{
			reader:  "record.SlotRule.KeepsSlotAt through record.SlotRule.KeepsSlot: " + string(stands),
			changes: []string{"KeepsSlotIn"},
			rule:    rule,
			outcome: func(t *testing.T, rule record.SlotRule) string {
				t.Helper()
				pool := migratedPool(t)
				var waiting func(*record.Issue)
				if stands == phase.AwaitingChildren {
					// The phase's shape check holds its held start beside it, and an open child
					// keeps the parent waiting through the pass, which would otherwise take it back.
					waiting = func(issue *record.Issue) {
						issue.ChildrenWait = &record.ChildrenWait{Start: phase.Implementing, Task: "Implement " + key + ".",
							Reason: "a child is open", Since: fixedNow.Add(-time.Hour)}
					}
					openChild(t, pool, "ACME-11", key)
				}
				acmeRoot(t, pool, key, stands, statusIn(stands), "a", nil, waiting)
				bindReaderSlot(t, pool, seed)
				takeSlot(t, pool, key)
				tickThrough(t, pool, ruledAdmission(t, 2, rule, silent()), "the pass")
				return slotWord(t, pool, key)
			},
			main: keeps(record.MainRule), changed: keeps(rule),
			why: "a started issue keeps its slot where the rule lets it",
		})
	}
	rows = append(rows,
		slotRuleReader{
			reader:  "record.NeedsSlot in record.Waiting",
			changes: []string{"KeepsSlotIn"},
			rule:    keepingNoSlotIn(phase.Implementing),
			outcome: func(t *testing.T, rule record.SlotRule) string {
				t.Helper()
				pool := migratedPool(t)
				admission := ruledAdmission(t, 1, rule, silent())
				const holder, returning = "ACME-30", "ACME-31"
				seedSlottedInPhase(t, pool, acmeProject, holder, "a", phase.Admitted, nil)
				// The project's first pass takes its permit cutover over the holder alone. The
				// returning run is recorded after it, so no permit carries it: its owed start is
				// returned work that still waits for first admission, as a member a re-admission
				// left mid-phase does, and the line places it only where its phase keeps a slot.
				tickThrough(t, pool, admission, "the cutover")
				acmeRoot(t, pool, returning, phase.Implementing, "in_progress", "b", nil, nil)
				oweMemberStart(t, pool, returning, returning, phase.Implementing)
				tickThrough(t, pool, admission, "the pass")
				line, _, _ := lineUnder(t, pool, rule)
				return lineWord(line)
			},
			main:    "the line is [ACME-31]",
			changed: "the line is []",
			why:     "the line offers a returning issue a slot only where its phase keeps one",
		},
		slotRuleReader{
			reader:  "blockers.waitsOf: the link wait",
			changes: []string{"LinkWaitGivesBack"},
			rule:    ruleWith("main with a link wait that keeps the slot", func(rule *record.SlotRule) { rule.LinkWaitGivesBack = false }),
			outcome: func(t *testing.T, rule record.SlotRule) string {
				t.Helper()
				pool := migratedPool(t)
				const waiter, blocker = "ACME-70", "ACME-71"
				acmeRoot(t, pool, waiter, phase.Implementing, "in_progress", "a", []string{blocker}, nil)
				takeSlot(t, pool, waiter)
				seedMirrorIn(t, pool, acmeProject, blocker, "in_progress")
				tickThrough(t, pool, ruledAdmission(t, 2, rule, silent()), "the pass")
				return slotWord(t, pool, waiter) + "; " + markWord(t, pool, waiter)
			},
			main:    "ACME-70 holds no slot; ACME-70 carries the mark of a release for a wait",
			changed: "ACME-70 holds a slot; ACME-70 carries no mark of a release for a wait",
			why:     "a started issue that waits on an unfinished blocked_by link gives its slot back for the wait only under a rule whose link wait does",
		},
		slotRuleReader{
			reader:  "record.Waiting's order of the line: returned work by rank",
			changes: []string{"Order"},
			rule:    ruleWith("main with returned work by rank", func(rule *record.SlotRule) { rule.Order = record.LineReturnedByRank }),
			outcome: func(t *testing.T, rule record.SlotRule) string {
				t.Helper()
				pool := migratedPool(t)
				admission := ruledAdmission(t, 1, rule, silent())
				const holder, older, newer = "ACME-110", "ACME-111", "ACME-112"
				seedSlottedInPhase(t, pool, acmeProject, holder, "a", phase.Admitted, nil)
				// Recorded after the project's cutover, the two returned runs carry no permit: each
				// waits at the full ceiling for first admission, in the returned part the rule orders.
				tickThrough(t, pool, admission, "the cutover")
				acmeRoot(t, pool, older, phase.Implementing, "in_progress", "c", nil, nil)
				oweMemberStart(t, pool, older, older, phase.Implementing)
				acmeRoot(t, pool, newer, phase.Implementing, "in_progress", "b", nil, nil)
				oweMemberStart(t, pool, newer, newer, phase.Implementing)
				tickThrough(t, pool, admission, "the pass")
				line, _, _ := lineUnder(t, pool, rule)
				return lineWord(line)
			},
			main:    "the line is [ACME-111 ACME-112]",
			changed: "the line is [ACME-112 ACME-111]",
			why:     "the issues whose work came back stand oldest first, or by rank under a rule that orders them so",
		},
	)
	return append(rows, signalRuleReaders()...)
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
		Steps: config.DesignGate("").Steps(), Clock: func() time.Time { return fixedNow }, SlotRule: rule}, log)
	admission := New(record.NewStore(), engine, cap, acmeProject, log)
	admission.now = func() time.Time { return fixedNow }
	return admission
}

// applyThrough seeds the decision for the current line, then runs one pass through the daemon's
// mirror, workflow and admission handlers. No separate rank-reader pass runs.
func applyThrough(t *testing.T, pool *pgxpool.Pool, admission *Admission, source, id string, fact intake.Fact) {
	t.Helper()
	seedFixtureRank(t, pool, admission)
	result, err := intake.ApplyFact(context.Background(), pool, source, id, fact,
		Handlers(record.NewStore(), acmeProject, admission.engine, admission)...)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply %s = %+v, %v", id, result.Refusal, err)
	}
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

// slotPhaseIssue gives the phase rows the part of acmeRoot's seed the slot predicate reads.
// Past-review phases have a live binding so a change to the list, not the lack of an approval,
// decides whether the issue keeps its slot.
func slotPhaseIssue(key string, stands phase.Phase) record.Issue {
	seed := record.Issue{Key: key, Tree: key, Generation: 1, Phase: stands, Status: statusIn(stands)}
	if record.PastReviewSlotPhase(stands) {
		seed.SlotBinding = &record.SlotBinding{Tree: key, Generation: seed.Generation, Task: "default",
			PullRequest: 42, ReviewEntry: 1, Head: "approved-head", ApprovedAt: keptAdmittedAt}
	}
	return seed
}

// bindReaderSlot records the seeded approval, where the issue has one, through the same store
// method that writes the binding at review approval. It does not owe a new slot.
func bindReaderSlot(t *testing.T, pool *pgxpool.Pool, seed record.Issue) {
	t.Helper()
	if seed.SlotBinding == nil {
		return
	}
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().BindSlot(t.Context(), tx, seed.Key, *seed.SlotBinding); err != nil {
			t.Fatalf("bind the approved slot of %s: %v", seed.Key, err)
		}
	})
}

// acmeQueuedRoot records key as a root handed to Legion that has never run, waiting at todo for
// its tree to be opened, with its mirror row.
func acmeQueuedRoot(t *testing.T, pool *pgxpool.Pool, key, rank string) {
	t.Helper()
	seedWaitingForProject(t, pool, acmeProject, key, rank)
	seedMirrorIn(t, pool, acmeProject, key, "todo")
}

// acmeChild records key as a member of root's running tree, filed under root, standing in stands
// with the Dispatch status status and the board's rank rank, with its mirror row. It writes no
// slot, as acmeRoot writes none.
func acmeChild(t *testing.T, pool *pgxpool.Pool, key, root string, stands phase.Phase, status, rank string) {
	t.Helper()
	parent := root
	putIssue(t, pool, record.Issue{Key: key, Tree: root, Parent: &parent, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: acmeProject, Title: key, Phase: stands, Generation: 1, Status: status,
		DispatchStatus: status, Rank: rank, LastDispatchSeq: 1})
	seedMirrorIn(t, pool, acmeProject, key, status)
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

// signOffOf is the sign-off of key's own architect, as the route writes it: its claim, the
// generation these fixtures seed (1) and the run of the step the issue stands in, which is the
// zero entry for a root no step record of this fixture holds. The workflow judges all three again
// under the fact lock (intake.ArchitectRequest), so a sign-off that named none of them would be
// refused as one of an architect outside the tree.
func signOffOf(t *testing.T, key string) intake.SignOff {
	t.Helper()
	return intake.SignOff{Issue: key, By: acmeToken(t, key, claim.RoleArchitect), Generation: 1}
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

// releaseForWaitAt takes key's slot back for a wait at the moment at, which the mark carries, as
// the pass's release for a wait does: the row goes and the mark that says why is written with it
// (record.Store.ReleaseSlotForWait). readmitted_members_test.go's releaseForWait is this at the
// pass's own clock.
func releaseForWaitAt(t *testing.T, pool *pgxpool.Pool, key string, at time.Time) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().ReleaseSlotForWait(context.Background(), tx, key, at); err != nil {
			t.Fatalf("release the slot of %s for a wait: %v", key, err)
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

// lineUnder is the waiting line of acmeProject as a pass under rule judges it, read after the pass
// from the stored state as the pass reads it — the live records, the line facts with rule on them
// (record.LineFacts.Rule), and blockers.JudgeLine over this project's own slots — with the rows it
// leaves behind, each with its word, and the facts with every judgement filled.
func lineUnder(t *testing.T, pool *pgxpool.Pool, rule record.SlotRule) ([]record.LineEntry, []record.HeldIssue, record.LineFacts) {
	t.Helper()
	records := record.NewStore()
	var line []record.LineEntry
	var held []record.HeldIssue
	var facts record.LineFacts
	inTx(t, pool, func(tx pgx.Tx) {
		ctx := context.Background()
		issues, err := records.LiveIssues(ctx, tx, acmeProject)
		if err != nil {
			t.Fatalf("list the live issues: %v", err)
		}
		slots, err := records.Slots(ctx, tx)
		if err != nil {
			t.Fatalf("list the slots: %v", err)
		}
		if facts, err = record.ReadLineFactsUnder(ctx, tx, records, acmeProject, issues, config.DesignGate("").Steps(), rule); err != nil {
			t.Fatalf("read the line facts: %v", err)
		}
		if _, facts, line, held, err = blockers.JudgeLine(ctx, tx, records, acmeProject, issues, record.OwnSlots(issues, slots), facts, nil, fixedNow); err != nil {
			t.Fatalf("judge the waiting line: %v", err)
		}
	})
	return line, held, facts
}

// slotWord says whether key holds one of the cap's slots.
func slotWord(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	if holdsSlot(t, pool, key) {
		return key + " holds a slot"
	}
	return key + " holds no slot"
}

// markWord says whether key carries the mark of a release for a wait (record.Issue.ReleasedForWaitAt).
func markWord(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	if issue(t, pool, key).ReleasedForWaitAt != nil {
		return key + " carries the mark of a release for a wait"
	}
	return key + " carries no mark of a release for a wait"
}

// phaseWord is the phase key's record stands in.
func phaseWord(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	return key + " stands in " + string(issue(t, pool, key).Phase)
}

// treeWord says whether key's tree stands open.
func treeWord(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	if treeOpenForProject(t, pool, acmeProject, key) {
		return "the tree of " + key + " is open"
	}
	return "the tree of " + key + " is not open"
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

// lineWord is the keys of a waiting line, in its order.
func lineWord(line []record.LineEntry) string {
	return "the line is [" + strings.Join(lineKeys(line), " ") + "]"
}

// lineKeys is the key of each member of line, in its order.
func lineKeys(line []record.LineEntry) []string {
	keys := make([]string, len(line))
	for i, entry := range line {
		keys[i] = entry.Issue.Key
	}
	return keys
}

// heldWord is the word the rows a judgement left behind give key: the first row of key, as the
// held list keeps it (record.HeldList).
func heldWord(held []record.HeldIssue, key string) string {
	for _, row := range held {
		if row.Issue == key {
			return key + " is held as " + string(row.Reason)
		}
	}
	return key + " is held by no word"
}

// startsWord is the supervise starts key holds, each with the role it starts, whether it carries a
// task, whether it waits for a slot and whether a lane may run it now.
func startsWord(key string, starts []midPhaseStart) string {
	if len(starts) == 0 {
		return key + " has no start"
	}
	described := make([]string, 0, len(starts))
	for _, start := range starts {
		task, slot, lane := "no task", "waits for no slot", "a lane may run"
		if start.task != "" {
			task = "a task"
		}
		if start.needsSlot {
			slot = "waits for a slot"
		}
		if !start.claimable {
			lane = "no lane may run"
		}
		described = append(described, fmt.Sprintf("a start of the %s carrying %s, which %s and %s", start.role, task, slot, lane))
	}
	return key + " has " + strings.Join(described, "; ")
}

// owedWord says whether the project owes key a start that waits for a slot
// (record.Store.OwedStarts, the read the line's returned part is built from).
func owedWord(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	var owes bool
	inTx(t, pool, func(tx pgx.Tx) {
		owed, err := record.NewStore().OwedStarts(context.Background(), tx, acmeProject)
		if err != nil {
			t.Fatalf("list the starts %s owes: %v", acmeProject, err)
		}
		owes = slices.ContainsFunc(owed, func(start record.OwedStart) bool { return start.Issue == key })
	})
	if owes {
		return "the project owes " + key + " a start that waits for a slot"
	}
	return "the project owes " + key + " no start that waits for a slot"
}

// stalledWord is the roots the tree-stalled notices name.
func stalledWord(roots []string) string {
	if len(roots) == 0 {
		return "the controller is told of no stopped tree"
	}
	return "the controller is told that [" + strings.Join(roots, " ") + "] stopped"
}

// whyWord is the answer of `why` the state, read under rule, serves key (projection.Project).
func whyWord(t *testing.T, pool *pgxpool.Pool, rule record.SlotRule, key string) string {
	t.Helper()
	var state string
	inTx(t, pool, func(tx pgx.Tx) {
		projected, err := projection.Project(context.Background(), projection.Inputs{Tx: tx, Store: record.NewStore(),
			Project: acmeProject, Steps: config.DesignGate("").Steps(), Now: fixedNow, SlotRule: rule})
		if err != nil {
			t.Fatalf("project the state: %v", err)
		}
		if why := projected.Issues[key].Why; why != nil {
			state = string(why.State)
		}
	})
	if state == "" {
		return key + " is served no why"
	}
	return key + " is served why " + state
}
