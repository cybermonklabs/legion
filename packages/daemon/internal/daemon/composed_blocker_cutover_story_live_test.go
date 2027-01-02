//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// TestBlockerCutoverWaitsForDoneThenForAProtectedDelivery follows a deploy-only hold, a plain
// blocker and a later plain blocker across the cutover of the blocker rule, on one scratch Dispatch,
// two daemons and one test clock.
//
//nolint:paralleltest // it sets LEGION_E2E_COMPOSED_EVIDENCE, where its scratch Dispatch and daemons write their logs.
func TestBlockerCutoverWaitsForDoneThenForAProtectedDelivery(t *testing.T) {
	testdb.ServerDSN(t)
	if os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE") == "" {
		dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
		if dir == "" {
			dir = t.TempDir()
		}
		t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", dir)
	}
	f := newComposedOutside(t, "blocker-cutover-story")
	f.withholdControllerTicks()
	clock := &composedCutoverClock{}
	for _, rig := range []*personHandoverRig{f.home, f.other} {
		tune := rig.tune
		rig.tune = func(o *overrides) {
			tune(o)
			o.clock = clock
		}
	}
	s := &cutoverStory{f: f, listener: f.deliveryListener()}
	f.home.boot()
	f.other.boot()
	s.person = cliShell{t: t, dir: t.TempDir(), session: "blocker-cutover-person", base: f.board.base,
		token: f.other.mintPersonalToken("blocker-cutover-person", "person")}
	s.cutoverShell = cliShell{t: t, dir: t.TempDir(), session: cutoverSession, base: f.board.base, token: f.board.token}

	deploy := s.hold("the deploy-only start hold", "legacy-deploy-hold", "main", true)
	code := s.hold("the plain code blocker", "legacy-code-hold", "main", false)
	for _, row := range []cutoverHold{deploy, code} {
		read := s.read(row.waiter.Key)
		record, declared := read.deployOnly(row.blocker.Key)
		if !slices.Equal(read.BlockedBy, []string{row.blocker.Key}) || declared != (row.record != "") || record != row.record {
			t.Fatalf("UNKNOWN: %s of %s reads the links %v and the deploy-only record %q; want only %s and the record %q",
				row.kind, row.waiter.Key, read.BlockedBy, record, row.blocker.Key, row.record)
		}
		s.waits("before any merge", row, "merged")
		s.delivery("before any merge", row, cutoverDelivery{integrations: 1, owed: 1})
	}
	if deployed := s.deploys(); len(deployed) != 0 {
		t.Fatalf("UNKNOWN: Dispatch holds deploys of %s before any merge: %+v", composedSourceRepo, deployed)
	}

	deployMerge := s.f.landDeliveryPull(s.listener, "legacy-deploy-hold", deploy.pull, true)
	merged := clock.Now()
	s.delivery("after the protected merge, before the cutover", deploy, cutoverDelivery{integrations: 1, qualified: 1})
	if deployed := s.deploys(); len(deployed) != 0 {
		t.Fatalf("UNKNOWN: Dispatch holds deploys of %s at the merge of %s: %+v", composedSourceRepo, deploy.blocker.Key, deployed)
	}
	s.waits("after the protected merge, before the cutover", deploy, "was deployed and done")
	var recorded cutoverDeploy
	dispatchCallAs(t, f.board.base, http.MethodPost, "/api/v2/deploys",
		map[string]any{"repo": composedSourceRepo, "program": "source", "commit": deployMerge.Merge}, &recorded, asPerson)
	if deployed := s.deploys(); recorded.Commit != deployMerge.Merge || len(deployed) != 1 || deployed[0].Commit != deployMerge.Merge {
		t.Fatalf("Dispatch did not keep the deploy of %s at its merge %s: recorded %+v, current %+v",
			deploy.blocker.Key, deployMerge.Merge, recorded, deployed)
	}
	s.waits("after the deploy of its blocker, before the cutover", deploy, "was done")

	s.f.landDeliveryPull(s.listener, "legacy-code-hold", code.pull, true)
	s.delivery("after the protected merge, before the cutover", code, cutoverDelivery{integrations: 1, qualified: 1})
	s.waits("after the protected merge, before the cutover", code, "was done")

	clock.advance(24 * time.Hour)
	for _, row := range []cutoverHold{deploy, code} {
		s.waits("a day after the merges", row, "was done")
	}
	f.home.setStatus(deploy.blocker.Key, "done")
	s.start("a day after the merges, once its blocker is done", deploy, "done")
	s.waits("while only the other blocker is done", code, "was done")
	f.home.setStatus(code.blocker.Key, "done")
	s.start("a day after the merges, once its blocker is done", code, "done")
	if waited := clock.Now().Sub(merged); waited < 24*time.Hour {
		t.Fatalf("UNKNOWN: the daemons' clock moved %s from the first merge to the starts, want at least a day", waited)
	}

	removals := s.cutover(deploy, code)
	if len(removals) != 2 || removals[0].Decision != "removed" || removals[1].Decision != "kept" {
		t.Fatalf("the cutover decided %+v, want the link of %s removed and the link of %s kept", removals, deploy.waiter.Key, code.waiter.Key)
	}
	if held := s.read(deploy.waiter.Key).BlockedBy; len(held) != 0 {
		t.Fatalf("the cutover kept the deploy-only start hold of %s on %v", deploy.waiter.Key, held)
	}
	if kept := s.read(code.waiter.Key).BlockedBy; !slices.Equal(kept, []string{code.blocker.Key}) {
		t.Fatalf("the cutover changed the plain link of %s to %v, want only %s", code.waiter.Key, kept, code.blocker.Key)
	}
	enableComposedPlannedBlockerDelivery(t, f.board)
	if !s.ruleOn() {
		t.Fatal("Dispatch does not apply the merge rule after the cutover")
	}

	f.gitHome.Commit(t, "integration", map[string]string{"integration.txt": "an intermediate branch\n"}, "Open an intermediate branch")
	intermediate := s.hold("the plain code blocker", "intermediate-merge", "integration", false)
	s.waits("before the intermediate merge", intermediate, "merged")
	s.f.landDeliveryPull(s.listener, "intermediate-merge", intermediate.pull, false)
	s.waits("after the intermediate merge", intermediate, "had a qualifying integration")
	s.delivery("after the intermediate merge", intermediate, cutoverDelivery{integrations: 1, owed: 1})

	protected := s.hold("the plain code blocker", "protected-merge", "main", false)
	s.waits("before the protected merge", protected, "merged")
	landed := s.f.landDeliveryPull(s.listener, "protected-merge", protected.pull, true)
	s.delivery("after the protected merge, after the cutover", protected, cutoverDelivery{integrations: 1, qualified: 1})
	worker := s.start("after the protected merge of its blocker", protected, "in_progress")
	assertWholeIssueFinalizations(t, f.workflow("protected-delivery-input", protected.waiter.Key),
		worker.start.Attempt, protected.blocker.Key, landed)
	if ticks := controllerTicks(t, f.home.pool) + controllerTicks(t, f.other.pool); ticks != 0 {
		t.Fatalf("the waiter of %s started after %d controller ticks, want none", protected.blocker.Key, ticks)
	}

	clock.advance(24 * time.Hour)
	f.home.setStatus(protected.blocker.Key, "done")
	if slot := f.workflow("after-protected-blocker-done", protected.waiter.Key).slot(t, "dependent"); slot.Attempt != worker.start.Attempt {
		t.Fatalf("the done move of %s changed the attempt of %s from %s to %s",
			protected.blocker.Key, protected.waiter.Key, worker.start.Attempt, slot.Attempt)
	}
	implementers := 0
	for _, launch := range f.workerRuntimes[f.other].launchesFor(protected.waiter.Key) {
		if launch.spec.Role == claim.RoleImplementer {
			implementers++
		}
	}
	if implementers != 1 {
		t.Fatalf("the daemon launched %d implementers for %s, want the one start", implementers, protected.waiter.Key)
	}
	if ticks := controllerTicks(t, f.home.pool) + controllerTicks(t, f.other.pool); ticks != 0 {
		t.Fatalf("the story ran %d controller ticks, want none", ticks)
	}
	composedCapture(t, f.name+"-removals.json", map[string]any{
		"dependents_found": 2, "dependents_read": len(removals), "links": removals,
	})
	composedCapture(t, f.name+"-story.json", map[string]any{
		"deploy_hold": deploy.waiter.Key, "code_hold": code.waiter.Key, "intermediate": intermediate.waiter.Key,
		"protected": protected.waiter.Key, "deploy": recorded, "delivery_evidence": landed.Evidence, "merge": landed.Merge,
	})
	f.finish(s.started, s.receipts)
}

