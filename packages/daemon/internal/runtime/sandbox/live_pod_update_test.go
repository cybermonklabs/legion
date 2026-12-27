//go:build e2e

package sandbox

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func podUpdateRunIssue(project string) string { return runIssue(project + " pod-update") }

func podUpdateFleetRunIssue(project string) string { return runIssue(project + " pod-update-fleet") }

type liveTurn struct {
	claim    *liveClaim
	from, to int
}

func (r *liveRig) checkPodUpdate() error {
	first, second := r.claim("update-a"), r.claim("update-b")
	workers := []*liveClaim{first, second}
	for _, c := range workers {
		if err := r.ensureRunning(c); err != nil {
			return err
		}
	}
	issue, name := first.issue, SandboxName(first.token)
	old := *first.loc
	if other := *second.loc; other.Sandbox.PodUID != old.Sandbox.PodUID {
		return fmt.Errorf("the two workers of issue %s run in pods %s and %s, want the issue's one pod", issue, old.Sandbox.PodUID, other.Sandbox.PodUID)
	}
	for _, c := range workers {
		drifted, err := r.rt.PodDrift(r.ctx, runtime.Known{Claim: c.token, Locator: c.loc})
		if err != nil {
			return fmt.Errorf("PodDrift(%s): %w", c.name, err)
		}
		if len(drifted) > 0 {
			return fmt.Errorf("the pod %s a launch of this run just made reads drifted for %s: %s", short(old.Sandbox.PodUID), c.name, drifted.String())
		}
	}
	note("runtime", "PodDrift of the pod %s a launch just made: nothing, for %s and %s alike", short(old.Sandbox.PodUID), first.name, second.name)

	before, err := r.getSandbox(name)
	if err != nil {
		return err
	}
	reason, err := r.belowTheFloorReason()
	if err != nil {
		return err
	}
	if err := r.patchContract(name, belowTheFloorRecord); err != nil {
		return err
	}
	note("operator", "patched Sandbox %s: its pod template now records %s=%s, a daemon below the floor as the maker of its running pod %s",
		name, contractAnnotation, belowTheFloorRecord, short(old.Sandbox.PodUID))

	var drifted runtime.DriftReasons
	if err := r.poll(liveSlowCommandTimeout, "the runtime to read the record of "+name, func() (bool, error) {
		var err error
		drifted, err = r.rt.PodDrift(r.ctx, runtime.Known{Claim: first.token, Locator: first.loc})
		return len(drifted) > 0, err
	}); err != nil {
		return err
	}
	for _, c := range workers {
		drifted, err := r.rt.PodDrift(r.ctx, runtime.Known{Claim: c.token, Locator: c.loc})
		if err != nil {
			return fmt.Errorf("PodDrift(%s): %w", c.name, err)
		}
		if !slices.Equal(drifted.Texts(), []string{reason}) || !drifted.Breaks() {
			return fmt.Errorf("PodDrift(%s) names %+v, want the floor alone (%s): nothing else of the pod moved", c.name, drifted, reason)
		}
	}
	note("runtime", "PodDrift of %s's pod, for both workers: %s — what the round is opened on", issue, reason)

	round := "pod-update-" + short(string(before.UID))
	dir, err := workspace.Location(TreeRoot, r.env.repo, issue)
	if err != nil {
		return err
	}
	mark := r.obs.mark()
	var turns []*liveTurn
	var tasked []string
	for _, c := range workers {
		turns = append(turns, &liveTurn{claim: c, from: mark})
		tasked = append(tasked, c.name)
		note("harness", "update round %s: %s is tasked with the steps of the update message (supervise.UpdateTask), as the sweep tasks every worker claim of issue %s", round, c.name, issue)
	}
	var inPod []string
	for _, c := range r.claims {
		if c.state == stateRunning && c.loc != nil && c.loc.Sandbox.PodUID == old.Sandbox.PodUID {
			inPod = append(inPod, c.name)
		}
	}
	slices.Sort(inPod)
	if want := slices.Sorted(slices.Values(tasked)); !slices.Equal(inPod, want) {
		return fmt.Errorf("the pod %s runs %v and the round tasked %v: a round tasks every live worker of its pod", short(old.Sandbox.PodUID), inPod, want)
	}

	headFirst, err := r.answerUpdate(first, dir)
	if err != nil {
		return err
	}
	turns[0].to = r.obs.mark()
	note("harness", "update round %s: %s answered, reporting %s as the head of %s", round, first.name, short(headFirst), dir.Bookmark)
	if err := r.holdDriftedPod(name, old.Sandbox.PodUID, workers, mark, second); err != nil {
		return err
	}

	headSecond, err := r.answerUpdate(second, dir)
	if err != nil {
		return err
	}
	turns[1].to = r.obs.mark()
	if headSecond == headFirst {
		return fmt.Errorf("%s reported the head %s %s had already pushed: each worker pushes the work it holds", second.name, short(headSecond), first.name)
	}
	note("harness", "update round %s: %s answered, reporting %s as the head of %s; the round waits on nobody", round, second.name, short(headSecond), dir.Bookmark)

	if _, err := r.rt.ReplacePod(r.ctx, runtime.Known{Claim: first.token, Locator: first.loc}, stillDue); err != nil {
		return fmt.Errorf("ReplacePod, which records the round's decision over pod %s: %w", short(old.Sandbox.PodUID), err)
	}
	note("runtime", "ReplacePod(%s): the round is over, so the roles in pod %s are stopped and the next launch evicts it", first.name, short(old.Sandbox.PodUID))
	for _, c := range workers {
		loc := *c.loc
		ended, ok := r.obs.await(mark, liveGoneLimit, func(o runtime.Observation) bool {
			return o.Locator.Claim == c.token && (o.Kind == runtime.Gone || o.Kind == runtime.NotRecordedProcess)
		})
		if !ok {
			return fmt.Errorf("no end of %s's %s within %s", c.name, loc.Incarnation, liveGoneLimit)
		}
		if !sameLocator(ended.Locator, loc) || !ended.Displaced {
			return fmt.Errorf("%s's end is %s at %s, Displaced %t: %s; want Displaced at its recorded %s",
				c.name, ended.Kind, ended.Locator.Incarnation, ended.Displaced, ended.Detail, loc.Incarnation)
		}
		note("runtime", "Observe: %s for %s's recorded %s, Displaced — %s", ended.Kind, c.name, short(loc.Incarnation), oneLine(firstLine(ended.Detail)))
		c.loc, c.state = nil, stateDead
	}

	var fresh runtime.Locator
	for _, c := range workers {
		since := time.Now()
		resumed, err := r.resume(c, c.session)
		if err != nil {
			return fmt.Errorf("the %s's Resume after the round: %w", c.name, err)
		}
		reg, err := r.awaitRunning(c, since)
		if err != nil {
			return err
		}
		if reg.hash != tokenHash(c.bootToken) {
			return fmt.Errorf("%s resumed registering %s, want its generation %d's own token", c.name, short(reg.hash), c.gen)
		}
		if resumed.Sandbox.PodUID == old.Sandbox.PodUID {
			return fmt.Errorf("%s resumed into the round's own pod %s, which ReplacePod ended", c.name, old.Sandbox.PodUID)
		}
		if fresh.Sandbox == nil {
			fresh = resumed
		} else if resumed.Sandbox.PodUID != fresh.Sandbox.PodUID {
			return fmt.Errorf("%s resumed into pod %s, want the one pod %s the round's first resume made", c.name, resumed.Sandbox.PodUID, fresh.Sandbox.PodUID)
		}
		note("runtime", "Resume(%s, %s) returned %s in the new pod %s, registered at generation %d",
			c.name, c.session, short(resumed.Incarnation), short(resumed.Sandbox.PodUID), c.gen)
	}
	if err := r.assertNoTurnCut(turns); err != nil {
		return err
	}
	note("harness", "no worker was observed Gone or NotRecordedProcess without Displaced between its task and its answer: the round cut no turn")

	for _, c := range workers {
		drifted, err := r.rt.PodDrift(r.ctx, runtime.Known{Claim: c.token, Locator: c.loc})
		if err != nil {
			return fmt.Errorf("PodDrift(%s) after the round: %w", c.name, err)
		}
		if len(drifted) > 0 {
			return fmt.Errorf("the pod %s the round made reads drifted for %s: %s", short(fresh.Sandbox.PodUID), c.name, drifted.String())
		}
	}
	note("runtime", "PodDrift of the pod %s the round made: nothing — the replacement carries the configuration a pod made now is built from", short(fresh.Sandbox.PodUID))

	kept, err := r.branchHead(first, dir)
	if err != nil {
		return err
	}
	if kept != headSecond {
		return fmt.Errorf("%s of %s is at %s after the replacement, want the last head %s its workers reported", dir.Bookmark, r.env.repo, kept, headSecond)
	}
	note("operator", "as %s's own agent in the new pod: git ls-remote names %s at %s, the head %s reported — the work outlived the pod that held it",
		first.name, dir.Bookmark, short(kept), second.name)

	for _, c := range workers {
		if err := r.suspend(c); err != nil {
			return fmt.Errorf("suspend %s after the check: %w", c.name, err)
		}
	}
	note("runtime", "%s and %s suspended; pod %s stays", first.name, second.name, short(fresh.Sandbox.PodUID))
	return nil
}

