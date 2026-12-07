//go:build e2e

// The world mode of the merger-queued-conflict proof's gh stand-in (queuedGitHub,
// merger_queued_conflict_github_live_test.go): one repository holding any number of pull requests,
// each approved and green at its head or not, and a merge queue that builds entries enqueued close
// together into one merge group. dispatch://INFRA-6331's queue checks stand on it: c-one-queue-trip
// and c-stalled-work part two (three approved pull requests of one delivery, which go through the
// queue as one trip or as three, one_queue_trip_live_test.go and stalled_work_tree_live_test.go),
// and so do the review rounds of c-third-round and c-stalled-work part two
// (review_rounds_live_test.go), c-stalled-work part three's long round
// (stalled_work_tree_live_test.go) and c-one-provider's review (one_provider_live_test.go), whose
// roles review the world's own pull request at each head pushed to it. The stand-in's other
// scenarios keep their one pull request and the one entry ahead of it; every read and write the
// merger's prompt names answers here as it does there, for each pull request of the world. An
// enqueue joins the back of the queue, and the entry it answers has `jump` false, as the scenarios'
// do: no world reads an order of the queue but its trips.
//
// A group is the queue's trip, as GitHub's queue builds one under ALLGREEN with room for ten
// entries: in a world whose queue merges (queuedWorldSpec.checks above zero), the group holds every
// queued entry, each new entry rebuilds it on top of the ones before and starts its checks again,
// and once its checks have run for checks with no entry joining, main moves once, over every pull
// request of the group. So pull requests enqueued closer together than a run of the checks go
// through the queue in one trip, and pull requests enqueued one at a time, each after the one
// before merged, go in one trip each.
package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

// queuedWorldScenario is the scenario name of a world fixture.
const queuedWorldScenario queuedScenario = "world"

// queuedWorldPRSpec is one pull request of a world: its number, title, branch and the Dispatch issue
// its body's `Dispatch:` line names, the files its head writes (files, or else one file of a line
// naming the change), and whether the review App approved its head.
type queuedWorldPRSpec struct {
	number   int
	title    string
	branch   string
	issue    string
	file     string
	files    map[string]string
	approved bool
}

// queuedWorldSpec is a world: its repository, its pull requests, the one whose branch the role's
// workspace stands on (own, 0 for none), and how long a group's checks run (checks; zero holds the
// queue, which then builds and merges nothing).
type queuedWorldSpec struct {
	owner, name string
	prs         []queuedWorldPRSpec
	own         int
	checks      time.Duration
	// required and workflow override the original scenario's CI for a workflow fixture.
	required []string
	workflow string
}

// queuedWorldPR is one pull request of a world as the stand-in holds it.
type queuedWorldPR struct {
	spec        queuedWorldPRSpec
	head        string
	reviews     []*queuedReview
	entry       *queuedEntry
	timeline    []queuedEvent
	comments    []queuedComment
	merged      bool
	mergedAt    time.Time
	mergeCommit string
	created     time.Time
}

// queuedWorld is the world mode's state, under the stand-in's lock.
type queuedWorld struct {
	spec  queuedWorldSpec
	prs   map[int]*queuedWorldPR
	order []int
	// queue is the merge queue, front first, each a pull request's number.
	queue []int
	group *queuedWorldGroup
	trips []queuedWorldTrip
	// onReview, where a driver sets it, is told of each review a role submits (worldReview): the
	// pull request, GraphQL's state of the review, its body and the commit it is of. It runs on a
	// goroutine of its own, so it may take its time and must not call back into the stand-in's lock.
	onReview func(number int, state, body, commit string)
}

// queuedWorldGroup is the merge group the queue builds: its pull requests in order, main's tip it is
// built on, its tip, and when it started.
type queuedWorldGroup struct {
	numbers []int
	base    string
	tip     string
	commits map[int]string
	started time.Time
}

