//go:build e2e

package daemon

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func (r *versionNewsLive) awaitPhase(key string, want phase.Phase) {
	r.t.Helper()
	r.await(fmt.Sprintf("%s in %s", key, want), versionNewsWait, func() (bool, string) {
		got := r.stateIssue(key).Phase
		return got == want, "phase " + string(got)
	})
}

func (r *versionNewsLive) holdPhase(key string, want phase.Phase) {
	r.t.Helper()
	deadline := time.Now().Add(liveSettle)
	for time.Now().Before(deadline) {
		if got := r.stateIssue(key).Phase; got != want {
			r.fail("%s moved to %s, want it to stay in %s", key, got, want)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (r *versionNewsLive) quiet(claimants []*versionNewsClaimant, mark, until time.Time) {
	r.t.Helper()
	time.Sleep(time.Until(until))
	for _, c := range claimants {
		if messages := c.since(mark); len(messages) > 0 {
			r.fail("%s was sent %d messages in the window, the first %q", c.name(), len(messages), versionNewsFirstLine(messages[0].message))
		}
	}
}

func versionNewsNames(claimants []*versionNewsClaimant) string {
	said := make([]string, len(claimants))
	for i, c := range claimants {
		said[i] = c.name()
	}
	return strings.Join(said, ", ")
}

func versionNewsFirstLine(task string) string {
	line, _, _ := strings.Cut(task, "\n")
	if len(line) > 160 {
		line = line[:160] + "…"
	}
	return line
}

func versionNewsNamesVersion(text string, n int) bool {
	return regexp.MustCompile(`\bversion ` + strconv.Itoa(n) + `\b`).MatchString(text)
}

func versionNewsNamesCheck(text, check string) bool {
	return strings.Contains(text, "Checks: "+strconv.Quote(check)+" ")
}

func (r *versionNewsLive) a2() {
	tree, unmoved := r.trees["a2"], r.trees["a2-unmoved"]
	reviewer := r.claimant(tree.root(), claim.RoleReviewer)
	others := []*versionNewsClaimant{r.claimant(unmoved.root(), claim.RoleReviewer), r.claimant(unmoved.root(), claim.RoleArchitect)}
	r.openTree(tree)
	r.openTree(unmoved)
	r.newVersion(tree, record.DesignStepSpec, versionNewsDesign, versionNewsDesignAgain, 2)
	r.held("version 2 of %s's spec, changing its Design section, closed the gate", tree.root().key)
	reviewer.startTurn()
	r.held("%s is in a turn", reviewer.name())
	mark := time.Now()
	r.approve(tree.spec, 2)
	r.awaitSteps(tree, "the gate of "+tree.root().key+" open at version 2", func(views map[record.DesignStep]api.GatedStepView) bool {
		view := views[record.DesignStepSpec]
		return view.Status == api.GatedStepApproved && view.CurrentVersion == 2
	})
	r.held("the person's approval of version 2 opened the gate again")

	time.Sleep(liveSettle)
	if messages := reviewer.since(mark); len(messages) > 0 {
		r.fail("%s was sent %q while its turn ran", reviewer.name(), versionNewsFirstLine(messages[0].message))
	}
	r.held("%s's connection was sent nothing while its turn ran (%s)", reviewer.name(), liveSettle)
	ended := time.Now()
	reviewer.endTurn()
	task := reviewer.awaitMessage("the news task", ended)
	r.note("%s was told, once its turn ended:\n%s", reviewer.name(), task.message)
	if !strings.Contains(task.message, `"Design"`) || strings.Contains(task.message, `"Summary"`) ||
		!versionNewsNamesVersion(task.message, 2) || !versionNewsNamesVersion(task.message, 1) {
		r.fail("%s's task names %s, want the changed section \"Design\", not the unchanged \"Summary\", and versions 2 and 1: %q",
			reviewer.name(), versionNewsFirstLine(task.message), task.message)
	}
	r.holdPhase(tree.root().key, phase.Reviewing)
	r.held("%s stays in reviewing after the task (%s)", tree.root().key, liveSettle)
	r.awaitPhase(tree.root().key, phase.Implementing)
	r.held("%s's request_backward_move moved %s to implementing", reviewer.name(), tree.root().key)
	r.quiet(others, mark, task.at.Add(liveSettle))
	r.held("%s, whose gate did not move, were sent nothing in the window the reviewer's task arrived in", versionNewsNames(others))
}

func (r *versionNewsLive) a1() {
	tree := r.trees["a1"]
	key := tree.root().key
	architect := r.claimant(tree.root(), claim.RoleArchitect)
	ask := r.requestApproval(architect, tree)
	named := map[string]int{}
	for _, document := range ask.Approval.Documents {
		named[document.ArtifactID] = document.Version
	}
	if len(named) != 2 || named[tree.spec] != 1 || named[tree.verification] != 1 {
		r.fail("the approval request (ask %s) names %v, want the spec %s and the Verification document %s, each at version 1", ask.ID, named, tree.spec, tree.verification)
	}
	r.held("one approval request (ask %s) names the spec and the Verification document, each at version 1", ask.ID)
	r.register(architect, record.DesignStepCriteria, tree.verification, 1)
	r.register(architect, record.DesignStepSpec, tree.spec, 1)
	r.awaitSteps(tree, "both rows of "+key+" registered and waiting", func(views map[record.DesignStep]api.GatedStepView) bool {
		return len(views) == 2 && views[record.DesignStepCriteria].Status == api.GatedStepWaiting && views[record.DesignStepSpec].Status == api.GatedStepWaiting
	})
	r.held("the registration facts of criteria and then spec applied under root-issues, and both rows wait on the person")
	r.approve(tree.spec, 1)
	views := r.awaitSteps(tree, "both rows of "+key+" approved", func(views map[record.DesignStep]api.GatedStepView) bool {
		return views[record.DesignStepCriteria].Status == api.GatedStepApproved && views[record.DesignStepSpec].Status == api.GatedStepApproved
	})
	r.held("one approval opened both rows: %s", versionNewsSteps(views))
	r.awaitPhase(key, phase.Planning)
	r.held("the open gate released %s into planning", key)
	r.newVersion(tree, record.DesignStepCriteria, versionNewsCheck, versionNewsCheckAgain, 2)
	views = r.gatedSteps(key)
	criteria, spec := views[record.DesignStepCriteria], views[record.DesignStepSpec]
	if criteria.ApprovedVersion == nil || *criteria.ApprovedVersion != 1 || spec.Status != api.GatedStepApproved {
		r.fail("after version 2 of the Verification document the rows are %s, want criteria waiting at version 2 with version 1 approved, and spec approved", versionNewsSteps(views))
	}
	r.held("version 2 of the Verification document closed the criteria row, the spec row standing approved: %s", versionNewsSteps(views))
}

func (r *versionNewsLive) a3() {
	accepting, implementing := r.trees["a3-accepting"], r.trees["a3-implementing"]
	owner := r.claimant(accepting.root(), claim.RoleArchitect)
	implementer := r.claimant(implementing.root(), claim.RoleImplementer)
	silent := []*versionNewsClaimant{implementer, r.claimant(implementing.root(), claim.RoleArchitect)}
	r.openTree(accepting)
	r.openTree(implementing)

	key := implementing.root().key
	var asks []struct {
		ID      string  `json:"id"`
		BlockID *string `json:"block_id"`
	}
	r.dispatchAs(versionNewsPerson, http.MethodGet, "/api/v1/issues/"+key+"/asks?state=all", nil, &asks)
	wave := ""
	for _, ask := range asks {
		if ask.BlockID != nil && *ask.BlockID == "wave" {
			wave = ask.ID
		}
	}
	if wave == "" {
		r.fail("Dispatch lists no ask of the ask block wave on %s: %+v", key, asks)
	}
	mark := time.Now()
	r.dispatchAs(versionNewsPerson, http.MethodPost, "/api/v1/asks/"+wave+"/answer", map[string]any{"selected": []string{"Two"}, "expected_edited_at": nil}, nil)
	r.note("POST /api/v1/asks/%s/answer as %s: Two", wave, versionNewsPerson)
	r.awaitSteps(implementing, "the answer's version of "+key+"'s spec approved in the daemon's gate", func(views map[record.DesignStep]api.GatedStepView) bool {
		view := views[record.DesignStepSpec]
		return view.CurrentVersion == 2 && view.Status == api.GatedStepApproved
	})
	r.held("the answer to the ask block wrote version 2 of %s's spec, which Dispatch approved by carrying the person's approval, and the gate stands open at it", key)

	r.newVersion(accepting, record.DesignStepCriteria, versionNewsCheck, versionNewsCheckAgain, 2)
	r.approve(accepting.verification, 2)
	task := owner.awaitMessage("the news of the accepting root's checks", mark)
	r.note("%s was told:\n%s", owner.name(), task.message)
	if !versionNewsNamesCheck(task.message, accepting.check) || !strings.Contains(task.message, accepting.root().key) ||
		!strings.Contains(task.message, "which you hold in accepting") || !versionNewsNamesVersion(task.message, 2) || !versionNewsNamesVersion(task.message, 1) {
		r.fail("%s's task names %s, want the changed check %s of %s, which it holds in accepting, and versions 2 and 1: %q",
			owner.name(), versionNewsFirstLine(task.message), accepting.check, accepting.root().key, task.message)
	}
	r.held("a checks-only approval reached the root architect, at entry %d of its phases row and given that entry, which holds %s in accepting, "+
		"naming the changed check %s and versions 1 and 2", r.standingEntry(owner), accepting.root().key, accepting.check)
	r.holdPhase(accepting.root().key, phase.Accepting)
	r.held("%s stays in accepting (%s)", accepting.root().key, liveSettle)
	r.quiet(silent, mark, task.at.Add(liveSettle))
	r.held("the ask-only version sent %s nothing, in the window the accepting root's task arrived in", versionNewsNames(silent))

	mark = time.Now()
	r.newVersion(implementing, record.DesignStepCriteria, versionNewsCheck, versionNewsCheckAgain, 2)
	r.approve(implementing.verification, 2)
	task = implementer.awaitMessage("the news of the implementing root's checks", mark)
	r.note("%s was told:\n%s", implementer.name(), task.message)
	if !versionNewsNamesCheck(task.message, implementing.check) || strings.Contains(task.message, `"Design"`) ||
		!versionNewsNamesVersion(task.message, 2) || !versionNewsNamesVersion(task.message, 1) {
		r.fail("%s's task names %s, want the changed check %s and versions 2 and 1, and no spec section: %q",
			implementer.name(), versionNewsFirstLine(task.message), implementing.check, task.message)
	}
	r.held("a checks-only approval reached %s, naming the changed check %s and versions 1 and 2", implementer.name(), implementing.check)
}

func (r *versionNewsLive) a6() {
	tree := r.trees["a6"]
	root, child := tree.root(), tree.members[1]
	merger := r.claimant(root, claim.RoleMerger)
	reviewer := r.claimant(child, claim.RoleReviewer)
	r.openTree(tree)
	r.recordMerged(root)
	r.awaitPhase(root.key, phase.Verifying)
	r.await("the merge of "+root.key+"'s pull request recorded", versionNewsWait, func() (bool, string) {
		state := r.storedPullRequestState(root)
		return state == record.PullRequestMerged, "pull request row " + string(state)
	})
	r.holdPhase(root.key, phase.Verifying)
	r.held("GitHub's merge of #%d is recorded and %s waits in verifying for %s", root.pr, root.key, child.key)
	mark := time.Now()
	r.newVersion(tree, record.DesignStepSpec, versionNewsDesign, versionNewsDesignAgain, 2)
	r.approve(tree.spec, 2)
	task := reviewer.awaitMessage("the news of the spec", mark)
	r.note("%s was told:\n%s", reviewer.name(), task.message)
	if !strings.Contains(task.message, `"Design"`) || !versionNewsNamesVersion(task.message, 2) || !versionNewsNamesVersion(task.message, 1) {
		r.fail("%s's task names %s, want the section \"Design\" and versions 2 and 1: %q", reviewer.name(), versionNewsFirstLine(task.message), task.message)
	}
	r.held("%s, unmerged in reviewing, was sent the task naming \"Design\" and versions 1 and 2", reviewer.name())
	r.quiet([]*versionNewsClaimant{merger}, mark, task.at.Add(liveSettle))
	r.held("%s, on a merged pull request, was sent nothing in the window %s's task arrived in", merger.name(), child.key)
	r.holdPhase(root.key, phase.Verifying)
}

// recordMerged records GitHub's merge of member's pull request where the all-tree reads a merge.
// Main's daemon took it from GitHub's pull request event, which a6 published. The all-tree deleted
// that consumer (4e533335) and the daemon's pull request reads (d7a83bf7): no event or read
// reaches it, workflowcore.Events.PullRequest has no caller, and GET /legion/v1/state serves no
// pull request (contract 20261225164057). What the all-tree still reads as a merge is the
// pull_requests row (record.untold's merged, the backward refusal), and what moves a merging issue
// on it is the take_merge effect the workflow core emits, which workflow.Engine.TakeMerge carries.
// So the row is written merged and that door applied, in the seed's exclusive transaction
// (seedTransact), with the engine the seed builds.
func (r *versionNewsLive) recordMerged(member *versionNewsIssue) {
	r.t.Helper()
	engine := workflow.New(record.NewStore(), engineConfig(r.cfg, "", nil), quietLogger(), workflowtest.Core)
	merge := "merge-" + strings.ToLower(member.key)
	if err := seedTransact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, member.key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s: %v", member.key, err)
		}
		if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{
			State: record.PullRequestMerged, Issue: member.key, Repo: r.repo, Number: member.pr, Branch: "legion/" + member.key,
			HeadSHA: versionNewsHead(member.key), MergeSHA: merge, Base: "main", MergedAt: time.Now().UTC(), Failing: []string{},
		}); err != nil {
			return err
		}
		stored, err := r.records.Plan(ctx, tx, member.key, issue.Generation)
		if err != nil {
			return err
		}
		task := ""
		if stored != nil {
			task, _ = stored.MergingTask()
		}
		return engine.TakeMerge(ctx, tx, *issue, task, r.repo, member.pr, true)
	}); err != nil {
		r.fail("record the merge of %s's pull request #%d as %s: %v", member.key, member.pr, merge, err)
	}
	r.note("recorded pull request #%d of %s merged as %s and took the merge through the workflow's TakeMerge", member.pr, member.key, merge)
}

