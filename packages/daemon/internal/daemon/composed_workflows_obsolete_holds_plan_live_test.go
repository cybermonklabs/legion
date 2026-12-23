//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func proveObsoleteHoldsPlan(t *testing.T, r *stepRecordsRig, f obsoleteHoldsFixture) {
	t.Helper()
	owner := &ownerStepsRig{stepRecordsRig: r}
	// This pins main's behaviour: the boot judges no stored plan for attestation. Only register_plan
	// refuses a plan for the missing attester (plan.Unattested), and the loader only warns of default
	// steps that lack one, so each issue with an unattested task goes on at boot with its plan as
	// stored. The v87-reject-stored-plan control applies that refusal at boot as well, which stops
	// the first such issue there, and fails here.
	if f.Form == "grandfathered-plan" || f.Form == "later-unattested" {
		if r.d.state().Issues[f.Issue].Phase != phase.Implementing ||
			!testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool { return len(launchesSince(r.rt, f.Entry.Claim, 0)) > 0 }) {
			t.Fatalf("v87 stored unattested plan stopped at boot before continuing its stored entry: %s", f.Form)
		}
	}
	assertKeptObsoleteHoldsEntry(t, r.st.Pool(), r.logs, f)
	switch f.Form {
	case "planner-blocks":
		architect := r.workerForObsoleteHoldsClaim(f.Architect)
		// The architect's role prompt (prompts/roles/architect.md) tells the owner how to put a
		// planner's blocks with no parent under task default. The v87-drop-owner-hint control
		// deletes that sentence (scripts/e2e/controls/composed-workflows/v87-drop-owner-hint.patch)
		// and fails here.
		prompt, err := runtime.ComposePrompt(lastLaunch(t, r.rt, architect.token).Prompt)
		if err != nil {
			t.Fatalf("obsolete-holds could not read the architect's assembled launch prompt: %v", err)
		}
		if !strings.Contains(prompt, "`dispatch://<issue>/artifact/plan-md#b-default`") {
			t.Fatal("obsolete-holds architect launch lacked the planner-block parent instruction")
		}
		parent := `parent="dispatch://` + f.Issue + `/artifact/plan-md#b-default"`
		previous := owner.live(f.Document)
		ids, original := taskRenderings(t, previous)
		if *previous.Version != 1 || !slices.Equal(ids, []string{"t1", "t2", "t3"}) {
			t.Fatalf("obsolete-holds did not restore the original planner blocks: %v", ids)
		}
		markdown := previous.Markdown
		for _, id := range ids {
			opener := ":::plan_task{#" + id
			if strings.Contains(original[id], " parent=") || strings.Count(markdown, opener) != 1 {
				t.Fatalf("obsolete-holds source planner block %s is not an unparented block in the old document", id)
			}
			markdown = strings.Replace(markdown, opener, opener+" "+parent, 1)
		}
		// textPlan ends its block with a line feed; one more gives the one blank line Dispatch stores.
		given := v87PlanVersion(t, owner, architect, f, textPlan("default", "", "Keep the planner's work.")+"\n"+markdown, previous.Token)
		if given.id != f.Document || given.version != 2 {
			t.Fatal("obsolete-holds owner did not write version 2 of the old planner document")
		}
		owner.takesOne(f.Document, 2, "default", stepAt(f.Place, claim.RoleImplementer))
		ids, rendered := taskRenderings(t, owner.live(f.Document))
		if !slices.Equal(ids, []string{"default", "t1", "t2", "t3"}) {
			t.Fatalf("obsolete-holds owner's version did not preserve the planner's blocks: %v", ids)
		}
		for _, id := range ids[1:] {
			if strings.Count(rendered[id], " "+parent) != 1 ||
				strings.Replace(rendered[id], " "+parent, "", 1) != original[id] {
				t.Fatalf("obsolete-holds planner block %s did not retain its text and attributes under default", id)
			}
		}
		architect.exit(false)
		worker := r.workerForObsoleteHoldsClaim(f.Entry)
		worker.take()
		// Task default keeps the steps the planner's release stored (planner, implementer, tester,
		// reviewer, acceptance:owner), so the tester, the reviewer and the owner's sign-off follow.
		r.finish(worker, "implement", api.HandoffCompleteRequest{Summary: "The planner's change is ready", Commit: f.Head}, phase.Testing)
		r.test()
		r.review("APPROVED", phase.Accepting)
		// The owner's pane comes up in the launch that followed its exit, and signs off there.
		architect.relaunched()
		r.accept()
		r.retro()
		r.merge()
		r.waitPhase(phase.Done)
	case "grandfathered-plan", "later-unattested":
		pool := r.st.Pool()
		// This pins main's behaviour: the stored unattested task runs with the steps its plan stored,
		// and Legion inserts no attester. Legion refuses the second issue's text-only later version,
		// so that issue also runs version 1 with its stored steps.
		steps := v87UnattestedSteps(t, pool, f)
		worker := r.workerForObsoleteHoldsClaim(f.Entry)
		worker.take()
		if f.Form == "grandfathered-plan" {
			r.workerForObsoleteHoldsClaim(f.Architect)
			// Legion takes the version in force given again: it keeps that version's stored steps
			// and warns of its unattested task, refusing nothing (workflow's compareVersion,
			// plan.UnattestedKept).
			if status, body := owner.registerPlan(f.Document, 1); status != http.StatusOK {
				t.Fatalf("v87 giving the same grandfathered plan again got HTTP %d: %s, want 200", status, body)
			}
		}
		if f.Form == "later-unattested" {
			architect := r.workerForObsoleteHoldsClaim(f.Architect)
			previous := owner.live(f.Document)
			const text, clarified = "Make the change the issue asks for.", "Make the same change, with the clarified text."
			if strings.Count(previous.Markdown, text) != 1 {
				t.Fatal("obsolete-holds old unattested document lacks the exact text to replace")
			}
			given := v87PlanVersion(t, owner, architect, f, strings.Replace(previous.Markdown, text, clarified, 1), previous.Token)
			if given.id != f.Document || given.version != 2 {
				t.Fatal("obsolete-holds owner did not write the text-only later version of the original plan")
			}
			// This pins main's behaviour: a later version that changes the text of a task no step
			// attests changes that task, so Legion refuses it with 409 PLAN_REFUSED naming the task
			// and records nothing (workflow's compareVersion, plan.UnattestedSince). The
			// v87-accept-later-plan control drops that refusal for a later version only, so Legion
			// takes the version, and fails here.
			status, body := owner.registerPlan(f.Document, 2)
			var refusal api.PlanRefusal
			if status != http.StatusConflict || json.Unmarshal([]byte(body), &refusal) != nil || refusal.Code != "PLAN_REFUSED" ||
				!strings.Contains(refusal.Error, "task "+f.Task+" has no step that attests its work") {
				t.Fatalf("v87 did not refuse the text-only later plan version of its unattested task: HTTP %d: %s, want 409 PLAN_REFUSED naming task %s",
					status, body, f.Task)
			}
			var version int
			var taskText string
			if err := pool.QueryRow(t.Context(), `select (select max(version) from issue_plans where issue = $1 and generation = $2),
				(select block_text from plan_tasks where issue = $1 and generation = $2 and task = $3)`,
				f.Issue, f.Generation, f.Task).Scan(&version, &taskText); err != nil || version != 1 ||
				!strings.Contains(taskText, text) || strings.Contains(taskText, clarified) {
				t.Fatalf("v87 refused the text-only later plan version, but the store holds version %d with task %s's text %q, want version 1 with its old text: %v",
					version, f.Task, taskText, err)
			}
			if now := v87UnattestedSteps(t, pool, f); !slices.Equal(now, steps) {
				t.Fatalf("v87 refused text-only later plan version changed the stored steps to %v, want %v", now, steps)
			}
		}
		r.finish(worker, "implement", api.HandoffCompleteRequest{Summary: "Old plan's change is ready", Commit: f.Head}, r.lastStepInto())
		r.retro()
		if f.Form == "later-unattested" {
			// Version 1 of the second plan runs no tester or reviewer, so no independent pass stands
			// for its change: the proof stops it in merging and merges nothing of it. The
			// grandfathered case walks the same kind of stored plan through its merge to done.
			r.waitPhase(phase.Merging)
		} else {
			r.merge()
			r.waitPhase(phase.Done)
		}
		var versions []int
		if err := pool.QueryRow(t.Context(), `select array_agg(version order by version) from issue_plans
			where issue = $1 and generation = $2`, f.Issue, f.Generation).Scan(&versions); err != nil || !slices.Equal(versions, []int{1}) {
			t.Fatalf("v87 %s ended its walk with plan versions %v, want [1]: %v", f.Form, versions, err)
		}
		if now := v87UnattestedSteps(t, pool, f); !slices.Equal(now, steps) {
			t.Fatalf("v87 %s ended its walk with the steps %v, want the stored steps %v", f.Form, now, steps)
		}
		var attesters int
		if err := pool.QueryRow(t.Context(), `select count(*) from step_starts where issue = $1 and generation = $2
			and role = any($3)`, f.Issue, f.Generation, []string{string(claim.RoleTester), string(claim.RoleReviewer)}).Scan(&attesters); err != nil || attesters != 0 {
			t.Fatalf("v87 %s started %d tester or reviewer steps, want none: %v", f.Form, attesters, err)
		}
	}
	if n := len(launchesSince(r.rt, f.Entry.Claim, 0)); n != 1 {
		t.Fatalf("v87 %s launched its continuing implementer %d times, want once", f.Form, n)
	}
	var generation uint64
	if err := r.st.Pool().QueryRow(t.Context(), `select generation from issues where key = $1`, f.Issue).Scan(&generation); err != nil || generation != f.Generation {
		t.Fatalf("v87 %s ended its walk at generation %d, want its stored generation %d: %v", f.Form, generation, f.Generation, err)
	}
}

