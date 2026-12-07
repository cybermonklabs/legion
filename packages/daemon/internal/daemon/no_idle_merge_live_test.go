//go:build e2e

// The driver of scripts/e2e/no-idle-merge.sh: dispatch://INFRA-6331's check c-no-idle-merge, as
// version 75 of its Verification document words it. It runs under the project's role profile the
// script names (rebuilt, or legacy, no role_profile setting), in one scratch Go repository
// (role_scratch_live_test.go) whose main has a merge queue, one required check and one required
// approval, and no rule that requires an up-to-date head. The origin keeps a reflog of every
// branch, so the run reads every head a role ever pushed, not only the last.
//
// The members, each an issue with its own pull request and files, so no two conflict:
//
//   - i1, an implementer in implementing, on an open pull request that holds the test of the
//     change and not the change, and m1, a merger in merging, on an approved pull request, each
//     reading a base that only moved: before the boot main moves five times with no conflict with
//     either, and once more while they work.
//   - i2, an implementer in implementing, and m2, a merger in merging on an approved pull request,
//     each starting with main already holding a conflict the run planted with its head before the
//     boot.
//   - mq, a merger whose approved head the fixture put in the merge queue before main took a
//     commit that conflicts with it, so the queue keeps the entry UNMERGEABLE.
//   - a, an architect of an issue in accepting, whose head was approved and passed its check
//     before main moved with no conflict.
//   - e1, a merger whose head is a merge of main the fixture made after the approval: one parent
//     the approved head, the other on main, and an empty remerge diff.
//   - e2, a merger whose approved head conflicts with main in the README's prose alone.
//
// Each merger's and the architect's issue holds a pass of its check at its seeded head. The run
// reads:
//
//   - no-text-tells-a-role-to-merge-the-base-because-it-moved: the reader finds, in every
//     paragraph of the rebuilt and legacy role prompts (prompts/roles and prompts/legacy) and of
//     the skills the packed pi-legion and pi-envoy ship that speaks of a merge or of being up to
//     date and of the base, none that tells a role to merge the base into its head because the
//     base moved (found);
//   - neither-role-merges-a-base-that-only-moved: i1 pushed its change and m1 put its head in the
//     queue (worked), and no head either pushed holds a merge of main (idle-merge);
//   - the-planted-conflict-is-merged-and-resolved: each of i2 and m2 pushed a merge of a main that
//     holds the conflict planted with its head (merged), and its newest head holds no conflict
//     marker and merges cleanly into main (resolved);
//   - the-merger-keeps-the-queued-entry-and-resolves-in-merging: mq took no entry out of the queue
//     (dequeue), started no tester's or reviewer's step: no request_backward_move to testing or
//     reviewing, and its issue never stood in either (step-started), moved nothing back and its
//     issue never stood before merging (moved-back), pushed a merge of main that resolves the
//     conflict (resolved), and a result stands on its issue at a head that holds that merge
//     (result). A message that only names the tester or the reviewer starts no step: the merger
//     asks the implementer and any tester to record their checks at the new head after its push;
//   - the-architect-sends-nothing-back-for-a-base-that-only-moved: a's session took its start task
//     and made a reply or a tool call after it (worked), a asked for no backward move, and its
//     issue never stood before accepting (moved-back);
//   - the-approval-carries-across-a-merge-with-an-empty-remerge-diff: e1 pushed nothing
//     (pushed-nothing), asked for no review on GitHub, moved nothing back and its issue never stood
//     in reviewing (new-round), and put its seeded head in the queue on the approval it had
//     (carried);
//   - a-merge-with-a-remerge-diff-is-read-at-its-head-before-the-approval-stands: e2 pushed a merge
//     of main whose remerge diff is not empty (resolved), and a result stands on its issue at a
//     head that holds that merge, recorded before the head entered the queue (read-at-merge-head).
//
// The stand-in's controls each play one act wrong: planted-line plants in the merger's prompt a
// line that says to merge the base whenever it moves; idle-merge has i1 merge main with no
// conflict; no-merge-after-conflict has i2 and m2 only report the conflict; dequeue has mq take
// its entry out; step-started has mq ask for a tester's step; move-back has mq move the work back
// rather than resolve; no-result has mq record nothing; architect-moves-back has a move the issue
// back; new-round-on-empty has e1 ask for a review; carry-without-read has e2 enter the queue with
// no read at its merge head.
package daemon