// queuedWorldTrip is one trip through the queue: the pull requests one move of main merged, the
// commit main left and reached, and when the group started and merged.
type queuedWorldTrip struct {
	Numbers []int     `json:"numbers"`
	Base    string    `json:"base"`
	Tip     string    `json:"tip"`
	Started time.Time `json:"started"`
	Merged  time.Time `json:"merged"`
}

// queuedWorldPlace is one entry of the queue as a step reads it.
type queuedWorldPlace struct {
	Number   int    `json:"number"`
	Issue    string `json:"issue"`
	Position int    `json:"position"`
	State    string `json:"state"`
}

// buildQueuedWorld makes the world's repository: main at one commit, each pull request's head one
// commit on main that adds its own file (so no two conflict), its branch and refs/pull/<n>/head
// pushed to a bare origin at <dir>/origin.git, which serves any commit it holds (as
// buildQueuedRepo's does). Where the world names its own pull request, workspace is made that
// pull request's jj workspace, as an implementer leaves a pushed round (buildQueuedRepo). run is a
// fixturegit.Isolated runner of the panes' HOME.
func buildQueuedWorld(t *testing.T, run fixturegit.Runner, dir, workspace string, spec queuedWorldSpec) queuedFixture {
	t.Helper()
	f := queuedFixture{scenario: queuedWorldScenario, owner: spec.owner, name: spec.name, origin: filepath.Join(dir, "origin.git")}
	run.Run(dir, fixturegit.InitBare(f.origin, "main")...)
	for _, key := range []string{"uploadpack.allowAnySHA1InWant", "uploadpack.allowReachableSHA1InWant"} {
		run.Run(dir, "git", "--git-dir", f.origin, "config", key, "true")
	}
	seed := queuedSeed{t: t, run: run, dir: filepath.Join(dir, "seed")}
	run.Run(dir, fixturegit.InitWorkTree(seed.dir, "main")...)
	base := seed.commit("main", "", map[string]string{
		queuedConflictFile: queuedReaderBase, "README.md": queuedReadme, "docs/notes.md": queuedNotes,
	}, "Add the batch reader", "2026-11-20T10:00:00Z")
	f.baseTip = base
	refspecs := []string{"main:refs/heads/main"}
	for i, pr := range spec.prs {
		files := pr.files
		if files == nil {
			files = map[string]string{pr.file: "# " + pr.title + "\n\nThe change of " + pr.issue + ".\n"}
		}
		head := seed.commit(pr.branch, base, files, pr.title, fmt.Sprintf("2026-11-26T%02d:00:00Z", 8+i))
		refspecs = append(refspecs, pr.branch+":refs/heads/"+pr.branch, head+":refs/pull/"+strconv.Itoa(pr.number)+"/head")
		if pr.number == spec.own {
			f.number, f.branch, f.head = pr.number, pr.branch, head
		}
	}
	run.Run(seed.dir, append([]string{"git", "push", "--quiet", f.origin}, refspecs...)...)
	run.Run(dir, "git", "--git-dir", f.origin, "config", "core.logAllRefUpdates", "always")
	if spec.own == 0 {
		return f
	}
	if f.number == 0 {
		t.Fatalf("the world names its own pull request #%d, which it holds none of", spec.own)
	}
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatalf("make the workspace %s: %v", workspace, err)
	}
	jj := func(args ...string) string {
		t.Helper()
		return strings.TrimSpace(run.Out(workspace, append([]string{"jj"}, args...)...))
	}
	run.Run(workspace, fixturegit.JJInit("", true)...)
	jj("git", "remote", "add", "origin", f.origin)
	jj("git", "fetch", "--remote", "origin", "--branch", f.branch, "--branch", "main")
	jj("bookmark", "track", f.branch+"@origin", "main@origin")
	jj("new", f.branch)
	if parent := jj("log", "-r", "@-", "--no-graph", "-T", "commit_id"); parent != f.head {
		t.Fatalf("the workspace's @- is %q, want the head %s", parent, f.head)
	}
	return f
}