func (r *versionNewsLive) storedPullRequestState(member *versionNewsIssue) record.PullRequestState {
	r.t.Helper()
	var state string
	if err := r.st.Pool().QueryRow(context.Background(), "select state from pull_requests where issue = $1 and number = $2",
		member.key, member.pr).Scan(&state); err != nil {
		r.fail("read the pull request row #%d of %s: %v", member.pr, member.key, err)
	}
	return record.PullRequestState(state)
}

func (r *versionNewsLive) processed(source, eventID string) bool {
	r.t.Helper()
	var taken bool
	if err := r.st.Pool().QueryRow(context.Background(),
		"select exists(select 1 from processed_events where source = $1 and event_id = $2)", source, eventID).Scan(&taken); err != nil {
		r.fail("read the processed event %s: %v", eventID, err)
	}
	return taken
}

func (r *versionNewsLive) r6() {
	tree := r.trees["r6"]
	holder, architect := r.claimant(tree.root(), claim.RoleImplementer), r.claimant(tree.root(), claim.RoleArchitect)
	children := []*versionNewsClaimant{r.claimant(tree.members[1], claim.RoleImplementer), r.claimant(tree.members[2], claim.RoleTester)}
	r.openTree(tree)
	mark := time.Now()
	r.newVersion(tree, record.DesignStepCriteria, versionNewsCheck, versionNewsCheckAgain, 2)
	r.approve(tree.verification, 2)
	task := holder.awaitMessage("the news of the root's checks", mark)
	r.note("%s was told:\n%s", holder.name(), task.message)
	if !versionNewsNamesCheck(task.message, tree.check) || !versionNewsNamesVersion(task.message, 2) || !versionNewsNamesVersion(task.message, 1) {
		r.fail("%s's task names %s, want the changed check %s and versions 2 and 1: %q", holder.name(), versionNewsFirstLine(task.message), tree.check, task.message)
	}
	r.held("the root's checks-only approval reached %s, at entry %d of its role and given that entry, naming the changed check %s and versions 1 and 2",
		holder.name(), r.standingEntry(holder), tree.check)
	summary := architect.awaitMessage("the root architect's summary of the root's checks", mark)
	r.note("%s was told:\n%s", architect.name(), summary.message)
	if !versionNewsNamesCheck(summary.message, tree.check) || !versionNewsNamesVersion(summary.message, 2) || !versionNewsNamesVersion(summary.message, 1) {
		r.fail("%s's summary names %s, want the changed check %s and versions 2 and 1: %q", architect.name(), versionNewsFirstLine(summary.message), tree.check, summary.message)
	}
	r.held("the same approval reached %s, at entry %d of its phases row and given that entry, with a summary naming the changed check %s and versions 1 and 2",
		architect.name(), r.standingEntry(architect), tree.check)
	r.quiet(children, mark, task.at.Add(liveSettle))
	r.held("%s were sent no task, so none naming %s, in the window the root's task arrived in", versionNewsNames(children), tree.check)
}