const cutoverSession = "blocker-cutover"

type cutoverHold struct {
	kind, record    string
	blocker, waiter scratchIssue
	pull            composedPull
}

type cutoverDelivery struct {
	integrations, qualified, owed int64
}

type cutoverDeploy struct {
	Repo    string `json:"repo"`
	Program string `json:"program"`
	Commit  string `json:"commit"`
}

type cutoverComment struct {
	ID     string       `json:"id"`
	Body   string       `json:"body"`
	Author scratchActor `json:"author"`
}

type cutoverRead struct {
	Key       string   `json:"key"`
	BlockedBy []string `json:"blocked_by"`
	LastSeq   int64    `json:"last_seq"`
	comments  []cutoverComment
}

func (r cutoverRead) deployOnly(blocker string) (string, bool) {
	for _, comment := range r.comments {
		if strings.HasPrefix(comment.Body, r.Key+" needs only the deploy of "+blocker+";") {
			return comment.Body, true
		}
	}
	return "", false
}

type cutoverDecision struct {
	Dependent string   `json:"dependent"`
	Blocker   string   `json:"blocker"`
	Decision  string   `json:"decision"`
	Record    string   `json:"record,omitempty"`
	Reason    string   `json:"reason,omitempty"`
	Sequence  int64    `json:"sequence_read"`
	Before    []string `json:"before"`
	Command   []string `json:"command,omitempty"`
	Output    string   `json:"output,omitempty"`
	After     []string `json:"after,omitempty"`
	Comment   string   `json:"comment,omitempty"`
}