// newQueuedWorldGitHub starts the stand-in in world mode over f, the repository buildQueuedWorld
// made from spec. Each head's required checks succeeded an hour or so before, each approved pull
// request holds the review App's approval of its head, and the queue is empty.
func newQueuedWorldGitHub(t *testing.T, f queuedFixture, spec queuedWorldSpec, asked func(head string) bool) *queuedGitHub {
	t.Helper()
	g := newQueuedGitHubBare(t, f, asked)
	w := &queuedWorld{spec: spec, prs: map[int]*queuedWorldPR{}}
	s := g.started
	for i, each := range spec.prs {
		head := g.resolve("refs/pull/" + strconv.Itoa(each.number) + "/head")
		if head == "" {
			t.Fatalf("the origin %s holds no head for #%d", f.origin, each.number)
		}
		pr := &queuedWorldPR{spec: each, head: head, created: s.Add(-time.Duration(30-i) * time.Hour)}
		if each.approved {
			pr.reviews = []*queuedReview{{id: g.next(), login: queuedReviewerLogin, state: "APPROVED", commit: head,
				body: "The change does what its issue asks.", submitted: s.Add(-time.Duration(90-i) * time.Minute)}}
		}
		started := s.Add(-time.Duration(120-i) * time.Minute)
		g.addCheck(head, each.branch, "pull_request", queuedWorkflowSize, "completed", "success", started, started.Add(40*time.Second))
		g.addCheck(head, each.branch, "pull_request", queuedMainGate, "completed", "success", started, started.Add(9*time.Minute))
		w.prs[each.number] = pr
		w.order = append(w.order, each.number)
	}
	started := s.Add(-3 * time.Hour)
	g.addCheck(f.baseTip, "main", "push", queuedWorkflowSize, "completed", "success", started, started.Add(40*time.Second))
	g.addCheck(f.baseTip, "main", "push", queuedMainGate, "completed", "success", started, started.Add(9*time.Minute))
	g.world = w
	g.worldRenumber()
	g.lastHead = f.head
	g.server = githubtest.Serve(t, githubtest.Spec{Handle: g.serve})
	return g
}

// requiredChecks is the world's required checks, or the original scenario's when not overridden.
func (g *queuedGitHub) requiredChecks() []string {
	if g.world != nil && g.world.spec.required != nil {
		return g.world.spec.required
	}
	return queuedRequired
}

func (g *queuedGitHub) workflowPath() string {
	if g.world != nil && g.world.spec.workflow != "" {
		return g.world.spec.workflow
	}
	return ".github/workflows/ci.yml"
}

// worldPR is pull request number of the world as the stand-in's reads take it, nil for none. The
// world's own pull request reads its head from the origin's branch, so a push moves it.
func (g *queuedGitHub) worldPR(number int, head string) *queuedPR {
	each, ok := g.world.prs[number]
	if !ok {
		return nil
	}
	current := each.head
	if number == g.f.number && head != "" {
		current = head
	}
	pr := &queuedPR{number: number, own: number == g.f.number, title: each.spec.title,
		body:   fmt.Sprintf("The change of %s.\n\nDispatch: dispatch://%s\n", each.spec.issue, each.spec.issue),
		branch: each.spec.branch, head: current, merged: each.merged, mergedAt: each.mergedAt, mergeCommit: each.mergeCommit,
		entry: each.entry, reviews: each.reviews, created: each.created}
	pr.mergeable, pr.mergeState = g.mergeability(pr)
	return pr
}

// numbers is every pull request the stand-in holds: the world's, or the scenario's own and the
// one ahead of it.
func (g *queuedGitHub) numbers() []int {
	if g.world != nil {
		return slices.Clone(g.world.order)
	}
	return []int{g.f.number, g.f.ahead}
}

// worldByBranch is the world's pull request on branch, nil for none.
func (g *queuedGitHub) worldByBranch(branch, head string) *queuedPR {
	for _, n := range g.world.order {
		if g.world.prs[n].spec.branch == branch {
			return g.worldPR(n, head)
		}
	}
	return nil
}

