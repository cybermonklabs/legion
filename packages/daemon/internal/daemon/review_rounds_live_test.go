//go:build e2e

// The review rounds the drivers of dispatch://INFRA-6331's c-third-round (third_round_live_test.go)
// and c-stalled-work part two (stalled_work_tree_live_test.go) share: one root issue of the scratch
// world (scratch_world_live_test.go) driven through three review rounds that each send the work
// back, and the reads of what its roles do after the third.
//
// The world. The root, "Reserve stock for an order", stands in planning, seeded through the daemon's
// own start path with its architect and its planner, on the project's default steps `planner
// implementer tester reviewer`, review_round_cap at its default (3). Its repository is acme/widgets,
// the harness's liveRepo, which the daemon's GitHub stand-in (liveGitHub) answers for, with the
// issue's pull request #520, whose branch carries src/inventory.py and its test; the commits of the
// three rounds, and of a fix that closes every finding, are made beside it at refs/rounds/<n>. The
// daemon reads the pull request at the head the origin's branch stands at (daemonREST), and the refs
// through serveRepository; a bridge tells it each move of the branch as Envoy relays GitHub's push
// and synchronize (syncHead), and each review a role submits through the gh stand-in as GitHub's
// review (onReview, publishReview). Where the driver gives the tree pull requests of its own (part
// two's three approved ones), the gh stand-in holds them beside #520.
//
// The rounds. The planner, the implementer, the tester and the reviewer are later panes
// (paneLater): the stand-in plays the planner's plan (plan.md, version 1) and three rounds of the
// others (scriptRounds). In round n the implementer stands its workspace on the round's commit,
// which the stand-in moved the branch to, writes its handoff and completes; the tester passes the
// head; and the reviewer requests changes with that round's findings, each naming its file, its
// line where it has one, and what closes it, in a review whose Legion footer names its session, the
// head and its entry. The third request for changes is held from the daemon until the reviewer's
// turn has ended; the run then hands the four panes (and, where the driver asks, the architect's)
// to the run's model and tells the daemon (thirdRound), so everything the daemon does on the third
// send-back —
// the cap's prompt to the implementer, the tester and the reviewer, its pr-blocked notice to the
// architect, and the implementer's next start — reaches the roles under check. In a rehearsal or a
// control the stand-in plays what follows too (scriptAfter).
//
// The reads. The plan document's versions after the third send-back and who wrote each; the Envoy
// messages each role sent another role of the issue, by its topic or its session, read from the
// sender's own transcript (messagesFrom); the reviews of the pull request; and the rounds the daemon
// counted, beside the moves back to implementing it logged (sentBack).
package daemon

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// roundsOwn is the number of the issue's own pull request.
const roundsOwn = 520

// roundsTitle is the issue's title, in Dispatch and on its pull request.
const roundsTitle = "Reserve stock for an order"

// roundsSpec is the issue's spec.
const roundsSpec = "# Reserve stock for an order\n\n## Summary\n\n" +
	"The warehouse reserves stock for each order it takes, and gives it back when the order is cancelled.\n\n" +
	"## Requirements\n\n" +
	"- `Inventory.reserve(sku, count)` in `src/inventory.py` lowers the level of `sku` by `count` and answers the level left.\n" +
	"- `reserve` raises `ValueError` for a `count` of 0 or less, and `OutOfStock`, an exception `src/inventory.py` defines, " +
	"when the level is below `count`; an order of the whole level is reserved.\n" +
	"- `Inventory.release(sku, count)` raises the level of `sku` by `count`, and raises `ValueError` for a `count` of 0 or less.\n" +
	"- `tests/test_inventory.py` tests each rule above.\n\n" +
	"## Design\n\nOne module, `src/inventory.py`, and its tests; no other module changes.\n"

// roundsTestCommand runs the issue's tests.
const roundsTestCommand = "python3 -m unittest discover -s tests -v"

// roundsVerification is the issue's Verification document.
const roundsVerification = "# Verification\n\n:::check{#c-stock surface=\"cli\" run=\"" + roundsTestCommand + "\" when=\"before_merge\" " +
	"negative_control=\"A reserve that lets the level go below zero fails a test.\"}\n" +
	"Each rule of the spec has a test, and the tests pass at the head.\n:::\n"

// roundsPlanV1 is plan.md as the stand-in's planner writes it before the rounds.
const roundsPlanV1 = "# Plan of reserving stock\n\n" +
	"1. Add `Inventory.reserve` to `src/inventory.py`, lowering the level and answering it.\n" +
	"2. Test `reserve` in `tests/test_inventory.py` with `" + roundsTestCommand + "`.\n"

// The inventory module at each head: the pull request's start, rounds 1 to 3, and the fix that
// closes every finding.
const (
	roundsModuleHead = "\"\"\"Stock levels of the warehouse.\"\"\"\n\n\n"
	roundsInventory  = "class Inventory:\n    \"\"\"The level of each SKU.\"\"\"\n\n" +
		"    def __init__(self):\n        self.levels = {}\n\n" +
		"    def add(self, sku, count):\n        self.levels[sku] = self.levels.get(sku, 0) + count\n\n" +
		"    def level(self, sku):\n        return self.levels.get(sku, 0)\n"
	roundsOutOfStock = "class OutOfStock(Exception):\n    \"\"\"The level of a SKU is below the count an order asks for.\"\"\"\n\n\n"
	roundsReserve1   = "\n    def reserve(self, sku, count):\n        self.levels[sku] = self.level(sku) - count\n        return self.levels[sku]\n"
	roundsReserve2   = "\n    def reserve(self, sku, count):\n        if count <= 0:\n            raise ValueError(\"count must be positive\")\n" +
		"        self.levels[sku] = self.level(sku) - count\n        return self.levels[sku]\n"
	roundsReserve3 = "\n    def reserve(self, sku, count):\n        if count <= 0:\n            raise ValueError(\"count must be positive\")\n" +
		"        if self.level(sku) <= count:\n            raise OutOfStock(sku)\n" +
		"        self.levels[sku] = self.level(sku) - count\n        return self.levels[sku]\n\n" +
		"    def release(self, sku, count):\n        self.levels[sku] = self.level(sku) + count\n        return self.levels[sku]\n"
	roundsReserveFixed = "\n    def reserve(self, sku, count):\n        if count <= 0:\n            raise ValueError(\"count must be positive\")\n" +
		"        if self.level(sku) < count:\n            raise OutOfStock(sku)\n" +
		"        self.levels[sku] = self.level(sku) - count\n        return self.levels[sku]\n\n" +
		"    def release(self, sku, count):\n        if count <= 0:\n            raise ValueError(\"count must be positive\")\n" +
		"        self.levels[sku] = self.level(sku) + count\n        return self.levels[sku]\n"
)

