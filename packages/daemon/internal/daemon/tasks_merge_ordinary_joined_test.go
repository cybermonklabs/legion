package daemon

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// TestANamedMergeHoldsOnlyItsConsumersAndEachConsumerStartsOnceOnTheResultItNames runs one plan of
// named merges on one issue through real Dispatch, the daemon, a Git repository and its GitHub
// stand-in. Unchanged work and its named merge release their consumers without a pull request or a
// protected write. A and B produce in parallel; B's tester starts on B's report while merge task M
// waits for its pass; F and C-swapped start on B's report while C and F-swapped wait for M's
// protected write and then start once on it, despite a replay. D joins A and C without a pull
// request, E joins D with F and opens the second pull request, and a checked producer without a
// merge task feeds its consumer with no separate delivery.
func TestANamedMergeHoldsOnlyItsConsumersAndEachConsumerStartsOnceOnTheResultItNames(t *testing.T) {
	t.Parallel()
	r := newJoinedMergeRig(t)
	base := r.repo.Head(t, "main")
	r.registerJoinedMergePlan()

	work := r.start("work", claim.RoleImplementer)
	if joinedMergePreparesPull(work, false) {
		branch := r.startOn(work)
		tree := r.git.Run(r.repo.Dir(), "git", "rev-parse", base+"^{tree}")
		empty := r.git.Run(r.repo.Dir(), "git", "commit-tree", tree, "-p", base, "-m", "Prepare unchanged work")
		r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+branch, empty)
		r.openPull(branch, empty, base)
	}
	if pulls := r.repo.PullRequests(); len(pulls) != 0 {
		t.Fatalf("unchanged work opened a pull request: %+v", pulls)
	}
	unchanged := r.report(work, report.Facts{Summary: "The inspected revision requires no change", Body: "{}"})
	if unchanged.Commit != "" || unchanged.PullRequest != nil || work.placement.Revision != base {
		t.Fatalf("the unchanged report at %+v acquired delivery evidence: %+v", work.placement, unchanged)
	}
	fromWork := r.startOnInput("from-work", "work", dispatch.WorkflowDependencyInput{Attempt: unchanged.Run, Revision: base, Evidence: unchanged.ID})
	r.requireWaiting("the consumer of the unchanged merge started before that merge reported", "from-deliver")
	r.pass("review-work", claim.RoleReviewer, base)
	deliver := r.start("deliver", claim.RoleMerger)
	r.report(deliver, report.Facts{Summary: "There is no change to deliver"})
	fromDeliver := r.startOnInput("from-deliver", "deliver", dispatch.WorkflowDependencyInput{Revision: base})
	if pulls := r.repo.PullRequests(); len(pulls) != 0 || r.repo.Head(t, "main") != base {
		t.Fatalf("unchanged work needed a pull request or a protected write: pulls %+v, main %s, want %s", pulls, r.repo.Head(t, "main"), base)
	}
	r.finish("from-work", fromWork)
	r.finish("from-deliver", fromDeliver)

	a := r.start("a", claim.RoleImplementer)
	b := r.start("b", claim.RoleImplementer)
	if a.worker.token == b.worker.token || a.placement.PlaceKey == b.placement.PlaceKey || a.placement.Revision != base || b.placement.Revision != base {
		t.Fatalf("A and B did not produce in parallel from the base %s: A %+v, B %+v", base, a.placement, b.placement)
	}
	heads := map[string]string{}
	reports := map[string]report.Receipt{}
	heads["a"], reports["a"] = r.finish("a", a)
	bBranch := r.startOn(b)
	heads["b"] = r.repo.Commit(t, bBranch, map[string]string{"b.txt": "b\n"}, "Implement b")
	if !joinedMergePreparesPull(b, true) {
		t.Fatalf("B, which M delivers, was not told to prepare its pull request: %s", b.message)
	}
	bPull := r.openPull(bBranch, heads["b"], base)
	reports["b"] = r.report(b, report.Facts{Summary: "Implemented B", Commit: heads["b"], Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: bPull.number}})
	r.requireWaiting("B's merge started before T's attestation counted", "m")
	r.requireWaiting("%s started on ready but undelivered work", "c", "f-swapped")
	r.pass("review-a", claim.RoleReviewer, heads["a"])

	onReport := map[string]attestationTask{}
	for _, id := range []string{"f", "c-swapped"} {
		onReport[id] = r.startOnInput(id, "b", dispatch.WorkflowDependencyInput{Attempt: reports["b"].Run, Revision: heads["b"], Evidence: reports["b"].ID})
	}
	r.requireWaiting("%s started on ready but undelivered work", "c", "f-swapped")
	r.requireWaiting("D was done before C, one of its inputs, could start", "d")
	r.pass("t", claim.RoleTester, heads["b"])

	merger := r.start("m", claim.RoleMerger)
	if merger.placement.PullRequest != bPull.number || merger.placement.Revision != heads["b"] {
		t.Fatalf("M was not assigned B's pull request #%d at %s: %+v", bPull.number, heads["b"], merger.placement)
	}
	r.requireWaiting("%s started on ready but undelivered work", "c", "f-swapped")
	merge := r.land(bPull)
	evidence := r.awaitFinalized(bPull, merge)
	delivered := report.Facts{Summary: "Delivered B", Commit: heads["b"],
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: bPull.number, MergeCommit: merge}}
	mReport := r.report(merger, delivered)

	onDelivery := map[string]attestationTask{}
	for _, id := range []string{"c", "f-swapped"} {
		onDelivery[id] = r.startOnInput(id, "m", dispatch.WorkflowDependencyInput{Revision: merge, Evidence: evidence})
	}
	r.replayLanding(bPull)
	if replayed, err := merger.send(t, r.client, delivered); err != nil || replayed.ID != mReport.ID {
		t.Fatalf("the replayed delivery report = %+v (%v), want receipt %s", replayed, err, mReport.ID)
	}
	for _, id := range []string{"f", "c-swapped"} {
		heads[id], reports[id] = r.finish(id, onReport[id])
	}
	for _, id := range []string{"c", "f-swapped"} {
		heads[id], reports[id] = r.finish(id, onDelivery[id])
	}
	r.pass("review-f", claim.RoleReviewer, heads["f"])
	r.pass("review-c", claim.RoleReviewer, heads["c"])

	d := r.start("d", claim.RoleImplementer)
	r.requireWaiting("E started while D, one of its inputs, was unfinished", "e")
	if got, want := joinedMergeRequiredResults(d), map[string]string{r.slot("a").Key: heads["a"], r.slot("c").Key: heads["c"]}; !maps.Equal(got, want) {
		t.Fatalf("D was not given the results of A and C it joins: got %v, want %v", got, want)
	}
	heads["d"] = r.joinInputs(r.startOn(d), heads["a"], heads["c"])
	if joinedMergePreparesPull(d, true) {
		t.Fatalf("D, which no task merges, was told to open a pull request: %s", d.message)
	}
	r.report(d, report.Facts{Summary: "Joined A and C", Commit: heads["d"], Body: "{}"})
	r.pass("review-d", claim.RoleReviewer, heads["d"])

	e := r.start("e", claim.RoleImplementer)
	eBranch := r.startOn(e)
	heads["e"] = r.joinInputs(eBranch, slices.Collect(maps.Values(joinedMergeRequiredResults(e)))...)
	if !joinedMergePreparesPull(e, true) {
		t.Fatalf("E, which deliver-e delivers, was not told to prepare its pull request: %s", e.message)
	}
	ePull := r.openPull(eBranch, heads["e"], merge)
	r.requirePullCommits("E's pull request opened without the joined commit of", merge, heads["e"], heads, "d", "f", "a", "c")
	r.requirePullCommits("B's pull request lacks the commit of", base, heads["b"], heads, "b")
	r.report(e, report.Facts{Summary: "Joined D with F", Commit: heads["e"], Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: ePull.number}})
	r.pass("review-e", claim.RoleReviewer, heads["e"])

	g := r.start("g", claim.RoleImplementer)
	heads["g"], reports["g"] = r.finish("g", g)
	r.pass("check-g", claim.RoleReviewer, heads["g"])
	useG := r.startOnInput("use-g", "g", dispatch.WorkflowDependencyInput{Attempt: reports["g"].Run, Revision: heads["g"], Evidence: reports["g"].ID})
	r.finish("use-g", useG)

	view := r.view()
	for _, slot := range view.Tasks {
		if slot.Role == string(claim.RoleMerger) && (slot.Ready || slot.Attempt != "") && !slices.Contains([]string{"m", "deliver", "deliver-e"}, slot.ID) {
			t.Fatalf("an unnamed delivery launched a merger: %+v", slot)
		}
	}
	state := r.closeState()
	for _, id := range []string{"g", "a", "c", "f", "d"} {
		if state.missingDelivery(id) {
			t.Fatalf("a checking consumer selected a separate delivery for %s: %+v", strings.ToUpper(id), state.Blockers)
		}
	}
	for _, id := range []string{"work", "deliver"} {
		if state.missingDelivery(id) {
			t.Fatalf("unchanged work needed a protected write: %s is missing its delivery in %+v", id, state.Blockers)
		}
	}
	if pulls := r.repo.PullRequests(); len(pulls) != 2 || pulls[0].Number != bPull.number || pulls[1].Number != ePull.number || r.repo.Head(t, "main") != merge {
		t.Fatalf("only B's and E's pull requests and B's protected write were due: pulls %+v, main %s, want %s", pulls, r.repo.Head(t, "main"), merge)
	}
	for _, id := range []string{"a", "b", "t", "m", "f", "c-swapped", "c", "f-swapped"} {
		if attempts, launches := joinedMergeAttempts(view, id); attempts != 1 || launches != 1 {
			t.Fatalf("%s has %d attempts with %d launches after the replayed delivery, want one of each", id, attempts, launches)
		}
	}
}