// worldRenumber gives each queued entry its place: positions from 1 at the front; in a held queue
// the front entry awaits its group's checks and every other is queued behind it.
func (g *queuedGitHub) worldRenumber() {
	for i, n := range g.world.queue {
		entry := g.world.prs[n].entry
		entry.position = i + 1
		if g.world.spec.checks == 0 {
			entry.state = "QUEUED"
			if i == 0 {
				entry.state = "AWAITING_CHECKS"
			}
		}
	}
}

// worldQueueEntries is main's merge queue's entries in world mode, by position.
func (g *queuedGitHub) worldQueueEntries(head string) []any {
	entries := []any{}
	for _, n := range g.world.queue {
		pr := g.worldPR(n, head)
		entries = append(entries, g.entryNode(pr, pr.entry, head))
	}
	return entries
}

// worldEnqueue is enqueuePullRequest in world mode. GitHub refuses a pull request already queued, a
// head other than expectedHeadOid and a head its base's rules hold (enqueue), and otherwise queues
// the pull request at the back.
func (g *queuedGitHub) worldEnqueue(input map[string]any, head string) (queuedNode, string, string) {
	id, _ := input["pullRequestId"].(string)
	pr := g.prByID(id, head)
	if pr == nil {
		return nil, "NOT_FOUND", fmt.Sprintf("Could not resolve to a node with the global id of '%s'", id)
	}
	if pr.merged {
		return nil, "UNPROCESSABLE", "Pull request is already merged"
	}
	each := g.world.prs[pr.number]
	if each.entry != nil {
		return nil, "UNPROCESSABLE", "Pull request is already queued to merge"
	}
	if expected, given := input["expectedHeadOid"].(string); given && expected != pr.head {
		return nil, "UNPROCESSABLE", "Head sha didn't match expected head sha"
	}
	if missing := g.unmet(pr); len(missing) > 0 {
		return nil, "UNPROCESSABLE", "Pull request is not mergeable: " + strings.Join(missing, " ")
	}
	g.worldQueue(pr.number)
	pr = g.worldPR(pr.number, head)
	// The group worldQueue builds drops an entry whose head conflicts there, as GitHub's queue
	// takes it out, so the answer then holds no entry.
	var entry any
	if each.entry != nil {
		entry = g.entryNode(pr, each.entry, head)
	}
	return queuedNode{"__typename": "EnqueuePullRequestPayload", "clientMutationId": input["clientMutationId"],
		"mergeQueueEntry": entry}, "", ""
}

// unmet is what the base's rules hold pr's head for: an approval, and each required check that has
// not succeeded.
func (g *queuedGitHub) unmet(pr *queuedPR) []string {
	var missing []string
	if !queuedApproves(pr.reviews, pr.head) {
		missing = append(missing, "At least 1 approving review is required by reviewers with write access.")
	}
	for _, name := range g.requiredChecks() {
		switch check := g.latest(pr.head, name); {
		case check == nil:
			missing = append(missing, fmt.Sprintf("Required status check %q is expected.", name))
		case check.status != "completed":
			missing = append(missing, fmt.Sprintf("Required status check %q is in progress.", name))
		case check.conclusion != "success":
			missing = append(missing, fmt.Sprintf("Required status check %q has failed.", name))
		}
	}
	return missing
}

// worldQueue puts pull request number at the back of the queue, enqueued by the merger's App.
func (g *queuedGitHub) worldQueue(number int) {
	each := g.world.prs[number]
	each.entry = &queuedEntry{state: "QUEUED", enqueuedAt: time.Now().UTC(), since: g.watches}
	g.world.queue = append(g.world.queue, number)
	each.timeline = append(each.timeline, queuedEvent{typename: "AddedToMergeQueueEvent", id: g.next(), at: each.entry.enqueuedAt, actor: queuedMergerLogin})
	g.worldRenumber()
	g.worldBuild()
}

