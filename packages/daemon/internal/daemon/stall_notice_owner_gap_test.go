//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"google.golang.org/api/option"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const ownerGapHead = "1111111111111111111111111111111111111111"
const ownerGapPR = 86

func (r *ownerGapRig) putPR(change func(*record.PullRequest)) {
	r.t.Helper()
	pr := &record.PullRequest{Issue: r.key, Repo: liveRepo, Number: ownerGapPR,
		Base: "main", Branch: "legion/" + r.key, HeadSHA: ownerGapHead, State: record.PullRequestOpen,
		Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
		Failing: []string{}, CheckRuns: []record.AttemptRun{}}
	if change != nil {
		change(pr)
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(ctx, tx, *pr)
	}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *ownerGapRig) pr() record.PullRequest {
	r.t.Helper()
	got, err := issueRecord(r.ctx, r.pool, r.records, r.key, "")
	if err != nil {
		r.t.Fatal(err)
	}
	pr := got.pullRequest()
	if pr == nil {
		r.t.Fatalf("%s has no pull request", r.key)
	}
	return *pr
}

func (r *ownerGapRig) apply(f intake.Fact) {
	r.t.Helper()
	r.fact++
	r.applyFact("stall-owner-gap", fmt.Sprintf("fact-%d", r.fact), f)
}

func (r *ownerGapRig) read(answer record.Mergeability, checks record.HeadChecks) intake.PullRequestMergeability {
	r.t.Helper()
	r.readAt = r.readAt.Add(time.Minute)
	if recorded := r.pr().StateReadAt; !r.readAt.After(recorded) {
		r.readAt = recorded.Add(time.Minute)
	}
	state := record.MergeStateClean
	if answer == record.MergeabilityConflicting {
		state = record.MergeStateDirty
	}
	return intake.PullRequestMergeability{Repo: liveRepo, Number: ownerGapPR, Base: "main", HeadSHA: ownerGapHead,
		ReadAt: r.readAt, Mergeable: answer, MergeState: state, HeadChecks: checks}
}

func (r *ownerGapRig) confirm(checks record.HeadChecks) {
	r.t.Helper()
	r.apply(r.read(record.MergeabilityConflicting, checks))
	if pr := r.pr(); pr.ConflictRead == nil || pr.ConflictingHead != "" {
		r.t.Fatalf("first conflict read = %+v; want a first read at A but not a confirmation", pr)
	}
	r.apply(r.read(record.MergeabilityConflicting, checks))
	if got := r.pr().ConflictingHead; got != ownerGapHead {
		r.t.Fatalf("confirmed head = %q, want %s", got, ownerGapHead)
	}
}

func (r *ownerGapRig) claimSeed(role claim.Role) supervise.Claim {
	c := r.running(r.key, role, supervise.StateIdle)
	c.Session = "ses_stall_" + string(role)
	return c
}

func (r *ownerGapRig) bootAt(issue record.Issue, roles ...claim.Role) {
	r.t.Helper()
	var claims []supervise.Claim
	for _, role := range roles {
		claims = append(claims, r.claimSeed(role))
	}
	r.bootWithClaims(issue, claims...)
}

func (r *ownerGapRig) bootWithClaims(issue record.Issue, claims ...supervise.Claim) {
	r.t.Helper()
	r.seed(issue, claims...)
	r.boot()
	r.eventually("the initial startup read pass to finish", func() bool { return len(r.lines("boot_read_summary")) == 1 })
	r.putPR(nil)
}

func (r *ownerGapRig) subscribe(role claim.Role, session string) *nats.Subscription {
	r.t.Helper()
	sub, err := r.conn.SubscribeSync("notifications.envoy.deliver." + session)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.conn.Flush(); err != nil {
		r.t.Fatal(err)
	}
	r.announce(role, session)
	return sub
}

func (r *ownerGapRig) announce(role claim.Role, session string) {
	r.t.Helper()
	r.sessionCall("/v1/interests/subscribe", map[string]any{
		"session_id": session, "self_subscribed": true, "topics": []string{},
		"delivery": map[string]any{"consumer": true, "epoch": session},
	})
	r.sessionCall("/v1/roles/set", map[string]any{"session_id": session, "role": string(r.token(r.key, role))})
}

func (r *ownerGapRig) sessionCall(path string, body any) {
	r.t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		r.t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(r.t.Context(), http.MethodPost, r.listener+path, bytes.NewReader(data))
	if err != nil {
		r.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+ownerGapSessionBearer)
	response, err := pollClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode/100 != 2 {
		body, _ := io.ReadAll(response.Body)
		r.t.Fatalf("session %s: %s: %s", path, response.Status, body)
	}
}

type ownerGapRow struct {
	id        int64
	kind      string
	payload   []byte
	createdAt time.Time
}

func (row ownerGapRow) key() string { return record.OutboxPublishKey(row.id, row.createdAt) }