func (r *versionNewsLive) off() {
	tree := r.trees["off"]
	silent := []*versionNewsClaimant{
		r.claimant(tree.root(), claim.RoleArchitect), r.claimant(tree.root(), claim.RoleImplementer), r.claimant(tree.members[1], claim.RoleReviewer),
	}
	key := tree.root().key
	r.register(r.claimant(tree.root(), claim.RoleArchitect), record.DesignStepSpec, tree.spec, 1)
	r.await("the gate of "+key+" approved at its registration", versionNewsWait, func() (bool, string) {
		gate := r.stateIssue(key).DesignGate
		if gate == nil {
			return false, "no designGate"
		}
		return gate.ApprovedVersion != nil && *gate.ApprovedVersion == 1, fmt.Sprintf("designGate %+v", *gate)
	})
	r.held("under gates.design off the architect's registration opened the gate of %s at version 1, with no person asked", key)
	var listed struct {
		LastSeq int64 `json:"last_seq"`
	}
	r.dispatchAgent(http.MethodGet, "/api/v1/issues/"+key, nil, http.StatusOK, &listed)
	mark := time.Now()
	r.newVersion(tree, record.DesignStepSpec, versionNewsDesign, versionNewsDesignAgain, 2)
	r.approve(tree.spec, 2)
	eventID := r.approvalEvent(key, listed.LastSeq, tree.spec, 2)
	r.await("the daemon's processed_events row of Dispatch event "+eventID, versionNewsWait, func() (bool, string) {
		return r.processed("dispatch", eventID), "not processed"
	})
	r.held("the daemon took in the person's approval of version 2 of %s's spec (%s)", key, eventID)
	r.quiet(silent, mark, time.Now().Add(liveSettle))
	r.held("under gates.design off the approved version sent %s nothing in the %s after the daemon had taken it in", versionNewsNames(silent), liveSettle)
}

func (r *versionNewsLive) approvalEvent(key string, after int64, artifact string, version int) string {
	r.t.Helper()
	var found string
	r.await(fmt.Sprintf("the artifact.approved event of version %d of %s on %s", version, artifact, key), versionNewsWait, func() (bool, string) {
		var events []struct {
			ID      int64  `json:"id"`
			Type    string `json:"type"`
			Payload struct {
				ArtifactID string `json:"artifact_id"`
				Version    any    `json:"version"`
			} `json:"payload"`
		}
		r.dispatchAgent(http.MethodGet, fmt.Sprintf("/api/v1/issues/%s/events?after=%d&limit=200", key, after), nil, http.StatusOK, &events)
		types := make([]string, len(events))
		for i, event := range events {
			types[i] = event.Type
			if number, ok := event.Payload.Version.(float64); ok && event.Type == "artifact.approved" && event.Payload.ArtifactID == artifact && int(number) == version {
				found = fmt.Sprintf("dispatch-%d", event.ID)
				return true, ""
			}
		}
		return false, fmt.Sprintf("events %v", types)
	})
	return found
}