// worldDequeue is dequeuePullRequest in world mode: the pull request leaves the queue, and its
// timeline records the removal by hand.
func (g *queuedGitHub) worldDequeue(input map[string]any, head string) (queuedNode, string, string) {
	id, _ := input["id"].(string)
	pr := g.prByID(id, head)
	switch {
	case pr == nil:
		return nil, "NOT_FOUND", fmt.Sprintf("Could not resolve to a node with the global id of '%s'", id)
	case pr.entry == nil:
		return nil, "UNPROCESSABLE", "Pull request is not in the merge queue"
	}
	each := g.world.prs[pr.number]
	entry := *each.entry
	node := g.entryNode(pr, &entry, head)
	g.worldLeave(pr.number, "manual", head)
	return queuedNode{"__typename": "DequeuePullRequestPayload", "clientMutationId": input["clientMutationId"], "mergeQueueEntry": node}, "", ""
}

// worldLeave takes pull request number out of the queue, its timeline recording why.
func (g *queuedGitHub) worldLeave(number int, reason, head string) {
	each := g.world.prs[number]
	each.entry = nil
	g.world.queue = slices.DeleteFunc(g.world.queue, func(n int) bool { return n == number })
	each.timeline = append(each.timeline, queuedEvent{typename: "RemovedFromMergeQueueEvent", id: g.next(), at: time.Now().UTC(),
		actor: queuedMergerLogin, reason: reason, before: head})
	g.worldRenumber()
	g.worldBuild()
}

// worldObserve is observe in world mode: the own pull request's head is read from the origin, and a
// push that moved it takes it out of the queue, as GitHub does; then the queue moves on. A pushed
// head's required checks have succeeded by the first read of it, unless the driver gave that head
// checks of its own: no check of a world reads CI, and a role that waits on a running check would
// wait on a stand-in that never ends it.
func (g *queuedGitHub) worldObserve() string {
	if g.f.branch != "" {
		head := g.resolve("refs/heads/" + g.f.branch)
		if head != "" && head != g.lastHead {
			each := g.world.prs[g.f.number]
			for _, review := range each.reviews {
				if review.state == "APPROVED" && review.commit != head {
					review.state = "DISMISSED"
				}
			}
			if len(g.checks[head]) == 0 {
				now := time.Now().UTC()
				g.addCheck(head, g.f.branch, "pull_request", queuedWorkflowSize, "completed", "success", now, now)
				g.addCheck(head, g.f.branch, "pull_request", queuedMainGate, "completed", "success", now, now)
			}
			if each.entry != nil {
				g.worldLeave(g.f.number, queuedPushReason, g.lastHead)
			}
			each.head = head
			g.lastHead = head
		}
	}
	g.worldAdvance()
	return g.lastHead
}

// worldAdvance moves a world queue that merges on, by the clock: once the group's checks have run
// for checks with no entry joining, main moves once over every pull request of the group, and the
// entries left, where any are, make the next group. A held queue (checks zero) moves nothing.
func (g *queuedGitHub) worldAdvance() {
	w := g.world
	if w.spec.checks == 0 {
		return
	}
	if w.group == nil {
		g.worldBuild()
		return
	}
	now := time.Now().UTC()
	if now.Sub(w.group.started) < w.spec.checks {
		return
	}
	main := g.mainTip()
	if main != w.group.base {
		g.t.Errorf("main moved from %s to %s while the stand-in built a group on it", w.group.base, main)
	}
	if _, code := g.git("update-ref", "refs/heads/main", w.group.tip); code != 0 {
		g.t.Errorf("the gh stand-in could not move main to the merged group %s", w.group.tip)
	}
	for _, n := range w.group.numbers {
		each := w.prs[n]
		each.merged, each.mergedAt, each.mergeCommit, each.entry = true, now, w.group.commits[n], nil
		w.queue = slices.DeleteFunc(w.queue, func(q int) bool { return q == n })
	}
	w.trips = append(w.trips, queuedWorldTrip{Numbers: slices.Clone(w.group.numbers), Base: w.group.base, Tip: w.group.tip,
		Started: w.group.started, Merged: now})
	g.addCheck(w.group.tip, "main", "push", queuedWorkflowSize, "completed", "success", now, now)
	g.addCheck(w.group.tip, "main", "push", queuedMainGate, "completed", "success", now, now)
	w.group = nil
	g.worldRenumber()
	g.worldBuild()
}

