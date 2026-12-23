package admit

import (
	"bytes"
	"context"
	"encoding/json"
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
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const acmeProject = "ACME"

type slotRuleReader struct {
	reader        string
	changes       []string
	rule          record.SlotRule
	outcome       func(t *testing.T, rule record.SlotRule) string
	main, changed string
	why           string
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
// each row under a rule that flips the membership in KeepsSlotIn of the phase the seeded issue
// stands at (record.StandsAt) alone: the phase itself, and for held the phase its hold is from,
// implementing, a hold whose origin the record knows. Its outcome is whether the seeded issue keeps
// its slot (KeepsSlotAt), provided it is in the workflow (record.InWorkflow). The three phases past
// the review start with a live approval binding so the list decides whether the issue keeps its
// slot; a done issue is out of the workflow either way. The entry held of the list, read where an
// issue stands at held itself, a hold of no known origin that only the step-run upgrade leaves, is
// read on the upgrade's own data by workflow's
// TestALegacyHoldOfNoKnownOriginKeepsTheHeldRuleThroughTheStepRunUpgrade.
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

func slotRuleChoices() []string {
	var choices []string
	for field := range reflect.TypeFor[record.SlotRule]().Fields() {
		if field.Name != "Name" {
			choices = append(choices, field.Name)
		}
	}
	return choices
}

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

func withMainChoice(rule record.SlotRule, choice string) record.SlotRule {
	value := reflect.ValueOf(&rule).Elem()
	value.FieldByName(choice).Set(reflect.ValueOf(record.MainRule).FieldByName(choice))
	rule.Name += ", " + choice + " as main's"
	return rule
}

func ruleWith(name string, change func(*record.SlotRule)) record.SlotRule {
	rule := record.MainRule
	rule.Name = name
	rule.KeepsSlotIn = slices.Clone(record.MainRule.KeepsSlotIn)
	change(&rule)
	return rule
}

func keepingSlotIn(stands phase.Phase) record.SlotRule {
	return ruleWith("main with a slot in "+string(stands), func(rule *record.SlotRule) {
		rule.KeepsSlotIn = append(rule.KeepsSlotIn, stands)
	})
}

func keepingNoSlotIn(stands phase.Phase) record.SlotRule {
	return ruleWith("main with no slot in "+string(stands), func(rule *record.SlotRule) {
		rule.KeepsSlotIn = slices.DeleteFunc(rule.KeepsSlotIn, func(kept phase.Phase) bool { return kept == stands })
	})
}

func keepingByPhaseAlone() record.SlotRule {
	return ruleWith("main with a slot past the review by phase alone", func(rule *record.SlotRule) {
		rule.BindsPastReview = false
	})
}

func flippingSlotIn(stands phase.Phase) record.SlotRule {
	if slices.Contains(record.MainRule.KeepsSlotIn, stands) {
		return keepingNoSlotIn(stands)
	}
	return keepingSlotIn(stands)
}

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

func slotRuleReaders() []slotRuleReader {
	var rows []slotRuleReader
	for _, stands := range phase.All {
		effective := stands
		if stands == phase.Held {
			effective = phase.Implementing
		}
		rule := flippingSlotIn(effective)
		const key = "ACME-10"
		seed := slotPhaseIssue(key, stands)
		keeps := func(rule record.SlotRule) string {
			if rule.KeepsSlotAt(seed, effective) && record.InWorkflow(seed) {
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
				if stands == phase.Step {
					runAtCheckerStep(t, pool, key, 1)
				}
				if stands == phase.Held {
					waiting = func(issue *record.Issue) {
						issue.Hold = &record.Hold{From: effective}
					}
				}
				if stands == phase.AwaitingChildren {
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
			why: "a started issue keeps its slot where the rule lets it, with a live binding in the phases that require one",
		})
	}
	rows = append(rows,
		slotRuleReader{
			reader:  "record.NeedsSlot in releaseSlots: the mark of a release for a wait",
			changes: []string{"BindsPastReview"},
			rule:    keepingByPhaseAlone(),
			outcome: func(t *testing.T, rule record.SlotRule) string {
				t.Helper()
				pool := migratedPool(t)
				const holder, marked = "ACME-20", "ACME-21"
				acmeRoot(t, pool, holder, phase.Implementing, "in_progress", "a", nil, nil)
				takeSlot(t, pool, holder)
				acmeRoot(t, pool, marked, phase.Accepting, "needs_review", "b", nil, nil)
				takeSlot(t, pool, marked)
				releaseForWaitAt(t, pool, marked, fixedNow.Add(-time.Hour))
				tickThrough(t, pool, ruledAdmission(t, 1, rule, silent()), "the pass")
				return slotWord(t, pool, marked) + "; " + markWord(t, pool, marked)
			},
			main:    "ACME-21 holds no slot; ACME-21 carries no mark of a release for a wait",
			changed: "ACME-21 holds no slot; ACME-21 carries the mark of a release for a wait",
			why: "an unbound issue in accepting loses its release mark under main because it needs no slot; " +
				"when its phase alone keeps a slot, the mark keeps its place in the line while the cap is full",
		},
		slotRuleReader{
			reader:  "record.NeedsSlot in record.Waiting",
			changes: []string{"KeepsSlotIn"},
			rule:    keepingNoSlotIn(phase.Implementing),
			outcome: func(t *testing.T, rule record.SlotRule) string {
				t.Helper()
				pool := migratedPool(t)
				const holder, returning = "ACME-30", "ACME-31"
				seedSlottedInPhase(t, pool, acmeProject, holder, "a", phase.Admitted, nil)
				acmeRoot(t, pool, returning, phase.Implementing, "in_progress", "b", nil, nil)
				oweMemberStart(t, pool, returning, returning, phase.Implementing)
				tickThrough(t, pool, ruledAdmission(t, 1, rule, silent()), "the pass")
				line, _, _ := lineUnder(t, pool, rule)
				return lineWord(line)
			},
			main:    "the line is [ACME-31]",
			changed: "the line is []",
			why:     "the line offers a returning issue a slot only where its phase keeps one",
		},
		slotRuleReader{
			reader:  "record.HeldReasonOf",
			changes: []string{"BindsPastReview"},
			rule:    keepingByPhaseAlone(),
			outcome: func(t *testing.T, rule record.SlotRule) string {
				t.Helper()
				pool := migratedPool(t)
				const key = "ACME-40"
				acmeRoot(t, pool, key, phase.Accepting, "needs_review", "a", nil, nil)
				approvedGate(t, pool, key)
				tickThrough(t, pool, ruledAdmission(t, 1, rule, silent()), "the pass")
				_, held, _ := lineUnder(t, pool, rule)
				return heldWord(held, key)
			},
			main:    "ACME-40 is held as at_work",
			changed: "ACME-40 is held as unclassified",
			why:     "an unbound issue in accepting is at work under main, or unclassified if its phase keeps a slot it does not hold",
		},
		slotRuleReader{
			reader:  "record.HeldReasonOf: the word of a stopped task",
			changes: []string{"BindsPastReview"},
			rule:    keepingByPhaseAlone(),
			outcome: func(t *testing.T, rule record.SlotRule) string {
				t.Helper()
				pool := migratedPool(t)
				const key = "ACME-45"
				acmeRoot(t, pool, key, phase.Held, "needs_review", "a", nil, func(root *record.Issue) {
					root.Hold = &record.Hold{From: phase.Accepting, Reason: record.HoldTaskStopped}
				})
				approvedGate(t, pool, key)
				tickThrough(t, pool, ruledAdmission(t, 1, rule, silent()), "the pass")
				_, held, _ := lineUnder(t, pool, rule)
				return heldWord(held, key)
			},
			main:    "ACME-45 is held as task_stopped",
			changed: "ACME-45 is held as unclassified",
			why: "an unbound issue stopped in accepting reads task_stopped under main; when accepting keeps a slot by phase alone, " +
				"an issue with no slot there is unclassified",
		},
		slotRuleReader{
			reader:  "admit's slotFor",
			changes: []string{"BindsPastReview"},
			rule:    keepingByPhaseAlone(),
			outcome: func(t *testing.T, rule record.SlotRule) string {
				t.Helper()
				pool := migratedPool(t)
				const holder, carried = "ACME-50", "ACME-51"
				seedSlottedInPhase(t, pool, acmeProject, holder, "a", phase.Admitted, nil)
				carriedRootForProject(t, pool, acmeProject, carried, phase.Accepting, "b")
				tickThrough(t, pool, ruledAdmission(t, 2, rule, silent()), "the pass")
				return slotWord(t, pool, carried) + "; " + treeWord(t, pool, carried)
			},
			main:    "ACME-51 holds no slot; the tree of ACME-51 is open",
			changed: "ACME-51 holds a slot; the tree of ACME-51 is open",
			why:     "a promotion opens an unbound carried root in accepting without a slot under main, or with a slot if accepting alone keeps one",
		},
		slotRuleReader{
			reader:  "workflow's startOrOwe mark and the SQL that reads it (outboxInOrder, OwedStarts)",
			changes: []string{"BindsPastReview"},
			rule:    keepingByPhaseAlone(),
			outcome: func(t *testing.T, rule record.SlotRule) string {
				t.Helper()
				pool := migratedPool(t)
				const holder, accepted = "ACME-60", "ACME-61"
				seedSlottedInPhase(t, pool, acmeProject, holder, "a", phase.Admitted, nil)
				acmeRoot(t, pool, accepted, phase.Accepting, "needs_review", "b", nil, nil)
				approvedGate(t, pool, accepted)
				applyThrough(t, pool, ruledAdmission(t, 1, rule, silent()), "api", "sign-off", signOffOf(t, pool, accepted))
				return phaseWord(t, pool, accepted) + "; " + startsWord(accepted, startsOfForProject(t, pool, acmeProject, accepted)) + "; " +
					owedWord(t, pool, accepted)
			},
			main: "ACME-61 stands in retro; ACME-61 has a start of the implementer carrying a task, which waits for no slot " +
				"and a lane may run; the project owes ACME-61 no start that waits for a slot",
			changed: "ACME-61 stands in retro; ACME-61 has a start of the implementer carrying a task, which waits for a slot " +
				"and no lane may run; the project owes ACME-61 a start that waits for a slot",
			why: "the unbound retro start waits for no slot under main; when retro keeps a slot by phase alone, the start carries " +
				"the mark that holds it unclaimable (outboxInOrder) and puts it in the line (OwedStarts)",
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
			reader:  "blockers.waitsOf: a link wait after the review",
			changes: []string{"BindsPastReview"},
			rule:    keepingByPhaseAlone(),
			outcome: func(t *testing.T, rule record.SlotRule) string {
				t.Helper()
				pool := migratedPool(t)
				const waiter, blocker = "ACME-72", "ACME-73"
				acmeRoot(t, pool, waiter, phase.Accepting, "needs_review", "a", []string{blocker}, nil)
				bindReaderSlot(t, pool, slotPhaseIssue(waiter, phase.Accepting))
				takeSlot(t, pool, waiter)
				seedMirrorIn(t, pool, acmeProject, blocker, "in_progress")
				tickThrough(t, pool, ruledAdmission(t, 2, rule, silent()), "the pass")
				return slotWord(t, pool, waiter) + "; " + markWord(t, pool, waiter)
			},
			main:    "ACME-72 holds a slot; ACME-72 carries no mark of a release for a wait",
			changed: "ACME-72 holds no slot; ACME-72 carries the mark of a release for a wait",
			why: "a bound issue in accepting keeps its slot despite an unfinished blocked_by link under main; " +
				"when accepting keeps a slot by phase alone, the link wait gives it back",
		},
		slotRuleReader{
			reader:  "workflow and admission: a review approval restores a released slot",
			changes: []string{"BindsPastReview"},
			rule:    keepingByPhaseAlone(),
			outcome: func(t *testing.T, rule record.SlotRule) string {
				t.Helper()
				pool := migratedPool(t)
				const reviewed, holder = "ACME-77", "ACME-78"
				acmeRoot(t, pool, reviewed, phase.Reviewing, "needs_review", "a", nil, nil)
				approvedGate(t, pool, reviewed)
				pwPullRequest(t, pool, reviewed, record.PullRequestOpen)
				seedStandingEntry(t, pool, record.PhaseRow{Issue: reviewed, Role: claim.RoleReviewer, Claim: "reviewer",
					Summary: pwReviewSummary, HandoffCommit: "head-42", HandoffRecord: "review-1", HandoffVersion: 1,
					CompletedAt: fixedNow.Add(-time.Hour)}, 1, "", fixedNow.Add(-2*time.Hour))
				takeSlot(t, pool, reviewed)
				releaseForWaitAt(t, pool, reviewed, fixedNow.Add(-time.Minute))
				acmeRoot(t, pool, holder, phase.Implementing, "in_progress", "b", nil, nil)
				takeSlot(t, pool, holder)
				admission := ruledAdmission(t, 1, rule, silent())
				applyThrough(t, pool, admission, "github", "review-approved", pwReview("APPROVED", "the change is right"))
				return fmt.Sprintf("%s; %s; live approval binding: %t", phaseWord(t, pool, reviewed),
					slotWord(t, pool, reviewed), issue(t, pool, reviewed).LiveSlotBinding() != nil)
			},
			main:    "ACME-77 stands in accepting; ACME-77 holds a slot; live approval binding: true",
			changed: "ACME-77 stands in accepting; ACME-77 holds no slot; live approval binding: false",
			why: "the approval of the reviewed head writes a binding under main and restores the slot the issue gave back, " +
				"even at a full cap; without BindsPastReview the same approval writes no binding and restores no slot",
		},
		slotRuleReader{
			reader:  "record.Waiting's order of the line: returned work by rank",
			changes: []string{"Order"},
			rule:    ruleWith("main with returned work by rank", func(rule *record.SlotRule) { rule.Order = record.LineReturnedByRank }),
			outcome: func(t *testing.T, rule record.SlotRule) string {
				t.Helper()
				pool := migratedPool(t)
				const holder, older, newer = "ACME-110", "ACME-111", "ACME-112"
				seedSlottedInPhase(t, pool, acmeProject, holder, "a", phase.Admitted, nil)
				acmeRoot(t, pool, older, phase.Implementing, "in_progress", "c", nil, nil)
				oweMemberStart(t, pool, older, older, phase.Implementing)
				acmeRoot(t, pool, newer, phase.Implementing, "in_progress", "b", nil, nil)
				oweMemberStart(t, pool, newer, newer, phase.Implementing)
				tickThrough(t, pool, ruledAdmission(t, 1, rule, silent()), "the pass")
				line, _, _ := lineUnder(t, pool, rule)
				return lineWord(line)
			},
			main:    "the line is [ACME-111 ACME-112]",
			changed: "the line is [ACME-112 ACME-111]",
			why:     "the issues whose work came back stand oldest first, or by rank under a rule that orders them so",
		},
		slotRuleReader{
			reader:  "admit's capLets in lineCanMove",
			changes: []string{"BindsPastReview"},
			rule:    keepingByPhaseAlone(),
			outcome: func(t *testing.T, rule record.SlotRule) string {
				t.Helper()
				pool := migratedPool(t)
				const awaiting, carried = "ACME-140", "ACME-141"
				registerControllerFor(t, pool, acmeProject)
				acmeRoot(t, pool, awaiting, phase.AwaitingPerson, "in_progress", "a", nil, nil)
				takeSlot(t, pool, awaiting)
				seedClaimForProject(t, claimStore(t, pool), acmeProject, awaiting, awaiting, claim.RoleArchitect, supervise.StateIdle)
				carriedRootForProject(t, pool, acmeProject, carried, phase.Accepting, "b")
				settled := settleMovements(t, pool, awaiting)
				admission := ruledAdmission(t, 1, rule, silent())
				admission.UseStalledTreeNotice(deploymentBound(t, ""))
				admission.now = func() time.Time { return settled.Add(7 * time.Hour) }
				tickThrough(t, pool, admission, "the measure")
				return stalledWord(stalledRoots(t, pool))
			},
			main:    "the controller is told of no stopped tree",
			changed: "the controller is told that [ACME-140] stopped",
			why: "the stall measure asks the cap what promotion asks it: the unbound carried root in accepting opens under a full cap " +
				"when it needs no slot, but when the phase alone keeps a slot the cap holds it and the line stops",
		},
		slotRuleReader{
			reader:  "record.LineFacts.InSlotlessPhase in readSlotHolders",
			changes: []string{"BindsPastReview"},
			rule:    keepingByPhaseAlone(),
			outcome: func(t *testing.T, rule record.SlotRule) string {
				t.Helper()
				pool := migratedPool(t)
				const root, member = "ACME-170", "ACME-171"
				seedTreeAndMemberForProject(t, pool, acmeProject, root, member, phase.Retro, 1, false)
				token := putWorkerClaimForProject(t, pool, acmeProject, root, member, claim.RoleImplementer, 1, supervise.StateSuspended,
					supervise.SuspendedByDaemon)
				seedStandingEntry(t, pool, record.PhaseRow{Issue: member, Role: claim.RoleImplementer, Claim: token},
					seededEntry, seededEntryTask(member), fixedNow)
				tickThrough(t, pool, ruledAdmission(t, 2, rule, silent()), "the pass")
				return startsWord(member, startsOfForProject(t, pool, acmeProject, member))
			},
			main:    "ACME-171 has a start of the implementer carrying a task, which waits for no slot and a lane may run",
			changed: "ACME-171 has no start",
			why: "the repair reaches the unbound retro under main because it needs no slot; when retro alone keeps a slot, " +
				"the repair leaves the issue to wait for a slot in the line",
		},
		slotRuleReader{
			reader:  "record.LineFacts.InSlotlessPhase in projection's atWorkInSlotlessPhase",
			changes: []string{"BindsPastReview"},
			rule:    keepingByPhaseAlone(),
			outcome: func(t *testing.T, rule record.SlotRule) string {
				t.Helper()
				pool := migratedPool(t)
				const key = "ACME-180"
				acmeRoot(t, pool, key, phase.Retro, "retro", "a", nil, nil)
				approvedGate(t, pool, key)
				tickThrough(t, pool, ruledAdmission(t, 2, rule, silent()), "the pass")
				return whyWord(t, pool, rule, key)
			},
			main:    "ACME-180 is served no why",
			changed: "ACME-180 is served why unlisted",
			why: "the unbound retro needs no slot under main, so the state lists it nowhere and serves no answer; " +
				"when retro alone keeps a slot the issue does not hold, it is unlisted",
		},
		slotRuleReader{
			reader:  "admit's capLets in the promotion: a P0 starts outside the cap",
			changes: []string{"StartsNow"},
			rule:    beforeP0Rule(),
			outcome: func(t *testing.T, rule record.SlotRule) string {
				t.Helper()
				pool := migratedPool(t)
				const holder, ranked, urgent, root, child = "ACME-220", "ACME-221", "ACME-222", "ACME-223", "ACME-224"
				acmeRoot(t, pool, holder, phase.Implementing, "in_progress", "a", nil, nil)
				takeSlot(t, pool, holder)
				acmeQueuedRoot(t, pool, ranked, "b")
				acmeQueuedRoot(t, pool, urgent, "c")
				acmeRoot(t, pool, root, phase.Accepting, "needs_review", "d", nil, nil)
				approvedGate(t, pool, root)
				acmeChild(t, pool, child, root, phase.Admitted, "todo", "d")
				admission := prioritizedAdmission(t, 1, rule, map[string]record.Priority{ranked: record.P1, urgent: record.P0, root: record.P0})
				tickThrough(t, pool, admission, "the pass")
				return openedWord(t, pool, ranked, urgent) + "; " + slotWord(t, pool, child) + "; " + slotWord(t, pool, holder)
			},
			main:    "the trees open of [ACME-221 ACME-222] are [ACME-222]; ACME-224 holds no slot; ACME-220 holds a slot",
			changed: "the trees open of [ACME-221 ACME-222] are []; ACME-224 holds no slot; ACME-220 holds a slot",
			why: "under main, which starts a P0 outside the cap, an issue whose own priority is P0 starts whatever the slots in use, " +
				"and one that takes P0 from its tree root alone, or is P1, waits; under a rule that starts none there, a full cap lets " +
				"no start through that needs a slot",
		},
		slotRuleReader{
			reader:  "admit's capLets in lineCanMove: a P0 starts outside the cap",
			changes: []string{"StartsNow"},
			rule:    beforeP0Rule(),
			outcome: func(t *testing.T, rule record.SlotRule) string {
				t.Helper()
				pool := migratedPool(t)
				const awaiting, urgent = "ACME-225", "ACME-226"
				registerControllerFor(t, pool, acmeProject)
				acmeRoot(t, pool, awaiting, phase.AwaitingPerson, "in_progress", "a", nil, nil)
				takeSlot(t, pool, awaiting)
				seedClaimForProject(t, claimStore(t, pool), acmeProject, awaiting, awaiting, claim.RoleArchitect, supervise.StateIdle)
				acmeQueuedRoot(t, pool, urgent, "b")
				settled := settleMovements(t, pool, awaiting)
				admission := prioritizedAdmission(t, 1, rule, map[string]record.Priority{urgent: record.P0})
				admission.UseStalledTreeNotice(deploymentBound(t, ""))
				admission.now = func() time.Time { return settled.Add(7 * time.Hour) }
				tickThrough(t, pool, admission, "the measure")
				return stalledWord(stalledRoots(t, pool))
			},
			main:    "the controller is told of no stopped tree",
			changed: "the controller is told that [ACME-225] stopped",
			why: "the stall measure's free-slot term asks the cap what the promotion asks it: under main, which starts a P0 outside " +
				"the cap, a root at P0 starts and the line moves; under a rule that starts none there, a root that never ran is held " +
				"by a full cap and the line is stopped",
		},
		slotRuleReader{
			reader:  "admit's lineCanMove: the cap counts no P0 holder",
			changes: []string{"StartsNow"},
			rule:    beforeP0Rule(),
			outcome: func(t *testing.T, rule record.SlotRule) string {
				t.Helper()
				pool := migratedPool(t)
				const awaiting, ranked = "ACME-227", "ACME-228"
				registerControllerFor(t, pool, acmeProject)
				acmeRoot(t, pool, awaiting, phase.AwaitingPerson, "in_progress", "a", nil, nil)
				takeSlot(t, pool, awaiting)
				seedClaimForProject(t, claimStore(t, pool), acmeProject, awaiting, awaiting, claim.RoleArchitect, supervise.StateIdle)
				acmeQueuedRoot(t, pool, ranked, "b")
				settled := settleMovements(t, pool, awaiting)
				admission := prioritizedAdmission(t, 1, rule, map[string]record.Priority{awaiting: record.P0, ranked: record.P1})
				admission.UseStalledTreeNotice(deploymentBound(t, ""))
				admission.now = func() time.Time { return settled.Add(7 * time.Hour) }
				tickThrough(t, pool, admission, "the measure")
				return stalledWord(stalledRoots(t, pool))
			},
			main:    "the controller is told of no stopped tree",
			changed: "the controller is told that [ACME-227] stopped",
			why: "the stall measure counts the holders the cap counts: under main, which starts a P0 outside the cap, a P0 holder " +
				"fills none of it, so the root at P1 starts and the line moves; under a rule that starts none there, a holder that " +
				"waits on a person fills the cap of one and the line is stopped",
		},
		slotRuleReader{
			reader:  "admit's promoteHolds: the cap counts the holders below P0, and the P0 bound the rest",
			changes: []string{"StartsNow"},
			rule:    beforeP0Rule(),
			outcome: func(t *testing.T, rule record.SlotRule) string {
				t.Helper()
				pool := migratedPool(t)
				const holder, first, ranked, second = "ACME-240", "ACME-241", "ACME-242", "ACME-243"
				acmeRoot(t, pool, holder, phase.Implementing, "in_progress", "a", nil, nil)
				takeSlot(t, pool, holder)
				acmeQueuedRoot(t, pool, first, "b")
				acmeQueuedRoot(t, pool, ranked, "c")
				acmeQueuedRoot(t, pool, second, "d")
				var logged bytes.Buffer
				admission := ruledAdmission(t, 1, rule, slog.New(slog.NewJSONHandler(&logged, nil)))
				admission.store = prioritized{Store: admission.store, of: map[string]record.Priority{holder: record.P0, first: record.P0,
					ranked: record.P1, second: record.P0}}
				admission.UseP0Bound(new(2))
				tickThrough(t, pool, admission, "the pass")
				return openedWord(t, pool, first, ranked, second) + "; " + p0LinesWord(t, &logged)
			},
			main: "the trees open of [ACME-241 ACME-242 ACME-243] are [ACME-241 ACME-242]; the pass logs [" +
				"admission starts a P0 issue outside the cap: ACME-241, 2 P0 holders, 0 other holders, cap 1, bound 2; " +
				"admission holds a P0 issue at the P0 bound: ACME-243, 2 P0 holders, 0 other holders, cap 1, bound 2]",
			changed: "the trees open of [ACME-241 ACME-242 ACME-243] are []; the pass logs no P0 line",
			why: "under main, which starts a P0 outside the cap, the cap counts no P0 holder, so the root at P1 starts, and the P0 " +
				"bound counts the P0 holders, so the first P0 root starts outside the cap and the second waits at the bound, each " +
				"logged with the holders, the cap and the bound; under a rule that starts none there, a holder fills the cap and no " +
				"root starts",
		},
		slotRuleReader{
			reader:  "admit's slotFree: a P0 holder and a P0 candidate take none of the cap's slots",
			changes: []string{"StartsNow"},
			rule:    beforeP0Rule(),
			outcome: func(t *testing.T, rule record.SlotRule) string {
				t.Helper()
				pool := migratedPool(t)
				const holder, urgent = "ACME-245", "ACME-246"
				acmeRoot(t, pool, holder, phase.Implementing, "in_progress", "a", nil, nil)
				takeSlot(t, pool, holder)
				acmeQueuedRoot(t, pool, urgent, "b")
				admission := prioritizedAdmission(t, 1, rule, map[string]record.Priority{holder: record.P0, urgent: record.P0})
				if slotFreeNow(t, pool, admission) {
					return "a slot of the cap stands free"
				}
				return "no slot of the cap stands free"
			},
			main:    "a slot of the cap stands free",
			changed: "no slot of the cap stands free",
			why: "under main, which starts a P0 outside the cap, neither the P0 holder nor the P0 root in the line counts against " +
				"the cap, so its one slot stands free; under a rule that starts none there, the holder fills the cap of one and the " +
				"root in the line would take a slot",
		},
	)
	return append(rows, signalRuleReaders()...)
}

func silent() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func ruledAdmission(t *testing.T, cap int, rule record.SlotRule, log *slog.Logger) *Admission {
	t.Helper()
	engine := workflow.New(record.NewStore(), workflow.Config{Project: acmeProject, Repositories: testRepositories,
		Steps: config.DesignGate("").Steps(), Clock: func() time.Time { return fixedNow }, SlotRule: rule}, log, workflowtest.Core)
	admission := New(record.NewStore(), engine, cap, acmeProject, log)
	admission.now = func() time.Time { return fixedNow }
	return admission
}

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

func tickThrough(t *testing.T, pool *pgxpool.Pool, admission *Admission, id string) {
	t.Helper()
	applyThrough(t, pool, admission, "controller", id, intake.ControllerTick{})
}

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

func slotPhaseIssue(key string, stands phase.Phase) record.Issue {
	seed := record.Issue{Key: key, Tree: key, Generation: 1, Phase: stands, Status: statusIn(stands)}
	if record.PastReviewSlotPhase(stands) {
		seed.SlotBinding = &record.SlotBinding{Tree: key, Generation: seed.Generation, Task: "default",
			PullRequest: 42, ReviewEntry: 1, Head: "approved-head", ApprovedAt: keptAdmittedAt}
	}
	return seed
}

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

func acmeQueuedRoot(t *testing.T, pool *pgxpool.Pool, key, rank string) {
	t.Helper()
	seedWaitingForProject(t, pool, acmeProject, key, rank)
	seedMirrorIn(t, pool, acmeProject, key, "todo")
}

func acmeChild(t *testing.T, pool *pgxpool.Pool, key, root string, stands phase.Phase, status, rank string) {
	t.Helper()
	parent := root
	putIssue(t, pool, record.Issue{Key: key, Tree: root, Parent: &parent, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: acmeProject, Title: key, Phase: stands, Generation: 1, Status: status,
		DispatchStatus: status, Rank: rank, LastDispatchSeq: 1})
	seedMirrorIn(t, pool, acmeProject, key, status)
}

func acmeProjectToken(t *testing.T) string {
	t.Helper()
	project, err := claim.ProjectToken(acmeProject)
	if err != nil {
		t.Fatalf("project token of %s: %v", acmeProject, err)
	}
	return project
}

func acmeToken(t *testing.T, key string, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.NewToken(acmeProjectToken(t), key, role)
	if err != nil {
		t.Fatalf("the %s token of %s: %v", role, key, err)
	}
	return token
}

func signOffOf(t *testing.T, pool *pgxpool.Pool, key string) intake.SignOff {
	t.Helper()
	return intake.SignOff{Issue: key, By: acmeToken(t, key, claim.RoleArchitect), Generation: 1, Entry: openStepOf(t, pool, key)}
}

func approvedGate(t *testing.T, pool *pgxpool.Pool, root string) {
	t.Helper()
	seedGate(t, pool, record.DesignGate{Issue: root, ArtifactID: "spec-" + root, LatestVersion: 1, ApprovedVersion: new(1)})
}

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

func releaseForWaitAt(t *testing.T, pool *pgxpool.Pool, key string, at time.Time) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().ReleaseSlotForWait(context.Background(), tx, key, at); err != nil {
			t.Fatalf("release the slot of %s for a wait: %v", key, err)
		}
	})
}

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

