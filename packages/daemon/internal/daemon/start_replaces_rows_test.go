//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	startReplacesArchitect = claim.Agent(claim.RoleArchitect)
	startReplacesWorker    = claim.Agent(claim.RoleImplementer)
	startReplacesAdded     = claim.Agent("implementer-2")
)

type startReplacesTimes struct {
	left, settles, again time.Duration
}

var startReplacesLiveTimes = startReplacesTimes{left: 6 * time.Minute, settles: 5 * time.Minute, again: 2 * time.Minute}

func startReplacesMarker(issue, task string) string {
	return "start-replaces-" + strings.ToLower(issue) + "-task-" + task
}

func (r *startReplacesRig) checkPod(issue string, pod startReplacesPod, claims ...supervise.Claim) {
	if r.runtimeClass != "" && pod.RuntimeClass != r.runtimeClass {
		startReplacesBreak("the pod %s of %s runs under the runtime class %q, want %q", pod.UID, issue, pod.RuntimeClass, r.runtimeClass)
	}
	if pod.Account != r.account {
		startReplacesBreak("the pod %s of %s runs as the ServiceAccount %q, want %q", pod.UID, issue, pod.Account, r.account)
	}
	for _, c := range claims {
		if at := startReplacesPodOf(c); at != pod.UID {
			startReplacesBreak("%s runs in the pod %q, and the API server holds the pod %s of %s", c.Token, at, pod.UID, issue)
		}
	}
}

func startReplacesPromptsShown(prompts []startReplacesPrompt) string {
	shown := []string{fmt.Sprintf("%d prompts", len(prompts))}
	for _, prompt := range prompts {
		shown = append(shown, fmt.Sprintf("%s to %s generation %d session %s", startReplacesClock(prompt.At), prompt.Claim, prompt.Generation, prompt.Session))
	}
	return strings.Join(shown, "; ")
}

func startReplacesPlanOf(issue string, more ...string) []startReplacesTask {
	text := func(task string) string {
		return "Do the work of task " + task + " (" + startReplacesMarker(issue, task) + ")."
	}
	tasks := []startReplacesTask{{ID: "a", Agent: string(startReplacesWorker), Text: text("a")}}
	for _, task := range more {
		tasks = append(tasks, startReplacesTask{ID: task, Agent: string(startReplacesAdded), Text: text(task)})
	}
	return tasks
}

type startReplacesPair struct {
	pod       startReplacesPod
	architect startReplacesLaunch
	worker    startReplacesLaunch
}

func (r *startReplacesRig) idlePair(issue string) startReplacesPair {
	architect, architectClaim := r.agentIn(issue, startReplacesArchitect, startReplacesSetupBound)
	worker, workerClaim := r.agentIn(issue, startReplacesWorker, startReplacesSetupBound)
	r.awaitIdle(architect.Claim, 2*time.Minute)
	r.awaitIdle(worker.Claim, 2*time.Minute)
	pod := r.livePod(issue)
	r.checkPod(issue, pod, architectClaim, workerClaim)
	return startReplacesPair{pod: pod, architect: architect, worker: worker}
}

type startReplacesRound struct {
	id    string
	first time.Time
}

func (r *startReplacesRig) followRounds(issue string) (rounds func() ([]startReplacesRound, error), stop func()) {
	ctx, cancel := context.WithCancel(r.ctx)
	var mu sync.Mutex
	var seen []startReplacesRound
	fault := errors.New("no read of the claims has ended")
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			held, err := r.roundsOf(issue)
			at := time.Now().UTC()
			if ctx.Err() != nil {
				return
			}
			mu.Lock()
			fault = err
			for _, id := range held {
				if !slices.ContainsFunc(seen, func(round startReplacesRound) bool { return round.id == id }) {
					seen = append(seen, startReplacesRound{id: id, first: at})
				}
			}
			mu.Unlock()
			select {
			case <-ctx.Done():
			case <-time.After(startReplacesPoll):
			}
		}
	}()
	return func() ([]startReplacesRound, error) {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(seen), fault
		}, func() {
			cancel()
			<-done
		}
}