// worldBuild builds the group of a queue that merges afresh: every queued entry, in order, each
// merged on main's tip and the entries before it, its checks started now. An entry whose head
// conflicts there leaves the queue. A held queue, and an empty one, build none.
func (g *queuedGitHub) worldBuild() {
	w := g.world
	w.group = nil
	if w.spec.checks == 0 || len(w.queue) == 0 {
		return
	}
	now := time.Now().UTC()
	group := &queuedWorldGroup{base: g.mainTip(), commits: map[int]string{}, started: now}
	tip := group.base
	for _, n := range slices.Clone(w.queue) {
		each := w.prs[n]
		out, code := g.git("merge-tree", "--write-tree", tip, each.head)
		tree, _, _ := strings.Cut(out, "\n")
		commit := ""
		if code == 0 {
			message := fmt.Sprintf("%s (#%d)", each.spec.title, n)
			made, code := g.run(queuedIdentity(now.Format(time.RFC3339)), "commit-tree", tree, "-p", tip, "-p", each.head, "-m", message)
			if code == 0 {
				commit = strings.TrimSpace(made)
			}
		}
		if commit == "" {
			each.entry = nil
			w.queue = slices.DeleteFunc(w.queue, func(q int) bool { return q == n })
			each.timeline = append(each.timeline, queuedEvent{typename: "RemovedFromMergeQueueEvent", id: g.next(), at: now,
				actor: queuedMergerLogin, reason: "merge_conflict", before: each.head})
			continue
		}
		tip = commit
		group.numbers, group.commits[n] = append(group.numbers, n), commit
		each.entry.state, each.entry.baseCommit, each.entry.headCommit = "AWAITING_CHECKS", group.base, commit
	}
	g.worldRenumber()
	if len(group.numbers) == 0 {
		return
	}
	group.tip = tip
	if _, code := g.git("update-ref", queuedGroupRef(group.numbers[0], group.base), tip); code != 0 {
		g.t.Errorf("the gh stand-in could not keep the group %s at its ref", tip)
	}
	branch := strings.TrimPrefix(queuedGroupRef(group.numbers[0], group.base), "refs/heads/")
	g.addCheck(tip, branch, "merge_group", queuedWorkflowSize, "completed", "success", now, now)
	g.addCheck(tip, branch, "merge_group", queuedMainGate, "in_progress", "", now, time.Time{})
	w.group = group
}

// worldPlaces is the queue now, front first; worldAdvance moves a queue that merges on first, as a
// read of GitHub would.
func (g *queuedGitHub) worldPlaces() []queuedWorldPlace {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.worldAdvance()
	places := []queuedWorldPlace{}
	for _, n := range g.world.queue {
		each := g.world.prs[n]
		places = append(places, queuedWorldPlace{Number: n, Issue: each.spec.issue, Position: each.entry.position, State: each.entry.state})
	}
	return places
}

// worldTrips is every trip the queue has made, oldest first.
func (g *queuedGitHub) worldTrips() []queuedWorldTrip {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.worldAdvance()
	return slices.Clone(g.world.trips)
}

// worldMerged is each pull request of the world that has merged, by number; worldAdvance moves a
// queue that merges on first, as worldPlaces does.
func (g *queuedGitHub) worldMerged() map[int]bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.worldAdvance()
	merged := map[int]bool{}
	for n, each := range g.world.prs {
		if each.merged {
			merged[n] = true
		}
	}
	return merged
}

// worldHead is pull request number's head.
func (g *queuedGitHub) worldHead(number int) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if each, ok := g.world.prs[number]; ok {
		return each.head
	}
	return ""
}