func prioritizedAdmission(t *testing.T, cap int, rule record.SlotRule, priorities map[string]record.Priority) *Admission {
	t.Helper()
	admission := ruledAdmission(t, cap, rule, silent())
	admission.store = prioritized{Store: admission.store, of: priorities}
	return admission
}

func beforeP0Rule() record.SlotRule {
	return ruleWith("before-p0", func(rule *record.SlotRule) { rule.StartsNow = false })
}

func p0LinesWord(t *testing.T, logged *bytes.Buffer) string {
	t.Helper()
	var said []string
	for line := range strings.Lines(logged.String()) {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("read the log line %q: %v", line, err)
		}
		if entry["msg"] != P0StartLine && entry["msg"] != P0BoundRefusalLine {
			continue
		}
		word := fmt.Sprintf("%s: %v, %v P0 holders, %v other holders, cap %v, bound %v", entry["msg"], entry["issue"],
			entry["p0_holders"], entry["other_holders"], entry["cap"], entry["p0_bound"])
		if !slices.Contains(said, word) {
			said = append(said, word)
		}
	}
	if len(said) == 0 {
		return "the pass logs no P0 line"
	}
	return "the pass logs [" + strings.Join(said, "; ") + "]"
}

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

func slotWord(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	if holdsSlot(t, pool, key) {
		return key + " holds a slot"
	}
	return key + " holds no slot"
}

func markWord(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	if issue(t, pool, key).ReleasedForWaitAt != nil {
		return key + " carries the mark of a release for a wait"
	}
	return key + " carries no mark of a release for a wait"
}

func phaseWord(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	return key + " stands in " + string(issue(t, pool, key).Phase)
}

func treeWord(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	if treeOpenForProject(t, pool, acmeProject, key) {
		return "the tree of " + key + " is open"
	}
	return "the tree of " + key + " is not open"
}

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

func lineWord(line []record.LineEntry) string {
	return "the line is [" + strings.Join(lineKeys(line), " ") + "]"
}

func lineKeys(line []record.LineEntry) []string {
	keys := make([]string, len(line))
	for i, entry := range line {
		keys[i] = entry.Issue.Key
	}
	return keys
}

func heldWord(held []record.HeldIssue, key string) string {
	for _, row := range held {
		if row.Issue == key {
			return key + " is held as " + string(row.Reason)
		}
	}
	return key + " is held by no word"
}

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

func stalledWord(roots []string) string {
	if len(roots) == 0 {
		return "the controller is told of no stopped tree"
	}
	return "the controller is told that [" + strings.Join(roots, " ") + "] stopped"
}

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