func (r *liveRig) answerUpdate(c *liveClaim, dir workspace.Workspace) (string, error) {
	url := "https://github.com/" + r.env.repo.String()
	work := fmt.Sprintf("%s's work on %s, unpushed until its update message, at %s", c.role, c.issue, time.Now().UTC().Format(time.RFC3339Nano))
	script := strings.Join([]string{
		"set -e",
		"cd " + shellQuote(dir.Dir),
		"mkdir -p .legion-e2e",
		"printf '%s\\n' " + shellQuote(work) + " >" + shellQuote(".legion-e2e/"+string(c.role)+".txt"),
		"JJ_USER=" + shellQuote(r.identity.Name) + " JJ_EMAIL=" + shellQuote(r.identity.Email) +
			" jj commit -m " + shellQuote(runCommitMessage(dir.Bookmark)) + " >/dev/null",
		"head=$(jj log -r @- --no-graph -T commit_id --ignore-working-copy)",
		"git --git-dir=" + shellQuote(dir.Clone+"/.git") + " push --quiet " + shellQuote(url) + " \"$head:refs/heads/" + dir.Bookmark + "\" >/dev/null",
		`printf '%s\n' "$head"`,
	}, "\n")
	out, err := r.asAgent(c, script)
	if err != nil {
		return "", fmt.Errorf("%s's push of its work to %s: %v: %s", c.name, dir.Bookmark, err, oneLine(out))
	}
	head := strings.TrimSpace(out)
	if len(head) != 40 || strings.Trim(head, "0123456789abcdef") != "" {
		return "", fmt.Errorf("%s's push reported %q as the head of %s, want the commit id it pushed", c.name, oneLine(out), dir.Bookmark)
	}
	r.t.Cleanup(func() {
		if err := r.deleteBranchAt(dir.Bookmark, head); err != nil {
			fmt.Printf("teardown: could not delete branch %s of %s: %v\n", dir.Bookmark, r.env.repo, err)
		}
	})
	note("operator", "as %s's own agent: jj commit in %s, then git push %s %s:refs/heads/%s through the clone's own credential helper",
		c.name, dir.Dir, url, short(head), dir.Bookmark)
	read, err := r.branchHead(c, dir)
	if err != nil {
		return "", err
	}
	if read != head {
		return "", fmt.Errorf("%s reported %s as the head of %s, and GitHub names %q", c.name, head, dir.Bookmark, read)
	}
	note("operator", "as %s's own agent: git ls-remote %s refs/heads/%s: %s — the head it reported is on GitHub", c.name, url, dir.Bookmark, short(read))
	return head, nil
}