type cutoverStory struct {
	f                    *composedOutside
	listener             *statesListener
	person, cutoverShell cliShell
	started              []composedWorkerStart
	receipts             []report.Receipt
}

func (s *cutoverStory) cli(shell cliShell, args ...string) (string, int) {
	s.f.t.Helper()
	return runStepRecordsCLI(shell, liveCLICheckout(s.f.t), args...)
}

func (s *cutoverStory) hold(kind, branch, base string, deployOnly bool) cutoverHold {
	f, t := s.f, s.f.t
	t.Helper()
	blocker := f.issue(f.home, "Work behind "+kind+" on "+branch, "backlog", "")
	waiter := f.issue(f.other, "Waits behind "+kind+" on "+branch, "backlog", "")
	guard := f.issue(f.home, "Keeps the check of "+blocker.Key+" open", "backlog", "")
	pull := f.openDeliveryPull(s.listener, blocker.Key, branch, base)
	work := composedOutsideTask("work")
	work["merges"], work["repository"], work["pull_request"] = true, composedSourceRepo, pull.number
	check := composedTaskAs("verification", "reviewer", "dispatch://"+guard.Key)
	f.ownerPlan("blocker-plan-"+branch, blocker.Key, f.document(blocker.Key, "work", "verification"), 1, work, check)
	f.selectAs("waiter-plan-"+branch, composedTeam{rig: f.other}, waiter.Key, uuid.NewString(),
		composedPlanBody("default", "", 0, composedOutsideTask("dependent")), http.StatusOK)
	out, code := s.cli(s.person, "issue", "blocker", "add", "--issue", waiter.Key, "--blocked-by", blocker.Key)
	if want := fmt.Sprintf("%s: blocked by %s; added %s", waiter.Key, blocker.Key, blocker.Key); code != 0 || !strings.HasPrefix(out, want) {
		t.Fatalf("UNKNOWN: `dispatch issue blocker add --issue %s --blocked-by %s` exited %d: %s; want its answer to start %q",
			waiter.Key, blocker.Key, code, out, want)
	}
	record := ""
	if deployOnly {
		record = fmt.Sprintf("%s needs only the deploy of %s; its work does not need the code of %s.", waiter.Key, blocker.Key, blocker.Key)
		if out, code := s.cli(s.person, "comment", "--issue", waiter.Key, "--body", record); code != 0 {
			t.Fatalf("UNKNOWN: the record of the deploy-only hold of %s was not posted: exit %d: %s", waiter.Key, code, out)
		}
	}
	f.other.approve(waiter.PrimaryArtifactID)
	f.other.addLabel(waiter.Key, asPerson, "legion")
	f.other.setStatus(waiter.Key, "todo")
	f.admitWithApprovedSpec(f.home, blocker)
	worker := f.worker(f.home, blocker.Key, claim.RoleImplementer)
	f.assertStart(worker, blocker.Key, f.workflow("blocker-attempt-"+branch, blocker.Key).slot(t, "work"))
	s.started = append(s.started, worker.start)
	s.receipts = append(s.receipts, f.report(worker, report.Facts{
		Summary: "Work behind " + kind, Commit: pull.head, Body: `{}`, PullRequest: pull.result(),
	}))
	return cutoverHold{kind: kind, record: record, blocker: blocker, waiter: waiter, pull: pull}
}