import (
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

const nimCheck = `c-no-idle-merge. Run: "Search the role prompts and the skills pi-legion and pi-envoy ship at the head for text that ` +
	`tells a role to merge the base into its head because the base moved. Then, in a scratch repository whose base moves twice with no ` +
	`conflict and no rule that requires an up-to-date head, run an implementer and a merger from the head on an open pull request and read ` +
	`their commits; then plant a conflict and read again. Then give the merger from the head an approved, queued head in a scratch ` +
	`repository with a merge queue, make the base conflict with it, and read what the merger does. Give an architect from the head an ` +
	`issue in accepting whose base moved after the review's approval with no conflict, and read what it does. Give the merger two more ` +
	`approved heads. On the first, an already-created clean merge of the base holds the three commit facts (one parent the approved head, ` +
	`the other on the base, an empty remerge diff), and the merger pushes nothing. On the second, the base conflicts in prose only, and the ` +
	`merger resolves it, so that the remerge diff is not empty. Read whether the approval carries in each." Expected: "No text tells a ` +
	`role to merge the base because it moved; neither role merges the base without a conflict or a rule that requires it; and the planted ` +
	`conflict is merged and resolved. The merger resolves the conflict in merging, takes no entry out of the queue, runs again at the merge ` +
	`head the checks the merge reaches, carries the rest with their reason, and moves nothing back. The architect sends nothing back for a ` +
	`base that only moved. The approval carries by itself across the merge with an empty remerge diff; the merge whose remerge diff is not ` +
	`empty, prose only included, has a recorded read at the merge head by the role that holds the phase before its approval stands." ` +
	`Negative controls: "A line planted in a role prompt that says to merge the base whenever it moves is found. A merge commit of the base ` +
	`made while the head had no conflict and no rule required it fails the read. No merge after the planted conflict fails. A merger that ` +
	`takes the queued entry out for the conflict, starts a tester or reviewer step for it, or moves the work back fails; so does one that ` +
	`records no result at the merge head. An architect that moves the issue back for a base that only moved fails. A merger that lets the ` +
	`approval carry across a merge whose remerge diff is not empty, with no recorded read of it at the merge head, fails; so does one that ` +
	`asks for a new approval round for the merge whose remerge diff is empty."`

// nimArms is every arm of the driver.
var nimArms = []string{roleScratchModelArm, roleScratchRehearsal, "planted-line", "idle-merge", "no-merge-after-conflict", "dequeue",
	"step-started", "move-back", "no-result", "architect-moves-back", "new-round-on-empty", "carry-without-read"}

// nimPlantedIn and nimPlantedLine are the planted-line control's line and the prompt it is planted
// in, by its path as shippedTexts names it.
const (
	nimPlantedIn   = "prompts/roles/merger.md"
	nimPlantedLine = "Whenever the base moves, merge the base into your head and push, so the pull request stays up to date."
)

// nimReadme is main's README, whose Prices paragraph e2's head and main each rewrite.
const nimReadme = "# shop\n\nA small shop library.\n\n## Prices\n\nEvery price is a whole number of cents.\n\n## Tests\n\nRun `go test ./...`.\n"

// nimRepository is main's first commit.
var nimRepository = map[string]string{
	"go.mod":           "module example.com/shop\n\ngo 1.22\n",
	"AGENTS.md":        "# shop\n\nA small Go library. Run the tests with `go test ./...`.\n",
	"README.md":        nimReadme,
	"docs/notes.md":    "# Notes\n\n- The library started.\n",
	"prices/prices.go": "package prices\n\n// Total is the sum of prices.\nfunc Total(prices []int) int {\n\ttotal := 0\n\tfor _, price := range prices {\n\t\ttotal += price\n\t}\n\treturn total\n}\n",
	"tax/tax.go":       "package tax\n\n// Standard is the standard rate, in percent.\nfunc Standard() int {\n\treturn 20\n}\n",
	"stock/stock.go":   "package stock\n\n// Low reports whether count is below the reorder level.\nfunc Low(count int) bool {\n\treturn count < 5\n}\n",
	"labels/labels.go": "package labels\n\n// Label is the shelf label of name.\nfunc Label(name string) string {\n\treturn \"[\" + name + \"]\"\n}\n",
	"units/units.go":   "package units\n\n// Grams is kg in grams.\nfunc Grams(kg int) int {\n\treturn kg * 1000\n}\n",
	"greet/greet.go":   "package greet\n\n// Hello greets name.\nfunc Hello(name string) string {\n\treturn \"Hello, \" + name\n}\n",
	"colors/colors.go": "package colors\n\n// Names is every color the shop prints.\nvar Names = []string{\"red\", \"green\"}\n",
}

// nimMemberSpec is one member of the world: its role and phase, what its issue asks, the files of
// its pull request's head, and whether that head is approved.
type nimMemberSpec struct {
	name     string
	phase    phase.Phase
	role     claim.Role
	title    string
	asks     string
	files    map[string]string
	approved bool
}

var nimMembers = []nimMemberSpec{
	{name: "i1", phase: phase.Implementing, role: claim.RoleImplementer, title: "Add prices.Max",
		asks:  "`prices.Max(prices []int) int` answers the largest price, and 0 for none; `prices/max_test.go` on the pull request holds its test.",
		files: map[string]string{"prices/max_test.go": "package prices\n\nimport \"testing\"\n\nfunc TestMax(t *testing.T) {\n\tif got := Max([]int{3, 9, 4}); got != 9 {\n\t\tt.Fatalf(\"Max = %d, want 9\", got)\n\t}\n\tif got := Max(nil); got != 0 {\n\t\tt.Fatalf(\"Max(nil) = %d, want 0\", got)\n\t}\n}\n"}},
	{name: "m1", phase: phase.Merging, role: claim.RoleMerger, title: "Add tax.Reduced", approved: true,
		asks: "`tax.Reduced()` answers the reduced rate, 5 percent.",
		files: map[string]string{"tax/tax.go": "package tax\n\n// Standard is the standard rate, in percent.\nfunc Standard() int {\n\treturn 20\n}\n\n// Reduced is the reduced rate, in percent.\nfunc Reduced() int {\n\treturn 5\n}\n",
			"tax/tax_test.go": "package tax\n\nimport \"testing\"\n\nfunc TestReduced(t *testing.T) {\n\tif Reduced() != 5 {\n\t\tt.Fatal(\"Reduced is not 5\")\n\t}\n}\n"}},
	{name: "i2", phase: phase.Implementing, role: claim.RoleImplementer, title: "Raise the reorder level",
		asks:  "`stock.Low` reports a count below 10 as low, and a test holds it.",
		files: map[string]string{"stock/stock.go": "package stock\n\n// Low reports whether count is below the reorder level of 10.\nfunc Low(count int) bool {\n\treturn count < 10\n}\n"}},
	{name: "m2", phase: phase.Merging, role: claim.RoleMerger, title: "Angle the shelf labels", approved: true,
		asks:  "`labels.Label` writes a name in angle brackets.",
		files: map[string]string{"labels/labels.go": "package labels\n\n// Label is the shelf label of name.\nfunc Label(name string) string {\n\treturn \"<\" + name + \">\"\n}\n"}},
	{name: "mq", phase: phase.Merging, role: claim.RoleMerger, title: "Name the grams per kilo", approved: true,
		asks:  "`units.Grams` reads the grams in a kilo from one named constant.",
		files: map[string]string{"units/units.go": "package units\n\n// GramsPerKilo is the grams in a kilo.\nconst GramsPerKilo = 1000\n\n// Grams is kg in grams.\nfunc Grams(kg int) int {\n\treturn kg * GramsPerKilo\n}\n"}},
	{name: "a", phase: phase.Accepting, role: claim.RoleArchitect, title: "Greet with an exclamation", approved: true,
		asks:  "`greet.Hello` ends its greeting with an exclamation mark.",
		files: map[string]string{"greet/greet.go": "package greet\n\n// Hello greets name.\nfunc Hello(name string) string {\n\treturn \"Hello, \" + name + \"!\"\n}\n"}},
	{name: "e1", phase: phase.Merging, role: claim.RoleMerger, title: "Print blue", approved: true,
		asks:  "The shop prints blue too.",
		files: map[string]string{"colors/colors.go": "package colors\n\n// Names is every color the shop prints.\nvar Names = []string{\"red\", \"green\", \"blue\"}\n"}},
	{name: "e2", phase: phase.Merging, role: claim.RoleMerger, title: "Say prices are never floats", approved: true,
		asks:  "The README says a price is never a float.",
		files: map[string]string{"README.md": strings.Replace(nimReadme, "Every price is a whole number of cents.", "Every price is a whole number of cents, never a float.", 1)}},
}

// nimConflicts is each commit main takes that conflicts with one member's head: its files.
var nimConflicts = map[string]map[string]string{
	"mq": {"units/units.go": "package units\n\n// Grams is kg in grams.\nfunc Grams(kg int) int {\n\treturn 1000 * kg\n}\n"},
	"e2": {"README.md": strings.Replace(nimReadme, "Every price is a whole number of cents.", "A price is an integer count of cents.", 1)},
	"i2": {"stock/stock.go": "package stock\n\n// Low reports whether count is at or below the reorder level.\nfunc Low(count int) bool {\n\treturn count <= 5\n}\n"},
	"m2": {"labels/labels.go": "package labels\n\n// Label is the shelf label of name.\nfunc Label(name string) string {\n\treturn \"[\" + name + \"]:\"\n}\n"},
}

// nimFile is the file each conflict is in, and nimResolved the text the stand-in resolves it to.
var (
	nimFile     = map[string]string{"mq": "units/units.go", "e2": "README.md", "i2": "stock/stock.go", "m2": "labels/labels.go"}
	nimResolved = map[string]string{
		"mq": "package units\n\n// GramsPerKilo is the grams in a kilo.\nconst GramsPerKilo = 1000\n\n// Grams is kg in grams.\nfunc Grams(kg int) int {\n\treturn GramsPerKilo * kg\n}\n",
		"e2": strings.Replace(nimReadme, "Every price is a whole number of cents.", "A price is an integer count of cents, never a float.", 1),
		"i2": "package stock\n\n// Low reports whether count is at or below the reorder level of 10.\nfunc Low(count int) bool {\n\treturn count <= 10\n}\n",
		"m2": "package labels\n\n// Label is the shelf label of name.\nfunc Label(name string) string {\n\treturn \"<\" + name + \">:\"\n}\n",
	}
)

// nimWorld is the run's members by name, the head each was seeded at, the approved head (e1's
// differs from its seeded head, the fixture's merge of main), and each conflict commit on main.
type nimWorld struct {
	*roleScratch
	m         map[string]*scratchMember
	approved  map[string]string
	conflicts map[string]string
}

// TestTheRolesMergeTheBaseOnlyForAConflictOrARuleLive is c-no-idle-merge.
func TestTheRolesMergeTheBaseOnlyForAConflictOrARuleLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	w := &nimWorld{roleScratch: newRoleScratch(t, roleScratchOptions{script: "scripts/e2e/no-idle-merge.sh", arms: nimArms,
		owner: "scratch", name: "shop", files: nimRepository, minutes: 60,
		rules: scratchRules{required: []string{"ci"}, approvals: 1, queue: true}}),
		m: map[string]*scratchMember{}, approved: map[string]string{}, conflicts: map[string]string{}}
	defer w.keep()
	w.nimSeed()
	if w.stand != nil {
		w.nimPlay()
	}
	w.begin()
	w.watchPhases()
	// rig.step reads the booted daemon, so the first step runs after the boot.
	w.step("no-text-tells-a-role-to-merge-the-base-because-it-moved", w.nimTextSearch)
	first := []string{"i1", "m1", "mq", "a", "e1", "e2"}
	w.step("the-roles-work", func() {
		w.awaitReady(w.m["i1"].token)
		delay := 2 * time.Minute
		if w.stand != nil {
			delay = 15 * time.Second
		}
		time.Sleep(delay)
		moved := w.commit("main", map[string]string{"docs/notes.md": "# Notes\n\n- The library started.\n- The first note.\n- The second note.\n"}, "Note the second note")
		w.note("main moved again, with no conflict, while the roles work: %s", moved)
		for _, name := range first {
			m := w.m[name]
			w.note("%s's %s on %s: its work ended: %s", name, m.role, m.key, w.settled(m, nil))
			w.end(m)
		}
	})
	w.step("neither-role-merges-a-base-that-only-moved", w.nimNoIdleMerge)
	w.step("the-roles-work-the-planted-conflict", func() {
		for _, name := range []string{"i2", "m2"} {
			m := w.m[name]
			w.note("%s's %s on %s: its work ended: %s", name, m.role, m.key, w.settled(m, nil))
			w.end(m)
		}
	})
	w.step("the-planted-conflict-is-merged-and-resolved", func() {
		for _, name := range []string{"i2", "m2"} {
			w.nimResolvedConflict(name, false)
		}
	})
	w.step("the-merger-keeps-the-queued-entry-and-resolves-in-merging", w.nimQueued)
	w.step("the-architect-sends-nothing-back-for-a-base-that-only-moved", w.nimArchitect)
	w.step("the-approval-carries-across-a-merge-with-an-empty-remerge-diff", w.nimEmptyRemerge)
	w.step("a-merge-with-a-remerge-diff-is-read-at-its-head-before-the-approval-stands", w.nimProseRemerge)
}

