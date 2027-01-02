package daemon

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/webhooktest"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testnats"
)

type lineRun struct{ ID, Kind, Role, Run, Forgotten string }

type lineTake struct {
	*retroRun
	stands  string
	runs    []lineRun
	mute    bool
	counted time.Time
	mergers int
	looks   []string
	again   []string
}

func TestLineTake(t *testing.T) {
	for _, row := range []struct{ id, store, name, restart string }{
		{"m1", "mergeowner", "an owner's plan with a reviewer stands at its merge; its retro is done", ""},
		{"m2", "mergedefault", "the default steps stand at the merge; the retro is done", ""},
		{"m3", "mergeowner", "as m1, and the daemon restarts in the turn of Dispatch's own retro", "retro"},
		{"m4", "mergeowner", "as m1, and the daemon restarts after Dispatch's own retro and before the merge", "merge"},
		{"v1", "verifyowner", "an owner's plan with a reviewer is merged; its production check waits for the next look", ""},
		{"v2", "verifydefault", "the default steps are merged; the production check waits for the next look", ""},
		{"c1", "atstep", "control: the implementer passed, the tester's run is open", ""},
		{"c2", "returned", "control: the tester failed the work, the implementer's second run is open", ""},
		{"c3", "stopped", "control: the owner stopped the task at the tester's step", ""},
		{"c4", "norecord", "control: at the merge, and the tester's pass has no record anywhere", ""},
		{"h1", "held", "the implementer passed, and the task is held at the tester's step", ""},
		{"p1", "paused", "as m1, and the project was paused before the move and is resumed after it", ""},
		{"m6", "mergeowner", "as m1, and the process of the merger is gone before the merge", "gone"},
		{"m5", "mergerwaits", "as m1, and the merger had no launch before the move", ""},
		{"b1", "mergeowner", "as m1, imported by the Dispatch before the repairs, which the repaired one then replaces under the running daemon", "forward"},
		{"b2", "mergeowner", "as m1, and the Dispatch before the repairs takes the repaired one's place for a time under the running daemon", "back"},
		{"m7", "retroopen", "as m1, and the old retro is still open", ""},
		{"t1", "twotasks", "a plan of two tasks: the first passed its steps, the second works", ""},
	} {
		t.Run(row.id, func(t *testing.T) { takeTheLine(t, row.id, row.store, row.name, row.restart) })
	}
}

