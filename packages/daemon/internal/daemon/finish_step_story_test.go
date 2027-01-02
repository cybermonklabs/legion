//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// finishCopy is one copy of the finish step: its issue, the pod of its build task, and the key and
// receipt of the report that the pod's agent made.
type finishCopy struct {
	name, host, issue string
	pod               *finishPod
	key               string
	receipt           report.Receipt
}

func finishPlan() []dispatch.WorkflowTask {
	return []dispatch.WorkflowTask{
		{ID: "build", Role: "implementer", Type: "implementation", Agent: "implementer", Merges: new(false)},
		{ID: "verify", Role: "tester", Type: "testing", Agent: "tester", Needs: []string{"build"}, Attests: []string{"build"}, Merges: new(false)},
	}
}

// TestFinishStepAcrossDaemonAndDispatchRestarts has the agent of a build task on each host finish
// through the dispatch command while the daemon is down, and follows each report from its save to
// the one successor that the restarted daemon starts: with the command's reply lost after Dispatch
// committed, with Dispatch away during the finish, and with the command killed between its save
// and its send.
func TestFinishStepAcrossDaemonAndDispatchRestarts(t *testing.T) {
	r := newFinishRig(t, "Finish step across restarts")
	r.cfg.AdmissionCap = 8
	copies := []*finishCopy{
		{name: "reply lost on Oh My Pi", host: "omp"}, {name: "reply lost on Claude Code", host: "claude"},
		{name: "Dispatch away", host: "claude"}, {name: "command killed", host: "omp"},
	}
	for _, c := range copies {
		c.issue = r.issue("Finish the build: " + c.name)
		r.plan(c.issue, finishPlan()...)
	}
	r.boot()
	for _, c := range copies {
		r.status(c.issue, "todo")
	}
	for _, c := range copies {
		r.answerArchitect(c.issue)
	}
	for _, c := range copies {
		c.pod = r.startPod(c.host, c.issue, "build")
		c.pod.taskStart()
	}
	lost, away, killed := copies[:2], copies[2], copies[3]

	r.d.stop()
	if response, err := http.Get(r.d.base + "/healthz"); err == nil {
		response.Body.Close()
		t.Fatalf("the stopped daemon answered healthz: %s", response.Status)
	}
	note := `{"note":"The change is ready to test."}`
	facts := report.Facts{Summary: "Implemented the task.", Commit: keepsHead, Body: note}

	p := away.pod
	outage := r.front.fault(&finishFault{match: reportsTo("", p.issue, p.launch.Attempt), away: true})
	run := p.turn(reportArgs(facts.Summary, facts.Commit, facts.Body))[0]
	away.key = run.answer().Key
	if run.code != 0 || !run.answer().Saved || away.key == "" {
		t.Fatalf("%s: %s, want the report saved and left to the launcher", away.name, run)
	}
	testwait.Eventually(t, away.name+": the launcher to try the report while Dispatch is away", func() bool {
		return len(r.front.seen(reportsTo("launcher", p.issue, p.launch.Attempt))) > 0
	})
	if answer, found := p.savedAnswer(away.key); found {
		t.Fatalf("%s: the launcher holds the answer %+v to the report although Dispatch gave none", away.name, answer)
	}
	if attempt := keepsAttempt(t, r.client, p.issue, p.launch.Attempt); attempt.Report != nil {
		t.Fatalf("%s: Dispatch holds the report %+v while it was away", away.name, attempt.Report)
	}
	r.front.clear(outage)

	for _, c := range lost {
		p := c.pod
		r.front.fault(&finishFault{match: reportsTo("command", p.issue, p.launch.Attempt), lose: true, left: 1})
		r.front.fault(&finishFault{match: reportsTo("launcher", p.issue, p.launch.Attempt), lose: true, left: 1})
		run := p.turn(reportArgs(facts.Summary, facts.Commit, facts.Body))[0]
		c.key = run.answer().Key
		if run.code != 0 || !run.answer().Saved || c.key == "" {
			t.Fatalf("%s: %s, want the report saved and its answer left to the launcher", c.name, run)
		}
		sent := r.front.seen(reportsTo("", p.issue, p.launch.Attempt))
		if len(sent) != 1 || sent[0].sender != "command" || !sent[0].forwarded || !sent[0].lost || sent[0].status != http.StatusOK {
			t.Fatalf("%s: Dispatch's addresses saw %v, want the command's one send, committed and its reply lost", c.name, sent)
		}
		if err := json.Unmarshal(sent[0].answer, &c.receipt); err != nil || c.receipt.Status != report.Accepted || c.receipt.ID == "" ||
			!c.receipt.ForLaunch(p.issue, p.launch.Attempt, p.launch.Launch, p.session) || !c.receipt.Facts.SameAs(facts) {
			t.Fatalf("%s: report while the daemon is down = %d %s (%v), want a receipt of launch %d of %s by %s with the commit %s",
				c.name, sent[0].status, sent[0].answer, err, p.launch.Launch, p.launch.Attempt, p.session, keepsHead)
		}
		r.recordedOnce(t, p.issue, p.launch.Attempt, c.receipt.ID, p.session, c.name+": while the daemon is down,")
		p.requireSavedOnce(c.key, sent[0])
		testwait.Eventually(t, c.name+": the launcher's first retry to reach Dispatch and lose its reply", func() bool {
			retries := r.front.seen(reportsTo("launcher", p.issue, p.launch.Attempt))
			return len(retries) == 1 && retries[0].lost
		})
		if answer, found := p.savedAnswer(c.key); found {
			t.Fatalf("%s: the launcher holds the answer %+v although both replies were lost", c.name, answer)
		}
		p.restartLauncher(p.made)
		c.pod.awaitAnswer(c.key, c.receipt.ID, c.name+": the restarted launcher's final answer")
	}

	p = killed.pod
	held := r.front.fault(&finishFault{match: reportsTo("", p.issue, p.launch.Attempt), release: make(chan struct{})})
	if run := p.killedReport(facts); run.code == 0 {
		t.Fatalf("%s: %s, want the command killed before its send reached Dispatch", killed.name, run)
	}
	testwait.Eventually(t, killed.name+": the launcher to try the report that the killed command saved", func() bool {
		return len(r.front.seen(reportsTo("launcher", p.issue, p.launch.Attempt))) > 0
	})
	p.stop()
	keys := p.savedKeys()
	if len(keys) != 1 {
		t.Fatalf("%s: the killed command left the saved requests %q, want its one report", killed.name, keys)
	}
	killed.key = keys[0]
	first := r.front.seen(reportsTo("command", p.issue, p.launch.Attempt))
	if len(first) != 1 || first[0].forwarded {
		t.Fatalf("%s: the command's sends are %v, want one that never reached Dispatch", killed.name, first)
	}
	p.requireSavedOnce(killed.key, first[0])
	if answer, found := p.savedAnswer(killed.key); found {
		t.Fatalf("%s: the pod holds the answer %+v before any send reached Dispatch", killed.name, answer)
	}
	p.restartLauncher(time.Now())
	p.turn()
	testwait.Receive(t, killed.name+": the end of a turn of the later run", p.ended)
	if retries := r.front.seen(reportsTo("launcher", p.issue, p.launch.Attempt)); len(retries) != 1 {
		t.Fatalf("%s: the launcher sent the report %d times, want only the try of the run that saved it: a later run has another login", killed.name, len(retries))
	}
	p.restartLauncher(p.made)
	testwait.Eventually(t, killed.name+": the restarted launcher to try the report before Dispatch gets it", func() bool {
		return len(r.front.seen(reportsTo("launcher", p.issue, p.launch.Attempt))) == 2
	})
	if _, found := p.savedAnswer(killed.key); found || len(p.savedKeys()) != 1 {
		t.Fatalf("%s: before the restarted launcher's send the pod holds %q and an answer %t, want the one report and no answer", killed.name, p.savedKeys(), found)
	}
	p.requireSavedOnce(killed.key, first[0])
	if attempt := keepsAttempt(t, r.client, p.issue, p.launch.Attempt); attempt.Report != nil {
		t.Fatalf("%s: Dispatch holds the report %+v before any send reached it", killed.name, attempt.Report)
	}
	close(held.release)
	r.front.clear(held)
	killed.receipt = p.awaitAnswer(killed.key, "", killed.name+": the launcher's final answer after its restart")

	p = away.pod
	away.receipt = p.awaitAnswer(away.key, "", away.name+": the running launcher's final answer after Dispatch came back")
	if turns, runs := p.turns.Load(), len(p.runs); turns != 2 || runs != 2 {
		t.Fatalf("%s: the agent had %d turns and ran the command %d times, want the task start and one report: the outage made it redo its work", away.name, turns, runs)
	}

	for _, c := range copies {
		p := c.pod
		if c.receipt.Status != report.Accepted || !c.receipt.ForLaunch(p.issue, p.launch.Attempt, p.launch.Launch, p.session) || !c.receipt.Facts.SameAs(facts) {
			t.Fatalf("%s: the final receipt is %+v, want an accepted receipt of launch %d of %s by %s with the commit %s",
				c.name, c.receipt, p.launch.Launch, p.launch.Attempt, p.session, keepsHead)
		}
		r.recordedOnce(t, p.issue, p.launch.Attempt, c.receipt.ID, p.session, c.name+": with the daemon down,")
		for _, write := range r.front.seen(reportsTo("", p.issue, p.launch.Attempt)) {
			if write.sender == "daemon" || write.session != p.session || write.key != c.key {
				t.Fatalf("%s: Dispatch's addresses saw %v, want only the worker's command and launcher with the saved key %s", c.name, write, c.key)
			}
		}
		if next := typedPlanSlot(t, readTypedPlan(t, r.client, p.issue), "verify"); !next.Ready || next.Attempt != "" {
			t.Fatalf("%s: the stopped daemon left the successor %+v, want ready and unstarted", c.name, next)
		}
		p.stop()
	}

	rebindHeldPorts(t, &r.cfg)
	r.boot()
	for _, c := range copies {
		p := c.pod
		tester := r.startTask(p.issue, "verify")
		if inputs := keepsAttempt(t, r.client, p.issue, tester.launch.Attempt).Inputs; len(inputs) != 1 || inputs[0].Attempt != p.launch.Attempt || !inputs[0].Attests {
			t.Fatalf("%s: the tester took the inputs %+v, want the accepted build attempt %s", c.name, inputs, p.launch.Attempt)
		}
	}
	for _, c := range copies {
		p := c.pod
		successors, builds := 0, 0
		for _, call := range append(r.rt.CallsOf("Spawn"), r.rt.CallsOf("Resume")...) {
			switch {
			case call.Spec.Issue == p.issue && call.Spec.Role == claim.RoleTester:
				successors++
			case call.Spec.Claim == p.launch.Claim:
				builds++
			}
		}
		if successors != 1 || builds != 1 {
			t.Fatalf("%s: the restarted daemon made %d tester launches and %d launches of the build worker, want one successor and no other assignment", c.name, successors, builds)
		}
		r.recordedOnce(t, p.issue, p.launch.Attempt, c.receipt.ID, p.session, c.name+": after the successor started,")
	}
}