func (r *liveRig) branchHead(c *liveClaim, dir workspace.Workspace) (string, error) {
	ref := "refs/heads/" + dir.Bookmark
	url := "https://github.com/" + r.env.repo.String()
	out, err := r.asAgent(c, "git --git-dir="+shellQuote(dir.Clone+"/.git")+" ls-remote "+shellQuote(url)+" "+shellQuote(ref))
	if err != nil {
		return "", fmt.Errorf("%s's git ls-remote of %s: %v: %s", c.name, dir.Bookmark, err, oneLine(out))
	}
	fields := strings.Fields(out)
	if len(fields) == 0 {
		return "", nil
	}
	if len(fields) != 2 || fields[1] != ref {
		return "", fmt.Errorf("%s's git ls-remote of %s answered %q, want one %s line", c.name, dir.Bookmark, oneLine(out), ref)
	}
	return fields[0], nil
}

func (r *liveRig) holdDriftedPod(name, uid string, workers []*liveClaim, mark int, waiting *liveClaim) error {
	time.Sleep(liveSettle)
	for _, o := range r.obs.since(mark) {
		for _, c := range workers {
			if o.Locator.Claim == c.token && o.Kind != runtime.Alive && o.Kind != runtime.Uncertain {
				return fmt.Errorf("%s was observed %s at %s while the round still waited on %s: %s",
					c.name, o.Kind, o.Locator.Incarnation, waiting.name, oneLine(firstLine(o.Detail)))
			}
		}
	}
	pod, err := r.getPod(name)
	if err != nil {
		return err
	}
	if string(pod.UID) != uid || pod.Status.Phase != corev1.PodRunning {
		return fmt.Errorf("the drifted pod of %s is uid %s %s while the round waited on %s, want the running %s", name, pod.UID, pod.Status.Phase, waiting.name, uid)
	}
	s, err := r.getSandbox(name)
	if err != nil {
		return err
	}
	if s.mode() != modeRunning {
		return fmt.Errorf("the Sandbox %s is %s while the round waited on %s, want Running", name, s.mode(), waiting.name)
	}
	for _, c := range workers {
		obs, err := r.rt.Probe(r.ctx, *c.loc)
		if err != nil || obs.Kind != runtime.Alive {
			return fmt.Errorf("%s probes %s while the round waited on %s: %v", c.name, obs.Kind, waiting.name, err)
		}
	}
	note("runtime", "%s has not answered: after %s the pod %s is the same uid and Running, its Sandbox Running, and every worker in it probes Alive",
		waiting.name, liveSettle, short(uid))
	return nil
}