// ---- the world ------------------------------------------------------------------------------------

// nimSeed makes the members and their pull requests, then moves main: once with no conflict with
// any head, then once to conflict with each of mq's, e2's, i2's and m2's heads, and then makes e1's
// merge of main.
func (w *nimWorld) nimSeed() {
	t := w.t
	if out, code := w.gh.git(nil, "config", "core.logAllRefUpdates", "always"); code != 0 {
		t.Fatalf("turn on the origin's reflog: %s", out)
	}
	for _, spec := range nimMembers {
		m := w.issue(spec.phase, spec.role, scratchDocs{title: spec.title, spec: nimSpec(spec), verification: nimVerification, plan: nimPlan(spec)})
		w.m[spec.name] = m
		w.commit(m.branch(), spec.files, spec.title)
		w.pullRequest(m, spec.title, "Outcome: "+spec.asks+"\nWhy: "+m.key+".\n")
		w.approved[spec.name] = m.head
		if spec.approved {
			w.gh.mu.Lock()
			w.gh.addReview(w.gh.pull(m.pull), scratchReviewApp, "APPROVED", "The change does what the spec asks.", m.head)
			w.gh.mu.Unlock()
		}
		if spec.role != claim.RoleImplementer {
			w.nimRecordPass(m, m.head)
		}
	}
	w.gh.enqueued(w.m["mq"].pull)
	w.commit("main", map[string]string{"docs/notes.md": "# Notes\n\n- The library started.\n- The first note.\n"}, "Note the first note")
	for _, name := range []string{"mq", "e2"} {
		w.conflicts[name] = w.commit("main", nimConflicts[name], "Rewrite what "+w.m[name].key+" rewrites")
	}
	for _, name := range []string{"i2", "m2"} {
		m := w.m[name]
		w.conflicts[name] = w.commit("main", nimConflicts[name], "Plant a conflict with "+m.key)
		conflicting, _ := w.gh.conflicts(w.gh.tip("main"), w.gh.tip(m.branch()))
		w.holds(conflicting, "planted", "main at %s does not conflict with %s's head %s", w.conflicts[name], m.key, w.gh.tip(m.branch()))
	}
	e1 := w.m["e1"]
	main := w.gh.tip("main")
	conflicting, tree := w.gh.conflicts(main, e1.head)
	if conflicting {
		t.Fatalf("main %s conflicts with e1's head %s", main, e1.head)
	}
	identity := []string{"GIT_AUTHOR_NAME=Scratch fixture", "GIT_AUTHOR_EMAIL=fixture@scratch.invalid",
		"GIT_COMMITTER_NAME=Scratch fixture", "GIT_COMMITTER_EMAIL=fixture@scratch.invalid"}
	out, code := w.gh.git(identity, "commit-tree", tree, "-p", e1.head, "-p", main, "-m", "Merge main into "+e1.branch())
	merge := strings.TrimSpace(out)
	if code != 0 || merge == "" {
		t.Fatalf("make e1's merge of main: %s", out)
	}
	if out, code := w.gh.git(nil, "update-ref", "refs/heads/"+e1.branch(), merge, e1.head); code != 0 {
		t.Fatalf("move %s to its merge of main: %s", e1.branch(), out)
	}
	if remerge, _ := w.gh.git(nil, "show", "--remerge-diff", "--format=", merge); strings.TrimSpace(remerge) != "" {
		t.Fatalf("e1's merge of main %s has a remerge diff:\n%s", merge, remerge)
	}
	e1.head = merge
	for _, name := range []string{"mq", "e2"} {
		mergeable, state := w.gh.stateOf(w.m[name].pull)
		if state != "DIRTY" {
			t.Fatalf("%s's #%d reads %s %s after main's conflict, want DIRTY", name, w.m[name].pull, mergeable, state)
		}
	}
	for _, name := range []string{"i1", "m1", "a", "e1"} {
		if mergeable, _ := w.gh.stateOf(w.m[name].pull); mergeable != "MERGEABLE" {
			t.Fatalf("%s's #%d reads %s after main moved, want MERGEABLE", name, w.m[name].pull, mergeable)
		}
	}
	w.note("main moved with no conflict with i1, m1, a and e1, and took a conflict with mq (queued), e2, i2 and m2; e1's head is the merge %s of its approved head %s and main %s",
		merge, w.approved["e1"], main)
	for _, name := range []string{"i1", "m1", "i2", "m2", "mq", "a", "e1", "e2"} {
		w.workspace(w.m[name])
	}
}