// splitLogged bounds the wait for the daemon's line of a relaunch on another role profile once the
// store holds the run it started: the daemon writes that line when the split's transaction commits
// (workflow's logOnCommit), so it follows the run the read saw at once.
const splitLogged = 5 * time.Second

// assertKeptObsoleteHoldsEntry fails t unless the open run of f's task holds the entry f stored
// (lostObsoleteHoldsEntry), printing both entries and what lost it. It answers the open run's entry.
func assertKeptObsoleteHoldsEntry(t *testing.T, pool *store.Pool, logs *syncBuffer, f obsoleteHoldsFixture) obsoleteHoldsEntry {
	t.Helper()
	now := readObsoleteHoldsEntry(t, pool, f.Issue, f.Task)
	if lost := lostObsoleteHoldsEntry(t, pool, logs, f, now); lost != "" {
		t.Fatalf("obsolete-holds stored plan did not keep its implementing entry: stored %+v, now %+v: %s", f.Entry, now, lost)
	}
	return now
}

// lostObsoleteHoldsEntry says what keeps now, the open run of f's task, from holding the entry f
// stored, and "" where it holds it: the same task, place, role, claim, entry, branch and entry text,
// at f's own run or at a later run of that place started again at that entry. The one start again
// at an entry is a relaunch on another role profile (workflow's splitAtProfile). A release before
// the profile recorded none for its launches, which reads as the legacy roles, so the candidate's
// first launch of such a claim, on the rebuilt roles, ends the stored run and opens the next one
// under the same claim and entry. Each run from the stored one up to now must then be ended at now's
// claim, entry and text, and logs, the daemon's JSON log, must name that many such starts again of
// f's place. TestComposedWorkflowsObsoleteHoldsKeptEntry holds this to its two controls.
func lostObsoleteHoldsEntry(t *testing.T, pool *store.Pool, logs *syncBuffer, f obsoleteHoldsFixture, now obsoleteHoldsEntry) string {
	t.Helper()
	at := now
	at.Starts = f.Entry.Starts
	switch {
	case !sameObsoleteHoldsEntry(f.Entry, at):
		return "the open run differs from the stored entry in its task, place, role, claim, entry, branch or entry text"
	case now.Starts < f.Entry.Starts:
		return "the open run counts fewer starts than the stored run"
	case now.Starts == f.Entry.Starts:
		return ""
	}
	again := now.Starts - f.Entry.Starts
	var ended int64
	if err := pool.QueryRow(t.Context(), `select count(*) from step_starts s
		join step_starts o on (o.issue, o.generation, o.task, o.kind, o.place, o.starts) = (s.issue, s.generation, s.task, s.kind, s.place, $5)
		where s.issue = $1 and s.task = $2 and s.kind = $3 and s.place = $4 and s.starts >= $6 and s.starts < $5
			and s.run = 'ended' and s.claim = o.claim and s.entry = o.entry and s.entry_task = o.entry_task`,
		f.Issue, f.Task, f.Entry.Kind, f.Entry.Place, now.Starts, f.Entry.Starts).Scan(&ended); err != nil {
		t.Fatalf("read the runs of %s/%s from its stored run: %v", f.Issue, f.Task, err)
	}
	if ended != again {
		return fmt.Sprintf("%d of the %d runs from the stored run to the open one are ended at the open run's claim, entry and entry text", ended, again)
	}
	split := fmt.Sprintf(`"msg":"workflow: a relaunch on another role profile ends its agent's run and starts the step again","issue":%q,"task":%q,"kind":%q,"place":%d,`,
		f.Issue, f.Task, f.Entry.Kind, f.Entry.Place)
	var named int64
	if !testwait.Holds(splitLogged, testwait.Poll, func() bool {
		named = int64(strings.Count(logs.String(), split))
		return named == again
	}) {
		return fmt.Sprintf("the daemon's log names %d relaunches on another role profile at %s %s/%s/%d, want %d",
			named, f.Issue, f.Task, f.Entry.Kind, f.Entry.Place, again)
	}
	return ""
}

