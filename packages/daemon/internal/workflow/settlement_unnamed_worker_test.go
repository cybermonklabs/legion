package workflow

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

func linkedPullRequest(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) record.PullRequest {
	t.Helper()
	link := record.PullRequestLink{Repo: "acme/other", Number: 45}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return engine.store.ReplacePullRequestLinks(t.Context(), tx, key, []record.PullRequestLink{link})
	})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: link.Repo, Number: link.Number,
		Branch: "fix/other", Base: "main", HeadSHA: "head-link", Failing: []string{}})
	linked := storedPullRequest(t, pool, link.Repo, link.Number)
	if linked == nil || !linked.Linked || linked.Task != "" {
		t.Fatalf("UNKNOWN: %s#%d is %+v, want the issue's link, no task's: the case's premise", link.Repo, link.Number, linked)
	}
	return *linked
}

func ciToldTo(t *testing.T, pool *pgxpool.Pool, key string, pr record.PullRequest, head string) []string {
	t.Helper()
	var told []string
	for _, message := range roleMessagesOf(t, pool, key) {
		if strings.Contains(message.Body, "Pull request "+prName(pr.Repo, pr.Number)+": CI settled at "+head) {
			told = append(told, message.Role)
		}
	}
	return told
}

func unnamedLines(t *testing.T, logged *testlog.Buffer) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(logged.String()), "\n") {
		var fields map[string]any
		if json.Unmarshal([]byte(line), &fields) != nil || fields["msg"] != settlementUnnamedLine {
			continue
		}
		lines = append(lines, fields)
	}
	return lines
}