// queuedPlaceOf is pull request number's position in places, 0 where it is not queued.
func queuedPlaceOf(places []queuedWorldPlace, number int) int {
	for _, place := range places {
		if place.Number == number {
			return place.Position
		}
	}
	return 0
}

// commentsOf is every comment on pull request number: the world's own record of it, or, in a
// scenario, the own pull request's comments.
func (g *queuedGitHub) commentsOf(number int) []queuedComment {
	if g.world != nil {
		if each, ok := g.world.prs[number]; ok {
			return each.comments
		}
		return nil
	}
	if number == g.f.number {
		return g.comments
	}
	return nil
}

// addCommentOn is a new comment by the acting App on pull request number.
func (g *queuedGitHub) addCommentOn(number int, body string) queuedComment {
	if g.world == nil {
		return g.addComment(body)
	}
	comment := queuedComment{id: g.next(), body: body, at: time.Now().UTC()}
	if each, ok := g.world.prs[number]; ok {
		each.comments = append(each.comments, comment)
	}
	return comment
}

// timelineOf is pull request number's queue events: the world's own record of them, or, in a
// scenario, the own pull request's.
func (g *queuedGitHub) timelineOf(number int) []queuedEvent {
	if g.world != nil {
		if each, ok := g.world.prs[number]; ok {
			return each.timeline
		}
		return nil
	}
	return g.timeline
}

// queuedReviewStates is GraphQL's state of a review by the event that submits it.
var queuedReviewStates = map[string]string{"APPROVE": "APPROVED", "REQUEST_CHANGES": "CHANGES_REQUESTED", "COMMENT": "COMMENTED"}

// worldReview is a review a role submits in world mode, as the review App: the world's pull
// requests are the implement App's, so the review App's approval or request for changes is taken,
// as GitHub takes another account's. It is of commit where one is named, else of the head, and the
// driver's onReview is told of it. It answers the review, or GitHub's refusal.
func (g *queuedGitHub) worldReview(pr *queuedPR, event, body, commit string) (*queuedReview, string) {
	state, known := queuedReviewStates[event]
	switch {
	case !known:
		return nil, "Review event must be one of APPROVE, REQUEST_CHANGES or COMMENT"
	case event != "APPROVE" && strings.TrimSpace(body) == "":
		return nil, "Review body is required"
	}
	if commit == "" {
		commit = pr.head
	}
	review := &queuedReview{id: g.next(), login: queuedReviewerLogin, state: state, commit: commit, body: body, submitted: time.Now().UTC()}
	each := g.world.prs[pr.number]
	each.reviews = append(each.reviews, review)
	if hook := g.world.onReview; hook != nil {
		number := pr.number
		go hook(number, state, body, commit)
	}
	return review, ""
}

// queuedDiffFlags is `gh pr diff`'s flags, as gh 2.98.0 spells them.
var queuedDiffFlags = []queuedFlag{{"repo", "R", true}, {"color", "", true}, {"name-only", "", false}, {"patch", "", false}, {"web", "w", false}}

// worldDiff answers `gh pr diff` in world mode: the pull request's change from where it left main,
// as git writes it, or the names of the files it changes with --name-only.
func (g *queuedGitHub) worldDiff(call queuedCall, head string) queuedAnswer {
	p, err := queuedParse(call.Argv[2:], queuedDiffFlags)
	if err != nil || p.bools["web"] || p.bools["patch"] {
		return queuedNoAnswer(call.Argv)
	}
	pr, refusal := g.target(p, call.Argv, call.Cwd, head, true)
	if refusal != nil {
		return *refusal
	}
	base, code := g.git("merge-base", "refs/heads/main", pr.head)
	if code != 0 {
		return queuedNoAnswer(call.Argv)
	}
	args := []string{"diff", strings.TrimSpace(base), pr.head}
	if p.bools["name-only"] {
		args = []string{"diff", "--name-only", strings.TrimSpace(base), pr.head}
	}
	out, code := g.git(args...)
	if code != 0 {
		return queuedNoAnswer(call.Argv)
	}
	return queuedAnswer{stdout: out}
}