// requireSavedOnce requires one saved report under key, of the pod's launch and session, whose bytes
// the write carried under the same key.
func (p *finishPod) requireSavedOnce(key string, write finishWrite) {
	t := p.r.t
	t.Helper()
	saved := p.savedReport(key)
	if saved.Key != key || saved.Issue != p.issue || saved.Attempt != p.launch.Attempt || saved.Launch != p.launch.Launch ||
		saved.BindingID != p.launch.BindingID || saved.Session != p.session || saved.Path != "/api/v2/issues/"+p.issue+"/runs/"+p.launch.Attempt+"/reports" {
		t.Fatalf("%s %s: the saved report is %+v, want launch %d of %s bound as %s to %s", p.host, p.issue, saved, p.launch.Launch, p.launch.Attempt, p.launch.BindingID, p.session)
	}
	if write.key != key || !bytes.Equal(write.body, []byte(saved.Body)) || write.session != p.session {
		t.Fatalf("%s %s: the %s sent key %s as %s with the bytes %s, want the saved key %s, the worker session %s and the saved bytes %s",
			p.host, p.issue, write.sender, write.key, write.session, write.body, key, p.session, saved.Body)
	}
}

// awaitAnswer waits for the launcher's final answer to key, requires it to be Dispatch's receipt,
// the receipt id when it is not empty, and requires the launcher's last send to carry the saved
// key and bytes with the worker's login.
func (p *finishPod) awaitAnswer(key, id, what string) report.Receipt {
	t := p.r.t
	t.Helper()
	var receipt report.Receipt
	testwait.Eventually(t, what, func() bool {
		answer, found := p.savedAnswer(key)
		if !found {
			return false
		}
		if err := json.Unmarshal([]byte(answer.Body), &receipt); answer.Status != http.StatusOK || err != nil || receipt.ID == "" || id != "" && receipt.ID != id {
			t.Fatalf("%s: the launcher's answer is %d %s (%v), want 200 and the receipt %s", what, answer.Status, answer.Body, err, id)
		}
		return true
	})
	retries := p.r.front.seen(reportsTo("launcher", p.issue, p.launch.Attempt))
	if len(retries) == 0 || !strings.Contains(string(retries[len(retries)-1].answer), receipt.ID) {
		t.Fatalf("%s: the launcher's sends are %v, want the last one answered with the receipt %s", what, retries, receipt.ID)
	}
	p.requireSavedOnce(key, retries[len(retries)-1])
	return receipt
}