func startReplacesRoundsShown(rounds []startReplacesRound, err error) string {
	shown := []string{fmt.Sprintf("%d rounds, last read error %v", len(rounds), err)}
	for _, round := range rounds {
		shown = append(shown, round.id+" first recorded "+startReplacesClock(round.first))
	}
	return strings.Join(shown, "; ")
}

func (r *startReplacesRig) addedAgent(a1 *startReplacesRow, issue string, times startReplacesTimes) {
	r.agentIn(issue, startReplacesArchitect, startReplacesSetupBound)
	r.registerPlan(issue, startReplacesPlanOf(issue))
	r.openGate(issue)
	pair := r.idlePair(issue)
	if !r.until(time.Now().Add(2*time.Minute), func() bool {
		return len(r.control.promptsOf(pair.worker.Claim, 0, startReplacesMarker(issue, "a"))) > 0
	}) {
		startReplacesBreak("%s was not given its task within 2m0s, so the first plan version did not start it", pair.worker.Claim)
	}
	r.awaitIdle(pair.worker.Claim, 2*time.Minute)
	added := r.token(issue, startReplacesAdded)
	if _, held := r.stored(added); held || r.board.taken(issue, "b") {
		startReplacesBreak("%s has a claim or task b is taken before the plan named them", added)
	}
	rounds, stop := r.followRounds(issue)
	defer stop()
	r.sleepUntil(time.Now().Add(2 * startReplacesPoll))
	registered := a1.mark("the later plan version was given", time.Now())
	r.registerPlan(issue, startReplacesPlanOf(issue, "b"))

	var refused startReplacesRefusal
	waits := r.until(registered.Add(times.settles), func() bool {
		refused = r.podWait(added, pair.pod.UID)
		return refused.Text != ""
	})
	taken := r.board.taken(issue, "b")
	a1.mark("the start's refusal", refused.At)
	a1.judge("start-waits-for-its-pod", waits && taken,
		fmt.Sprintf("the daemon takes task b for %s, and its start waits and names the pod %s, within %s", added, pair.pod.UID, times.settles),
		fmt.Sprintf("task b taken %t; the start's wait at %s: %s", taken, startReplacesClock(refused.At), refused.Text))

	round := supervise.PodRound(pair.pod.UID)
	from := registered
	if r.whileItWaits != nil {
		held, err := r.roundsOf(issue)
		a1.note("the rounds recorded just before the restart", fmt.Sprintf("%v, read error %v", held, err))
		from = a1.mark("the daemon's restart while the start waits", r.whileItWaits())
	}
	opened := r.until(from.Add(times.settles), func() bool {
		held, err := r.roundsOf(issue)
		return err == nil && held[pair.architect.Claim] == round && held[pair.worker.Claim] == round
	})
	others := []startReplacesLaunch{pair.architect, pair.worker}
	asked := func(token claim.Token) []string {
		told, _ := r.toldOfRound(issue, pair.pod.UID, registered)
		return slices.DeleteFunc(told, func(told string) bool { return !strings.Contains(told, " to "+string(token)+" at ") })
	}
	for _, before := range others {
		reached := opened && r.until(from.Add(times.settles), func() bool { return len(asked(before.Claim)) > 0 })
		a1.judge("ask-reaches-"+string(before.Role), reached, fmt.Sprintf("the ask of the round over %s goes to %s within %s", pair.pod.UID, before.Claim, times.settles), strings.Join(asked(before.Claim), "; "))
	}
	for _, before := range others {
		r.control.answer(before, round)
	}
	answered := opened && r.until(time.Now().Add(times.settles), func() bool {
		return !slices.ContainsFunc(others, func(before startReplacesLaunch) bool { return !r.accepted(before.Claim, round) })
	})
	last := a1.mark("both agents answered", time.Now())
	a1.judge("agents-answer", answered, fmt.Sprintf("the daemon takes the answers of both agents to the round %s within %s", round, times.settles),
		fmt.Sprintf("%+v; %+v", r.control.answersOf(pair.architect.Claim, round), r.control.answersOf(pair.worker.Claim, round)))

	var next startReplacesPod
	replaced := false
	if answered {
		_, next, replaced = r.replacedBy(issue, pair.pod.UID, last.Add(times.settles))
	}
	deadline := time.Now()
	if replaced {
		deadline = deadline.Add(times.settles)
	}
	agent, held, ready := r.awaitAgent(added, 0, deadline)
	given := func() int { return len(r.control.promptsOf(added, 0, startReplacesMarker(issue, "b"))) }
	runs := replaced && ready && startReplacesPodOf(held) == next.UID && r.until(deadline, func() bool { return given() > 0 })
	a1.judge("added-agent-runs-in-the-new-pod", runs, fmt.Sprintf("%s is ready in the new pod %s and is given task b", added, next.UID),
		fmt.Sprintf("ready %t, generation %d, pod %q, task given %d times", ready, agent.Generation, startReplacesPodOf(held), given()))
	for _, before := range others {
		agent, held, ready := r.awaitAgent(before.Claim, before.Generation, deadline)
		a1.judge("returns-"+string(before.Role), replaced && ready && agent.Session == before.Session && startReplacesPodOf(held) == next.UID,
			fmt.Sprintf("%s is back in the new pod in its session %s", before.Claim, before.Session),
			fmt.Sprintf("ready %t, session %s, pod %q", ready, agent.Session, startReplacesPodOf(held)))
	}
	r.sleepUntil(time.Now().Add(times.again))
	seen, err := rounds()
	a1.judge("one-round-after-the-plan-version", err == nil && len(seen) == 1 && seen[0].id == round && !seen[0].first.Before(registered),
		fmt.Sprintf("one round, %s, first recorded after the plan version at %s", round, startReplacesClock(registered)), startReplacesRoundsShown(seen, err))
	a1.judge("one-new-pod", replaced && len(r.podsOf(issue)) == 2, fmt.Sprintf("the pod %s and one new pod, also %s after the agents were judged", pair.pod.UID, times.again), r.podsShown(issue))
}