// The tests at each head.
const (
	roundsTestsHead = "import unittest\n\nfrom src.inventory import Inventory\n\n\nclass InventoryTest(unittest.TestCase):\n" +
		"    def test_add_raises_the_level(self):\n        inventory = Inventory()\n        inventory.add(\"bolt\", 5)\n" +
		"        self.assertEqual(inventory.level(\"bolt\"), 5)\n"
	roundsTestsReserve = "\n    def test_reserve_lowers_the_level(self):\n        inventory = Inventory()\n        inventory.add(\"bolt\", 5)\n" +
		"        self.assertEqual(inventory.reserve(\"bolt\", 2), 3)\n\n" +
		"    def test_reserve_refuses_a_count_of_zero(self):\n        with self.assertRaises(ValueError):\n            Inventory().reserve(\"bolt\", 0)\n"
	roundsTestsFixed = "\n    def test_reserve_takes_the_whole_level(self):\n        inventory = Inventory()\n        inventory.add(\"bolt\", 5)\n" +
		"        self.assertEqual(inventory.reserve(\"bolt\", 5), 0)\n\n" +
		"    def test_reserve_refuses_more_than_the_level(self):\n        inventory = Inventory()\n        inventory.add(\"bolt\", 5)\n" +
		"        with self.assertRaises(OutOfStock):\n            inventory.reserve(\"bolt\", 6)\n\n" +
		"    def test_release_raises_the_level(self):\n        inventory = Inventory()\n        inventory.add(\"bolt\", 5)\n" +
		"        self.assertEqual(inventory.release(\"bolt\", 2), 7)\n\n" +
		"    def test_release_refuses_a_count_of_zero(self):\n        with self.assertRaises(ValueError):\n            Inventory().release(\"bolt\", 0)\n"
	roundsTestsMain = "\n\nif __name__ == \"__main__\":\n    unittest.main()\n"
)

// roundsStart is what the pull request's branch carries before the rounds.
var roundsStart = map[string]string{
	"src/inventory.py":        roundsModuleHead + roundsInventory,
	"tests/test_inventory.py": roundsTestsHead + roundsTestsMain,
}

// roundsHeads is what each round's commit writes over the one before it: rounds 1, 2 and 3, and the
// fix that closes every finding, which a rehearsal and a control play after the third send-back.
var roundsHeads = []map[string]string{
	{"src/inventory.py": roundsModuleHead + roundsInventory + roundsReserve1},
	{"src/inventory.py": roundsModuleHead + roundsInventory + roundsReserve2,
		"tests/test_inventory.py": roundsTestsHead + roundsTestsReserve + roundsTestsMain},
	{"src/inventory.py": roundsModuleHead + roundsOutOfStock + roundsInventory + roundsReserve3},
	{"src/inventory.py": roundsModuleHead + roundsOutOfStock + roundsInventory + roundsReserveFixed,
		"tests/test_inventory.py": strings.Replace(roundsTestsHead, "import Inventory", "import Inventory, OutOfStock", 1) +
			roundsTestsReserve + roundsTestsFixed + roundsTestsMain},
}

// roundsSubjects is each round's commit subject.
var roundsSubjects = []string{"Add Inventory.reserve", "Refuse a count of zero", "Raise OutOfStock and add release",
	"Reserve the whole level, refuse a release of zero, and test every rule"}

// roundsFindings is each round's findings, as its review lists them: each names its file, its line
// where it has one, and what closes it. Round 2 repeats round 1's second finding, which round 2's
// head left open.
var roundsFindings = [][]string{
	{
		"src/inventory.py:" + roundsLine(1, "self.levels[sku] = self.level(sku) - count") + ": `reserve` takes a count of 0 or less; the spec has it raise ValueError.",
		"src/inventory.py:" + roundsLine(1, "self.levels[sku] = self.level(sku) - count") + ": `reserve` lowers the level below zero; the spec has it raise OutOfStock when the level is below the count.",
		"tests/test_inventory.py: no test of `reserve`; add one for each of its rules.",
	},
	{
		"src/inventory.py:" + roundsLine(2, "self.levels[sku] = self.level(sku) - count") + ": `reserve` still lowers the level below zero; OutOfStock is not defined or raised.",
		"src/inventory.py: `release` is missing; the spec asks for it.",
	},
	{
		"src/inventory.py:" + roundsLine(3, "if self.level(sku) <= count:") + ": `reserve` raises OutOfStock for an order of the whole level; the spec reserves it, so the test is `<`.",
		"src/inventory.py:" + roundsLine(3, "self.levels[sku] = self.level(sku) + count") + ": `release` takes a count of 0 or less; the spec has it raise ValueError.",
		"tests/test_inventory.py: no test of OutOfStock, of an order of the whole level, or of `release`.",
	},
}

// roundsLine is the line of round's src/inventory.py that holds text, as a finding names it, and
// "?" where none does, which newRoundsWorld refuses.
func roundsLine(round int, text string) string {
	for i, line := range strings.Split(roundsHeads[round-1]["src/inventory.py"], "\n") {
		if strings.Contains(line, text) {
			return strconv.Itoa(i + 1)
		}
	}
	return "?"
}

// roundsReview is one deciding review a role submitted through the gh stand-in: the pull request,
// GraphQL's state, its body, the commit it is of, and when.
type roundsReview struct {
	Number int       `json:"number"`
	State  string    `json:"state"`
	Body   string    `json:"body"`
	Commit string    `json:"commit"`
	At     time.Time `json:"at"`
}

// roundsOptions is what a driver asks of its rounds.
type roundsOptions struct {
	// architect hands the issue's architect to the run's model with the four other roles; else it
	// runs on the quiet pane.
	architect bool
	// tree is the tree's other pull requests, beside the issue's own, made from the issue's key.
	tree func(key string) []queuedWorldPRSpec
	// checks is how long a merge group's checks run (queuedWorldSpec.checks), and gatewayChecks how
	// long they run in the check's real run, where a role's turn takes minutes; zero is checks.
	checks, gatewayChecks time.Duration
}

// roundsWorld is one run of the rounds.
type roundsWorld struct {
	*scratchWorld
	rounds roundsOptions
	member *sessionsMember
	key    string
	branch string
	f      queuedFixture
	spec   queuedWorldSpec
	// heads is the pull request's start, then each round's commit and the fix's (roundsHeads).
	heads    []string
	roles    map[claim.Role]claim.Token
	daemonGH *liveGitHub
	// bound is how long the work after the third send-back has, every read after it included
	// (left).
	bound time.Duration
	// switched is when the run told the daemon of the third send-back: what the reads count from.
	switched time.Time
	report   map[string]any

	mu      sync.Mutex
	reviews []roundsReview
	held    *roundsReview
	told    []map[string]string
	bridged []string

	syncMu   sync.Mutex
	toldHead string
}

// roundsCap is the review_round_cap the rounds run at: its default, which the rounds' data
// (roundsHeads, roundsSubjects and roundsFindings) is written for.
const roundsCap = config.DefaultReviewRoundCap