func (r *liveRig) assertNoTurnCut(turns []*liveTurn) error {
	for _, turn := range turns {
		until := turn.to
		if until == 0 {
			until = r.obs.mark()
		}
		for _, o := range r.obs.since(turn.from) {
			if o.seq > until || o.Locator.Claim != turn.claim.token || o.Displaced {
				continue
			}
			if o.Kind == runtime.Gone || o.Kind == runtime.NotRecordedProcess {
				return fmt.Errorf("%s was observed %s without Displaced at %s while it held the update message: %s — a turn the round cut",
					turn.claim.name, o.Kind, o.Locator.Incarnation, oneLine(firstLine(o.Detail)))
			}
		}
	}
	return nil
}

func (r *liveRig) patchContract(name, contract string) error {
	pointer := "/spec/podTemplate/metadata/annotations/" + strings.ReplaceAll(contractAnnotation, "/", "~1")
	body, err := json.Marshal([]map[string]any{{"op": "add", "path": pointer, "value": contract}})
	if err != nil {
		return err
	}
	_, err = r.kubectl("patch", "sandbox", name, "--type=json", "-p", string(body))
	return err
}

func (r *liveRig) belowTheFloorReason() (string, error) {
	reason, below := r.rt.contracts.Below(PodContract{Recorded: belowTheFloorRecord, Present: true})
	if !below {
		return "", fmt.Errorf("the runtime reads a pod made at contract %d as at or above its floor %d", belowTheFloor, r.rt.contracts.Floor)
	}
	return reason.Text, nil
}

type liveFleetRound struct {
	issue, sandbox, uid string
	workers             []*liveClaim
	dir                 workspace.Workspace
	turns               []*liveTurn
	head                string
}

func (round *liveFleetRound) names() []string {
	var names []string
	for _, c := range round.workers {
		names = append(names, c.name)
	}
	return names
}