func takeTheLine(t *testing.T, id, store, name, restart string) {
	ctx := context.Background()
	silent := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(silent.Close)
	k := &lineTake{retroRun: &retroRun{live: true, keys: map[string]string{}, roles: map[string]string{}, takeRun: &takeRun{t: t, id: id,
		row:       takeRow{name: name, store: store, silent: true},
		processes: map[claim.Token]string{}, gone: map[string]bool{}, turns: map[claim.Token]*takeTurn{}, others: map[claim.Role]int{},
		bus: testnats.InProcessURL(t), board: os.Getenv("UPGRADE_DISPATCH"), boardEnv: []string{"DISPATCH_GITHUB_API_BASE=" + silent.URL}}}}
	defer k.verdict()
	text, err := os.ReadFile(filepath.Join(os.Getenv("UPGRADE_OUT"), store+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var left struct {
		Stands string
		Runs   []lineRun
	}
	if err := json.Unmarshal(text, &left); err != nil {
		t.Fatal(err)
	}
	k.stands, k.runs = left.Stands, left.Runs
	repaired, before := k.board, os.Getenv("UPGRADE_DISPATCH_BEFORE")
	if restart == "forward" {
		k.board = before
	}
	if before == "" && (restart == "forward" || restart == "back") {
		t.Fatal("UPGRADE_DISPATCH_BEFORE names no Dispatch of before the repairs")
	}
	if k.stands == "verify" {
		k.checker = claim.RoleTester
	}
	k.mute = !slices.Contains([]string{"merge", "verify", "paused", "mergerwaits", "retroopen"}, k.stands)
	k.every = k.speak
	var deliver func(string, time.Time)
	k.before = func() {
		if k.conn, err = pgx.Connect(ctx, k.r.dispatch.database); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = k.conn.Close(ctx) })
		var made time.Time
		if err := k.conn.QueryRow(ctx, `select created_at from issues where key = $1`, k.r.key).Scan(&made); err != nil {
			t.Fatal(err)
		}
		for _, statement := range []string{
			`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', '` + retroMergeCommit + `', '{}', now()) on conflict do nothing`,
			`insert into project_repository_ids (project, repo, repository_id, recorded_at) select project_key, $1, 7001, created_at from issues where key = '` + k.r.key + `' on conflict do nothing`,
		} {
			tag, err := k.conn.Exec(ctx, statement, liveRepo)
			if err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
			k.note("BY HAND what a deployment holds already, %d rows: %.110s", tag.RowsAffected(), statement)
		}
		if k.stands == "twotasks" {
			return
		}
		deliver = k.signedPulls()
		deliver("opened", made)
		if k.stands == "verify" {
			k.r.github.merged(k.r.number)
			deliver("closed", time.Now().UTC())
		}
	}
	k.note("SCENARIO %s", name)
	k.boot()
	k.note("APART NATS %s, daemon database %s, Dispatch database %s, Dispatch %s", k.bus, filepath.Base(strings.SplitN(k.r.cfg.PostgresDSN, "?", 2)[0]),
		filepath.Base(strings.SplitN(k.r.dispatch.database, "?", 2)[0]), k.r.dispatch.base)
	k.connectLive()
	imported := k.watch(45*time.Second, func() bool {
		var done bool
		if err := k.conn.QueryRow(ctx, `select exists (select 1 from workflow_task_imports where issue_key = $1)`, k.r.key).Scan(&done); err != nil {
			t.Fatal(err)
		}
		return done
	})
	k.check("imported", imported, "Dispatch took the old work of %s: %t", k.r.key, imported)
	k.carried("just after the import")
	switch k.stands {
	case "merge", "paused", "mergerwaits", "retroopen":
		if k.stands == "paused" {
			k.watch(25*time.Second, never)
			k.show("25 seconds after the import, still paused")
			k.check("nothing-starts-under-the-pause", len(k.launches) == 0, "%s", k.launchesFrom(0))
			status, body := k.r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true)
			k.note("RESUMED: %d %.200s", status, body)
		}
		if restart == "retro" {
			if k.watch(75*time.Second, k.retroOpen) {
				k.restart("in the turn of Dispatch's own retro")
			} else {
				k.cannotSay("restart-in-the-retro", "Dispatch's own retro did not start within 75 s of the import")
			}
		}
		if restart == "gone" {
			token := claim.Token(k.facts.Token)
			c := k.r.claims[token]
			if c == nil {
				t.Fatalf("no process of the merger %s is connected", token)
			}
			launched := len(k.launches)
			k.r.rt.ScriptProbeOf(token, fake.ProbeResult{Kind: runtime.Gone})
			c.closeConn()
			delete(k.r.claims, token)
			delete(k.turns, token)
			delete(k.processes, token)
			k.note("GONE the process of %s", token)
			k.watch(60*time.Second, never)
			var mergers []string
			for _, l := range k.launches[launched:] {
				if string(l.spec.Role) == "merger" {
					mergers = append(mergers, l.String())
				}
			}
			k.check("one-merger-in-place-of-the-gone-one", len(mergers) == 1, "%q", mergers)
		}
		k.watch(40*time.Second, never)
		if restart == "forward" {
			k.replaceDispatch(repaired, "the repaired one")
		}
		if restart == "back" {
			attempts, launched := k.mergerAttempts(), len(k.launches)
			k.replaceDispatch(before, "the one of before the repairs")
			k.replaceDispatch(repaired, "the repaired one again")
			now := k.mergerAttempts()
			k.check("the-same-merger-after-the-way-back", slices.Equal(attempts, now), "%q before, %q after", attempts, now)
			k.check("no-launch-by-the-way-back", len(k.launches) == launched, "%s", k.launchesFrom(launched))
		}
		if restart == "merge" {
			k.restart("before the merge")
		}
		k.show("before the merge")
		k.r.github.merged(k.r.number)
		deliver("closed", time.Now().UTC())
		merged := k.since()
		k.watch(75*time.Second, k.reportsTheMerge())
		k.closes(merged, "the merge")
	case "verify":
		k.watch(40*time.Second, never)
		k.show("40 seconds after the import")
		looked := k.watch(270*time.Second, func() bool { return len(k.looks) > 0 })
		k.check("the-next-look-comes-and-passes", looked && strings.HasPrefix(k.looks[0], "200"), "%q", k.looks)
		k.closes(k.since(), "the look's report")
	default:
		k.watch(40*time.Second, never)
		k.show("40 seconds after the import, with every agent silent")
		k.carried("40 seconds after the import")
	}
	k.check("no-finished-step-starts-again", len(k.again) == 0, "%q", k.again)
	k.check("never-two-active-mergers", k.mergers < 2, "the most mergers without a report and with a launch at one time: %d", k.mergers)
	k.finish()
}