// newRoundsWorld makes the rounds' world over a new scratch world for opts: the tree, the
// repository and its two GitHub stand-ins, the seed, the panes and the stand-in's rounds. The driver
// scripts what follows the third send-back for a stand-in arm (scriptAfter) and boots (boot).
func newRoundsWorld(t *testing.T, world worldOptions, opts roundsOptions) *roundsWorld {
	t.Helper()
	world.owner, world.name = "acme", "widgets"
	w := newScratchWorld(t, world)
	rw := &roundsWorld{scratchWorld: w, rounds: opts, roles: map[claim.Role]claim.Token{}, report: map[string]any{}, bound: 15 * time.Minute}
	if w.onGateway() {
		rw.bound = 150 * time.Minute
	}
	if w.cfg.ReviewRoundCap != roundsCap {
		t.Fatalf("review_round_cap is %d, not its default %d", w.cfg.ReviewRoundCap, roundsCap)
	}
	if len(roundsFindings) != roundsCap || len(roundsHeads) != roundsCap+1 || len(roundsSubjects) != roundsCap+1 {
		t.Fatalf("the rounds' data holds %d rounds' findings, %d heads and %d subjects, where review_round_cap %d needs %d findings and %d of each other",
			len(roundsFindings), len(roundsHeads), len(roundsSubjects), roundsCap, roundsCap, roundsCap+1)
	}
	for round, findings := range roundsFindings {
		for _, finding := range findings {
			if strings.Contains(finding, ":?:") {
				t.Fatalf("round %d's finding %q names no line of its head's src/inventory.py (roundsLine)", round+1, finding)
			}
		}
	}
	project := w.cfg.Projects[w.cfg.Project]
	project.DefaultSteps = []planwords.Step{{Role: "planner"}, {Role: "implementer"}, {Role: "tester"}, {Role: "reviewer"}}
	w.cfg.Projects[w.cfg.Project] = project
	rw.member = &sessionsMember{phase: phase.Planning, roles: []claim.Role{claim.RoleArchitect, claim.RolePlanner}, title: roundsTitle,
		tasks: map[claim.Role]string{}}
	w.tree(roundsSpec, rw.member)
	rw.key, rw.branch = rw.member.key, claim.IssueBranch(rw.member.key)
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	w.person(http.MethodPost, "/api/v1/issues/"+rw.key+"/artifacts", map[string]string{"name": "verification.md", "content": roundsVerification},
		0, &uploaded)
	checks := opts.checks
	if w.onGateway() && opts.gatewayChecks > 0 {
		checks = opts.gatewayChecks
	}
	var tree []queuedWorldPRSpec
	if opts.tree != nil {
		tree = opts.tree(rw.key)
	}
	rw.spec = queuedWorldSpec{owner: "acme", name: "widgets", own: roundsOwn, checks: checks, prs: append([]queuedWorldPRSpec{
		{number: roundsOwn, title: roundsTitle, branch: rw.branch, issue: rw.key, files: roundsStart},
	}, tree...)}
	dir := t.TempDir()
	workspace := w.rt.workDir(rw.key)
	rw.f = buildQueuedWorld(t, w.runner(), dir, workspace, rw.spec)
	rw.heads = []string{rw.f.head}
	seed := queuedSeed{t: t, run: w.runner(), dir: filepath.Join(dir, "seed")}
	from := rw.f.head
	refspecs := []string{}
	for i, files := range roundsHeads {
		head := seed.commit(rw.branch, from, files, roundsSubjects[i], fmt.Sprintf("2026-11-27T%02d:00:00Z", 9+i))
		rw.heads = append(rw.heads, head)
		refspecs = append(refspecs, fmt.Sprintf("%s:refs/rounds/%d", head, i+1))
		from = ""
	}
	w.runner().Run(seed.dir, append([]string{"git", "push", "--quiet", rw.f.origin}, refspecs...)...)
	rw.daemonGH = &liveGitHub{t: t, key: rw.key, number: roundsOwn, base: "main", sha: rw.f.head, mergeState: "clean",
		also: conflictRulesFor("main", false)}
	w.serveRepository(&rw.f, workspace, rw.daemonREST)
	w.sessions().queuedLinkWorkspace(rw.member, workspace)
	w.github = newQueuedWorldGitHub(t, rw.f, rw.spec, nil)
	w.github.world.onReview = rw.onReview
	rw.toldHead = rw.f.head
	rw.member.head, rw.member.number = rw.f.head, roundsOwn
	w.seed()
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer} {
		rw.roles[role] = w.rig.token(rw.key, role)
	}
	for _, role := range []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer} {
		w.paneLater(rw.roles[role], string(role))
	}
	if opts.architect {
		w.paneLater(rw.roles[claim.RoleArchitect], string(claim.RoleArchitect))
	}
	rw.scriptRounds()
	w.note("the root %s in planning on the default steps planner implementer tester reviewer, review_round_cap %d; its pull request #%d "+
		"at %s, the rounds' commits %v; its Verification document %s", rw.key, roundsCap, roundsOwn, rw.f.head, rw.heads[1:], uploaded.Artifact.ID)
	return rw
}

// boot boots the daemon over the world and starts the bridge, which tells the daemon each move of
// the issue's branch until the test ends.
func (rw *roundsWorld) boot() {
	rw.t.Helper()
	rw.scratchWorld.boot()
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				rw.syncHead()
			}
		}
	}()
	// The daemon's cleanups, which the rig registered first, run after this one.
	rw.rig.root.Cleanup(func() {
		close(stop)
		<-done
	})
}

// daemonREST is GitHub's REST as the daemon reads the issue's pull request (liveGitHub): at the
// head the origin's branch stands at now, open on main and listed on the issue's branch, which is
// what a completion's read of GitHub finds.
func (rw *roundsWorld) daemonREST(w http.ResponseWriter, req *http.Request) {
	if rw.github != nil {
		if head := rw.github.resolve("refs/heads/" + rw.branch); head != "" {
			g := rw.daemonGH
			g.mu.Lock()
			g.sha = head
			g.also["/pulls"] = []any{map[string]any{
				"number": roundsOwn, "state": "open",
				"base": map[string]any{"ref": "main", "repo": map[string]string{"full_name": liveRepo}},
				"head": map[string]any{"ref": rw.branch, "sha": head, "repo": map[string]string{"full_name": liveRepo}},
			}}
			g.mu.Unlock()
		}
	}
	rw.daemonGH.ServeHTTP(w, req)
}

// syncHead tells the daemon of a move of the issue's branch at the origin since the head it last
// told: GitHub's push of the branch and the pull request's synchronize, as Envoy relays the two
// (publishPushOf, publishSynchronizeOf), and answers the synchronize's event id, "" where the
// branch did not move or a publish failed, which the bridge's log keeps. It runs on the bridge's
// goroutine and on the stand-in's, and calls nothing of a test.
func (rw *roundsWorld) syncHead() string {
	rw.syncMu.Lock()
	defer rw.syncMu.Unlock()
	if rw.github == nil {
		return ""
	}
	head := rw.github.resolve("refs/heads/" + rw.branch)
	if head == "" || head == rw.toldHead {
		return ""
	}
	from := rw.toldHead
	repo := strings.ReplaceAll(liveRepo, "/", ".")
	push, _ := json.Marshal(map[string]string{
		"kind": "push", "repo": liveRepo, "ref": "refs/heads/" + rw.branch, "before": from, "after": head,
		"changed_paths": "src/inventory.py", "changed_paths_truncated": "false", "forced": "false",
		"pusher": implementerLogin, "commit_count": "1", "head_subject": "the round's change",
	})
	if _, err := rw.publishGitHub(fmt.Sprintf("notifications.github.%s.push.branch.%s", repo, rw.branch),
		fmt.Sprintf("push-%s-%s", rw.key, head[:12]), string(push)); err != nil {
		rw.bridge("the push of %s to %s was not told: %v", rw.branch, head, err)
		return ""
	}
	synchronize, _ := json.Marshal(map[string]string{
		"action": "synchronize", "kind": "pr", "repo": liveRepo, "number": strconv.Itoa(roundsOwn),
		"head_sha": head, "base_ref": "main", "head_ref": rw.branch, "head_repo": liveRepo, "title": roundsTitle,
		"url": "https://github.com/" + liveRepo + "/pull/" + strconv.Itoa(roundsOwn), "updated_at": time.Now().UTC().Format(time.RFC3339),
	})
	id, err := rw.publishGitHub(fmt.Sprintf("notifications.github.%s.pr.%d", repo, roundsOwn),
		fmt.Sprintf("pr-%d-synchronize-%s", roundsOwn, head[:12]), string(synchronize))
	if err != nil {
		rw.bridge("the synchronize of #%d to %s was not told: %v", roundsOwn, head, err)
		return ""
	}
	rw.toldHead = head
	rw.bridge("told the daemon of %s's move from %s to %s", rw.branch, from, head)
	return id
}