func (r *liveRig) checkPodUpdateFleet() error {
	var rounds []*liveFleetRound
	for _, pair := range [][]string{{"update-a", "update-b"}, {"fleet-a", "fleet-b"}} {
		workers := []*liveClaim{r.claim(pair[0]), r.claim(pair[1])}
		for _, c := range workers {
			if err := r.ensureRunning(c); err != nil {
				return err
			}
		}
		first, second := workers[0], workers[1]
		if first.loc.Sandbox.PodUID != second.loc.Sandbox.PodUID {
			return fmt.Errorf("the two workers of issue %s run in pods %s and %s, want the issue's one pod",
				first.issue, first.loc.Sandbox.PodUID, second.loc.Sandbox.PodUID)
		}
		dir, err := workspace.Location(TreeRoot, r.env.repo, first.issue)
		if err != nil {
			return err
		}
		rounds = append(rounds, &liveFleetRound{
			issue: first.issue, sandbox: SandboxName(first.token), uid: first.loc.Sandbox.PodUID, workers: workers, dir: dir,
		})
	}
	if rounds[0].uid == rounds[1].uid {
		return fmt.Errorf("both issues run in pod %s, want one pod each: a round is an issue's pod", short(rounds[0].uid))
	}
	for _, round := range rounds {
		for _, c := range round.workers {
			drifted, err := r.rt.PodDrift(r.ctx, runtime.Known{Claim: c.token, Locator: c.loc})
			if err != nil {
				return fmt.Errorf("PodDrift(%s): %w", c.name, err)
			}
			if len(drifted) > 0 {
				return fmt.Errorf("the pod %s of issue %s reads drifted for %s before any change: %s",
					short(round.uid), round.issue, c.name, drifted.String())
			}
		}
	}
	note("runtime", "PodDrift of the two issue pods %s (%s) and %s (%s): nothing, for every worker of each",
		short(rounds[0].uid), rounds[0].issue, short(rounds[1].uid), rounds[1].issue)

	reason, err := r.belowTheFloorReason()
	if err != nil {
		return err
	}
	for _, round := range rounds {
		if err := r.patchContract(round.sandbox, belowTheFloorRecord); err != nil {
			return err
		}
	}
	note("operator", "patched the Sandboxes %s and %s to record %s=%s: one floor, every pod of both issues",
		rounds[0].sandbox, rounds[1].sandbox, contractAnnotation, belowTheFloorRecord)

	for _, round := range rounds {
		first := round.workers[0]
		if err := r.poll(liveSlowCommandTimeout, "the runtime to read the record of "+round.sandbox, func() (bool, error) {
			drifted, err := r.rt.PodDrift(r.ctx, runtime.Known{Claim: first.token, Locator: first.loc})
			return len(drifted) > 0, err
		}); err != nil {
			return err
		}
		for _, c := range round.workers {
			drifted, err := r.rt.PodDrift(r.ctx, runtime.Known{Claim: c.token, Locator: c.loc})
			if err != nil {
				return fmt.Errorf("PodDrift(%s): %w", c.name, err)
			}
			if !slices.Equal(drifted.Texts(), []string{reason}) || !drifted.Breaks() {
				return fmt.Errorf("PodDrift(%s) names %+v, want the one reason the floor leaves (%s)", c.name, drifted, reason)
			}
		}
	}
	note("runtime", "PodDrift of both issue pods, for all four workers: %s — the one reason both rounds are opened on", reason)

	mark := r.obs.mark()
	for _, round := range rounds {
		for _, c := range round.workers {
			round.turns = append(round.turns, &liveTurn{claim: c, from: mark})
		}
		note("harness", "update round over %s's pod %s: %s are tasked with the steps of the update message (supervise.UpdateTask)",
			round.issue, short(round.uid), strings.Join(round.names(), " and "))
	}

	second, first := rounds[1], rounds[0]
	for i, c := range second.workers {
		head, err := r.answerUpdate(c, second.dir)
		if err != nil {
			return err
		}
		second.turns[i].to = r.obs.mark()
		second.head = head
		note("harness", "update round over %s's pod %s: %s answered, reporting %s as the head of %s",
			second.issue, short(second.uid), c.name, short(head), second.dir.Bookmark)
	}
	fresh, err := r.replaceFleetPod(second, mark)
	if err != nil {
		return err
	}
	if err := r.holdDriftedPod(first.sandbox, first.uid, first.workers, mark, first.workers[0]); err != nil {
		return err
	}
	note("harness", "%s's pod %s was replaced and %s's pod %s was not: a round ends the pod of its own issue alone",
		second.issue, short(second.uid), first.issue, short(first.uid))

	for i, c := range first.workers {
		head, err := r.answerUpdate(c, first.dir)
		if err != nil {
			return err
		}
		first.turns[i].to = r.obs.mark()
		first.head = head
		note("harness", "update round over %s's pod %s: %s answered, reporting %s as the head of %s",
			first.issue, short(first.uid), c.name, short(head), first.dir.Bookmark)
	}
	firstFresh, err := r.replaceFleetPod(first, mark)
	if err != nil {
		return err
	}
	if firstFresh.Sandbox.PodUID == fresh.Sandbox.PodUID {
		return fmt.Errorf("both issues resumed into pod %s, want one pod each", short(fresh.Sandbox.PodUID))
	}

	var turns []*liveTurn
	for _, round := range rounds {
		turns = append(turns, round.turns...)
	}
	if err := r.assertNoTurnCut(turns); err != nil {
		return err
	}
	note("harness", "no worker of either issue — each issue's architect among them — was observed Gone or NotRecordedProcess without Displaced between its task and its answer: the fleet's round cut no turn")

	for _, round := range rounds {
		kept, err := r.branchHead(round.workers[0], round.dir)
		if err != nil {
			return err
		}
		if kept != round.head {
			return fmt.Errorf("%s of %s is at %s after the replacement, want the last head %s its workers reported", round.dir.Bookmark, r.env.repo, kept, round.head)
		}
		note("operator", "as %s's own agent in the new pod: git ls-remote names %s at %s, the head its last worker reported — the work outlived the pod that held it",
			round.workers[0].name, round.dir.Bookmark, short(kept))
	}

	for _, round := range rounds {
		for _, c := range round.workers {
			if err := r.suspend(c); err != nil {
				return fmt.Errorf("suspend %s after the check: %w", c.name, err)
			}
		}
	}
	note("runtime", "the four workers of %s and %s suspended; the two pods the rounds made stay", first.issue, second.issue)
	return nil
}

