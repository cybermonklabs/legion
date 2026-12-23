//go:build e2e

// The harness the two live proofs of a head that conflicts with its base share:
// conflict_no_takeover_live_test.go's, a conflict in testing that keeps the tester's round, asks
// no merge forward and tells the tester once (dispatch://INFRA-4374), and
// conflict_merger_live_test.go's, a conflict past the review that the merger merges forward. Each
// driver embeds conflictLive, liveIssueProof (live_issue_proof_test.go) grown for a conflict:
// the daemon booted with its own log kept in memory as it is written, which the steps read the
// daemon's decisions of a conflicting head from, and with the listener stand-in refusing a publish
// to a role no session holds, as the real listener does; what the listener stand-in took on each
// role topic of an issue since a step's baseline; the notices the issue's architect took since
// then; the merge-forward messages the daemon logged; the wait for the outbox to have published
// every message of an issue; the read of a role's connection that must stay silent; the pull
// request's record of its conflict and its merge forward; and what GitHub answers of the base
// branch for a head it answers conflicting. What one proof alone drives stays in its driver.
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	conflictRequiredCheck = "ci"
	conflictBase          = "main"
)

const (
	conflictFirstReadLine  = "workflow: a conflict read waits for a second read"
	conflictSecondReadLine = "outbox conflict confirm: GitHub answered; the workflow decides on the answer"
	conflictAskedLine      = "workflow: merge forward asked"
	conflictNoMergeLine    = "workflow: a confirmed conflict needs no merge yet"
)

const conflictSecondReadBound = 3 * time.Minute

type conflictLive struct {
	liveIssueProof
	logged  *recordingLog
	heard   map[claim.Role]int
	refused map[claim.Role]int
}

func (r *conflictLive) bootLogged() {
	r.t.Helper()
	r.rt.InPod = true
	r.notices.refuseUnheldRoles()
	o := fakeRuntime(r.rt, r.built)
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.github.url
	r.logged = newRecordingLog(r.log())
	r.d = startDaemonLogging(r.t, r.cfg, o, slog.New(r.logged))
}

func (c *liveClaimant) silent(within time.Duration) {
	t := c.p.t
	t.Helper()
	if err := c.sh.conn.SetReadDeadline(time.Now().Add(within)); err != nil {
		t.Fatalf("set the read deadline on the %s's connection: %v", c.role, err)
	}
	line, err := c.sh.lines.ReadBytes('\n')
	var timeout net.Error
	switch {
	case errors.As(err, &timeout) && timeout.Timeout():
		return
	case err != nil:
		t.Fatalf("read the %s's connection: %v", c.role, err)
	default:
		t.Fatalf("the daemon sent the %s %q, want nothing at all", c.role, strings.TrimSpace(string(line)))
	}
}

func (r *conflictLive) loggedFor(message, issue string) []loggedRecord {
	return r.logged.matching(func(kept loggedRecord) bool { return kept.Message == message && kept.Attrs["issue"] == issue })
}

func (r *conflictLive) awaitLogged(message, issue string, bound time.Duration) loggedRecord {
	r.t.Helper()
	var lines []loggedRecord
	testwait.WithinPolling(r.t, bound, 100*time.Millisecond, fmt.Sprintf("the daemon's line %q for %s", message, issue), func() bool {
		lines = r.loggedFor(message, issue)
		return len(lines) > 0
	})
	return lines[0]
}

func (r *conflictLive) roleTopic(issue string, role claim.Role) string {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return notify.RoleTopicPrefix + string(token)
}

func (r *conflictLive) heardOn(issue string) map[claim.Role]int {
	heard := map[claim.Role]int{}
	for _, role := range claim.Roles {
		heard[role] = len(r.notices.acceptedOn(r.roleTopic(issue, role)))
	}
	return heard
}

func (r *conflictLive) refusalsOn(issue string) map[claim.Role]int {
	refused := map[claim.Role]int{}
	for _, role := range claim.Roles {
		refused[role] = len(r.notices.refusedOn(r.roleTopic(issue, role)))
	}
	return refused
}

func (r *conflictLive) awaitHeard(role claim.Role, count int, bound time.Duration) []listenerPublish {
	r.t.Helper()
	topic := r.roleTopic(r.key, role)
	var heard []listenerPublish
	testwait.WithinPolling(r.t, bound, testwait.Poll, fmt.Sprintf("%d message(s) on the %s's role topic %s since the baseline", count, role, topic), func() bool {
		heard = r.notices.acceptedOn(topic)
		return len(heard) >= r.heard[role]+count
	})
	return heard[r.heard[role]:]
}

func (r *conflictLive) architectNoticesSince() []record.Notice {
	r.t.Helper()
	var notices []record.Notice
	for _, published := range r.notices.acceptedOn(r.roleTopic(r.key, claim.RoleArchitect))[r.heard[claim.RoleArchitect]:] {
		var notice record.Notice
		if err := json.Unmarshal([]byte(published.Payload), &notice); err != nil {
			r.t.Fatalf("decode the architect's notice %q: %v", published.Payload, err)
		}
		notices = append(notices, notice)
	}
	return notices
}

func (r *conflictLive) published(issue string) {
	r.t.Helper()
	kinds := []string{string(record.OutboxKindNotice), string(record.OutboxKindRoleMessage), string(record.OutboxKindHookPrompt),
		string(record.OutboxKindMergeForward)}
	testwait.Eventually(r.t, "the outbox to publish every message of "+issue+" it holds", func() bool {
		var rows int
		if err := r.st.Pool().QueryRow(context.Background(), "select count(*) from outbox where issue = $1 and kind = any($2)",
			issue, kinds).Scan(&rows); err != nil {
			r.t.Fatalf("read the outbox rows of %s: %v", issue, err)
		}
		return rows == 0
	})
}

func (r *conflictLive) mergeForwardsLogged(issue string) []loggedRecord {
	return r.logged.matching(func(kept loggedRecord) bool {
		return strings.HasPrefix(kept.Message, "outbox merge-forward message") && kept.Attrs["issue"] == issue
	})
}

func (r *conflictLive) pullRequestOf(issue string) record.PullRequest {
	r.t.Helper()
	var pr *record.PullRequest
	r.write("nothing: a read of the pull request of "+issue, func(tx pgx.Tx) error {
		var err error
		pr, err = r.records.PullRequestOnBranch(context.Background(), tx, issue, claim.IssueBranch(issue))
		return err
	})
	if pr == nil {
		r.t.Fatalf("the store records no pull request for %s", issue)
	}
	return *pr
}

func conflictRulesFor(base string, strict bool) map[string]any {
	return map[string]any{
		"/rules/branches/" + base: []map[string]any{
			{"type": "pull_request"},
			{"type": "required_status_checks", "parameters": map[string]any{
				"required_status_checks":               []map[string]string{{"context": conflictRequiredCheck}},
				"strict_required_status_checks_policy": strict,
			}},
		},
		"/branches/" + base: map[string]any{"name": base, "protected": false},
	}
}