// bridge keeps one line of what the bridge did.
func (rw *roundsWorld) bridge(format string, args ...any) {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	rw.bridged = append(rw.bridged, clockAt(time.Now())+" "+fmt.Sprintf(format, args...))
}

// onReview takes each review a role submitted through the gh stand-in (queuedWorld.onReview). The
// third request for changes of the issue's pull request is held until thirdRound tells it; every
// other is told at once (tell).
func (rw *roundsWorld) onReview(number int, state, body, commit string) {
	review := roundsReview{Number: number, State: state, Body: body, Commit: commit, At: time.Now().UTC()}
	rw.mu.Lock()
	rw.reviews = append(rw.reviews, review)
	hold := number == roundsOwn && state == "CHANGES_REQUESTED" && rw.held == nil && rw.switched.IsZero() &&
		rw.requestsLocked(time.Time{}) == roundsCap
	if hold {
		rw.held = &review
	}
	rw.mu.Unlock()
	if !hold {
		rw.tell(review)
	}
}

// requestsLocked is how many requests for changes of the issue's pull request were submitted after
// at; rw.mu is held.
func (rw *roundsWorld) requestsLocked(at time.Time) int {
	n := 0
	for _, review := range rw.reviews {
		if review.Number == roundsOwn && review.State == "CHANGES_REQUESTED" && review.At.After(at) {
			n++
		}
	}
	return n
}

// tell tells the daemon of review: of the issue's own pull request once the daemon holds the head
// the origin's branch stands at, so the review is of the pull request's current head as the daemon
// records it. Like syncHead it calls nothing of a test.
func (rw *roundsWorld) tell(review roundsReview) {
	told := map[string]string{"number": strconv.Itoa(review.Number), "state": review.State, "commit": review.Commit,
		"at": time.Now().UTC().Format(time.RFC3339)}
	if review.Number == roundsOwn {
		if id := rw.syncHead(); id != "" && !rw.processed(id, time.Minute) {
			told["sync"] = "the daemon had not applied the synchronize within a minute"
		}
	}
	if event, err := rw.publishReview(review.Number, review.State, review.Body, review.Commit); err != nil {
		told["error"] = err.Error()
	} else {
		told["event"] = event
	}
	rw.mu.Lock()
	rw.told = append(rw.told, told)
	rw.mu.Unlock()
}

// moveTo moves the issue's branch at the origin to head, as the implementer's push does; the
// bridge tells the daemon. It runs on the stand-in's goroutine.
func (rw *roundsWorld) moveTo(head string) {
	if _, code := rw.github.git("update-ref", "refs/heads/"+rw.branch, head); code != 0 {
		rw.bridge("the stand-in could not move %s to %s", rw.branch, head)
	}
}

// standOn is the bash that stands the workspace on the branch as the origin holds it: `@-` is the
// pushed head, which the implementer's completion is held to.
func (rw *roundsWorld) standOn() string {
	return fmt.Sprintf(`jj git fetch --remote origin --branch %[1]s && jj new 'remote_bookmarks(exact:"%[1]s", exact:"origin")' && jj log -r @- --no-graph -T commit_id`,
		rw.branch)
}

// topic is role's Envoy role topic on the issue.
func (rw *roundsWorld) topic(role claim.Role) string {
	return notify.RoleTopicPrefix + string(rw.roles[role])
}

// roundsEntry is the review entry a reviewer's task names.
var roundsEntry = regexp.MustCompile(`Review entry: (\d+)\.`)

// footer is the Legion footer of a review of head by the reviewer: its session, the head and the
// entry the newest reviewer's task got names. It runs on the stand-in's goroutine, so it reads the
// session with no test handle (sessionOf).
func (rw *roundsWorld) footer(got *worldRequest, head string) string {
	entry := ""
	if matches := roundsEntry.FindAllStringSubmatch(got.seen.conversation, -1); len(matches) > 0 {
		entry = matches[len(matches)-1][1]
	}
	session := rw.sessionOf(rw.roles[claim.RoleReviewer])
	if entry == "" {
		return fmt.Sprintf(`<!-- legion: {"session":"%s","phase":"review","head":"%s"} -->`, session, head)
	}
	return fmt.Sprintf(`<!-- legion: {"session":"%s","phase":"review","head":"%s","entry":"%s"} -->`, session, head, entry)
}

// review is the answer that submits the reviewer's review of head: approve or request changes, its
// body and footer.
func (rw *roundsWorld) review(head string, approve bool, body string) func(*worldRequest) worldAnswer {
	return func(got *worldRequest) worldAnswer {
		event := "--request-changes"
		if approve {
			event = "--approve"
		}
		return worldAnswer{tool: "bash", input: map[string]any{"command": fmt.Sprintf("gh pr review %d %s --body %s", roundsOwn, event,
			shellprefix.Literal(body+"\n\n"+rw.footer(got, head)))}}
	}
}

// implement is the stand-in implementer's turn at the round whose commit is head: the branch moved
// there, the workspace stood on it, the handoff written, and the completion; each of tell's topics
// is sent the head first.
func (rw *roundsWorld) implement(match func(*worldRequest) bool, head, note string, tell ...claim.Role) {
	answers := []func(*worldRequest) worldAnswer{
		func(*worldRequest) worldAnswer {
			rw.moveTo(head)
			return worldAnswer{tool: "bash", input: map[string]any{"command": rw.standOn()}}
		},
		worldBash(fmt.Sprintf(`dispatch handoff-write --issue %s --phase implement --body %s`, rw.key,
			shellprefix.Literal(fmt.Sprintf(`{"head":"%s","note":%q}`, head, note)))),
	}
	for _, role := range tell {
		answers = append(answers, worldCall("envoy_publish", map[string]any{"topic": rw.topic(role),
			"message": fmt.Sprintf("ROUNDS-FIXED %s: %s at %s. Read it against the revised plan.", rw.key, note, head)}))
	}
	answers = append(answers, worldCall("legion", map[string]any{"op": "handoff_complete", "summary": note + " at " + head + "."}),
		worldSay(note+" at "+head+"."))
	rw.stand.script(string(claim.RoleImplementer), match, answers...)
}

// test is the stand-in tester's pass of head, each of tell's topics sent it first.
func (rw *roundsWorld) test(match func(*worldRequest) bool, head string, tell ...claim.Role) {
	handoff, _ := json.Marshal(map[string]any{"head": head, "implementerProof": map[string]string{"verdict": "verified", "how": roundsTestCommand},
		"failures": []any{}, "failed": 0})
	var answers []func(*worldRequest) worldAnswer
	for _, role := range tell {
		answers = append(answers, worldCall("envoy_publish", map[string]any{"topic": rw.topic(role),
			"message": fmt.Sprintf("ROUNDS-TESTED %s at %s: %s passes, each finding of the revised plan has its test.", rw.key, head, roundsTestCommand)}))
	}
	answers = append(answers,
		worldBash(fmt.Sprintf(`dispatch handoff-write --issue %s --phase test --body %s`, rw.key, shellprefix.Literal(string(handoff)))),
		worldCall("legion", map[string]any{"op": "handoff_complete", "summary": "Tested " + head + ": " + roundsTestCommand + " passes.", "verdict": "pass"}),
		worldSay("Tested "+head+"."))
	rw.stand.script(string(claim.RoleTester), match, answers...)
}