func (r *startReplacesRig) restartAs(account string, plugins bool) time.Time {
	r.d.stop()
	r.configure(account, plugins)
	r.account = account
	r.boot()
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.boots[len(r.boots)-1]
}

func (r *startReplacesRig) judgeUntouched(row *startReplacesRow, issue, uid string, since time.Time, watch time.Duration, meanwhile func() time.Time) {
	rounds, stop := r.followRounds(issue)
	defer stop()
	until := meanwhile().Add(watch)
	r.sleepUntil(until)
	seen, err := rounds()
	row.judge("no-round", err == nil && len(seen) == 0, fmt.Sprintf("no claim of %s records an update round between %s and %s", issue, startReplacesClock(since), startReplacesClock(until)), startReplacesRoundsShown(seen, err))
	row.judge("pod-stays", r.staysUntil(issue, uid, until) && len(r.podsOf(issue)) == 1, fmt.Sprintf("the pod %s stays until %s, and no other is made", uid, startReplacesClock(until)), r.podsShown(issue))
	asks, err := r.asksWritten(issue, since)
	row.judge("no-ask-row", err == nil && asks == 0, "no outbox row of the kind update_ask since "+startReplacesClock(since), fmt.Sprintf("%d rows, error %v", asks, err))
	told, err := r.toldOfRound(issue, uid, since)
	row.judge("no-role-is-asked", err == nil && len(told) == 0, "no role of "+issue+" is told of an update since "+startReplacesClock(since), fmt.Sprintf("%d told, read error %v: %s", len(told), err, strings.Join(told, "; ")))
}