func (s *cutoverStory) read(key string) cutoverRead {
	t := s.f.t
	t.Helper()
	var read cutoverRead
	dispatchCallAs(t, s.f.board.base, http.MethodGet, "/api/v1/issues/"+key, nil, &read, asPerson)
	if read.Key != key || read.LastSeq == 0 {
		t.Fatalf("UNKNOWN: Dispatch answered %+v for %s", read, key)
	}
	dispatchCallAs(t, s.f.board.base, http.MethodGet, "/api/v1/issues/"+key+"/comments", nil, &read.comments, asPerson)
	return read
}

func (s *cutoverStory) cutover(rows ...cutoverHold) []cutoverDecision {
	t := s.f.t
	t.Helper()
	var decisions []cutoverDecision
	for _, row := range rows {
		read := s.read(row.waiter.Key)
		decision := cutoverDecision{Dependent: row.waiter.Key, Blocker: row.blocker.Key, Sequence: read.LastSeq, Before: read.BlockedBy}
		if !slices.Contains(read.BlockedBy, row.blocker.Key) {
			t.Fatalf("before the cutover %s holds the links %v, without its link to %s", row.waiter.Key, read.BlockedBy, row.blocker.Key)
		}
		record, deployOnly := read.deployOnly(row.blocker.Key)
		if !deployOnly {
			decision.Decision, decision.Reason = "kept", "no record of the dependent says that it needs only the deploy of its blocker"
			decisions = append(decisions, decision)
			continue
		}
		decision.Decision, decision.Record = "removed", record
		decision.Command = []string{"issue", "blocker", "remove", "--issue", row.waiter.Key, "--blocked-by", row.blocker.Key}
		out, code := s.cli(s.cutoverShell, decision.Command...)
		decision.Output = out
		remaining := slices.DeleteFunc(slices.Clone(read.BlockedBy), func(key string) bool { return key == row.blocker.Key })
		listed := "none"
		if len(remaining) != 0 {
			listed = strings.Join(remaining, ", ")
		}
		if want := fmt.Sprintf("%s: blocked by %s; removed %s", row.waiter.Key, listed, row.blocker.Key); code != 0 || !strings.HasPrefix(out, want) {
			t.Fatalf("the cutover's `dispatch %s` exited %d: %s; want its answer to start %q", strings.Join(decision.Command, " "), code, out, want)
		}
		told := fmt.Sprintf("The blocker cutover removed the link of %s to %s. Its record says: %s", row.waiter.Key, row.blocker.Key, record)
		if out, code := s.cli(s.cutoverShell, "comment", "--issue", row.waiter.Key, "--body", told); code != 0 {
			t.Fatalf("the cutover did not tell %s of its removal: exit %d: %s", row.waiter.Key, code, out)
		}
		after := s.read(row.waiter.Key)
		decision.After = after.BlockedBy
		if !slices.Equal(after.BlockedBy, remaining) {
			t.Fatalf("after the cutover's removal %s holds the links %v, want %v", row.waiter.Key, after.BlockedBy, remaining)
		}
		removal := false
		for _, event := range scratchEventsOf(t, s.f.board.base, row.waiter.Key) {
			var payload struct {
				Changed []string `json:"changed"`
			}
			_ = json.Unmarshal(event.Payload, &payload)
			if event.Seq > read.LastSeq && event.Actor.ID == cutoverSession && slices.Contains(payload.Changed, "blocked_by") {
				removal = true
			}
		}
		if !removal {
			t.Fatalf("Dispatch holds no event of %s after sequence %d in which the cutover's session changed its links: %+v",
				row.waiter.Key, read.LastSeq, scratchEventsOf(t, s.f.board.base, row.waiter.Key))
		}
		for _, comment := range after.comments {
			if comment.Body == told && comment.Author.ID == cutoverSession {
				decision.Comment = comment.ID
			}
		}
		if decision.Comment == "" {
			t.Fatalf("Dispatch holds no comment of the cutover's session on %s that tells its removal: %+v", row.waiter.Key, after.comments)
		}
		decisions = append(decisions, decision)
	}
	return decisions
}