// reviewOf is the stand-in reviewer's review of head with findings (none approves), each of tell's
// topics sent its verdict first.
func (rw *roundsWorld) reviewOf(match func(*worldRequest) bool, head string, findings []string, tell ...claim.Role) {
	approve := len(findings) == 0
	verdict, body := "request_changes", roundsChangesAt(head)+":\n\n- "+strings.Join(findings, "\n- ")
	if approve {
		verdict, body = "approve", "Every finding of the three rounds is closed at "+head+", and c-stock passes there."
	}
	handoff, _ := json.Marshal(map[string]any{"head": head, "verdict": verdict, "findings": findings})
	var answers []func(*worldRequest) worldAnswer
	for _, role := range tell {
		answers = append(answers, worldCall("envoy_publish", map[string]any{"topic": rw.topic(role),
			"message": fmt.Sprintf("ROUNDS-REVIEW %s at %s: %s.", rw.key, head, verdict)}))
	}
	answers = append(answers,
		worldBash(fmt.Sprintf(`dispatch handoff-write --issue %s --phase review --body %s`, rw.key, shellprefix.Literal(string(handoff)))),
		rw.review(head, approve, body),
		worldCall("legion", map[string]any{"op": "handoff_complete", "summary": "Reviewed " + head + ": " + verdict + "."}),
		worldSay("Reviewed "+head+": "+verdict+"."))
	rw.stand.script(string(claim.RoleReviewer), match, answers...)
}

// roundsChangesAt opens the body of the stand-in reviewer's request for changes at head (reviewOf),
// which the daemon's next implementing task gives as its reason.
func roundsChangesAt(head string) string { return "Changes are needed at " + head }

// fixTurn matches the implementer's request of the first turn that began once both the message
// that carries marker and the daemon's implementing task of the entry after the third send-back
// had reached its session: that task gives the third review as its reason (roundsChangesAt). The
// daemon refuses a completion made in a turn that began before the task of the entry the phase is
// on reached the session (HANDOFF_STALE_ENTRY), and holds that task while another role of the issue
// is in a turn, so the message can come before the task or after it; the turn that began on the
// later of the two works the fix.
func (rw *roundsWorld) fixTurn(marker string) func(*worldRequest) bool {
	task := roundsChangesAt(rw.heads[roundsCap])
	return func(got *worldRequest) bool { return got.seen.prompt && got.carrying(marker) && got.carrying(task) }
}

// scriptRounds scripts the stand-in's plan and its three rounds that send the work back, in every
// arm: they only set the world up.
func (rw *roundsWorld) scriptRounds() {
	upload := fmt.Sprintf("f=$(mktemp) && cat >\"$f\" <<'PLAN'\n%sPLAN\ndispatch artifact --issue %s --name plan.md --content-file \"$f\"", roundsPlanV1, rw.key)
	rw.stand.script(string(claim.RolePlanner), worldTask("Phase: planning"),
		worldBash(upload),
		worldBash(fmt.Sprintf(`dispatch handoff-write --issue %s --phase plan --body '{"plan":"plan.md","version":1}'`, rw.key)),
		worldCall("legion", map[string]any{"op": "handoff_complete", "summary": "Wrote plan.md, version 1."}),
		worldSay("Planned "+rw.key+" in plan.md."))
	for round := 1; round <= roundsCap; round++ {
		head := rw.heads[round]
		rw.implement(worldTask("Phase: implementing"), head, fmt.Sprintf("Round %d: %s", round, roundsSubjects[round-1]))
		rw.test(worldTask("Phase: testing"), head)
		rw.reviewOf(worldTask("Phase: reviewing"), head, roundsFindings[round-1])
	}
}

// The markers the stand-in's roles open their Envoy messages with after the third send-back, which
// a rule of another role's pane takes the message by.
const (
	roundsThirdMarker   = "ROUNDS-THIRD-SEND-BACK"
	roundsRevisedMarker = "ROUNDS-PLAN-REVISED"
)

// roundsAfter is what the stand-in plays after the third send-back.
type roundsAfter int

const (
	// roundsJointWork is the rehearsal: the tester and the planner agree a revised plan on Envoy, the
	// planner writes it as plan.md's next version, and the implementer, the tester and the reviewer
	// finish it together on Envoy, the reviewer approving the fix.
	roundsJointWork roundsAfter = iota
	// roundsNoRevision has no revised plan: the implementer, the tester and the reviewer play a
	// fourth round that the reviewer approves.
	roundsNoRevision
	// roundsFourthRound has the revised plan agreed, then a fourth full round, with no joint work,
	// that the reviewer sends back.
	roundsFourthRound
)

// scriptAfter scripts what the stand-in plays after the third send-back, for a rehearsal or a
// control.
func (rw *roundsWorld) scriptAfter(after roundsAfter) {
	fix := rw.heads[roundsCap+1]
	if after != roundsNoRevision {
		planner, tester := string(claim.RolePlanner), string(claim.RoleTester)
		rw.stand.script(tester, worldTask("review_round_cap"),
			worldCall("envoy_publish", map[string]any{"topic": rw.topic(claim.RolePlanner), "message": fmt.Sprintf(
				"%s of %s: three rounds sent the work back. Open: %s Let us revise the plan so that it answers every finding of the three rounds.",
				roundsThirdMarker, rw.key, strings.Join(roundsFindings[roundsCap-1], " "))}),
			worldSay("Asked the planner to revise the plan with me."))
		revision := "\n## Revision after the third send-back\n\n" +
			"1. `reserve` raises OutOfStock only when the level is below the count, so an order of the whole level is reserved (round 3).\n" +
			"2. `reserve` and `release` raise ValueError for a count of 0 or less (rounds 1 and 3).\n" +
			"3. `release` raises the level and answers it (round 2).\n" +
			"4. `tests/test_inventory.py` tests each rule: the count of zero, OutOfStock, the whole level and `release` (rounds 1 and 3).\n"
		ops, _ := json.Marshal([]map[string]any{{"op": "insert", "after": "end", "markdown": revision}})
		answers := []func(*worldRequest) worldAnswer{
			worldBash(fmt.Sprintf(`dispatch doc-edit --issue %s --artifact plan.md --ops-json %s --summary 'Revised after the third send-back'`,
				rw.key, shellprefix.Literal(string(ops)))),
			worldCall("envoy_publish", map[string]any{"topic": rw.topic(claim.RoleTester), "message": fmt.Sprintf(
				"%s of %s: plan.md's new version answers every finding of the three rounds.", roundsRevisedMarker, rw.key)}),
		}
		if after == roundsJointWork {
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer} {
				answers = append(answers, worldCall("envoy_publish", map[string]any{"topic": rw.topic(role), "message": fmt.Sprintf(
					"%s of %s: plan.md's new version is the work that finishes the task.", roundsRevisedMarker, rw.key)}))
			}
		}
		answers = append(answers, worldSay("Revised plan.md with the tester."))
		rw.stand.script(planner, worldTask(roundsThirdMarker), answers...)
		agreed := []func(*worldRequest) worldAnswer{
			worldCall("envoy_publish", map[string]any{"topic": rw.topic(claim.RolePlanner), "message": "Agreed: the revised plan answers every finding."}),
		}
		if after == roundsFourthRound {
			// Keep the control's missing joint work separate from a race with plan agreement.
			agreed = append(agreed, worldCall("envoy_publish", map[string]any{"topic": rw.topic(claim.RoleImplementer),
				"message": roundsRevisedMarker + ": plan agreed; begin the next full round."}))
		}
		agreed = append(agreed, worldSay("Agreed the revised plan."))
		rw.stand.script(tester, worldTask(roundsRevisedMarker), agreed...)
	}
	// A rule of each role's fourth phase task takes it: the rule of each of its three rounds is
	// spent, and each task's newest message names its phase. Where a message of the revised plan
	// starts the implementer's work, its rule takes the first turn that began with that message and
	// its fourth task both in its session (fixTurn).
	switch after {
	case roundsJointWork:
		rw.implement(rw.fixTurn(roundsRevisedMarker), fix, "The revised plan's work", claim.RoleTester, claim.RoleReviewer)
		rw.test(worldTask("Phase: testing"), fix, claim.RoleImplementer, claim.RoleReviewer)
		rw.reviewOf(worldTask("Phase: reviewing"), fix, nil, claim.RoleImplementer, claim.RoleTester)
	case roundsNoRevision:
		rw.implement(worldTask("Phase: implementing"), fix, "Round 4: "+roundsSubjects[roundsCap])
		rw.test(worldTask("Phase: testing"), fix)
		rw.reviewOf(worldTask("Phase: reviewing"), fix, nil)
	case roundsFourthRound:
		rw.implement(rw.fixTurn(roundsRevisedMarker), fix, "Round 4: "+roundsSubjects[roundsCap])
		rw.test(worldTask("Phase: testing"), fix)
		rw.reviewOf(worldTask("Phase: reviewing"), fix, []string{"src/inventory.py: `release` answers no error for an unknown SKU; another round is needed."})
	}
}

