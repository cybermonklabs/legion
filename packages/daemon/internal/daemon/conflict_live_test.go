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
// branch for a head it answers conflicting, with the front that answers one read of it 404
// (rulesRefusal). What one proof alone drives stays in its driver.
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// conflictBase is the base branch of every pull request of these proofs, the repository's
// default, and conflictRequiredCheck the one check its ruleset requires (conflictRulesFor). The
// daemon reads that ruleset for a conflicting head (readBaseRules).
const (
	conflictRequiredCheck = "ci"
	conflictBase          = "main"
)

// The lines the daemon logs for what it decides of a conflicting head, which the steps read its
// decisions from: the first read (workflow's mergeability), the second read's attempt that GitHub
// answered (the outbox's conflictConfirm), the ask a confirmed conflict needs (workflow's
// mergeForward), and the confirmed conflict that needs none (mergeability).
const (
	conflictFirstReadLine  = "workflow: a conflict read waits for a second read"
	conflictSecondReadLine = "outbox conflict confirm: GitHub answered; the workflow decides on the answer"
	conflictAskedLine      = "workflow: merge forward asked"
	conflictNoMergeLine    = "workflow: a confirmed conflict needs no merge yet"
)

// conflictSecondReadBound is how long a step waits for what the second read decides: the minute
// the daemon waits after a first read (workflow's conflictConfirmWait), with room for the lane that
// runs the read and the one that publishes the messages it writes.
const conflictSecondReadBound = 3 * time.Minute

// conflictLive is what a live proof of a conflicting head holds beyond liveIssueProof: the daemon's
// own log, kept in memory as it is written, and how many messages each role topic of the issue had
// taken, and how many publishes the listener had refused on each, at the step's baseline, so a
// later step reads what the conflict sent apart from anything before it.
type conflictLive struct {
	liveIssueProof
	// logged is the daemon's own log, kept in memory as it is written, which the steps read the
	// daemon's decisions of a conflicting head from.
	logged *recordingLog
	// decisions is the same log as production's JSON handler writes it, beneath logged, which the
	// steps read the conflict rule's lines and the conflict state at each move from
	// (decision_lines_live_test.go).
	decisions *decisionLines
	// rulesHeld is the place among decisions' lines of each ConflictRuleLine a step has held to its
	// keys (wantReadRule, wantEntryRule), which everyRuleLineHeld reads.
	rulesHeld map[int]bool
	// heard is how many messages each role topic of the issue had taken at the baseline a step set.
	heard map[claim.Role]int
	// refused is how many publishes the listener had refused on each role topic of the issue at
	// that baseline (refusalsOn).
	refused map[claim.Role]int
}

// bootLogged boots the daemon as liveIssueProof.boot does, with the daemon's own log also kept in
// memory as it is written (recordingLog, as sub_architect_live_test.go keeps it), since the steps
// read what the daemon decided of a conflicting head from the lines it logs for it. The listener
// stand-in refuses a publish to a role no session holds, as the real listener does
// (noticeListener's refuseUnheldRoles), and records each such refusal (refusalsOn): a held message
// waits until a session holds its role (the daemon's deliverHeld), and the holder the stand-in
// names is the session liveIssueProof.register registered.
// The recording log hands each record to slog's JSON handler with the production handler's
// options, at debug, which writes it into decisions, and to the evidence file's handler.
func (r *conflictLive) bootLogged() {
	r.t.Helper()
	r.rt.InPod = true
	r.notices.refuseUnheldRoles()
	o := fakeRuntime(r.rt, r.built)
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.github.url
	r.decisions = &decisionLines{}
	r.logged = newRecordingLog(slog.New(slog.NewMultiHandler(
		slog.NewJSONHandler(r.decisions, redact.HandlerOptions(&slog.HandlerOptions{Level: slog.LevelDebug})), r.log().Handler())))
	r.d = startDaemonLogging(r.t, r.cfg, o, slog.New(r.logged))
}

// silent holds that the daemon sends this role's connection nothing at all for within: the RPC
// carries no abort frame, and nothing else it could send would end that role's turn either.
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

// loggedFor is every line the daemon logged with message for issue, oldest first.
func (r *conflictLive) loggedFor(message, issue string) []loggedRecord {
	return r.logged.matching(func(kept loggedRecord) bool { return kept.Message == message && kept.Attrs["issue"] == issue })
}

// awaitLogged waits up to bound for the daemon's first line with message for issue, and returns it.
// The log grows with every line the daemon writes at debug, so it is read ten times a second rather
// than at testwait's own pace.
func (r *conflictLive) awaitLogged(message, issue string, bound time.Duration) loggedRecord {
	r.t.Helper()
	var lines []loggedRecord
	testwait.WithinPolling(r.t, bound, 100*time.Millisecond, fmt.Sprintf("the daemon's line %q for %s", message, issue), func() bool {
		lines = r.loggedFor(message, issue)
		return len(lines) > 0
	})
	return lines[0]
}

// roleTopic is the Envoy role topic of role's claim on issue, as the daemon spells it.
func (r *conflictLive) roleTopic(issue string, role claim.Role) string {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return notify.RoleTopicPrefix + string(token)
}