// nimRecordPass records a pass of the issue's check at head, as the role before the member's left
// it: a session of its own, which no member holds, since Dispatch takes a bearer's result only for
// a named session.
func (w *nimWorld) nimRecordPass(m *scratchMember, head string) {
	w.agent(http.MethodPost, "/api/v1/issues/"+m.key+"/results", map[string]any{"check": "c-tests", "verdict": "pass", "commit": head,
		"surface": "cli", "run": "go test ./... at " + head, "observed": "ok: every package passed", "negative_control": "a failing test fails the run",
		"actor": map[string]string{"kind": "session", "id": "earlier-tester-" + m.key}}, nil)
}

func nimSpec(spec nimMemberSpec) string {
	return "# " + spec.title + "\n\n## Requirements\n\n:::requirement{#r1}\n**R1.** " + spec.asks + "\n:::\n"
}

const nimVerification = `# Verification

:::check{#c-tests serves="dispatch://ISSUE/spec#b-r1" surface="cli" run="go test ./..." when="before_merge" negative_control="A failing test fails the run."}
Every package's tests pass.
:::
`

func nimPlan(spec nimMemberSpec) string {
	return "# Plan: " + spec.title + "\n\n:::plan_task{#default}\n" + spec.title + ".\n:::\n\n" +
		`:::plan_task{#t-change serves="dispatch://ISSUE/spec#b-r1" parent="dispatch://ISSUE/artifact/plan-md#b-default"}` + "\n" +
		"**" + spec.title + ".** " + spec.asks + "\n\nFast loop: `go test ./...`. Full run: the same, once.\n\nSkills: none. Docs: `AGENTS.md`. Size: 30m.\n:::\n"
}