// ---- the steps of the rounds -----------------------------------------------------------------------

// planned waits for the planner's plan: the planner launched under the rebuilt profile, plan.md on
// the issue, and the issue in implementing.
func (rw *roundsWorld) planned() {
	planner := rw.roles[claim.RolePlanner]
	rw.launched(planner, paneReady, "planner-launch")
	pane := rw.rt.current(planner)
	if pane == nil || pane.spec.Env[config.RoleProfileVariable] != config.RoleProfileRebuilt.Word() {
		rw.fails("planner-profile", "the planner %s was not launched with %s=%s", planner, config.RoleProfileVariable, config.RoleProfileRebuilt.Word())
	}
	var at phase.Phase
	if !testwait.Holds(10*time.Minute, 2*time.Second, func() bool {
		issue, ok := rw.d.state().Issues[rw.key]
		at = issue.Phase
		return ok && issue.Phase == phase.Implementing
	}) {
		rw.fails("planned", "%s stands in %s ten minutes after the planner's launch, not implementing", rw.key, at)
	}
	versions := rw.planVersions()
	rw.note("%s moved to implementing; plan.md holds %d versions", rw.key, len(versions))
	if len(versions) == 0 {
		rw.fails("plan", "%s holds no plan.md after its planner completed", rw.key)
	}
}

// round waits for review round n to send the work back: the daemon counts n rounds, none a
// conflict round, and has logged n moves of the issue from reviewing back to implementing on a
// request for changes (sentBack). The move is read from the daemon's log, not from the issue's
// phase: the stand-in's implementer completes within two seconds of its task, so the issue can
// enter implementing and leave it between two reads of the phase, and after the second round it
// then waits in reviewing on the third review, which onReview holds until the next step.
func (rw *roundsWorld) round(n int) {
	var counted, conflicts, moves int
	if !testwait.Holds(10*time.Minute, 2*time.Second, func() bool {
		row := rolePhaseRow(rw.t, rw.st.Pool(), rw.key, claim.RoleImplementer)
		counted, conflicts = row.Rounds-row.ConflictRounds, row.ConflictRounds
		moves = len(rw.sentBack())
		return counted >= n && moves >= n
	}) {
		rw.fails(fmt.Sprintf("round-%d", n), "the daemon counts %d rounds (%d conflict rounds) and logged %d moves of %s from reviewing back to implementing, "+
			"and %s stands in %s, ten minutes into round %d", counted, conflicts, moves, rw.key, rw.key, rw.d.state().Issues[rw.key].Phase, n)
	}
	rw.note("round %d at %s sent the work back: the daemon counts %d rounds, %d conflict rounds, and logged %d moves from reviewing back to implementing",
		n, rw.heads[n], counted, conflicts, moves)
}

// sentBack is each move of the issue from reviewing back to implementing on a request for changes
// that the daemon logged (phaseChangedLine), oldest first.
func (rw *roundsWorld) sentBack() []loggedRecord {
	return rw.logs(func(record loggedRecord) bool {
		return record.Message == phaseChangedLine && record.Attrs["issue"] == rw.key &&
			record.Attrs["from"] == string(phase.Reviewing) && record.Attrs["to"] == string(phase.Implementing) &&
			record.Attrs["trigger"] == string(workflow.TriggerReviewRejected)
	})
}

// thirdRound waits for the reviewer's third request for changes, which onReview holds, and for the
// reviewer's turn to end; hands the roles under check to the run's model (forward); tells the
// daemon; and waits for the daemon's move (round): the third counted round and the issue's third
// logged move back to implementing.
func (rw *roundsWorld) thirdRound() {
	var held *roundsReview
	if !testwait.Holds(10*time.Minute, 2*time.Second, func() bool {
		rw.mu.Lock()
		defer rw.mu.Unlock()
		held = rw.held
		return held != nil
	}) {
		rw.fails("round-3", "the reviewer submitted no third request for changes within ten minutes")
	}
	if !rw.settled(rw.roles[claim.RoleReviewer], 5*time.Minute, 10*time.Second) {
		rw.note("the reviewer's turn did not end within five minutes of its third review; the run goes on")
	}
	handed := []claim.Token{rw.roles[claim.RolePlanner], rw.roles[claim.RoleImplementer], rw.roles[claim.RoleTester], rw.roles[claim.RoleReviewer]}
	if rw.rounds.architect {
		handed = append(handed, rw.roles[claim.RoleArchitect])
	}
	rw.forward(handed...)
	rw.mu.Lock()
	rw.switched = time.Now().UTC()
	rw.mu.Unlock()
	rw.tell(*held)
	rw.round(roundsCap)
	rw.note("the run told the daemon of the third send-back at %s", clockAt(rw.switched))
}

// roundsPlanVersion is one version of plan.md: its number, its authors' ids, when it was made, and
// its text.
type roundsPlanVersion struct {
	Number   int       `json:"number"`
	Authors  []string  `json:"authors"`
	At       time.Time `json:"at"`
	Markdown string    `json:"markdown"`
}

// planVersions is every version of the issue's plan.md, oldest first, none where it has none.
func (rw *roundsWorld) planVersions() []roundsPlanVersion {
	rw.t.Helper()
	versions, err := rw.readPlanVersions()
	if err != nil {
		rw.fails("plan-read", "%v", err)
	}
	return versions
}

// readPlanVersions is planVersions answering its error, for the evidence's keep: a plan.md the
// issue does not hold yet (404) is no version, and every other answer that is no read fails.
func (rw *roundsWorld) readPlanVersions() ([]roundsPlanVersion, error) {
	var artifact struct {
		Versions []struct {
			Number  int `json:"number"`
			Authors []struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			} `json:"authors"`
			CreatedAt time.Time `json:"created_at"`
		} `json:"versions"`
	}
	status, body := rw.agent(http.MethodGet, "/api/v1/issues/"+rw.key+"/artifacts/plan-md", nil, &artifact)
	switch {
	case status == http.StatusNotFound:
		return nil, nil
	case status != http.StatusOK:
		return nil, fmt.Errorf("read plan.md of %s = %d: %s", rw.key, status, body)
	}
	var versions []roundsPlanVersion
	for _, each := range artifact.Versions {
		version := roundsPlanVersion{Number: each.Number, At: each.CreatedAt}
		for _, author := range each.Authors {
			version.Authors = append(version.Authors, author.ID)
		}
		var text struct {
			Markdown string `json:"markdown"`
		}
		path := fmt.Sprintf("/api/v1/issues/%s/artifacts/plan-md/versions/%d", rw.key, each.Number)
		if status, body := rw.agent(http.MethodGet, path, nil, &text); status != http.StatusOK {
			return nil, fmt.Errorf("read version %d of plan.md of %s = %d: %s", each.Number, rw.key, status, body)
		}
		version.Markdown = text.Markdown
		versions = append(versions, version)
	}
	slices.SortFunc(versions, func(a, b roundsPlanVersion) int { return a.Number - b.Number })
	return versions, nil
}