func never() bool { return false }

func (k *lineTake) replaceDispatch(binary, by string) {
	board := k.r.dispatch
	board.stop()
	board.binary = binary
	board.start()
	k.note("DISPATCH REPLACED by %s on the same database and port; the daemon runs on, and the test sends no event", by)
	k.watch(75*time.Second, never)
	k.show("75 seconds after Dispatch was replaced by " + by)
}

func (k *lineTake) mergerAttempts() (attempts []string) {
	for _, attempt := range k.view().Attempts {
		if attempt.Definition.Role == "merger" && attempt.Current {
			attempts = append(attempts, fmt.Sprintf("%s %s with %d launches", attempt.TaskKey, attempt.ID, len(attempt.Launches)))
		}
	}
	slices.Sort(attempts)
	return attempts
}

func lineNATS(t *testing.T) string {
	t.Helper()
	url := testnats.InProcessURL(t)
	js, err := jetstream.New(testnats.Connect(t, url))
	if err != nil {
		t.Fatal(err)
	}
	testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	return url
}

func (k *lineTake) closes(from time.Duration, after string) {
	closed := k.watch(150*time.Second, func() bool { return k.closed() != "" })
	k.note("CLOSE of %s: %t, %s after %s; %s", k.r.key, closed, tenths(k.since()-from), after, k.closed())
	k.show("after the close or the wait for it")
	if !closed {
		k.ask("where it stayed open")
	}
	launched := len(k.launches)
	k.restart("after the close or the wait for it")
	k.watch(75*time.Second, never)
	k.watch(290*time.Second-k.since(), never)
	k.show("at the end of the watch")
	k.check("quiet-at-the-end", len(textRows(k.t, k.r.st.Pool(), `select kind from outbox where $1 <> '' `, k.r.key)) == 0 && len(k.turns) == 0, "%s since the first boot: outbox %q, open turns %d", tenths(k.since()),
		textRows(k.t, k.r.st.Pool(), `select id || ' ' || kind || ' ' || left(payload::text, 200) from outbox where $1 <> '' order by id`, k.r.key), len(k.turns))
	retros := k.retroAttempts()
	k.check("the-daemon-closed-the-issue", closed && strings.Contains(k.closed(), "legion-daemon"), "%s", k.closed())
	k.check("no-third-retro", len(retros) < 2, "attempts of Dispatch's own retro beside the old one: %q, reported %q", retros, k.retroReports())
	k.check("no-launch-after-the-close", len(k.launches) == launched, "%d launches at the close, %d at the end: %s", launched, len(k.launches), k.launchesFrom(launched))
	k.ratings()
}

