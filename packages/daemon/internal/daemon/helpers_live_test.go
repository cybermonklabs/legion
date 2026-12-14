//go:build e2e

package daemon

// helpers_live_test.go holds the seams of the approved-version-news live proof's part-one driver
// (approved_version_news_live_test.go, its steps and its seed) that this release gives and an older
// base lacks: the plan the seed gives each member, the approvals the start path's told row is
// checked against, the read of a root's approvals in the state, and what an architect does before a
// person's approval is recorded. Part one's control builds that driver over a base commit, copies
// none of this file, and writes each seam's base version from scripts/e2e/lib in its place
// (scripts/e2e/approved-version-news.sh, control_compat). Part two's seed gives its plans through
// seedPlan too.

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/record"
)

// seedPlan writes the plan of issue that giver, an architect of its tree, gave as version 1 of
// artifact ("" for a plan with no document on Dispatch): one task a, its words versionNewsTaskText,
// whose steps are steps and whose `serves` is serves, waiting at no act, as a give leaves a plan
// before the issue's first step (workflow's planGiven). Each step's agent is named as the workflow
// names it (record.NameAgents). The seed places the task where the issue's phase stands when it
// seeds the issue there (seedIssueAt).
func seedPlan(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, giver claim.Token, artifact string, steps, serves []string) error {
	parsed, err := stepplan.ParseSteps(strings.Join(steps, " "))
	if err != nil {
		return err
	}
	rows := make([]record.PlanStep, len(parsed))
	for i, step := range parsed {
		rows[i] = record.PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: "a", Position: i + 1, Role: step.Role,
			Type: record.BuiltinDeployment.Roles[step.Role].Type, AgentKey: step.Key}
	}
	version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: artifact,
		Source: record.PlanSourceOwner, GivenBy: giver, GivenAt: time.Now().UTC().Truncate(time.Microsecond), Added: []string{"a"}}
	task := record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: versionNewsTaskText(issue.Key),
		Needs: []string{}, Serves: serves, State: record.TaskWaiting}
	return records.PutPlan(ctx, tx, version, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, rows))
}

// seedApproved writes the daemon's record of a person's approval of version of each document of
// root, by step (record.DesignApproval, the cache of Dispatch's approval), as the daemon writes it
// once it reads that approval.
func seedApproved(ctx context.Context, tx pgx.Tx, records record.Store, root string, documents map[record.DesignStep]string, version int) error {
	for _, step := range record.DesignSteps {
		artifact, held := documents[step]
		if !held {
			continue
		}
		approved := version
		if err := records.PutApproval(ctx, tx, record.DesignApproval{Issue: root, Step: step, ArtifactID: artifact, ApprovedVersion: &approved}); err != nil {
			return err
		}
	}
	return nil
}

// versionNewsApprovals is the approval of each design document that issue, one issue's entry in
// GET /legion/v1/state, lists in its `approvals` (api.ApprovalView): the newest version a person
// approved, by step, 0 for a document no person approved.
func versionNewsApprovals(issue json.RawMessage) (map[record.DesignStep]int, error) {
	var read struct {
		Approvals []api.ApprovalView `json:"approvals"`
	}
	if err := json.Unmarshal(issue, &read); err != nil {
		return nil, err
	}
	approved := make(map[record.DesignStep]int, len(read.Approvals))
	for _, approval := range read.Approvals {
		approved[approval.Step] = approval.Approved
	}
	return approved, nil
}

// versionNewsRegisterForApproval is what tree's architect does between its approval request and
// the person's approval, beyond the request: nothing, since this daemon records a person's approval
// of every design document of a tree root. A base from before the approval transition records one
// only on a gate its architect registered, and the base's version of this seam registers it.
func versionNewsRegisterForApproval(*versionNewsLive, *versionNewsClaimant, *versionNewsTree) {}

// launches counts the launches the runtime made of token.
func (r *personHandoverRig) launches(token string) int {
	count := 0
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && string(call.Spec.Claim) == token {
			count++
		}
	}
	return count
}