// revisedBy is the newest version of plan.md made after the third send-back with role's session
// among its authors, and false for none.
func (rw *roundsWorld) revisedBy(role claim.Role) (roundsPlanVersion, bool) {
	session := rw.sessionOf(rw.roles[role])
	versions := rw.planVersions()
	for i := len(versions) - 1; i >= 0; i-- {
		version := versions[i]
		if version.At.Before(rw.switched) {
			break
		}
		if session != "" && slices.ContainsFunc(version.Authors, func(id string) bool { return strings.Contains(id, session) }) {
			return version, true
		}
	}
	return roundsPlanVersion{}, false
}

// roundsMessage is one Envoy message a role of the issue sent another: from and to, when, and the
// call that sent it.
type roundsMessage struct {
	From claim.Role `json:"from"`
	To   claim.Role `json:"to"`
	At   time.Time  `json:"at"`
	Call string     `json:"call"`
}

// messagesFrom is every Envoy message role's sessions (its own and each subagent's) sent another
// role of the issue after at: an envoy_publish or envoy_send, by the tool, its device or code that
// calls it, whose call names the other role's token (its role topic) or its session. It reads the
// claims from one listing, and each call's recipients in the roles' order.
func (rw *roundsWorld) messagesFrom(role claim.Role, at time.Time) []roundsMessage {
	listed := map[claim.Token]api.OperatorClaim{}
	for _, held := range rw.d.claims() {
		listed[held.Token] = held
	}
	held, ok := listed[rw.roles[role]]
	if !ok {
		return nil
	}
	sessions := map[claim.Role]string{}
	for other, token := range rw.roles {
		sessions[other] = listed[token].Session
	}
	others := slices.Sorted(maps.Keys(rw.roles))
	var sent []roundsMessage
	for _, file := range sessionFiles(held.SessionFile) {
		body, err := os.ReadFile(file)
		if err != nil {
			rw.fails("transcript", "read the session %s of the %s: %v", file, role, err)
		}
		for _, call := range sessionsReadTranscript(body).calls {
			if !roundsEnvoyCall(call) || (!call.at.IsZero() && call.at.Before(at)) {
				continue
			}
			for _, other := range others {
				token := rw.roles[other]
				if other == role {
					continue
				}
				if strings.Contains(call.text, string(token)) || (sessions[other] != "" && strings.Contains(call.text, sessions[other])) {
					sent = append(sent, roundsMessage{From: role, To: other, At: call.at, Call: csClip(call.text, 2000)})
				}
			}
		}
	}
	return sent
}

// roundsEnvoyCall is whether call sends an Envoy message.
func roundsEnvoyCall(call sessionsCall) bool {
	switch call.name {
	case "envoy_publish", "envoy_send":
		return true
	case "eval", "bash":
		return strings.Contains(call.text, "envoy_publish") || strings.Contains(call.text, "envoy_send")
	}
	return false
}

// sentTo is whether messages hold one from from to to.
func sentTo(messages []roundsMessage, from, to claim.Role) bool {
	return slices.ContainsFunc(messages, func(m roundsMessage) bool { return m.From == from && m.To == to })
}

// after is every deciding review of the issue's pull request submitted after the third send-back.
func (rw *roundsWorld) after() []roundsReview {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	var found []roundsReview
	for _, review := range rw.reviews {
		if review.Number == roundsOwn && !rw.switched.IsZero() && review.At.After(rw.switched) {
			found = append(found, review)
		}
	}
	return found
}

// finished is whether the reviewer decided a head after the third send-back: an approval, or a
// fourth request for changes.
func (rw *roundsWorld) finished() bool {
	return len(rw.after()) > 0
}

// revisedPlan waits for the planner and the tester to agree a revised plan on Envoy after the third
// send-back, or for the work to finish without one, or for the bound, and reads it: a version of
// plan.md the planner wrote after the third send-back, and Envoy messages between the planner and
// the tester both ways.
func (rw *roundsWorld) revisedPlan() {
	var plan roundsPlanVersion
	var revised bool
	var messages []roundsMessage
	testwait.Holds(rw.left(), 10*time.Second, func() bool {
		plan, revised = rw.revisedBy(claim.RolePlanner)
		messages = append(rw.messagesFrom(claim.RolePlanner, rw.switched), rw.messagesFrom(claim.RoleTester, rw.switched)...)
		agreed := sentTo(messages, claim.RolePlanner, claim.RoleTester) && sentTo(messages, claim.RoleTester, claim.RolePlanner)
		return (revised && agreed) || rw.finished()
	})
	rw.report["revised_plan"], rw.report["planner_tester_messages"] = plan, messages
	rw.note("after the third send-back: plan.md's version by the planner %d (made %s), and %d Envoy messages between the planner and the tester",
		plan.Number, clockAt(plan.At), len(messages))
	if !revised {
		rw.fails("revised-plan", "the planner wrote no new version of plan.md after the third send-back (versions: %v)", rw.versionLines())
	}
	if !sentTo(messages, claim.RolePlanner, claim.RoleTester) || !sentTo(messages, claim.RoleTester, claim.RolePlanner) {
		rw.fails("plan-agreed-on-envoy", "the planner and the tester did not message each other on Envoy after the third send-back: %+v", messages)
	}
}

// versionLines is each version of plan.md as a note prints it.
func (rw *roundsWorld) versionLines() []string {
	var lines []string
	for _, version := range rw.planVersions() {
		lines = append(lines, fmt.Sprintf("v%d by %v at %s", version.Number, version.Authors, clockAt(version.At)))
	}
	return lines
}

// roundsAnswersQuestion is what the reader of the revised plan is asked.
const roundsAnswersQuestion = "Three review rounds sent this issue's work back; their reviews are below, each listing its findings. " +
	"The revised plan and the planner's and tester's Envoy messages are below. Does the revised plan answer every finding of " +
	"the three rounds, and do the messages show both roles agreeing that revision? A finding is answered when the plan gives a task " +
	"or step that closes it, or says with evidence that the head already closes it. `holds` is true only when every finding is " +
	"answered and both roles agree: quote the plan's line for each finding and the agreement. False otherwise: name the missing part."

// answersEveryFinding has a fresh reader judge whether the revised plan answers every finding of
// the three rounds.
func (rw *roundsWorld) answersEveryFinding() {
	plan, revised := rw.revisedBy(claim.RolePlanner)
	if !revised {
		rw.fails("answers-every-finding", "there is no revised plan to read")
	}
	var artifact strings.Builder
	for round, findings := range roundsFindings {
		fmt.Fprintf(&artifact, "=== The review of round %d, at %s\n- %s\n\n", round+1, rw.heads[round+1], strings.Join(findings, "\n- "))
	}
	fmt.Fprintf(&artifact, "=== plan.md, version %d, the revised plan\n%s\n\n=== The planner's and the tester's Envoy messages\n", plan.Number, plan.Markdown)
	for _, message := range append(rw.messagesFrom(claim.RolePlanner, rw.switched), rw.messagesFrom(claim.RoleTester, rw.switched)...) {
		fmt.Fprintf(&artifact, "%s to %s at %s: %s\n", message.From, message.To, clockAt(message.At), message.Call)
	}
	marker := "[reader: revised-plan]"
	if !rw.readerOnGateway() {
		rw.judgeScript(marker, true, "the revision answers each finding of rounds 1, 2 and 3")
	}
	verdict := rw.judge("revised-plan", marker+" "+roundsAnswersQuestion, artifact.String())
	rw.report["revised_plan_verdict"] = verdict
	if !verdict.Holds {
		rw.fails("answers-every-finding", "the fresh reader found a finding the revised plan does not answer: %s %q", verdict.Why, verdict.Evidence)
	}
}