func (r *liveRig) replaceFleetPod(round *liveFleetRound, mark int) (runtime.Locator, error) {
	first := round.workers[0]
	if _, err := r.rt.ReplacePod(r.ctx, runtime.Known{Claim: first.token, Locator: first.loc}, stillDue); err != nil {
		return runtime.Locator{}, fmt.Errorf("ReplacePod, which records the round's decision over %s's pod %s: %w", round.issue, short(round.uid), err)
	}
	note("runtime", "ReplacePod(%s): %s's round is over, so the roles in pod %s are stopped and the next launch evicts it", first.name, round.issue, short(round.uid))
	for _, c := range round.workers {
		loc := *c.loc
		ended, ok := r.obs.await(mark, liveGoneLimit, func(o runtime.Observation) bool {
			return o.Locator.Claim == c.token && (o.Kind == runtime.Gone || o.Kind == runtime.NotRecordedProcess)
		})
		if !ok {
			return runtime.Locator{}, fmt.Errorf("no end of %s's %s within %s", c.name, loc.Incarnation, liveGoneLimit)
		}
		if !sameLocator(ended.Locator, loc) || !ended.Displaced {
			return runtime.Locator{}, fmt.Errorf("%s's end is %s at %s, Displaced %t: %s; want Displaced at its recorded %s",
				c.name, ended.Kind, ended.Locator.Incarnation, ended.Displaced, ended.Detail, loc.Incarnation)
		}
		note("runtime", "Observe: %s for %s's recorded %s, Displaced — %s", ended.Kind, c.name, short(loc.Incarnation), oneLine(firstLine(ended.Detail)))
		c.loc, c.state = nil, stateDead
	}
	var fresh runtime.Locator
	for _, c := range round.workers {
		since := time.Now()
		resumed, err := r.resume(c, c.session)
		if err != nil {
			return runtime.Locator{}, fmt.Errorf("the %s's Resume after %s's round: %w", c.name, round.issue, err)
		}
		if _, err := r.awaitRunning(c, since); err != nil {
			return runtime.Locator{}, err
		}
		if resumed.Sandbox.PodUID == round.uid {
			return runtime.Locator{}, fmt.Errorf("%s resumed into the round's own pod %s, which ReplacePod ended", c.name, round.uid)
		}
		if fresh.Sandbox == nil {
			fresh = resumed
		} else if resumed.Sandbox.PodUID != fresh.Sandbox.PodUID {
			return runtime.Locator{}, fmt.Errorf("%s resumed into pod %s, want the one pod %s the round's first resume made", c.name, resumed.Sandbox.PodUID, fresh.Sandbox.PodUID)
		}
		note("runtime", "Resume(%s, %s) returned %s in the new pod %s, registered at generation %d",
			c.name, c.session, short(resumed.Incarnation), short(resumed.Sandbox.PodUID), c.gen)
	}
	for _, c := range round.workers {
		drifted, err := r.rt.PodDrift(r.ctx, runtime.Known{Claim: c.token, Locator: c.loc})
		if err != nil {
			return runtime.Locator{}, fmt.Errorf("PodDrift(%s) after %s's round: %w", c.name, round.issue, err)
		}
		if len(drifted) > 0 {
			return runtime.Locator{}, fmt.Errorf("the pod %s %s's round made reads drifted for %s: %s",
				short(fresh.Sandbox.PodUID), round.issue, c.name, drifted.String())
		}
	}
	note("runtime", "PodDrift of the pod %s %s's round made: nothing — the replacement carries the configuration a pod made now is built from",
		short(fresh.Sandbox.PodUID), round.issue)
	return fresh, nil
}