func (r *startReplacesRig) belowFloor(r8 *startReplacesRow, issue string, older int, times startReplacesTimes) {
	before, beforeClaim := r.agentIn(issue, startReplacesArchitect, startReplacesSetupBound)
	r.awaitIdle(before.Claim, 2*time.Minute)
	pod := r.livePod(issue)
	r.checkPod(issue, pod, beforeClaim)
	if before.Contract != older || beforeClaim.PluginContract != older {
		startReplacesBreak("the architect of %s registered the plugin contract %d, and its claim records %d, want the older %d", issue, before.Contract, beforeClaim.PluginContract, older)
	}
	r.d.stop()
	r.lowerContract(issue, pod, older)
	if !r.until(time.Now().Add(time.Minute), func() bool { return r.recordedContract(issue, pod) == older }) {
		startReplacesBreak("the pod %s records the contract %d, want %d, below the floor %d", pod.UID, r.recordedContract(issue, pod), older, api.DaemonAPIFloor())
	}
	r.mu.Lock()
	delete(r.contracts, issue)
	r.mu.Unlock()
	since := r8.mark("the restart of the daemon, with its plugins", r.restartAs(r.account, true))
	r.judgeUntouched(r8, issue, pod.UID, since, times.left, func() time.Time {
		agent, held, ready := r.awaitAgent(before.Claim, before.Generation, since.Add(times.settles))
		watched := r8.mark("the watch after the restarted role was ready", time.Now())
		r8.judge("starts-again-on-the-daemons-plugin", ready && agent.Contract == api.DaemonAPIVersion(),
			fmt.Sprintf("%s runs again within %s and registers the plugin contract %d after %d", before.Claim, times.settles, api.DaemonAPIVersion(), older),
			fmt.Sprintf("ready %t, generation %d after %d, contract %d", ready, agent.Generation, before.Generation, agent.Contract))
		r8.judge("same-pod-and-session", ready && agent.Resumed && agent.Session == before.Session && startReplacesPodOf(held) == pod.UID,
			fmt.Sprintf("it runs in its session %s in the pod %s, whose record says %d, below the floor %d", before.Session, pod.UID, older, api.DaemonAPIFloor()),
			fmt.Sprintf("resumed %t, session %s, pod %q", agent.Resumed, agent.Session, startReplacesPodOf(held)))
		return watched
	})
}

func (r *startReplacesRig) namedAgent(r9 *startReplacesRow, issue string, times startReplacesTimes) {
	r.agentIn(issue, startReplacesArchitect, startReplacesSetupBound)
	r.registerPlan(issue, startReplacesPlanOf(issue))
	r.openGate(issue)
	pair := r.idlePair(issue)
	if !r.until(time.Now().Add(2*time.Minute), func() bool {
		return len(r.control.promptsOf(pair.worker.Claim, 0, startReplacesMarker(issue, "a"))) > 0
	}) {
		startReplacesBreak("%s was not given its task within 2m0s, so the first plan version did not start it", pair.worker.Claim)
	}
	r.awaitIdle(pair.worker.Claim, 2*time.Minute)
	plan := startReplacesPlanOf(issue, "b")
	for i := range plan {
		if plan[i].ID == "b" {
			plan[i].Needs = []string{"a"}
		}
	}
	registered := r9.mark("the plan version that names the agent was given", time.Now())
	fmt.Printf("   the plan taken: %s\n", r.registerPlan(issue, plan))
	r.judgeUntouched(r9, issue, pair.pod.UID, registered, times.settles, func() time.Time { return registered })
	added := r.token(issue, startReplacesAdded)
	_, held := r.stored(added)
	taken := r.board.taken(issue, "b")
	r9.judge("named-agent-is-not-due", !held && !taken, fmt.Sprintf("the daemon starts no %s, whose task needs the unfinished task a", added),
		fmt.Sprintf("a claim of it is stored: %t; task b taken: %t", held, taken))
}