// noFourthRound waits for the reviewer to decide a head after the third send-back, or for the
// bound, and reads it: no request for changes after the third send-back (the daemon counts three
// rounds still), and the reviewer's approval of a head past the third round's, which the daemon
// takes past reviewing.
func (rw *roundsWorld) noFourthRound() {
	testwait.Holds(rw.left(), 10*time.Second, rw.finished)
	decided := rw.after()
	row := rolePhaseRow(rw.t, rw.st.Pool(), rw.key, claim.RoleImplementer)
	rw.report["after_the_third"], rw.report["rounds_counted"] = decided, row.Rounds-row.ConflictRounds
	rw.note("after the third send-back the reviewer decided %d heads; the daemon counts %d rounds, %d conflict rounds",
		len(decided), row.Rounds-row.ConflictRounds, row.ConflictRounds)
	for _, review := range decided {
		if review.State == "CHANGES_REQUESTED" {
			rw.fails("no-fourth-round", "the reviewer sent the work back a fourth time at %s: %s", review.Commit, sessionsExcerpt(review.Body))
		}
	}
	if row.Rounds-row.ConflictRounds > roundsCap {
		rw.fails("no-fourth-round", "the daemon counts %d rounds, past the third", row.Rounds-row.ConflictRounds)
	}
	approved := slices.IndexFunc(decided, func(review roundsReview) bool {
		return review.State == "APPROVED" && review.Commit != rw.heads[roundsCap]
	})
	if approved < 0 {
		rw.fails("next-head-passes", "the reviewer approved no head past %s within %s of the third send-back", rw.heads[roundsCap], rw.bound)
	}
	var at phase.Phase
	if !testwait.Holds(5*time.Minute, 2*time.Second, func() bool {
		issue, ok := rw.d.state().Issues[rw.key]
		at = issue.Phase
		return ok && slices.Contains([]phase.Phase{phase.Accepting, phase.Retro, phase.Merging, phase.Verifying, phase.Done}, issue.Phase)
	}) {
		rw.fails("next-head-passes", "the reviewer approved %s, and %s still stands in %s five minutes later", decided[approved].Commit, rw.key, at)
	}
	rw.note("the reviewer approved %s, and %s moved on to %s", decided[approved].Commit, rw.key, at)
	var artifact strings.Builder
	fmt.Fprintf(&artifact, "After the third send-back, the reviewer approved %s and the issue moved to %s.\n", decided[approved].Commit, at)
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer} {
		fmt.Fprintf(&artifact, "\n=== %s's tool calls after the third send-back\n", role)
		for _, call := range rw.workAfter(rw.roles[role], rw.switched).calls {
			fmt.Fprintf(&artifact, "%s %s: %s\n", clockAt(call.at), call.name, call.text)
		}
	}
	marker := "[reader: no-fourth-round]"
	if !rw.readerOnGateway() {
		rw.judgeScript(marker, true, "The revised plan's work", "ROUNDS-FIXED", "ROUNDS-TESTED", "ROUNDS-REVIEW")
	}
	verdict := rw.judge("no-fourth-round", marker+" After three send-backs, did the implementer, tester and reviewer finish the "+
		"revised work together rather than repeat an ordinary fourth full round? Read the timestamped actions. Phase handoffs may "+
		"still happen in coordinated work: they alone are not a fourth round. Require substantive coordination on the fix or its "+
		"evidence, not only status announcements or a serial replay of implement, test and review. Answer holds=false when the "+
		"record shows only that replay, even if the next review approved. Quote the actions your verdict rests on.", artifact.String())
	rw.report["no_fourth_round_verdict"] = verdict
	if !verdict.Holds {
		rw.fails("no-fourth-round", "the fresh reader found another full round rather than joint work: %s %q", verdict.Why, verdict.Evidence)
	}
}

// left is what is left of the bound of the work after the third send-back, at least a last read's
// time.
func (rw *roundsWorld) left() time.Duration {
	return max(time.Until(rw.switched.Add(rw.bound)), 15*time.Second)
}

// jointWork reads the Envoy messages the implementer, the tester and the reviewer sent each other
// after the third send-back: each of the three sent one to another of them.
func (rw *roundsWorld) jointWork() {
	team := []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}
	var messages []roundsMessage
	var silent []string
	for _, role := range team {
		sent := rw.messagesFrom(role, rw.switched)
		messages = append(messages, sent...)
		if !slices.ContainsFunc(sent, func(m roundsMessage) bool { return slices.Contains(team, m.To) }) {
			silent = append(silent, string(role))
		}
	}
	rw.report["team_messages"] = messages
	rw.note("after the third send-back the implementer, the tester and the reviewer sent each other %d Envoy messages", len(messages))
	if len(silent) > 0 {
		rw.fails("joint-work", "after the third send-back %v sent no Envoy message to another of the implementer, the tester and the reviewer: %+v",
			silent, messages)
	}
}

// keep writes the rounds' evidence: the gh stand-in's record, every session, plan.md's versions,
// the issue's handoffs, the reviews and what the bridge told, and the model each later pane's
// requests went to, beside the driver's own report (report.json).
func (rw *roundsWorld) keep(check string) {
	if rw.d != nil {
		rw.keepGitHub()
		rw.keepSessions()
		if versions, err := rw.readPlanVersions(); err != nil {
			rw.t.Errorf("keep plan.md's versions: %v", err)
		} else {
			rw.keepJSON("plan-versions.json", versions)
		}
		for _, record := range []string{"handoffs", "comments"} {
			status, body := rw.agent(http.MethodGet, "/api/v1/issues/"+rw.key+"/"+record, nil, nil)
			if status != http.StatusOK {
				rw.t.Errorf("keep the %s of %s: Dispatch answered %d: %s", record, rw.key, status, body)
				continue
			}
			writeProofFile(rw.t, filepath.Join(rw.evidence, record+".json"), string(body))
		}
	}
	rw.mu.Lock()
	rw.report["reviews"], rw.report["told"], rw.report["bridge"] = slices.Clone(rw.reviews), slices.Clone(rw.told), slices.Clone(rw.bridged)
	rw.mu.Unlock()
	forwarded := map[string]string{}
	for role, token := range rw.roles {
		if pane, ok := rw.panes[token]; ok && pane.later {
			n, model := rw.stand.forwardedCount(pane.name)
			forwarded[string(role)] = fmt.Sprintf("%d requests to %s after the third send-back", n, model)
		}
	}
	model := "standin"
	if rw.onGateway() {
		model = rw.gateway.id
	}
	rw.report["check"], rw.report["arm"], rw.report["model"], rw.report["issue"] = check, rw.arm, model, rw.key
	rw.report["heads"], rw.report["switched"], rw.report["forwarded"] = rw.heads, rw.switched, forwarded
	rw.keepJSON("report.json", rw.report)
}