func (row ownerGapRow) namesKey(key string) bool {
	base := row.key()
	id, ok := record.NoticeRowOfKey(key)
	return ok && id == row.id && (key == base || strings.HasPrefix(key, base+":"))
}

func (r *ownerGapRig) rows() []ownerGapRow {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id, kind::text, payload, created_at from outbox where issue = $1 and (
		(kind = 'role_message' and payload ? 'conflict') or kind = 'merge_forward' or
		(kind = 'notice' and payload->>'kind' in ('checks-red', 'review-stuck'))) order by id`, r.key)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var result []ownerGapRow
	for rows.Next() {
		var row ownerGapRow
		if err := rows.Scan(&row.id, &row.kind, &row.payload, &row.createdAt); err != nil {
			r.t.Fatal(err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return result
}

func (r *ownerGapRig) row(kind string, role claim.Role, at phase.Phase, head string) ownerGapRow {
	r.t.Helper()
	var matches []ownerGapRow
	for _, row := range r.rows() {
		var payload struct {
			Kind     string                   `json:"kind"`
			Step     string                   `json:"step"`
			Role     string                   `json:"role"`
			Head     string                   `json:"head"`
			Phase    phase.Phase              `json:"phase"`
			Conflict *record.ConflictDelivery `json:"conflict"`
		}
		if err := json.Unmarshal(row.payload, &payload); err != nil {
			r.t.Fatal(err)
		}
		name, to, when, sha := row.kind, payload.Role, payload.Phase, payload.Head
		switch row.kind {
		case "role_message":
			name = "conflict"
			if payload.Conflict == nil || payload.Conflict.Repo != liveRepo || payload.Conflict.Number != ownerGapPR {
				r.t.Fatalf("row %d does not name this issue's conflict: %s", row.id, row.payload)
			}
			to, when, sha = string(role), payload.Conflict.Phase, payload.Conflict.Head
			if payload.Role != string(r.token(r.key, role)) {
				continue
			}
		case "merge_forward":
			name = payload.Step
		case "notice":
			name = payload.Kind
			to = string(claim.RoleArchitect)
			if strings.Contains(string(row.payload), head) {
				sha = head
			}
		}
		if name == kind && to == string(role) && when == at && sha == head {
			matches = append(matches, row)
		}
	}
	if len(matches) != 1 {
		for _, row := range r.rows() {
			r.t.Logf("row %d %s %s", row.id, row.kind, row.payload)
		}
		r.t.Fatalf("have %d %s rows for %s in %s at %s, want one", len(matches), kind, role, at, head)
	}
	return matches[0]
}

func (r *ownerGapRig) release(row ownerGapRow) {
	r.t.Helper()
	r.eventually(fmt.Sprintf("row %d not to hold an outbox lease", row.id), func() bool {
		return r.count(`select count(*) from outbox where id = $1 and lease_token <> ''`, row.id) == 0
	})
	r.mu.Lock()
	delete(r.retryHeld, row.key())
	r.mu.Unlock()
	result, err := r.pool.Exec(r.ctx, `update outbox set next_at = $2 where id = $1`, row.id, r.dueNow().Add(-time.Second))
	if err != nil || result.RowsAffected() != 1 {
		r.t.Fatalf("make the original row %d due: %v (%v)", row.id, result, err)
	}
}

func (r *ownerGapRig) awaitEnd(row ownerGapRow) {
	r.t.Helper()
	r.eventually(fmt.Sprintf("original outbox row %d to finish", row.id), func() bool {
		return r.count(`select count(*) from outbox where id = $1`, row.id) == 0
	})
}

func (r *ownerGapRig) framesFor(sub *nats.Subscription, row ownerGapRow, role claim.Role, words ...string) (event, wireKey string) {
	r.t.Helper()
	wait, cancel := context.WithTimeout(r.t.Context(), 15*time.Second)
	defer cancel()
	for {
		msg, err := sub.NextMsgWithContext(wait)
		if err != nil {
			r.t.Fatalf("receive row %d as %s: %v", row.id, role, err)
		}
		if msg.Header.Get("Envoy-Probe") == "1" {
			if err := msg.Respond([]byte("done")); err != nil {
				r.t.Fatal(err)
			}
			continue
		}
		var frame struct {
			ID      string `json:"event_id"`
			Topic   string `json:"topic"`
			Message string `json:"message"`
			Payload string `json:"payload"`
		}
		if err := json.Unmarshal(msg.Data, &frame); err != nil || frame.ID == "" {
			r.t.Fatalf("relay frame has no event identity: %s: %v", msg.Data, err)
		}
		if err := msg.Respond([]byte("received")); err != nil {
			r.t.Fatal(err)
		}
		matches := strings.HasSuffix(frame.Topic, string(r.token(r.key, role)))
		for _, word := range words {
			matches = matches && strings.Contains(frame.Message+frame.Payload, word)
		}
		if matches {
			r.eventually("the stored frame's row to wait for its receipt", func() bool {
				if n := r.count(`select count(*) from outbox where id = $1`, row.id); n == 0 {
					r.t.Fatalf("row %d ended on storage before the recipient took its frame", row.id)
				}
				return r.count(`select count(*) from outbox where id = $1 and lease_token = ''`, row.id) == 1
			})
			if err := r.pool.QueryRow(r.ctx, `select first_publish->>'dedupe_key' from outbox where id = $1`, row.id).Scan(&wireKey); err != nil || !row.namesKey(wireKey) {
				r.t.Fatalf("row %d kept publish key %q, want its dated key or that key with a held contract: %v", row.id, wireKey, err)
			}
		}
		if err := msg.Respond([]byte("done")); err != nil {
			r.t.Fatal(err)
		}
		if matches {
			return frame.ID, wireKey
		}
	}
}

func (r *ownerGapRig) take(sub *nats.Subscription, row ownerGapRow, role claim.Role, session string, words ...string) {
	r.t.Helper()
	if row.kind != "notice" || !bytes.Contains(row.payload, []byte(`"review-stuck"`)) {
		words = append([]string{ownerGapHead}, words...)
	}
	event, wireKey := r.framesFor(sub, row, role, words...)
	wait, cancel := context.WithTimeout(r.t.Context(), 15*time.Second)
	defer cancel()
	for {
		msg, err := r.reports.NextMsgWithContext(wait)
		if err != nil {
			r.t.Fatalf("no listener receipt for row %d's event %s: %v", row.id, event, err)
		}
		var report struct {
			EventID         string `json:"event_id"`
			SourceDedupeKey string `json:"source_dedupe_key"`
			SourceEventID   string `json:"source_event_id"`
			DedupeKey       string `json:"dedupe_key"`
			Source, Payload string
		}
		if err := json.Unmarshal(msg.Data, &report); err != nil {
			r.t.Fatal(err)
		}
		if report.SourceEventID != event {
			continue
		}
		if report.EventID == "" || report.SourceDedupeKey != wireKey ||
			report.Source != "envoy" || !strings.HasPrefix(report.DedupeKey, "envoy.receipt.") ||
			!strings.Contains(report.Payload, "Session "+session+", which holds role "+string(r.token(r.key, role))) {
			r.t.Fatalf("receipt for row %d's event %s = %s, want the real take of its key by %s", row.id, event, msg.Data, session)
		}
		r.awaitEnd(row)
		if n := r.count(`select count(*) from processed_events where source = $1 and event_id = $2`, report.Source, report.EventID); n != 1 {
			r.t.Fatalf("listener receipt %s for row %d (event %s, key %s) has %d processed-event marks, want one", report.EventID, row.id, event, report.SourceDedupeKey, n)
		}
		r.t.Logf("listener receipt %s for row %d (event %s, key %s) was processed and the row ended", report.EventID, row.id, event, report.SourceDedupeKey)
		return
	}
}

func (r *ownerGapRig) sends(row ownerGapRow) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, sent := range r.publishes {
		if row.namesKey(sent.Key) {
			n++
		}
	}
	return n
}

func (r *ownerGapRig) credit(role claim.Role, at phase.Phase, launch uint64) record.ConflictNoticeState {
	r.t.Helper()
	got := r.pr().ConflictNotice
	if got == nil || got.Head != ownerGapHead || got.Phase != at || got.Owner != r.token(r.key, role) ||
		got.Delivered != (launch > 0) || got.SentLaunch != launch {
		r.t.Fatalf("notice credit = %+v, want %s at %s in %s, told at launch %d", got, role, ownerGapHead, at, launch)
	}
	return *got
}

func (r *ownerGapRig) standing(at phase.Phase) *record.Issue {
	r.t.Helper()
	issue := r.recordOf(r.key)
	if issue == nil || issue.Phase != at {
		r.t.Fatalf("issue = %+v, want phase %s", issue, at)
	}
	return issue
}

func (r *ownerGapRig) requireRows(want int, allowArchitectChecksRed ...bool) {
	r.t.Helper()
	rows := r.rows()
	if len(allowArchitectChecksRed) != 0 && allowArchitectChecksRed[0] {
		rows = slices.DeleteFunc(rows, func(row ownerGapRow) bool {
			var n record.Notice
			return row.kind == "notice" && json.Unmarshal(row.payload, &n) == nil &&
				n.Kind == "checks-red" && n.Role == claim.RoleArchitect && n.Phase == phase.Merging
		})
	}
	if len(rows) != want {
		for _, row := range rows {
			r.t.Logf("row %d %s %s", row.id, row.kind, row.payload)
		}
		r.t.Fatalf("have %d conflict rows, want %d", len(rows), want)
	}
}

func TestStallOwnerGapHeldTester(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	issue := r.root(r.key, phase.Held)
	issue.Hold = &record.Hold{From: phase.Testing, Reason: record.HoldEscalated}
	r.bootAt(issue, claim.RoleTester)
	c := r.claim(r.token(r.key, claim.RoleTester))
	sub := r.subscribe(claim.RoleTester, c.Session)
	r.confirm(record.HeadChecksConcluded)
	r.requireRows(1)
	row := r.row("conflict", claim.RoleTester, phase.Testing, ownerGapHead)
	r.release(row)
	r.take(sub, row, claim.RoleTester, c.Session, "conflicts with main", "The merger handles the conflict during merging")
	r.credit(claim.RoleTester, phase.Testing, c.Generation)
	got := r.standing(phase.Held)
	if got.Hold == nil || got.Hold.From != phase.Testing || got.Hold.Reason != record.HoldEscalated {
		t.Fatalf("hold after the tester took the notice = %+v, want the escalation hold", got.Hold)
	}
	r.requireRows(0)
}

func TestStallOwnerGapRestartCredit(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	r.bootAt(r.root(r.key, phase.Testing), claim.RoleTester)
	c := r.claim(r.token(r.key, claim.RoleTester))
	sub := r.subscribe(claim.RoleTester, c.Session)
	r.confirm(record.HeadChecksConcluded)
	row := r.row("conflict", claim.RoleTester, phase.Testing, ownerGapHead)
	r.release(row)
	r.take(sub, row, claim.RoleTester, c.Session, "The merger handles the conflict during merging")
	want := r.credit(claim.RoleTester, phase.Testing, c.Generation)
	r.github.mu.Lock()
	r.github.conflicting, r.github.mergeState = true, "dirty"
	r.github.mu.Unlock()
	r.setGitHubAnswer("")
	before := r.pr().StateReadAt
	r.clock.advance(time.Minute)
	r.restart()
	r.eventually("startup to reread the still-conflicting head after restart", func() bool {
		pr := r.pr()
		return pr.StateReadAt.After(before) && pr.Mergeability == record.MergeabilityConflicting
	})
	if got := r.credit(claim.RoleTester, phase.Testing, c.Generation); got != want || r.sends(row) != 1 {
		t.Fatalf("restart changed original notice credit or sent it again: got %+v, want %+v, sends %d", got, want, r.sends(row))
	}
	r.requireRows(0)
}

func TestStallOwnerGapCapturedReads(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	r.bootAt(r.root(r.key, phase.Testing), claim.RoleTester, claim.RoleReviewer)
	r.live(claim.RoleReviewer)
	c := r.claim(r.token(r.key, claim.RoleTester))
	sub := r.subscribe(claim.RoleTester, c.Session)
	r.apply(r.read(record.MergeabilityConflicting, record.HeadChecksUnread))
	mature := r.read(record.MergeabilityConflicting, record.HeadChecksUnread)
	later := r.read(record.MergeabilityConflicting, record.HeadChecksUnread)
	r.apply(mature)
	row := r.row("conflict", claim.RoleTester, phase.Testing, ownerGapHead)
	r.release(row)
	r.take(sub, row, claim.RoleTester, c.Session, "The merger handles the conflict during merging")
	want := r.credit(claim.RoleTester, phase.Testing, c.Generation)
	r.apply(later)
	if got := r.credit(claim.RoleTester, phase.Testing, c.Generation); got != want || !r.pr().StateReadAt.Equal(later.ReadAt.Truncate(time.Microsecond)) || r.sends(row) != 1 {
		t.Fatalf("the later captured read did not apply without retelling: credit %+v, read %s, original sends %d", got, r.pr().StateReadAt, r.sends(row))
	}
	r.requireRows(0)
	r.complete(claim.RoleTester, "pass")
	r.standing(phase.Reviewing)
	r.apply(r.read(record.MergeabilityConflicting, record.HeadChecksUnread))
	r.requireRows(0)
	if got := r.credit(claim.RoleTester, phase.Testing, c.Generation); got != want {
		t.Fatalf("the reviewing phase changed the original tester's take credit: %+v; want %+v", got, want)
	}
}

func TestStallOwnerGapCleanRestart(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	r.bootAt(r.root(r.key, phase.Testing), claim.RoleTester)
	c := r.claim(r.token(r.key, claim.RoleTester))
	sub := r.subscribe(claim.RoleTester, c.Session)
	r.confirm(record.HeadChecksConcluded)
	old := r.row("conflict", claim.RoleTester, phase.Testing, ownerGapHead)
	r.apply(r.read(record.MergeabilityMergeable, record.HeadChecksConcluded))
	cleanAt := r.pr().StateReadAt
	r.setGitHubAnswer("")
	r.restart()
	r.eventually("the actual startup read to refresh clean evidence at the same head", func() bool {
		pr := r.pr()
		return pr.StateReadAt.After(cleanAt) && pr.Mergeability == record.MergeabilityMergeable
	})
	pr := r.pr()
	r.setGitHubAnswer("fixture")
	if pr.ConflictNotice != nil || pr.ConflictingHead != "" || pr.HeadSHA != ownerGapHead {
		t.Fatalf("record after boot with clean evidence = %+v", pr)
	}
	r.release(old)
	r.awaitEnd(old)
	if sends := r.sends(old); sends != 0 {
		t.Fatalf("stale row %d published %d times", old.id, sends)
	}
	r.confirm(record.HeadChecksConcluded)
	newRow := r.row("conflict", claim.RoleTester, phase.Testing, ownerGapHead)
	if newRow.id == old.id {
		t.Fatalf("a fresh confirmation reused stale row %d", old.id)
	}
	r.release(newRow)
	r.take(sub, newRow, claim.RoleTester, c.Session, "The merger handles the conflict during merging")
	r.requireRows(0)
}

func TestStallOwnerGapTransientAttempt(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	r.servePublishOutageWrites()
	r.bootAt(r.root(r.key, phase.Testing), claim.RoleTester)
	c := r.claim(r.token(r.key, claim.RoleTester))
	sub := r.subscribe(claim.RoleTester, c.Session)
	r.confirm(record.HeadChecksConcluded)
	row := r.row("conflict", claim.RoleTester, phase.Testing, ownerGapHead)
	r.refuseOnce(row, "504-delivery-failed")
	r.release(row)
	r.eventually("the first failed attempt to leave the original row waiting", func() bool {
		return r.sends(row) == 1 && r.count(`select count(*) from outbox where id = $1 and attempts = 1 and lease_token = ''`, row.id) == 1
	})
	r.credit(claim.RoleTester, phase.Testing, 0)
	r.release(row)
	r.take(sub, row, claim.RoleTester, c.Session, "The merger handles the conflict during merging")
	r.credit(claim.RoleTester, phase.Testing, c.Generation)
	if sends := r.sends(row); sends != 2 {
		t.Fatalf("original row %d made %d attempts, want one failure and one take", row.id, sends)
	}
	r.requireRows(0)
}

func (r *ownerGapRig) plan(roles ...string) {
	r.t.Helper()
	defs := stepplan.BuiltinRoles()
	steps := make([]record.PlanStep, len(roles))
	for i, role := range roles {
		name, agent, _ := strings.Cut(role, ":")
		steps[i] = record.PlanStep{Issue: r.key, Generation: 1, Task: "a", Position: i + 1,
			Role: name, AgentKey: agent, Type: defs[name].Type}
	}
	err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		p := record.PlanVersion{Issue: r.key, Generation: 1, Version: 1, Source: record.PlanSourceOwner,
			ArtifactID: "owner-gap-plan", GivenBy: r.token(r.key, claim.RoleArchitect), GivenAt: r.clock.Now()}
		task := record.PlanTask{Issue: r.key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
		return r.records.PutPlan(ctx, tx, p, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
	})
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *ownerGapRig) complete(role claim.Role, verdict string) {
	r.t.Helper()
	fact, err := routeFact(r.ctx, r.pool, intake.HandoffComplete{Issue: r.key, Role: role,
		Claim: r.token(r.key, role), Generation: 1, Commit: ownerGapHead, Verdict: verdict,
		Summary: "Finished " + string(role), HandoffRecord: "owner-gap-" + string(role), HandoffVersion: 1})
	if err != nil {
		r.t.Fatal(err)
	}
	r.apply(fact)
}

func (r *ownerGapRig) live(role claim.Role) (supervise.Claim, *nats.Subscription) {
	r.t.Helper()
	c := r.claim(r.token(r.key, role))
	return c, r.subscribe(role, c.Session)
}

func TestStallOwnerGapAwaitingChildren(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	child := r.issue(2)
	r.board.place(child, "todo", r.key, true)
	r.plan("planner", "implementer", "tester", "reviewer", "acceptance:owner")
	issue := r.root(r.key, phase.AwaitingChildren)
	issue.SetChildrenWait(&record.ChildrenWait{Start: phase.Reviewing, Task: "Review the widget.", Reason: "The child is open.",
		Since: r.clock.Now(), Children: []string{child}})
	r.bootAt(issue, claim.RoleArchitect)
	c, sub := r.live(claim.RoleArchitect)
	r.confirm(record.HeadChecksConcluded)
	r.requireRows(1)
	row := r.row("conflict", claim.RoleArchitect, phase.AwaitingChildren, ownerGapHead)
	r.release(row)
	r.take(sub, row, claim.RoleArchitect, c.Session, "The merger handles the conflict during merging")
	r.credit(claim.RoleArchitect, phase.AwaitingChildren, c.Generation)
	wait := r.standing(phase.AwaitingChildren).ChildrenWait
	if wait == nil || wait.Owner.String() != "a" || wait.Start != phase.Reviewing || !slices.Equal(wait.Children, []string{child}) {
		t.Fatalf("the conflict notice changed the children wait: %+v", wait)
	}
	r.requireRows(0)
}

func TestStallOwnerGapPlannerBeforeImplementer(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	r.plan("planner", "implementer", "reviewer")
	r.bootAt(r.root(r.key, phase.Planning), claim.RolePlanner, claim.RoleImplementer)
	c, sub := r.live(claim.RolePlanner)
	r.confirm(record.HeadChecksConcluded)
	r.requireRows(1)
	row := r.row("conflict", claim.RolePlanner, phase.Planning, ownerGapHead)
	r.release(row)
	r.take(sub, row, claim.RolePlanner, c.Session, "The merger handles the conflict during merging")
	r.credit(claim.RolePlanner, phase.Planning, c.Generation)
	if r.standing(phase.Planning).Hold != nil {
		t.Fatal("the conflict notice held the planner")
	}
	r.requireRows(0)
}

func (r *ownerGapRig) setGitHubAnswer(answer string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answer = answer
}

func (r *ownerGapRig) serveGitHub(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	answer := r.answer
	r.mu.Unlock()
	if answer == "fixture" && (req.URL.Path == "/graphql" ||
		strings.HasPrefix(req.URL.Path, "/repos/"+liveRepo+"/pulls")) {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if req.Method == http.MethodPost && req.URL.Path == "/graphql" {
		data, err := io.ReadAll(req.Body)
		if err != nil {
			r.t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(data))
		if asked, batch := liveBatchQuery(req); batch {
			r.mu.Lock()
			r.batches++
			r.mu.Unlock()
			if answer == "unknown" {
				node := liveBatchNode(ownerGapPR, ownerGapHead, "legion/"+r.key, "main", true, "unknown")
				node["mergeable"] = "UNKNOWN"
				_, _ = io.WriteString(w, liveBatchAnswer(r.t, asked, map[int]map[string]any{ownerGapPR: node}))
				return
			}
		}
		req.Body = io.NopCloser(bytes.NewReader(data))
	}
	if answer == "unknown" && req.Method == http.MethodGet && req.URL.Path == fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, ownerGapPR) {
		r.github.write(w, map[string]any{"number": ownerGapPR, "state": "open", "mergeable": nil,
			"mergeable_state": "unknown", "base": map[string]string{"ref": "main", "sha": liveBaseSHA},
			"head": map[string]string{"ref": "legion/" + r.key, "sha": ownerGapHead}})
		return
	}
	r.github.ServeHTTP(w, req)
}

func (r *ownerGapRig) holdDuringPause(row ownerGapRow) {
	r.t.Helper()
	r.release(row)
	var rows, sends int
	if testwait.Holds(2*pauseRigOutboxSweep, testwait.Poll, func() bool {
		rows = r.count(`select count(*) from outbox where id = $1 and lease_token = '' and attempts = 0 and next_at <= now()`, row.id)
		sends = r.sends(row)
		return rows != 1 || sends != 0
	}) {
		r.t.Fatalf("due row %d did not stay unattempted under pause: rows %d, sends %d", row.id, rows, sends)
	}
}

func (r *ownerGapRig) resumeNoticeHolder(was supervise.Claim, since int) supervise.Claim {
	r.t.Helper()
	r.runPacing(since, 1, func(launch waveLaunch) {
		if launch.claim == was.Token {
			r.ready(was.Token)
		}
	}, func(api.State) {})
	c := r.claim(was.Token)
	if c.Generation <= was.Generation || c.Session != was.Session {
		r.t.Fatalf("resumed %s generation/session = %d/%q, want a later launch of %d/%q", c.Role, c.Generation, c.Session, was.Generation, was.Session)
	}
	r.announce(c.Role, c.Session)
	return c
}

func TestStallOwnerGapPauseRestart(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	seed := r.claimSeed(claim.RoleTester)
	seed.LaunchProfile = "rebuilt"
	r.bootWithClaims(r.root(r.key, phase.Testing), seed)
	c, sub := r.live(claim.RoleTester)
	r.confirm(record.HeadChecksConcluded)
	row := r.row("conflict", claim.RoleTester, phase.Testing, ownerGapHead)
	pause := r.pauseProject()
	r.holdDuringPause(row)
	r.github.mu.Lock()
	r.github.conflicting, r.github.mergeState = true, "dirty"
	r.github.mu.Unlock()
	r.setGitHubAnswer("")
	r.restart()
	r.holdDuringPause(row)
	if got := r.row("conflict", claim.RoleTester, phase.Testing, ownerGapHead); got.id != row.id || r.sends(row) != 0 {
		t.Fatalf("pause %d did not keep the unattempted original across boot: original %d, got %d, sends %d", pause.ID, row.id, got.id, r.sends(row))
	}
	r.credit(claim.RoleTester, phase.Testing, 0)
	starts := len(r.rt.launches())
	r.resumeProject()
	c = r.resumeNoticeHolder(c, starts)
	r.take(sub, row, claim.RoleTester, c.Session, "The merger handles the conflict during merging")
	r.credit(claim.RoleTester, phase.Testing, c.Generation)
	r.requireRows(0)
}

func TestStallOwnerGapPauseOwnerChange(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	r.bootAt(r.root(r.key, phase.Testing), claim.RoleTester, claim.RoleReviewer)
	r.live(claim.RoleTester)
	reviewer, sub := r.live(claim.RoleReviewer)
	r.confirm(record.HeadChecksConcluded)
	old := r.row("conflict", claim.RoleTester, phase.Testing, ownerGapHead)
	r.pauseProject()
	r.holdDuringPause(old)
	if got := r.row("conflict", claim.RoleTester, phase.Testing, ownerGapHead); got.id != old.id || r.sends(old) != 0 {
		t.Fatalf("the pause changed or published the tester's original row %d: got %d, sends %d", old.id, got.id, r.sends(old))
	}
	if result, err := r.pool.Exec(r.ctx, `update outbox set next_at = $2 where id = $1`, old.id, r.clock.Now()); err != nil || result.RowsAffected() != 1 {
		t.Fatalf("delay the original row until after the handoff: %v (%v)", result, err)
	}
	r.resumeProject()
	r.complete(claim.RoleTester, "pass")
	r.standing(phase.Reviewing)
	next := r.row("conflict", claim.RoleReviewer, phase.Reviewing, ownerGapHead)
	r.release(old)
	r.awaitEnd(old)
	if sends := r.sends(old); sends != 0 {
		t.Fatalf("the old tester row published %d times after the reviewer took the phase", sends)
	}
	r.github.mu.Lock()
	r.github.conflicting, r.github.mergeState = true, "dirty"
	r.github.mu.Unlock()
	r.setGitHubAnswer("")
	starts := len(r.rt.launches())
	r.release(next)
	reviewer = r.resumeNoticeHolder(reviewer, starts)
	r.take(sub, next, claim.RoleReviewer, reviewer.Session, "The merger handles the conflict during merging")
	r.credit(claim.RoleReviewer, phase.Reviewing, reviewer.Generation)
	r.requireRows(0)
}

// The old unknown-to-follow trajectory is superseded by #6334. A fresh base
// push is new debt even though an unknown answer did not keep the first debt.
func TestStallOwnerGapMergingUnknown(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	r.o.mergeStateRetry = 20 * time.Millisecond
	r.bootAt(r.root(r.key, phase.Merging), claim.RoleMerger, claim.RoleImplementer)
	merger, sub := r.live(claim.RoleMerger)
	batches := func() int {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.batches
	}
	initial := batches()
	before := r.pr().StateReadAt
	r.setGitHubAnswer("unknown")
	r.apply(intake.BasePush{Repo: liveRepo, Branch: "main", After: "3333333333333333333333333333333333333333"})
	r.eventually("the first base push to store its unknown answer", func() bool {
		pr := r.pr()
		return pr.HeadSHA == ownerGapHead && pr.StateReadAt.After(before) && pr.BaseMoved == "" && pr.Mergeability == record.MergeabilityUnknown
	})
	r.setGitHubAnswer("")
	r.github.mu.Lock()
	r.github.conflicting, r.github.mergeState = true, "dirty"
	r.github.mu.Unlock()
	var got int
	if testwait.Holds(500*time.Millisecond, testwait.Poll, func() bool {
		got = batches()
		return got != initial+1 || r.pr().ConflictRead != nil
	}) {
		t.Fatalf("a one-shot merging read followed unknown: batch count %d → %d, want one read and no conflict", initial, got)
	}
	r.requireRows(0)
	r.apply(intake.BasePush{Repo: liveRepo, Branch: "main", After: "4444444444444444444444444444444444444444"})
	r.eventually("a fresh base push to record the first conflict of A", func() bool {
		pr := r.pr()
		return pr.ConflictRead != nil && pr.ConflictingHead == "" && pr.HeadSHA == ownerGapHead
	})
	if n := r.count(`select count(*) from outbox where issue = $1 and kind = 'conflict_confirm'`, r.key); n != 1 {
		t.Fatalf("fresh conflict queued %d confirmations, want one", n)
	}
	testwait.WithinPolling(t, 90*time.Second, 25*time.Millisecond, "the durable confirmation read to confirm the current head", func() bool {
		return r.pr().ConflictingHead == ownerGapHead
	})
	r.requireRows(1)
	row := r.row("conflict", claim.RoleMerger, phase.Merging, ownerGapHead)
	r.release(row)
	r.take(sub, row, claim.RoleMerger, merger.Session, "The merger handles the conflict during merging")
	r.credit(claim.RoleMerger, phase.Merging, merger.Generation)
	r.requireRows(0)
}

func (r *ownerGapRig) issueFallback() (*pubsubStandin, func() []string) {
	r.t.Helper()
	topic := &pubsubStandin{}
	sink := httptest.NewServer(topic)
	r.t.Cleanup(sink.Close)
	var err error
	r.o.noticeAlerts, err = alertline.NewRoute(r.ctx, slog.New(slog.NewJSONHandler(r.logs, nil)), r.cfg.Project,
		"projects/scratch-project/topics/alerts-to-slack", option.WithEndpoint(sink.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		r.t.Fatal(err)
	}
	var messagePost http.Handler
	board, err := url.Parse(r.cfg.DispatchURL)
	if err != nil {
		r.t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(board)
	proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if (req.Method == http.MethodPost && req.URL.Path == "/api/v1/issues/"+r.key+"/comments") ||
			(req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/api/v1/issues/"+r.key+"/comments/")) {
			messagePost.ServeHTTP(w, req)
			return
		}
		forward.ServeHTTP(w, req)
	}))
	origin := "http://" + proxy.Listener.Addr().String()
	scratch := startScratchDispatchOn(r.t, scratchDispatchOptions{env: []string{"DISPATCH_PROOF_ORIGINS=" + origin}})
	dispatchCall(r.t, scratch.base, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": r.cfg.Project, "name": "Conflict notice delivery",
	}, nil)
	var created struct {
		Key string `json:"key"`
	}
	dispatchCall(r.t, scratch.base, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": r.cfg.Project, "title": "The architect cannot take this notice",
	}, &created)
	if created.Key != r.key {
		r.t.Fatalf("scratch Dispatch created %s rather than the daemon's %s", created.Key, r.key)
	}
	issuePage, err := url.Parse(scratch.base)
	if err != nil {
		r.t.Fatal(err)
	}
	messagePost = httputil.NewSingleHostReverseProxy(issuePage)
	proxy.Start()
	r.t.Cleanup(proxy.Close)
	r.cfg.DispatchURL = proxy.URL
	return topic, func() []string {
		client := dispatch.New(scratch.base, api.DaemonAPIVersion(), dispatch.BearerTransport(scratch.token, nil))
		comments, err := client.NoticeBodiesSince(r.t.Context(), r.key, time.Time{})
		if err != nil {
			r.t.Fatal(err)
		}
		bodies := make([]string, len(comments))
		for i, comment := range comments {
			bodies[i] = comment.Body
		}
		return bodies
	}
}

func (r *ownerGapRig) refuseOnce(row ownerGapRow, capture string) {
	r.t.Helper()
	data, err := os.ReadFile("../notify/testdata/publish/" + capture + ".json")
	if err != nil {
		r.t.Fatal(err)
	}
	var wire struct {
		Response struct {
			Status int    `json:"status"`
			Body   string `json:"body"`
		} `json:"response"`
	}
	if err := json.Unmarshal(data, &wire); err != nil || wire.Response.Status < 400 || wire.Response.Body == "" {
		r.t.Fatalf("fixture %s has no refusal response: %+v, %v", capture, wire, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refuse[row.key()] = []ownerGapRefusal{{wire.Response.Status, wire.Response.Body}}
}

func TestStallOwnerGapPermanentRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, fixture string }{
		{"capability", "403-capability"},
		{"grant", "403-publish-denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newOwnerGapRig(t)
			alerts, posts := r.issueFallback()
			r.bootAt(r.root(r.key, phase.Testing), claim.RoleTester)
			r.live(claim.RoleTester)
			r.confirm(record.HeadChecksConcluded)
			row := r.row("conflict", claim.RoleTester, phase.Testing, ownerGapHead)
			r.refuseOnce(row, tc.fixture)
			r.release(row)
			r.awaitEnd(row)
			decoded, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKind(row.kind), Issue: r.key, Payload: row.payload})
			stored, ok := decoded.(record.RoleMessage)
			if err != nil || !ok || stored.Conflict == nil || !strings.Contains(stored.Body, ownerGapHead) {
				t.Fatalf("original row %d holds %#v (%v), want the conflict notice for A", row.id, decoded, err)
			}
			if got := posts(); len(got) != 1 || !strings.Contains(got[0], stored.Body) ||
				!strings.HasSuffix(got[0], fmt.Sprintf("<!-- legion-outbox:%d -->", row.id)) {
				t.Fatalf("issue %s has %q, want one comment carrying row %d's conflict notice and marker", r.key, got, row.id)
			}
			requireNoFallbackAlerts(t, alerts)
			r.mu.Lock()
			for _, sent := range r.publishes {
				if sent.Key == row.key() && !strings.HasSuffix(sent.Topic, string(r.token(r.key, claim.RoleTester))) {
					t.Errorf("another role carried refused notice row %d: %+v", row.id, sent)
				}
			}
			r.mu.Unlock()
			if r.sends(row) != 1 {
				t.Fatal("a permanent refusal retried")
			}
			r.credit(claim.RoleTester, phase.Testing, 0)
			r.requireRows(0)
		})
	}
}