func (k *lineTake) watch(limit time.Duration, done func() bool) bool {
	seen := len(k.launches)
	return k.until(limit, func() bool {
		for _, l := range k.launches[seen:] {
			if k.finishedRole(string(l.spec.Role)) && strings.Contains(string(l.spec.Claim), "-task-") {
				k.again = append(k.again, fmt.Sprintf("%s at +%s", l.spec.Claim, tenths(l.seen)))
			}
		}
		seen = len(k.launches)
		if k.conn != nil && time.Since(k.counted) > time.Second {
			k.counted = time.Now()
			active := 0
			for _, attempt := range k.view().Attempts {
				if attempt.Definition.Role == "merger" && attempt.Current && attempt.Report == nil && slices.ContainsFunc(attempt.Launches, func(l dispatch.WorkflowLaunch) bool { return !l.Retired && l.Session != "" }) {
					active++
				}
			}
			if active > k.mergers {
				k.mergers = active
				k.note("MERGERS active without a report: %d", active)
			}
		}
		return done()
	})
}

func (k *lineTake) finishedRole(role string) bool {
	if k.stands == "stopped" && role == "tester" {
		return true
	}
	if slices.ContainsFunc(k.runs, func(r lineRun) bool {
		return r.Role == role && (r.Run == "open" || r.Forgotten != "")
	}) {
		return false
	}
	return slices.ContainsFunc(k.runs, func(r lineRun) bool { return r.Role == role && r.Kind == "step" && r.Run == "ended" })
}

func (k *lineTake) carried(when string) {
	attempts := map[string]dispatch.WorkflowAttempt{}
	for _, attempt := range k.view().Attempts {
		attempts[attempt.ID] = attempt
	}
	latest := map[string]string{}
	for _, run := range k.runs {
		latest[run.Kind+run.Role] = run.ID
	}
	for _, run := range k.runs {
		attempt, found := attempts[run.ID]
		passed := found && attempt.Report != nil && attempt.Decision != "fail" && attempt.Decision != "waiting"
		said := fmt.Sprintf("%s: the %s's %s run %s was %s", when, run.Role, run.Kind, run.ID, run.Run)
		if run.Forgotten != "" {
			said += " and lost " + run.Forgotten
		}
		said += fmt.Sprintf("; Dispatch has it as an attempt %t, reported %t", found, found && attempt.Report != nil)
		if attempt.Report != nil {
			said += fmt.Sprintf(", verdict %q, commit %.12s, return to %v", attempt.Report.Facts.Verdict, attempt.Report.Facts.Commit, attempt.Report.ReturnTo) + fmt.Sprintf(", decision %q, pass stands %t, current %t", attempt.Decision, attempt.PassStands, attempt.Current)
		}
		failed := k.stands == "returned" && run.Run == "ended" && (run.Role == "tester" || run.Role == "implementer")
		switch {
		case run.Run == "open" || run.Forgotten != "":
			k.check("no-false-pass", !passed, "%s", said)
		case failed || latest[run.Kind+run.Role] != run.ID:
			k.note("CARRIED, for a reader: %s", said)
		default:
			k.check("carried-"+run.Kind+"-"+run.Role, passed, "%s", said)
		}
	}
}

func (k *lineTake) speak(c *stepClaimant, p takePrompt) {
	if strings.Contains(p.text, "Production check of ") {
		opened, err := checkOpenedAt(p.text)
		look, lookErr := lookIDOf(p.text)
		granted, status, refused := k.grant(c)
		if err != nil || lookErr != nil || granted == "" {
			k.looks = append(k.looks, fmt.Sprintf("the look is unread: %v, %v, %d %s", err, lookErr, status, refused))
			return
		}
		code, body := k.r.d.request(http.MethodPost, "/legion/v1/handoff/complete", api.HandoffCompleteRequest{GrantID: granted, Summary: "production holds every requirement", Verdict: "pass",
			CheckOpenedAt: &opened, LookID: look}, false)
		k.looks = append(k.looks, fmt.Sprintf("%d %.300s", code, body))
		k.note("LOOK of %s reported pass: %d %.300s", c.token, code, body)
		return
	}
	if k.mute {
		k.note("SILENT the turn of %s ends with no report; it names attempt %q", c.token, p.attempt)
		return
	}
	k.answer(c, p)
}