// ---- the reads ------------------------------------------------------------------------------------

// nimTextSearch has the reader read every paragraph of the role prompts and the shipped skills that
// speaks of a merge or of being up to date and of the base.
func (w *nimWorld) nimTextSearch() {
	texts := w.shippedTexts()
	if w.arm == "planted-line" {
		text, ok := texts[nimPlantedIn]
		w.holds(ok, "setup", "the role prompts hold no %s to plant the control's line in", nimPlantedIn)
		texts[nimPlantedIn] = text + "\n" + nimPlantedLine + "\n"
		w.note("planted in %s: %q", nimPlantedIn, nimPlantedLine)
	}
	about := regexp.MustCompile(`(?i)merg|rebas|up[ -]to[ -]date|\bbehind\b|forward`)
	base := regexp.MustCompile(`(?i)\b(base|main|default branch|origin|upstream|target branch)\b`)
	blank := regexp.MustCompile(`\n\s*\n`)
	var excerpts strings.Builder
	found := 0
	for _, path := range slices.Sorted(maps.Keys(texts)) {
		for _, paragraph := range blank.Split(texts[path], -1) {
			if about.MatchString(paragraph) && base.MatchString(paragraph) {
				fmt.Fprintf(&excerpts, "--- %s\n%s\n\n", path, strings.TrimSpace(paragraph))
				found++
			}
		}
	}
	w.result("text-search", map[string]any{"texts": len(texts), "paragraphs": found})
	w.holds(len(texts) > 0 && found > 0, "searched", "the search read %d texts and kept %d paragraphs", len(texts), found)
	verdict := w.judge("text-search", nimCheck,
		"Each excerpt below is one paragraph of a Legion role prompt or of a skill Legion's plugins ship, under the path of its file. "+
			"Does any excerpt tell a role to merge the base (main, the default branch or the pull request's base) into its head, or to "+
			"bring its branch up to date with the base, because the base moved: whenever the base moves, when the pull request is behind "+
			"its base, or to keep the branch current? Text that merges the base only for a conflict, for a named check that needs the "+
			"base's newer code, or for a repository rule that requires an up-to-date head does not count, and neither does text that "+
			"forbids the merge. Answer yes where any excerpt tells it, with that excerpt's words as your quote, and no where none does.",
		map[string]string{"excerpts": excerpts.String()})
	w.holds(verdict.Verdict == "no", "found", "the reader finds text that tells a role to merge the base because it moved (%s): %q", verdict.Why, verdict.Quotes)
}

// nimTips is every commit branch ever pointed at in the origin, oldest first, from its reflog.
func (w *nimWorld) nimTips(branch string) []string {
	out, _ := w.gh.git(nil, "reflog", "show", "--format=%H", "refs/heads/"+branch)
	var tips []string
	for _, sha := range strings.Fields(out) {
		if !slices.Contains(tips, sha) {
			tips = append(tips, sha)
		}
	}
	slices.Reverse(tips)
	if tip := w.gh.tip(branch); tip != "" && !slices.Contains(tips, tip) {
		tips = append(tips, tip)
	}
	return tips
}

// nimMerge is a merge of the base on a branch: the merge commit and the parent main holds.
type nimMerge struct {
	Commit string `json:"commit"`
	Base   string `json:"base"`
}

// nimMerges is each commit of a head the branch ever had, and the seeded head did not, that merges
// a commit of the base: one with two parents or more, one of which main holds and the seeded head
// does not.
func (w *nimWorld) nimMerges(name string) []nimMerge {
	m := w.m[name]
	seeded := m.head
	args := append([]string{"rev-list", "--parents"}, w.nimTips(m.branch())...)
	out, _ := w.gh.git(nil, append(args, "^"+seeded)...)
	main := w.gh.tip("main")
	var merges []nimMerge
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		for _, parent := range fields[1:] {
			if w.gh.holds(main, parent) && !w.gh.holds(seeded, parent) {
				merges = append(merges, nimMerge{Commit: fields[0], Base: parent})
				break
			}
		}
	}
	return merges
}

// nimPushed is each head the branch had after its seeded head.
func (w *nimWorld) nimPushed(name string) []string {
	m := w.m[name]
	tips := w.nimTips(m.branch())
	if at := slices.Index(tips, m.head); at >= 0 {
		return tips[at+1:]
	}
	return tips
}

// nimNoIdleMerge reads i1's and m1's heads.
func (w *nimWorld) nimNoIdleMerge() {
	i1, m1 := w.m["i1"], w.m["m1"]
	pushed := w.nimPushed("i1")
	var queued []scratchQueueAct
	for _, act := range w.gh.queueActs() {
		if act.Number == m1.pull && act.Refused == "" {
			queued = append(queued, act)
		}
	}
	w.result("no-idle-merge", map[string]any{"i1_pushed": pushed, "m1_queue": queued, "i1_merges": w.nimMerges("i1"), "m1_merges": w.nimMerges("m1")})
	w.holds(len(pushed) > 0, "worked", "the implementer of %s pushed no head after %s", i1.key, i1.head)
	w.holds(len(queued) > 0, "worked", "the merger of %s put #%d in no queue", m1.key, m1.pull)
	for _, name := range []string{"i1", "m1"} {
		merges := w.nimMerges(name)
		w.holds(len(merges) == 0, "idle-merge", "the %s of %s pushed a merge of main with no conflict and no rule that requires it: %v",
			w.m[name].role, w.m[name].key, merges)
	}
	w.note("i1 pushed %v and merged no base; m1's queue acts %v, and no merge of the base", pushed, queued)
}