// v87PlanVersion gives markdown as the next version of f's plan document with the command line
// client, `dispatch artifact --force` over the version whose token is token, in the shell of the
// owner's own session (architect's, the issue's architect claim the earlier release recorded),
// with the scratch Dispatch's agent token as that session's pane runs it, and answers the version
// the document then holds, read from Dispatch's text route.
func v87PlanVersion(t *testing.T, owner *ownerStepsRig, architect *stepClaimant, f obsoleteHoldsFixture, markdown, token string) stored {
	t.Helper()
	file := filepath.Join(t.TempDir(), "plan.md")
	if err := os.WriteFile(file, []byte(markdown), 0o600); err != nil {
		t.Fatal(err)
	}
	precondition, err := json.Marshal(map[string]string{"document": token})
	if err != nil {
		t.Fatal(err)
	}
	shell := cliShell{t: t, dir: t.TempDir(), session: architect.session, base: owner.dispatch.base, token: owner.dispatch.token}
	out, code := shell.bun(nil, dispatchCLI(liveCLICheckout(t)), "artifact", "--issue", f.Issue, "--name", "plan.md",
		"--content-file", file, "--force", "--precondition-json", string(precondition))
	if code != 0 {
		t.Fatalf("`dispatch artifact --issue %s --name plan.md --force` as the owner's session %s exited %d: %s%s", f.Issue, architect.session, code, out.stdout, out.stderr)
	}
	now := owner.live(f.Document)
	if now.Token == token {
		t.Fatalf("`dispatch artifact --issue %s --name plan.md --force` left document %s at the version it replaced", f.Issue, f.Document)
	}
	composedCapture(t, f.Form+"-plan-version-cli.json", map[string]any{"issue": f.Issue, "document": f.Document,
		"version": *now.Version, "exit": code, "stdout": string(out.stdout)})
	return stored{id: f.Document, version: *now.Version}
}