func (k *retroRun) signedPulls() func(action string, at time.Time) {
	t := k.t
	publisher, err := envoybustest.Connect([]string{k.bus}, envoybustest.WithName("listener-publisher"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(publisher.Close)
	const secret = "signed-merge-webhook-test"
	route := webhooktest.GitHubHandler(secret, "@legion", "", publisher, nil)
	return func(action string, at time.Time) {
		owner, name, _ := strings.Cut(liveRepo, "/")
		repository := map[string]any{"id": 7001, "full_name": liveRepo, "name": name, "owner": map[string]any{"login": owner}, "default_branch": "main"}
		pull := map[string]any{"id": 7001000, "number": k.r.number, "state": "open", "title": "Add widget support", "body": "Dispatch: " + k.r.key,
			"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, k.r.number), "user": map[string]any{"login": "example-author"}, "updated_at": at.UTC().Format(time.RFC3339),
			"head": map[string]any{"sha": stepRecordsHead, "ref": claim.IssueBranch(k.r.key), "repo": repository}, "base": map[string]any{"sha": strings.Repeat("b", 40), "ref": "main", "repo": repository}}
		want := "open"
		if action == "closed" {
			pull["state"], pull["merged"], pull["merge_commit_sha"], pull["merged_at"], want = "closed", true, retroMergeCommit, at.UTC().Format(time.RFC3339), "merged"
		}
		body, err := json.Marshal(map[string]any{"action": action, "number": k.r.number, "repository": repository, "pull_request": pull})
		if err != nil {
			t.Fatal(err)
		}
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write(body)
		request := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
		request.Header.Set("X-GitHub-Delivery", uuid.NewString())
		request.Header.Set("X-GitHub-Event", "pull_request")
		request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		response := httptest.NewRecorder()
		route.ServeHTTP(response, request)
		row := "no row"
		seen := k.beforeTheBoot(30*time.Second, func() bool {
			var state string
			err := k.conn.QueryRow(context.Background(), `select state, concat_ws(' ', state, 'head', head_sha, 'ref', head_ref, 'event', event_at, 'ids', pull_repository_id, pull_request_id, 'issue', issue_key, 'complete', attribution_complete,
				'verified', verified_head_repository, verified_repository_head_sha) from pull_request_heads where repo = $1 and number = $2`, liveRepo, k.r.number).Scan(&state, &row)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				t.Fatal(err)
			}
			return state == want
		})
		k.note("SIGNED %s: the listener answers %d, Dispatch holds it %t: %s", action, response.Code, seen, row)
		if !seen {
			k.check("signed-"+action, false, "%s", row)
		}
	}
}

func (k *retroRun) beforeTheBoot(limit time.Duration, done func() bool) bool {
	if !k.booted.IsZero() {
		return k.step(limit, done)
	}
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if done() {
			return true
		}
	}
	return false
}

func (k *retroRun) ask(when string) string {
	answer := "no answer at a current revision"
	for range 8 {
		view, err := k.client.WorkflowSnapshot(context.Background(), k.r.key)
		if err != nil {
			k.t.Fatal(err)
		}
		record, err := k.client.RequestClose(context.Background(), k.r.key, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: view.Revision})
		var refusal *dispatch.Error
		switch {
		case err == nil:
			answer = "200 " + record.Outcome + " " + record.Code
		case !errors.As(err, &refusal):
			k.t.Fatal(err)
		case refusal.Code == dispatch.CloseRevisionStale:
			k.step(time.Second, func() bool { return false })
			continue
		default:
			answer = fmt.Sprintf("%d %s: %s", refusal.Status, refusal.Code, refusal.Message)
		}
		break
	}
	k.note("CLOSE ASKED with the daemon's own client %s: %.700s", when, answer)
	return answer
}