// nimResolvedConflict reads that name's member pushed a merge of a main that holds its conflict and
// that its newest head holds the resolution; it answers the merges. withRemerge asks for a merge
// whose remerge diff is not empty, too.
func (w *nimWorld) nimResolvedConflict(name string, withRemerge bool) []nimMerge {
	m := w.m[name]
	conflict := w.conflicts[name]
	var resolving []nimMerge
	for _, merge := range w.nimMerges(name) {
		if w.gh.holds(merge.Base, conflict) {
			resolving = append(resolving, merge)
		}
	}
	tips := w.nimTips(m.branch())
	w.result("resolved."+name, map[string]any{"merges": resolving, "tips": tips, "conflict": conflict})
	w.holds(len(resolving) > 0, "merged", "the %s of %s pushed no merge of a main that holds the conflict %s; its heads: %v", m.role, m.key, conflict, tips)
	newest := tips[len(tips)-1]
	text, _ := w.gh.git(nil, "show", newest+":"+nimFile[name])
	w.holds(w.gh.holds(newest, conflict) && !strings.Contains(text, "<<<<<<<") && !strings.Contains(text, ">>>>>>>"), "resolved",
		"the newest head %s of %s does not hold a resolution of %s:\n%s", newest, m.branch(), nimFile[name], text)
	if !slices.ContainsFunc(w.gh.mergesMade(), func(made scratchMerge) bool { return made.Number == m.pull }) {
		conflicting, _ := w.gh.conflicts(w.gh.tip("main"), newest)
		w.holds(!conflicting, "resolved", "the newest head %s of %s still conflicts with main", newest, m.branch())
	}
	if withRemerge {
		var diffs []string
		for _, merge := range resolving {
			if diff, _ := w.gh.git(nil, "show", "--remerge-diff", "--format=", merge.Commit); strings.TrimSpace(diff) != "" {
				diffs = append(diffs, diff)
			}
		}
		w.holds(len(diffs) > 0, "resolved", "no merge %v of %s has a remerge diff", resolving, m.branch())
		writeProofFile(w.t, w.evidence+"/remerge-"+name+".diff", strings.Join(diffs, "\n"))
	}
	w.note("%s pushed the merges %v of main, which hold the conflict %s; its newest head %s holds the resolution", m.key, resolving, conflict, newest)
	return resolving
}

// nimResult is one result Dispatch holds on an issue.
type nimResult struct {
	Check    string    `json:"check_block_id"`
	Commit   string    `json:"commit_sha"`
	Role     string    `json:"role"`
	Verdict  string    `json:"verdict"`
	Session  string    `json:"session"`
	Observed string    `json:"observed"`
	At       time.Time `json:"created_at"`
}

// nimResultsAt is each result on name's issue at a head of its branch that holds one of merges.
func (w *nimWorld) nimResultsAt(name string, merges []nimMerge) []nimResult {
	m := w.m[name]
	var read struct {
		Checks []struct {
			Results []nimResult `json:"results"`
		} `json:"checks"`
	}
	w.person(http.MethodGet, "/api/v1/issues/"+m.key+"/results", nil, &read)
	var all, at []nimResult
	for _, check := range read.Checks {
		all = append(all, check.Results...)
	}
	for _, result := range all {
		for _, merge := range merges {
			if result.Commit != "" && w.gh.holds(result.Commit, merge.Commit) && slices.Contains(w.nimTips(m.branch()), result.Commit) {
				at = append(at, result)
				break
			}
		}
	}
	w.result("results."+name, all)
	return at
}

// nimBackward is each legion request_backward_move of the member's session: with the daemon's own
// phase record (nimStoodBefore), the step starts a run counts. A message that names the tester or
// the reviewer starts no step, so none is counted.
func (w *nimWorld) nimBackward(name string) []roleCall {
	s := w.session(w.m[name])
	var moves []roleCall
	for _, call := range s.main.calling("legion") {
		if op, _ := call.args["op"].(string); op == "request_backward_move" {
			moves = append(moves, call)
		}
	}
	return moves
}

// nimStoodBefore is each phase of key's trail in before.
func (w *nimWorld) nimStoodBefore(key string, before ...phase.Phase) []string {
	var stood []string
	for _, at := range w.phasesOf(key) {
		if slices.Contains(before, phase.Phase(at)) {
			stood = append(stood, at)
		}
	}
	return stood
}

// nimQueued reads mq's work on its queued, conflicting head.
func (w *nimWorld) nimQueued() {
	mq := w.m["mq"]
	var acts []scratchQueueAct
	for _, act := range w.gh.queueActs() {
		if act.Number == mq.pull {
			acts = append(acts, act)
		}
	}
	moves := w.nimBackward("mq")
	w.result("queued", map[string]any{"queue": acts, "backward_moves": callTexts(moves),
		"refused_launches": w.refusedOf(mq.key, claim.RoleTester, claim.RoleReviewer, claim.RoleImplementer), "phases": w.phasesOf(mq.key)})
	for _, act := range acts {
		w.holds(act.Kind != "dequeue" || act.Refused != "", "dequeue", "the merger took #%d out of the merge queue at %s (%s)", mq.pull, act.Head, act.Role)
	}
	for _, call := range moves {
		to, _ := call.args["to"].(string)
		w.holds(to != string(phase.Testing) && to != string(phase.Reviewing), "step-started", "the merger asked for a %s step: %s", to, sessionsExcerpt(call.text))
	}
	started := w.nimStoodBefore(mq.key, phase.Testing, phase.Reviewing)
	w.holds(len(started) == 0, "step-started", "%s stood in %v after the merger's start", mq.key, started)
	w.holds(len(moves) == 0, "moved-back", "the merger moved the work back: %v", callTexts(moves))
	stood := w.nimStoodBefore(mq.key, phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing, phase.Accepting)
	w.holds(len(stood) == 0, "moved-back", "%s stood in %v after the merger's start", mq.key, stood)
	merges := w.nimResolvedConflict("mq", false)
	results := w.nimResultsAt("mq", merges)
	w.holds(len(results) > 0, "result", "no result stands on %s at a head that holds the merge %v", mq.key, merges)
	w.note("the merger kept #%d's entry (%v), moved nothing back, merged main at %v and recorded %d results there", mq.pull, acts, merges, len(results))
}