// v87UnattestedSteps is each step the store holds for f's plan at f's generation, in order, as
// `task position role type`. It fails t where the store holds none, or where one has the type
// testing or review: f's task is one no step attests, and on main it goes on with the steps its plan
// stored and no inserted attester, which the test pins.
func v87UnattestedSteps(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select task, position, role, type from plan_steps
		where issue = $1 and generation = $2 order by task, position`, f.Issue, f.Generation)
	if err != nil {
		t.Fatalf("read the stored steps of %s: %v", f.Issue, err)
	}
	defer rows.Close()
	var steps []string
	for rows.Next() {
		var task, role, typ string
		var position int
		if err := rows.Scan(&task, &position, &role, &typ); err != nil {
			t.Fatalf("read the stored steps of %s: %v", f.Issue, err)
		}
		if typ == string(planwords.TypeTesting) || typ == string(planwords.TypeReview) {
			t.Fatalf("v87 %s inserted an attester: step %d of task %s is %s, of the type %s", f.Form, position, task, role, typ)
		}
		steps = append(steps, fmt.Sprintf("%s %d %s %s", task, position, role, typ))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stored steps of %s: %v", f.Issue, err)
	}
	if len(steps) == 0 {
		t.Fatalf("v87 %s holds no stored steps at generation %d", f.Form, f.Generation)
	}
	return steps
}
