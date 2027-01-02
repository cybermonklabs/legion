package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const deployToldSource = "deploy-recorded-told"

func (e *Engine) deployRecorded(ctx context.Context, tx pgx.Tx, fact intake.DispatchDeployRecorded) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil || issue == nil || issue.Project != e.cfg.Project || record.OutOfWorkflow(issue.Status) {
		return intake.Result{}, err
	}
	deployed := fact.DeployedAt.UTC().Format(time.RFC3339Nano)
	program, err := json.Marshal([]string{fact.Key, strings.ToLower(fact.Repo), fact.Program})
	if err != nil {
		return intake.Result{}, err
	}
	prefix := strings.TrimSuffix(string(program), "]") + ","
	told, err := record.ProcessedUnder(ctx, tx, deployToldSource, prefix)
	if err != nil {
		return intake.Result{}, err
	}
	var older []string
	for _, mark := range told {
		var earlier []string
		if err := json.Unmarshal([]byte(mark), &earlier); err != nil || len(earlier) != 5 {
			return intake.Result{}, fmt.Errorf("read the told deploy %q of %s: %v", mark, fact.Key, err)
		}
		at, err := time.Parse(time.RFC3339Nano, earlier[4])
		if err != nil {
			return intake.Result{}, fmt.Errorf("read the time of the told deploy %q of %s: %w", mark, fact.Key, err)
		}
		if at.Before(fact.DeployedAt) {
			older = append(older, mark)
		}
		why := ""
		switch {
		case earlier[3] == fact.Commit && at.Equal(fact.DeployedAt):
			why = "the architect was told of this deploy already"
		case at.After(fact.DeployedAt):
			why = "the architect was told of a later deploy of this program already"
		}
		if why != "" {
			e.logOnCommit(ctx, "workflow: a recorded deploy is not told to the architect", "issue", fact.Key, "repo", fact.Repo,
				"program", fact.Program, "commit", fact.Commit, "deployed_at", deployed, "seq", fact.Seq, "because", why,
				"told_commit", earlier[3], "told_deployed_at", earlier[4])
			return intake.Result{}, nil
		}
	}
	if len(older) > 0 {
		if _, err := tx.Exec(ctx, `delete from processed_events where source = $1 and event_id = any($2)`, deployToldSource, older); err != nil {
			return intake.Result{}, fmt.Errorf("forget the earlier told deploys of %s: %w", fact.Key, err)
		}
	}
	mark, err := json.Marshal([]string{fact.Key, strings.ToLower(fact.Repo), fact.Program, fact.Commit, deployed})
	if err != nil {
		return intake.Result{}, err
	}
	if _, err := e.store.MarkProcessed(ctx, tx, deployToldSource, string(mark)); err != nil {
		return intake.Result{}, err
	}
	reason := fmt.Sprintf("Dispatch recorded a deploy of %s from %s at commit %s, deployed at %s, on %s. "+
		"Legion starts no tester for it. If that commit holds the last planned merge of %s, you decide whether one fresh tester "+
		"runs the live checks of %s on this deploy, and you start at most one for it.",
		fact.Program, fact.Repo, fact.Commit, deployed, fact.Key, fact.Key, fact.Key)
	if err := e.notice(ctx, tx, fact.Key, record.Notice{Kind: record.DeployRecordedNotice, Role: claim.RoleArchitect, Reason: reason}); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: a recorded deploy is queued for the architect", "issue", fact.Key, "repo", fact.Repo,
		"program", fact.Program, "commit", fact.Commit, "deployed_at", deployed, "seq", fact.Seq)
	return intake.Result{}, nil
}