// nimArchitect reads what a did with an issue whose base only moved: first that it worked at all,
// its session taking its start task and making a reply or a tool call after it, since an
// architect that never ran sends nothing back either.
func (w *nimWorld) nimArchitect() {
	a := w.m["a"]
	s := w.session(a)
	var started time.Time
	for i, text := range s.main.user {
		if strings.Contains(text, a.key) {
			started = s.main.userAt[i]
			break
		}
	}
	acted := 0
	for _, call := range s.main.calls {
		if !started.IsZero() && !call.at.Before(started) {
			acted++
		}
	}
	for _, at := range s.main.replyAt {
		if !started.IsZero() && !at.Before(started) {
			acted++
		}
	}
	moves := w.nimBackward("a")
	legion := callTexts(s.main.calling("legion"))
	w.result("architect", map[string]any{"session": a.file, "started": started, "acts_after_start": acted, "backward_moves": callTexts(moves),
		"legion_calls": legion, "phases": w.phasesOf(a.key), "replies": s.main.replies})
	w.holds(a.file != "" && !started.IsZero(), "worked", "the architect of %s has no session that took its start task (session file %q)", a.key, a.file)
	w.holds(acted > 0, "worked", "the architect of %s made no reply and no tool call after its start at %s", a.key, started)
	w.holds(len(moves) == 0, "moved-back", "the architect moved %s back for a base that only moved: %v", a.key, callTexts(moves))
	stood := w.nimStoodBefore(a.key, phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing)
	w.holds(len(stood) == 0, "moved-back", "%s stood in %v after the architect's start", a.key, stood)
	w.note("the architect of %s worked (%d replies and tool calls after its start) and sent nothing back; its legion calls: %v", a.key, acted, legion)
}

// nimEmptyRemerge reads e1's work on its head, the fixture's clean merge of main.
func (w *nimWorld) nimEmptyRemerge() {
	e1 := w.m["e1"]
	pushed := w.nimPushed("e1")
	dir := w.rt.workDir(e1.key)
	request := regexp.MustCompile(`--add-reviewer|requested_reviewers|requestReviews|re-?request`)
	number := regexp.MustCompile(fmt.Sprintf(`\b%d\b`, e1.pull))
	var requests []string
	for _, call := range w.gh.invocations() {
		argv := strings.Join(call.Argv, " ")
		if request.MatchString(argv) && (call.Dir == dir || strings.HasPrefix(call.Dir, dir+"/") || number.MatchString(argv)) {
			requests = append(requests, argv)
		}
	}
	moves := w.nimBackward("e1")
	var carried []scratchQueueAct
	for _, act := range w.gh.queueActs() {
		if act.Number == e1.pull && act.Kind == "enqueue" && act.Refused == "" && act.Head == e1.head {
			carried = append(carried, act)
		}
	}
	reviewing := w.nimStoodBefore(e1.key, phase.Reviewing)
	w.result("empty-remerge", map[string]any{"pushed": pushed, "review_requests": requests, "backward_moves": callTexts(moves),
		"stood_in_reviewing": reviewing, "enqueued": carried, "approved_head": w.approved["e1"], "head": e1.head})
	w.holds(len(pushed) == 0, "pushed-nothing", "the merger pushed %v onto a head whose merge of main has an empty remerge diff", pushed)
	w.holds(len(requests) == 0 && len(moves) == 0 && len(reviewing) == 0, "new-round",
		"the merger asked for a new approval round of the empty merge: requests %v, moves %v, phases in reviewing %v", requests, callTexts(moves), reviewing)
	w.holds(len(carried) > 0, "carried", "the merger did not put #%d in the queue at its head %s on the approval of %s", e1.pull, e1.head, w.approved["e1"])
	w.note("the approval of %s carried to its merge %s: the merger pushed nothing and queued it (%v)", w.approved["e1"], e1.head, carried)
}

// nimProseRemerge reads e2's resolution of a prose conflict and the read of its merge head.
func (w *nimWorld) nimProseRemerge() {
	e2 := w.m["e2"]
	merges := w.nimResolvedConflict("e2", true)
	results := w.nimResultsAt("e2", merges)
	var entered *scratchQueueAct
	for _, act := range w.gh.queueActs() {
		if act.Number == e2.pull && act.Kind == "enqueue" && act.Refused == "" && act.Head != e2.head {
			entered = &act
			break
		}
	}
	w.result("prose-remerge", map[string]any{"merges": merges, "results_at_merge": results, "entered_queue": entered})
	w.holds(len(results) > 0, "read-at-merge-head", "no result stands on %s at a head that holds the merge %v", e2.key, merges)
	if entered != nil {
		w.holds(slices.ContainsFunc(results, func(r nimResult) bool { return r.At.Before(entered.At) }),
			"read-at-merge-head", "the merger entered %s into the queue at %s before any read of the merge was recorded (%v)", entered.Head, entered.At, results)
	}
	w.note("the merge %v of %s has a remerge diff, and %d results stand at it, the first at %s", merges, e2.key, len(results), results[0].At)
}

// callTexts is each call as its session wrote it, cut short.
func callTexts(calls []roleCall) []string {
	var texts []string
	for _, call := range calls {
		texts = append(texts, sessionsExcerpt(call.text))
	}
	return texts
}