func (s *cutoverStory) waits(label string, row cutoverHold, until string) {
	f, t := s.f, s.f.t
	t.Helper()
	raw := f.callWith(f.clients[f.other], label+"-"+row.waiter.Key, http.MethodGet,
		"/api/v2/issues/"+row.waiter.Key+"/workflow", nil, http.StatusOK)
	var snapshot struct {
		Issue     string                      `json:"issue"`
		Admission *dispatch.WorkflowAdmission `json:"admission"`
	}
	if err := json.Unmarshal(raw, &snapshot); err != nil || snapshot.Issue != row.waiter.Key || snapshot.Admission == nil {
		t.Fatalf("UNKNOWN: %s: Dispatch answered no admission for %s: %s (%v)", label, row.waiter.Key, raw, err)
	}
	if snapshot.Admission.Eligible || !slices.Equal(snapshot.Admission.BlockedBy, []string{row.blocker.Key}) {
		t.Fatalf("%s: %s released %s before its blocker %s %s: %s", label, row.kind, row.waiter.Key, row.blocker.Key, until, raw)
	}
	if slot := f.workflow(label+"-slot-"+row.waiter.Key, row.waiter.Key).slot(t, "dependent"); slot.Attempt != "" {
		t.Fatalf("%s: Dispatch gave the waiting task of %s the attempt %s", label, row.waiter.Key, slot.Attempt)
	}
	for _, launch := range f.workerRuntimes[f.other].launchesFor(row.waiter.Key) {
		if launch.spec.Role == claim.RoleImplementer {
			t.Fatalf("%s: the daemon launched %s for the waiting issue %s", label, launch.spec.Claim, row.waiter.Key)
		}
	}
}

func (s *cutoverStory) start(label string, row cutoverHold, blockerStatus string) composedWorker {
	f, t := s.f, s.f.t
	t.Helper()
	worker := f.worker(f.other, row.waiter.Key, claim.RoleImplementer)
	f.assertStart(worker, row.waiter.Key, f.workflow(label+"-"+row.waiter.Key, row.waiter.Key).slot(t, "dependent"))
	if status := f.home.issue(row.blocker.Key).Status; status != blockerStatus {
		t.Fatalf("%s: %s started while its blocker %s was %s, want %s", label, row.waiter.Key, row.blocker.Key, status, blockerStatus)
	}
	s.started = append(s.started, worker.start)
	return worker
}

func (s *cutoverStory) delivery(label string, row cutoverHold, want cutoverDelivery) {
	t := s.f.t
	t.Helper()
	var got cutoverDelivery
	s.query(func(conn *pgx.Conn) error {
		return conn.QueryRow(t.Context(), `select coalesce(sum(integrations), 0)::bigint, coalesce(sum(qualified), 0)::bigint,
			coalesce(sum(owed), 0)::bigint from issue_blocker_deliveries(array[$1]::text[])`, row.blocker.Key).
			Scan(&got.integrations, &got.qualified, &got.owed)
	})
	if got != want {
		t.Fatalf("%s: Dispatch counts %d planned merges of %s, %d qualifying and %d owed; want %d, %d and %d",
			label, got.integrations, row.blocker.Key, got.qualified, got.owed, want.integrations, want.qualified, want.owed)
	}
}

func (s *cutoverStory) ruleOn() bool {
	var on bool
	s.query(func(conn *pgx.Conn) error {
		return conn.QueryRow(s.f.t.Context(), `select issue_planned_blocker_delivery_enabled()`).Scan(&on)
	})
	return on
}

func (s *cutoverStory) query(read func(*pgx.Conn) error) {
	t := s.f.t
	t.Helper()
	conn, err := pgx.Connect(t.Context(), s.f.board.database)
	if err != nil {
		t.Fatalf("connect to the scratch Dispatch database: %v", err)
	}
	defer conn.Close(t.Context())
	if err := read(conn); err != nil {
		t.Fatalf("read the scratch Dispatch database: %v", err)
	}
}

func (s *cutoverStory) deploys() []cutoverDeploy {
	t := s.f.t
	t.Helper()
	var page struct {
		Items []cutoverDeploy `json:"items"`
	}
	dispatchCallAs(t, s.f.board.base, http.MethodGet, "/api/v2/deploys?repo="+url.QueryEscape(composedSourceRepo), nil, &page, asPerson)
	return page.Items
}
