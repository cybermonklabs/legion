package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

const retroMergeCommit = "00000000000000000000000000000000000003e8"

type retroRun struct {
	*takeRun
	conn      *pgx.Conn
	relayed   int64
	lastRelay time.Time
	keys      map[string]string
	roles     map[string]string
	reported  []string
	live      bool
	refused   map[string]string
	taken     []string

	moved       map[string]bool
	rated       []string
	replays     []string
	liveRefused []string
}

func (k *retroRun) step(limit time.Duration, done func() bool) bool {
	return k.until(limit, func() bool {
		if !k.live && time.Since(k.lastRelay) > time.Second {
			k.relay()
		}
		return done()
	})
}

func (k *retroRun) relay() {
	k.lastRelay = time.Now()
	var feed []json.RawMessage
	if err := k.r.personRead(fmt.Sprintf("/api/v1/issues/%s/events?after=%d", k.r.key, k.relayed), &feed); err != nil {
		k.note("NOTE the events of %s are unread: %v", k.r.key, err)
		return
	}
	for _, stored := range feed {
		var head struct {
			ID   int64  `json:"id"`
			Seq  int64  `json:"seq"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(stored, &head); err != nil || head.Seq <= k.relayed {
			continue
		}
		k.r.publishEnvelope("notifications.dispatch.issue."+k.r.key+"."+head.Type, "dispatch", fmt.Sprintf("dispatch-%d", head.ID), string(stored))
		k.relayed = head.Seq
		k.note("EVENT %d %s goes to the daemon", head.Seq, head.Type)
	}
}

func (k *retroRun) bump(why string) {
	status, body := k.r.dispatchRequest("PATCH", "/api/v1/issues/"+k.r.key, map[string]any{"title": k.facts.Title + " (" + why + ")"}, "X-Dispatch-User", "step-records")
	if status != 200 {
		k.note("NOTE the change that brings an event is answered %d %.300s", status, body)
	}
	k.relay()
}

func (k *retroRun) pull(state string) {
	ctx := context.Background()
	for _, statement := range []string{
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', '` + retroMergeCommit + `', '{}', now()) on conflict do nothing`,
		`delete from pull_request_heads where repo = $1`,
	} {
		if _, err := k.conn.Exec(ctx, statement, liveRepo); err != nil {
			k.t.Fatalf("%s: %v", statement, err)
		}
	}
	merge, merged := "''", "null"
	if state == "merged" {
		merge, merged = "'"+retroMergeCommit+"'", "now()"
	}
	if _, err := k.conn.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at, merge_commit_sha, merged_at,
		attribution_complete, verified_head_repository, verified_repository_head_sha, verified_repository_event_at,
		pull_repository_id, pull_request_id, verified_repository_pull_repository_id, verified_repository_pull_request_id)
		values ($1, $2, $3, $4, 'main', $5, $6, now(), now(), `+merge+`, `+merged+`, true, $1, $3, now(), 1, 1000, 1, 1000)`,
		liveRepo, k.r.number, stepRecordsHead, claim.IssueBranch(k.r.key), state, k.r.key); err != nil {
		k.t.Fatalf("record the pull request as %s: %v", state, err)
	}
	k.note("BY HAND the pull request %s#%d is %s in Dispatch", liveRepo, k.r.number, state)
}

func (k *retroRun) view() dispatch.WorkflowSnapshot {
	view, err := k.client.WorkflowSnapshot(context.Background(), k.r.key)
	if err != nil {
		k.note("NOTE Dispatch's workflow is unread: %v", err)
	}
	for _, attempt := range view.Attempts {
		k.keys[attempt.ID], k.roles[attempt.ID] = attempt.TaskKey, attempt.Definition.Role
	}
	return view
}

func (k *retroRun) ownRetro(p takePrompt) bool {
	if p.attempt == "" {
		return false
	}
	if _, known := k.keys[p.attempt]; !known {
		k.view()
	}
	return strings.HasPrefix(k.keys[p.attempt], "generated/retro/") && !k.moved[p.attempt]
}

func (k *retroRun) retroOpen() bool {
	for _, turn := range k.turns {
		if turn.prompt >= 0 && k.ownRetro(k.prompts[turn.prompt]) {
			return true
		}
	}
	return false
}

func (k *retroRun) retroReports() []string { return k.reported }

func (k *retroRun) retroAttempts() (attempts []string) {
	for _, attempt := range k.view().Attempts {
		if strings.HasPrefix(attempt.TaskKey, "generated/retro/") && !k.moved[attempt.ID] {
			attempts = append(attempts, attempt.TaskKey+" "+attempt.ID)
		}
	}
	slices.Sort(attempts)
	return attempts
}

func (k *retroRun) launchesFrom(place int) string {
	var said []string
	for _, l := range k.launches[min(place, len(k.launches)):] {
		said = append(said, l.String())
	}
	return fmt.Sprintf("%q", said)
}

func (k *retroRun) answer(c *stepClaimant, p takePrompt) {
	retro := k.ownRetro(p)
	k.note("TURN of %s in %s ends; its text names attempt %q, task %q, role %q", c.token, c.session, p.attempt, k.keys[p.attempt], k.roles[p.attempt])
	if p.attempt == "" && strings.Contains(p.text, retroSkill) {
		k.reportsLive(c)
		return
	}
	if p.attempt == "" || k.roles[p.attempt] == "merger" {
		return
	}
	if k.moved[p.attempt] {
		k.reportsMoved(c, p)
		return
	}
	facts := report.Facts{Summary: "done", Verdict: "pass", Commit: k.head(), Body: "{}"}
	if report.HandoffPhase(k.roles[p.attempt]) == "" {
		facts.Body = ""
	}
	if retro {
		score, reason := 4, "The second retro, on the new release, rated this plan."
		facts = report.Facts{Summary: "Looked back a second time.", Rating: &score, RatingReason: &reason}
	}
	receipt, err := k.client.SubmitRunReport(context.Background(), k.r.key, p.attempt, report.Submission{Launch: p.launch, BindingID: p.binding, Session: c.session, Facts: facts})
	k.note("REPORT of %s on %s: %s %q, %v", c.token, k.keys[p.attempt], receipt.ID, receipt.Status, err)
	if retro && err == nil {
		k.reported = append(k.reported, p.attempt)
	}
}

func (k *retroRun) reportsTheMerge() func() bool {
	said, last := map[string]string{}, time.Time{}
	return func() bool {
		if time.Since(last) < time.Second {
			return false
		}
		last = time.Now()
		left := 0
		for _, attempt := range k.view().Attempts {
			if attempt.Definition.Role != "merger" || !attempt.Current || attempt.Report != nil || len(attempt.Launches) == 0 {
				continue
			}
			left++
			var binding, session string
			var launch uint64
			if err := k.r.st.Pool().QueryRow(context.Background(), `select binding_id::text, launch, session from task_agent_launches where attempt::text = $1 and session <> '' order by launch desc limit 1`,
				attempt.ID).Scan(&binding, &launch, &session); err != nil {
				k.note("NOTE the merger's attempt %s has no launch with a session: %v", attempt.ID, err)
				continue
			}
			receipt, err := k.client.SubmitRunReport(context.Background(), k.r.key, attempt.ID, report.Submission{Launch: launch, BindingID: binding, Session: session,
				Facts: report.Facts{Summary: "Merged the pull request.", Commit: k.head(),
					PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: k.r.number, MergeCommit: retroMergeCommit}}})
			if text := fmt.Sprintf("%q, %v", receipt.Status, err); text != said[attempt.ID] {
				said[attempt.ID] = text
				k.refused[attempt.TaskKey+" "+attempt.ID] = text
				k.note("MERGE REPORT of attempt %s, task %s, launch %d in %s: %s", attempt.ID, attempt.TaskKey, launch, session, text)
			}
			if err == nil {
				left--
				k.taken = append(k.taken, attempt.TaskKey+" "+attempt.ID)
				delete(k.refused, attempt.TaskKey+" "+attempt.ID)
			}
		}
		return left == 0 && len(said) > 0
	}
}

func (k *retroRun) closed() string {
	var text string
	err := k.conn.QueryRow(context.Background(), `select coalesce((select 'closed at ' || i.closed_at || ' status ' || i.status || ' by ' || coalesce((select to_jsonb(e)::text from events e
		where e.issue_key = i.key and e.type = 'issue.closed' order by e.id desc limit 1), 'no event') from issues i where i.key = $1 and i.closed_at is not null), '')`, k.r.key).Scan(&text)
	if err != nil {
		k.t.Fatal(err)
	}
	return text
}

func (k *retroRun) show(when string) {
	view := k.view()
	k.note("STATE %s: open %t, status %q, closesDelivered %t", when, view.Open, view.Status, closesDelivered(view))
	k.snapshot(when)
	for _, query := range []string{
		`select 'owed ' || kind || ' ' || left(payload::text, 300) from outbox where done_at is null and $1 <> '' order by id`,
		`select 'daemon phase ' || phase || ' status ' || status || ' generation ' || generation from issues where key = $1`,
		`select 'claim row ' || token || ' ' || state || ' process ' || (locator is not null) || ' over ' || coalesce(to_jsonb(c)->>'over', '-') from claims c where issue = $1 order by token`,
	} {
		rows, err := k.r.st.Pool().Query(context.Background(), query, k.r.key)
		if err != nil {
			k.note("NOTE unread: %v", err)
			continue
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			k.note("NOTE unread: %v", err)
		}
		for _, line := range lines {
			k.note("STATE %s: %s", when, line)
		}
	}
	if !view.Open {
		return
	}
}

func (k *retroRun) ratings() {
	read, err := k.r.readStepsOf(k.r.key)
	if err != nil {
		k.note("RATING the step records are unread: %v", err)
		return
	}
	for _, task := range read.Tasks {
		for _, step := range task.Steps {
			if text, err := json.Marshal(step); err == nil && (strings.Contains(string(text), `"retro"`) || strings.Contains(string(text), `"rating"`)) {
				k.note("RATING record of task %s: %.900s", task.Task, text)
			}
		}
	}
	plans, err := k.r.readPlans()
	text, _ := json.Marshal(plans)
	k.note("RATING the project's plans: %.1500s %v", text, err)
}

func (k *retroRun) restart(when string) {
	k.readCalls()
	r := k.r
	k.note("RESTART %s: %d claims connected, %d turns open", when, len(r.claims), len(k.turns))
	r.d.stop()
	k.readCalls()
	rebindHeldPorts(k.t, &r.cfg)
	k.callsRead = 0
	r.boot()
	for _, token := range slices.Sorted(maps.Keys(r.claims)) {
		c := r.claims[token]
		stored, found, err := r.st.ReadClaim(context.Background(), token)
		if err != nil || !found || stored.Locator == nil {
			k.note("RESTART %s has no process in the store: found %t, %v", token, found, err)
			c.closeConn()
			delete(r.claims, token)
			delete(k.turns, token)
			continue
		}
		if err := k.connect(c); err != nil {
			k.note("RESTART %s is not connected again: %v", token, err)
		}
	}
	k.note("RESTART %s: the daemon runs again", when)
}
