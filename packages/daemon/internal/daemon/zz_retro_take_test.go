package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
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
}

func TestRetroTake(t *testing.T) {
	for _, row := range []struct {
		id, name                         string
		inRetro, beforeMerge, afterClose bool
	}{
		{id: "r1", name: "the first retro finished before the move; no restart"},
		{id: "r2", name: "the same; the daemon restarts in the turn of the second retro and after the close", inRetro: true, afterClose: true},
		{id: "r3", name: "the same; the daemon restarts after the second retro and before the merge", beforeMerge: true, afterClose: true},
	} {
		t.Run(row.id, func(t *testing.T) {
			ctx := context.Background()
			k := &retroRun{keys: map[string]string{}, roles: map[string]string{}, takeRun: &takeRun{t: t, id: row.id, row: takeRow{name: row.name, store: "retrodone", silent: true},
				processes: map[claim.Token]string{}, gone: map[string]bool{}, turns: map[claim.Token]*takeTurn{}, others: map[claim.Role]int{}}}
			defer k.verdict()
			k.every = k.answer
			k.note("SCENARIO %s", row.name)
			k.boot()
			k.connectLive()
			var err error
			if k.conn, err = pgx.Connect(ctx, k.r.dispatch.database); err != nil {
				t.Fatal(err)
			}
			defer k.conn.Close(ctx)
			if err := k.conn.QueryRow(ctx, `select last_seq from issues where key = $1`, k.r.key).Scan(&k.relayed); err != nil {
				t.Fatal(err)
			}
			imported := k.step(45*time.Second, func() bool {
				var done bool
				if err := k.conn.QueryRow(ctx, `select exists (select 1 from workflow_task_imports where issue_key = $1)`, k.r.key).Scan(&done); err != nil {
					t.Fatal(err)
				}
				return done
			})
			k.check("imported", imported, "Dispatch took the old work of %s: %t", k.r.key, imported)
			k.step(3*time.Second, func() bool { return false })
			k.show("after the import")
			tag, err := k.conn.Exec(ctx, `update workflow_run_launches set placement = placement || '{"repository_id": 1, "pull_id": 1000}'::jsonb
				where issue_key = $1 and kind = 'task' and placement->>'pull_request' is not null`, k.r.key)
			k.note("BY HAND, in place of the repair that is still to come: the ids of the pull request written on %d launches, %v", tag.RowsAffected(), err)
			k.pull("open")
			k.bump("the ids are known")
			idsAt := k.since()
			early := k.step(75*time.Second, func() bool { return k.retroOpen() || len(k.retroReports()) > 0 })
			k.note("SECOND RETRO before the merge: started %t, %s after the ids", early, tenths(k.since()-idsAt))
			if early && row.inRetro && k.retroOpen() {
				k.restart("in the turn of the second retro")
			}
			if early {
				k.step(60*time.Second, func() bool { return len(k.retroReports()) > 0 })
			}
			k.show("before the merge")
			if row.beforeMerge {
				k.restart("after the second retro's report and before the merge")
			}
			k.pull("merged")
			mergedAt := k.since()
			k.step(45*time.Second, k.reportsTheMerge())
			if !early {
				k.step(90*time.Second, func() bool { return k.retroOpen() || len(k.retroReports()) > 0 || k.closed() != "" })
				if row.inRetro && k.retroOpen() {
					k.restart("in the turn of the second retro")
				}
			}
			closed := k.step(150*time.Second, func() bool { return k.closed() != "" })
			k.note("CLOSE of %s: %t, %s after the merge; %s", k.r.key, closed, tenths(k.since()-mergedAt), k.closed())
			k.show("after the close or the wait for it")
			retros, launched := k.retroAttempts(), len(k.launches)
			if row.afterClose {
				k.restart("after the close")
			}
			k.step(80*time.Second, func() bool { return false })
			k.show("80 seconds later")
			again := k.retroAttempts()
			k.check("the-second-retro-started-and-reported", len(k.retroReports()) == 1, "accepted reports of Dispatch's own retro: %q", k.retroReports())
			k.check("the-daemon-closed-the-issue", closed && strings.Contains(k.closed(), "legion-daemon"), "%s", k.closed())
			k.check("no-third-retro", len(again) == 1 && slices.Equal(again, retros), "attempts of Dispatch's own retro: %q, and at the end %q", retros, again)
			k.check("no-launch-after-the-close", len(k.launches) == launched, "%d launches at the close, %d at the end: %s", launched, len(k.launches), k.launchesFrom(launched))
			k.ratings()
			k.finish()
		})
	}
}

func (k *retroRun) step(limit time.Duration, done func() bool) bool {
	return k.until(limit, func() bool {
		if time.Since(k.lastRelay) > time.Second {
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
	return strings.HasPrefix(k.keys[p.attempt], "generated/retro/")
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
		if strings.HasPrefix(attempt.TaskKey, "generated/retro/") {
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
	if p.attempt == "" || k.roles[p.attempt] == "merger" {
		return
	}
	facts := report.Facts{Summary: "done", Verdict: "pass", Commit: stepRecordsHead, Body: "{}"}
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
	said, last := "", time.Time{}
	return func() bool {
		if time.Since(last) < time.Second {
			return false
		}
		last = time.Now()
		for _, attempt := range k.view().Attempts {
			if attempt.Definition.Role != "merger" || !attempt.Current || attempt.Report != nil || len(attempt.Launches) == 0 {
				continue
			}
			l := attempt.Launches[len(attempt.Launches)-1]
			receipt, err := k.client.SubmitRunReport(context.Background(), k.r.key, attempt.ID, report.Submission{Launch: l.Number, BindingID: l.BindingID, Session: l.Session,
				Facts: report.Facts{Summary: "Merged the pull request.", Commit: stepRecordsHead,
					PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: k.r.number, MergeCommit: retroMergeCommit}}})
			if text := fmt.Sprintf("%q, %v", receipt.Status, err); text != said {
				said = text
				k.note("MERGE REPORT of attempt %s, task %s, launch %d in %s: %s", attempt.ID, attempt.TaskKey, l.Number, l.Session, text)
			}
			return err == nil
		}
		return false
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
