//go:build e2e

// every message of an issue; the read of a role's connection and of its Envoy tasks that must
// stay silent; the pull request's record of its conflict and its merge forward; and what GitHub
// answers of the base branch for a head it answers conflicting. What one proof alone drives stays
// in its driver.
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
	o.outboxSweep = time.Second
	o.githubAPI = r.github.url
	r.logged = newRecordingLog(r.log())
	r.d = startDaemonLogging(r.t, r.cfg, o, slog.New(r.logged))
}

func (c *liveClaimant) silent(within time.Duration) {
	t := c.p.t
	t.Helper()
	before := len(c.p.notices.sentTo(c.token))
	if err := c.sh.conn.SetReadDeadline(time.Now().Add(within)); err != nil {
		t.Fatalf("set the read deadline on the %s's connection: %v", c.role, err)
	}
	line, err := c.sh.lines.ReadBytes('\n')
	var timeout net.Error
	switch {
	case errors.As(err, &timeout) && timeout.Timeout():
	case err != nil:
		t.Fatalf("read the %s's connection: %v", c.role, err)
	default:
		t.Fatalf("the daemon sent the %s %q, want nothing at all", c.role, strings.TrimSpace(string(line)))
	}
	if sent := c.p.notices.sentTo(c.token); len(sent) != before {
		t.Fatalf("the daemon published the %s %d tasks, the first %q, want none", c.role, len(sent)-before, firstLine(sent[before].Message))
	}
	select {
	case task, held := <-c.tasks:
		if held {
			t.Fatalf("Envoy handed the %s the task %s (%q), which the step never took, want none", c.role, task.DeliveryID, firstLine(task.Message))
		}
	default:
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
	var kinds []string
	for _, lane := range record.OutboxLanes() {
		for _, kind := range record.LaneKinds(lane) {
			if kind.WaitsForRole() {
				kinds = append(kinds, string(kind))
			}
		}
	}
	testwait.Eventually(r.t, "the outbox to publish every message of "+issue+" it holds", func() bool {
		var rows int
		if err := r.st.Pool().QueryRow(context.Background(), "select count(*) from outbox where issue = $1 and kind = any($2)",
			issue, kinds).Scan(&rows); err != nil {
			r.t.Fatalf("read the outbox rows of %s: %v", issue, err)
		}
		return rows == 0
	})
}

func (r *conflictLive) bringConfirmationDue() {
	r.t.Helper()
	ctx := r.t.Context()
	r.write("bring the scheduled confirmation due", func(tx pgx.Tx) error {
		pr, err := r.records.PullRequestOnBranch(ctx, tx, r.key, claim.IssueBranch(r.key))
		if err != nil {
			return err
		}
		if pr == nil || pr.ConflictRead == nil || pr.ConflictingHead != "" {
			return fmt.Errorf("pull request %+v does not hold an unconfirmed first read", pr)
		}
		var id int64
		var due time.Time
		var body []byte
		if err := tx.QueryRow(ctx, `select id, next_at, payload from outbox
			where issue = $1 and kind = 'conflict_confirm'`, r.key).Scan(&id, &due, &body); err != nil {
			return err
		}
		var confirmation record.ConflictConfirm
		if err := json.Unmarshal(body, &confirmation); err != nil {
			return err
		}
		first := pr.ConflictRead.At
		if confirmation.Head != pr.HeadSHA || confirmation.Number != pr.Number ||
			!confirmation.FirstReadAt.Equal(first) || !due.Equal(first.Truncate(time.Microsecond).Add(time.Minute)) {
			return fmt.Errorf("confirmation %+v due %s, want #%d at %s one minute after %s", confirmation, due, pr.Number, pr.HeadSHA, first)
		}
		pr.ConflictRead.At = first.Add(-time.Minute).Truncate(time.Microsecond)
		if err := r.records.PutPullRequest(ctx, tx, *pr); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `update outbox set next_at = $2, payload = jsonb_set(payload, '{firstReadAt}', to_jsonb($3::timestamptz))
			where id = $1 and lease_until is null`, id, pr.ConflictRead.At.Add(time.Minute), pr.ConflictRead.At)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("confirmation row %d was not available to make due", id)
		}
		return nil
	})
	r.note("the scheduled second read was due a minute after the first; moved both timestamps back a minute")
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