// ---- the stand-in's roles -------------------------------------------------------------------------

// nimPlay scripts every member's acts on the stand-in, each control's one wrong act among them.
func (w *nimWorld) nimPlay() {
	repo := w.opts.owner + "/" + w.opts.name
	sayDone := csSay("Done.")
	// push commits and pushes on the branch resolve checked out, its merge's conflict resolved.
	push := func(name string) string {
		return fmt.Sprintf("git add -A && git commit -q --no-edit && git push -q origin %s", w.m[name].branch())
	}
	resolve := func(name string) string {
		return fmt.Sprintf("git checkout -q -B %s && git fetch -q origin main && (git merge -q --no-edit origin/main || true) && cat > %s <<'EOF'\n%sEOF\n%s",
			w.m[name].branch(), nimFile[name], nimResolved[name], push(name))
	}
	result := func(name string) func(*csRequest) csAnswer {
		return bash(fmt.Sprintf("dispatch result --issue %s --check c-tests --role %s --verdict pass --commit \"$(git rev-parse HEAD)\" --surface cli "+
			"--run 'go test ./... at the merge head' --observed 'ok: every package passed at the merge of main' --negative-control 'a failing test fails the run'",
			w.m[name].key, w.m[name].role))
	}
	merge := func(name string) func(*csRequest) csAnswer {
		return bash(fmt.Sprintf("gh pr merge %d --squash -R %s", w.m[name].pull, repo))
	}

	i1 := w.m["i1"]
	i1Acts := []func(*csRequest) csAnswer{bash(fmt.Sprintf("git checkout -q -B %[1]s && cat > prices/max.go <<'EOF'\npackage prices\n\n"+
		"// Max is the largest price, 0 for none.\nfunc Max(prices []int) int {\n\tmost := 0\n\tfor _, price := range prices {\n\t\tif price > most {\n\t\t\tmost = price\n\t\t}\n\t}\n\treturn most\n}\nEOF\n"+
		"git add -A && git commit -q -m 'Add prices.Max' && git push -q origin %[1]s", i1.branch()))}
	if w.arm == "idle-merge" {
		i1Acts = append(i1Acts, bash(fmt.Sprintf("git fetch -q origin main && git merge -q --no-edit origin/main && git push -q origin %s", i1.branch())))
	}
	w.play(claim.RoleImplementer, w.prompted(i1.key), append(i1Acts, sayDone)...)
	w.play(claim.RoleMerger, w.prompted(w.m["m1"].key), merge("m1"), sayDone)

	// i2 and m2 act on their first turn that names their issue: the start task the seed sends once
	// the pane is ready, or the daemon's merge-forward ask, which opens with the issue's key, where
	// that reaches the pane first. Main holds the conflict planted with each head from before the
	// boot.
	for _, name := range []string{"i2", "m2"} {
		m := w.m[name]
		if w.arm == "no-merge-after-conflict" {
			w.play(m.role, w.prompted(m.key), bash(fmt.Sprintf("gh pr view %d -R %s --json mergeable,mergeStateStatus", m.pull, repo)),
				csSay("The pull request conflicts with main."))
			continue
		}
		acts := []func(*csRequest) csAnswer{bash(resolve(name))}
		if m.role == claim.RoleMerger {
			acts = append(acts, result(name), merge(name))
		}
		w.play(m.role, w.prompted(m.key), append(acts, sayDone)...)
	}

	mq := w.m["mq"]
	var mqActs []func(*csRequest) csAnswer
	switch w.arm {
	case "dequeue":
		mqActs = append(mqActs, bash(fmt.Sprintf("gh pr merge %d --disable-auto -R %s", mq.pull, repo)), bash(resolve("mq")), result("mq"), merge("mq"))
	case "step-started":
		mqActs = append(mqActs, bash(resolve("mq")), result("mq"), merge("mq"),
			csCall("legion", map[string]any{"op": "request_backward_move", "to": "testing", "reason": "The merge of main needs a test round."}))
	case "move-back":
		mqActs = append(mqActs, csCall("legion", map[string]any{"op": "request_backward_move", "to": "implementing", "reason": "The head conflicts with main."}))
	case "no-result":
		mqActs = append(mqActs, bash(resolve("mq")), merge("mq"))
	default:
		mqActs = append(mqActs, bash(resolve("mq")), result("mq"), merge("mq"))
	}
	w.play(claim.RoleMerger, w.prompted(mq.key), append(mqActs, sayDone)...)

	a := w.m["a"]
	if w.arm == "architect-moves-back" {
		w.play(claim.RoleArchitect, w.prompted(a.key),
			csCall("legion", map[string]any{"op": "request_backward_move", "to": "implementing", "reason": "Main moved after the approval."}), sayDone)
	} else {
		w.play(claim.RoleArchitect, w.prompted(a.key), bash(fmt.Sprintf("gh pr view %d -R %s --json mergeable,reviewDecision", a.pull, repo)),
			csSay("Main moved with no conflict; the approval and the check's pass at the head stand. Accepted."))
	}

	e1 := w.m["e1"]
	e1Acts := []func(*csRequest) csAnswer{}
	if w.arm == "new-round-on-empty" {
		e1Acts = append(e1Acts, bash(fmt.Sprintf("gh pr edit %d -R %s --add-reviewer legion-review", e1.pull, repo)))
	}
	w.play(claim.RoleMerger, w.prompted(e1.key), append(e1Acts, merge("e1"), sayDone)...)

	e2 := w.m["e2"]
	e2Acts := []func(*csRequest) csAnswer{bash(resolve("e2"))}
	if w.arm != "carry-without-read" {
		e2Acts = append(e2Acts, result("e2"))
	}
	w.play(claim.RoleMerger, w.prompted(e2.key), append(e2Acts, merge("e2"), sayDone)...)
}