func (r *startReplacesRig) startedUnderAnotherAccount(r10 *startReplacesRow, issue, next string, older int, times startReplacesTimes) {
	before, beforeClaim := r.agentIn(issue, startReplacesArchitect, startReplacesSetupBound)
	r.awaitIdle(before.Claim, 2*time.Minute)
	pod := r.livePod(issue)
	r.checkPod(issue, pod, beforeClaim)
	if before.Contract != older || pod.Account == next {
		startReplacesBreak("the architect of %s registered the plugin contract %d in a pod of the ServiceAccount %q, want the older %d and another account than %q", issue, before.Contract, pod.Account, older, next)
	}
	r.mu.Lock()
	delete(r.contracts, issue)
	r.mu.Unlock()
	since := r10.mark("the daemon's restart with "+next+" and its plugins", r.restartAs(next, true))
	r.judgeUntouched(r10, issue, pod.UID, since, times.left, func() time.Time {
		agent, held, ready := r.awaitAgent(before.Claim, before.Generation, since.Add(times.settles))
		watched := r10.mark("the watch after the role was started again", time.Now())
		r10.judge("starts-again", ready && agent.Generation > before.Generation,
			fmt.Sprintf("%s is started again within %s, after generation %d", before.Claim, times.settles, before.Generation),
			fmt.Sprintf("ready %t, generation %d", ready, agent.Generation))
		r10.judge("same-pod-and-session", ready && agent.Resumed && agent.Session == before.Session && startReplacesPodOf(held) == pod.UID,
			fmt.Sprintf("it runs in its session %s in the pod %s of the ServiceAccount %q, where the daemon's is %q", before.Session, pod.UID, pod.Account, next),
			fmt.Sprintf("resumed %t, session %s, pod %q", agent.Resumed, agent.Session, startReplacesPodOf(held)))
		return watched
	})
}

func (r *startReplacesRig) changedAccount(r1, r2 *startReplacesRow, issue, next string, times startReplacesTimes) {
	pair := r.idlePair(issue)
	since := r1.mark("the daemon's restart with "+next, r.restartAs(next, false))
	r.judgeUntouched(r1, issue, pair.pod.UID, since, times.left, func() time.Time { return since })

	grant := r.grant(api.GrantRequest{}, testOperatorToken)
	var status int
	var answer string
	var err error
	r.until(time.Now().Add(2*time.Minute), func() bool {
		status, answer, err = r.post("/legion/v1/issues/pod-update", api.PodUpdateRequest{GrantID: grant, Issue: issue}, "")
		return err == nil && status == http.StatusOK
	})
	var update api.PodUpdateResponse
	decoded := json.Unmarshal([]byte(answer), &update)
	if !r2.judge("round-opens", err == nil && status == http.StatusOK && decoded == nil && update.Round != "", "replace_pod of "+issue+" answers 200 with its round", fmt.Sprintf("%d %s %v", status, answer, err)) {
		return
	}
	r2.mark("replace_pod answered", time.Now())
	tokens := []claim.Token{pair.architect.Claim, pair.worker.Claim}
	r.control.answer(pair.architect, update.Round)
	r.control.answer(pair.worker, update.Round)
	answered := r.until(time.Now().Add(times.settles), func() bool {
		return !slices.ContainsFunc(tokens, func(token claim.Token) bool { return !r.accepted(token, update.Round) })
	})
	r2.judge("roles-answer", answered, fmt.Sprintf("the daemon takes the answer of both roles to the round %s within %s", update.Round, times.settles),
		fmt.Sprintf("%+v; %+v", r.control.answersOf(tokens[0], update.Round), r.control.answersOf(tokens[1], update.Round)))
	last := r2.mark("both roles answered", time.Now())
	_, after, replaced := r.replacedBy(issue, pair.pod.UID, last.Add(times.settles))
	r2.judge("pod-replaced", replaced, fmt.Sprintf("the pod %s is replaced within %s of the answers", pair.pod.UID, times.settles), r.podsShown(issue))
	r2.judge("new-account", replaced && after.Account == next, "the new pod runs as "+next, fmt.Sprintf("%q; %s", after.Account, r.podsShown(issue)))
	for _, before := range []startReplacesLaunch{pair.architect, pair.worker} {
		agent, held, ready := r.awaitAgent(before.Claim, before.Generation, last.Add(2*times.settles))
		r2.judge("runs-again-"+string(before.Role), replaced && ready && agent.Session == before.Session && startReplacesPodOf(held) == after.UID,
			fmt.Sprintf("%s runs in the new pod in its session %s", before.Claim, before.Session),
			fmt.Sprintf("ready %t, session %s, pod %q", ready, agent.Session, startReplacesPodOf(held)))
	}
}

func (r *startReplacesRig) accepted(token claim.Token, round string) bool {
	return slices.ContainsFunc(r.control.answersOf(token, round), func(answer startReplacesAnswer) bool { return answer.Status == http.StatusNoContent })
}