// heardOn is how many messages the listener has taken on the role topic of each of issue's roles,
// the architect's among them.
func (r *conflictLive) heardOn(issue string) map[claim.Role]int {
	heard := map[claim.Role]int{}
	for _, role := range claim.Roles {
		heard[role] = len(r.notices.acceptedOn(r.roleTopic(issue, role)))
	}
	return heard
}

// refusalsOn is how many publishes the listener has refused on the role topic of each of issue's
// roles, the architect's among them (noticeListener's refusedOn). The listener refuses a publish to
// a role no session holds (bootLogged), so each is a message the daemon tried to send to a role
// nobody holds, and a step that says a topic took nothing expects no refusal on it either: a role
// message the listener refuses ends undelivered, as does a notice to an architect whose claim
// ended (the outbox's roleMessage and noticeAnswered), and neither is ever counted as heard.
func (r *conflictLive) refusalsOn(issue string) map[claim.Role]int {
	refused := map[claim.Role]int{}
	for _, role := range claim.Roles {
		refused[role] = len(r.notices.refusedOn(r.roleTopic(issue, role)))
	}
	return refused
}

// awaitHeard waits up to bound for the role topic of role on the issue to have taken count messages
// more than it had at the baseline (heard), and returns every message it took since then, oldest
// first.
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

// architectNoticesSince is every notice the architect's role topic of the issue took since the
// baseline (heard), each decoded from the payload the outbox publishes it with (record.Notice).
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

// published waits for the outbox to hold no message of issue still to be published to a role
// topic — a notice, a role message, a hook prompt or a merge-forward message — so the step that
// counts what the topics took does not count while a message an earlier step wrote is on its way.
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

// mergeForwardsLogged is every line the daemon logged for a merge-forward message of issue, oldest
// first: the daemon logs each such message it delivers or ends undelivered, with the role and the
// step it names.
func (r *conflictLive) mergeForwardsLogged(issue string) []loggedRecord {
	return r.logged.matching(func(kept loggedRecord) bool {
		return strings.HasPrefix(kept.Message, "outbox merge-forward message") && kept.Attrs["issue"] == issue
	})
}

// pullRequestOf is issue's pull request as the store records it, which no route shows whole: its
// conflicting head and its merge forward.
func (r *conflictLive) pullRequestOf(issue string) record.PullRequest {
	r.t.Helper()
	var pr *record.PullRequest
	r.write("nothing: a read of the pull request of "+issue, func(tx pgx.Tx) error {
		var err error
		pr, err = r.records.PullRequest(context.Background(), tx, issue)
		return err
	})
	if pr == nil {
		r.t.Fatalf("the store records no pull request for %s", issue)
	}
	return *pr
}

// conflictRulesFor is GitHub's answer for base: a ruleset that requires ci and, when strict, a
// pull request current with base, on a branch otherwise unprotected. GitHub's 404 instead leaves
// the rules unread (record.BaseRules.Unread), which rulesRefusal answers to one read of them. Each
// answer is keyed by its path under /repos/acme/widgets, as liveGitHub's also holds it, and a
// driver adds its own answers to the map it is given.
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

// rulesRefusal stands in front of GitHub's stand-in (liveGitHub) and answers GitHub's 404 for a
// branch it does not know to one read of the rules of conflictBase, the next one once refuseNext
// asks it to, and every other request as the stand-in answers it. The daemon reads the rules of
// that conflicting read as unread (readBaseRules: record.BaseRules.Unread names GitHub's answer)
// and logs that read of the rules with why (rulesReadLine). The read of the rules after it gets the
// stand-in's ruleset again: the stand-in names no ETag, so the daemon's conditional reads of the
// rules (readBaseRules) keep no tag to send, and each asks afresh.
type rulesRefusal struct {
	answer  http.HandlerFunc
	mu      sync.Mutex
	armed   bool
	refused int
}

// refuseRulesOnce puts a rulesRefusal in front of g, the stand-in serveGitHub started, and names
// the front's address as g's, the address the boot hands the daemon (bootLogged): the daemon then
// reaches the stand-in through the front alone.
func refuseRulesOnce(t *testing.T, g *liveGitHub) *rulesRefusal {
	t.Helper()
	front := &rulesRefusal{answer: g.ServeHTTP}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: front.ServeHTTP})
	return front
}

// refuseNext has the front answer the next read of the base's rules 404.
func (f *rulesRefusal) refuseNext() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.armed = true
}

// refusals is how many reads of the base's rules the front has answered 404.
func (f *rulesRefusal) refusals() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.refused
}

func (f *rulesRefusal) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	f.mu.Lock()
	refuse := f.armed && req.Method == http.MethodGet && req.URL.Path == "/repos/"+liveRepo+"/rules/branches/"+conflictBase
	if refuse {
		f.armed = false
		f.refused++
	}
	f.mu.Unlock()
	if !refuse {
		f.answer(w, req)
		return
	}
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `{"message":"Not Found"}`)
}
