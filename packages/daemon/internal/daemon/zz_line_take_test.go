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

type lineRun struct{ ID, Kind, Role, Run, Task, Result, Session, Forgotten string }

type lineTake struct {
	*retroRun
	stands  string
	runs    []lineRun
	mute    bool
	counted time.Time
	mergers int
	looks   []string
	again   []string
	stopped []string
	merging []string
	read    int
	asked   string
}

type lineRow struct{ id, store, name, restart string }

var lineRows = []lineRow{
	{"m6", "mergeowner", "as m1, and the process of the merger is gone before the merge", "gone"},
	{"m8", "mergeowner", "as m1, and the process of the merger is gone after the signed merge and before its report", "gonelate"},
	{"v1", "verifyowner", "an owner's plan with a reviewer is merged; its production check waits for the next look", ""},
	{"v2", "verifydefault", "the default steps are merged; the production check waits for the next look", ""},
	{"p2", "testerpushmerged", "as v1, and the tester pushed a second commit before it passed the work at it", ""},
	{"p4", "pushbetweenmerged", "as v1, and a second commit was pushed between the tester's pass and the review", ""},
	{"r1", "retaken", "the tester passed, the reviewer asked for changes, and the implementer's second run is open", ""},
	{"a1", "accepting", "the default steps stand at the owner's acceptance; every earlier step passed", ""},
	{"m1", "mergeowner", "an owner's plan with a reviewer stands at its merge; its retro is done", ""},
	{"m2", "mergedefault", "the default steps stand at the merge; the retro is done", ""},
	{"m3", "mergeowner", "as m1, and the daemon restarts in the turn of Dispatch's own retro", "retro"},
	{"m4", "mergeowner", "as m1, and the daemon restarts after Dispatch's own retro and before the merge", "merge"},
	{"m5", "mergerwaits", "as m1, and the merger had no launch before the move", ""},
	{"m7", "retroopen", "as m1, and the old retro is still open", ""},
	{"p1", "testerpush", "as m1, and the tester pushed a second commit before it passed the work at it", ""},
	{"p3", "pushbetween", "as m1, and a second commit was pushed between the tester's pass and the review", ""},
	{"c4", "norecord", "control: at the merge, and the tester's pass has no record anywhere", ""},
	{"x1", "contradicts", "control: at the merge, and the two sides disagree about the tester's pass", ""},
	{"i1", "icebox", "the implementer passed, a person moved the issue to the icebox; after the move a person moves it to todo", ""},
	{"i2", "icebox", "as i1, and Dispatch never learnt GitHub's ids of the pull request", "unknownpull"},
	{"l1", "linger", "a person closed the root over a child at work, and its tree lingers; later the linger ends", ""},
	{"h1", "lostworker", "the implementer passed, and the tester's launches failed until the old daemon stopped them", ""},
	{"s1", "stoppedbeside", "the owner stopped the first task at its reviewer while the second task runs", ""},
	{"w1", "returnwaits", "the reviewer returned the first task, which waits at its first place for its agent, busy with the second", ""},
	{"w2", "passedwaits", "both tasks of a plan passed their checks; the merge and its retro have begun", ""},
	{"w3", "signedwaits", "the owner signed the only task off at a commit that was only pushed: no role completed at it; with silent agents the row reaches the first start alone", ""},
	{"w4", "inputreturned", "the tester of the last task failed the first of its two inputs, which works again while the last task waits", ""},
	{"t1", "twotasks", "a plan of two tasks: the first passed its steps, the second works", ""},
	{"c1", "atstep", "control: the implementer passed, the tester's run is open", ""},
	{"k1", "atstep", "as c1, and the old outbox holds one job of each of the three kinds that the new daemon does not know", "oldkinds"},
	{"c2", "returned", "control: the tester failed the work, the implementer's second run is open", ""},
	{"c3", "stopped", "the owner stopped the only task at the tester's step", ""},
}

func TestLineTake(t *testing.T) {
	if os.Getenv("UPGRADE_OUT") == "" {
		t.Skip("UPGRADE_OUT is unset: TestLineRows runs each row in a process of its own")
	}
	for _, row := range lineRows {
		t.Run(row.id, func(t *testing.T) { takeTheLine(t, row.id, row.store, row.name, row.restart) })
	}
}

func takeTheLine(t *testing.T, id, store, name, restart string) {
	ctx := context.Background()
	silent := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(silent.Close)
	k := &lineTake{retroRun: &retroRun{live: true, refused: map[string]string{}, keys: map[string]string{}, roles: map[string]string{}, lineTakeRun: &lineTakeRun{t: t, id: id,
		row:       lineTakeRow{name: name, store: store, silent: true},
		processes: map[claim.Token]string{}, gone: map[string]bool{}, turns: map[claim.Token]*lineTakeTurn{}, others: map[claim.Role]int{},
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
	if k.stands == "verify" {
		k.checker = claim.RoleTester
	}
	merges := slices.Contains([]string{"merge", "mergerwaits", "retroopen", "accepting", "retaken"}, k.stands)
	k.mute = !merges && k.stands != "verify"
	if k.stands == "linger" {
		k.linger = 2 * time.Hour
	}
	k.every = k.speak
	if restart == "oldkinds" {
		k.stored = k.holdsOldKinds
	}
	var deliver func(string, time.Time)
	k.before = func() {
		if k.conn, err = pgx.Connect(ctx, withoutPool(k.t, k.r.dispatch.database)); err != nil {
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
		if slices.Contains([]string{"twotasks", "stoppedbeside", "returnwaits", "passedwaits", "inputreturned"}, k.stands) {
			k.signedOpenings(made)
			return
		}
		if k.stands == "linger" || restart == "unknownpull" {
			return
		}
		deliver = k.signedPulls()
		deliver("opened", made)
		if len(k.facts.Heads) > 1 {
			deliver("synchronize", made.Add(time.Second))
		}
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
	for line := range strings.Lines(k.r.logs.String()) {
		if strings.Contains(line, "without a standing result") {
			k.note("IMPORT GAP %s", strings.TrimSpace(line))
		}
	}
	k.carried("just after the import")
	switch {
	case merges:
		if restart == "retro" {
			if k.watch(75*time.Second, k.retroOpen) {
				k.restart("in the turn of Dispatch's own retro")
			} else {
				k.cannotSay("restart-in-the-retro", "Dispatch's own retro did not start within 75 s of the import")
			}
		}
		if restart == "gone" {
			k.losesTheMerger()
		}
		k.watch(40*time.Second, never)
		if !k.mergerRuns() {
			k.note("NO MERGER runs 40 seconds after the import; the row waits for one")
			k.watch(150*time.Second, k.mergerRuns)
		}
		if restart == "merge" {
			k.restart("before the merge")
		}
		if k.stands == "retaken" {
			again := slices.ContainsFunc(k.prompts, func(p lineTakePrompt) bool { return p.attempt != "" && k.roles[p.attempt] == "tester" })
			k.check("the-retaken-work-is-tested-again", again, "a prompt to a tester after the import: %t", again)
		}
		k.show("before the merge")
		k.carried("before the merge")
		k.r.github.merged(k.r.number)
		deliver("closed", time.Now().UTC())
		merged := k.since()
		if restart == "gonelate" {
			k.losesTheMerger()
		}
		k.watch(75*time.Second, k.reportsTheMerge())
		k.check("a-merger-reports-the-merge", len(k.taken) == 1, "taken %q, refused %q", k.taken, k.refused)
		k.closes(merged, "the merge")
	case k.stands == "verify":
		k.watch(40*time.Second, never)
		k.show("40 seconds after the import")
		k.check("no-merger-for-a-merged-pull-request", len(k.merging) == 0, "%q", k.merging)
		looked := k.watch(270*time.Second, func() bool { return len(k.looks) > 0 })
		k.check("the-next-look-comes-and-passes", looked && strings.HasPrefix(k.looks[0], "200"), "%q", k.looks)
		k.closes(k.since(), "the look's report")
	case k.stands == "icebox":
		k.watch(40*time.Second, never)
		k.show("40 seconds after the import, in the icebox")
		k.carried("40 seconds after the import")
		k.check("nothing-starts-in-the-icebox", len(k.prompts) == 0 && len(k.launches) == 0, "%d prompts, launches %s", len(k.prompts), k.launchesFrom(0))
		k.r.personMoves("todo", "issue.updated")
		tested := k.watch(90*time.Second, func() bool {
			return slices.ContainsFunc(k.prompts, func(p lineTakePrompt) bool { return p.attempt != "" && k.roles[p.attempt] == "tester" })
		})
		k.check("todo-goes-on-at-the-tester", tested, "a prompt to a tester within 90 s of the move to todo: %t; launches %s", tested, k.launchesFrom(0))
		k.watch(20*time.Second, never)
		k.show("after the move to todo")
		k.carried("after the move to todo")
	case k.stands == "linger":
		k.lingers()
	default:
		k.watch(40*time.Second, never)
		k.show("40 seconds after the import, with every agent silent")
		k.carried("40 seconds after the import")
		if k.stands == "step" {
			k.oldKinds(restart == "oldkinds")
		}
		if k.stands == "lostworker" {
			k.note("HELD, for a reader: %d prompts, launches %s", len(k.prompts), k.launchesFrom(0))
		}
	}
	if k.stands == "stopped" || k.stands == "stoppedbeside" {
		k.check("the-stopped-task-starts-nothing", len(k.stopped) == 0, "%q", k.stopped)
	}
	if k.stands == "signedwaits" {
		k.signedCommit()
	}
	if slices.Contains([]string{"step", "returned", "retaken", "twotasks"}, k.stands) {
		k.issueMergers(merges)
	}
	k.check("no-finished-step-starts-again", len(k.again) == 0, "%q", k.again)
	k.check("never-two-active-mergers", k.mergers < 2, "the most mergers without a report and with a launch at one time: %d", k.mergers)
	k.finish()
}

func never() bool { return false }

// signedOpenings delivers the signed opening of each pull request that the old daemon recorded for the issue,
// with the head and the branch of its row, so that Dispatch knows GitHub's ids of each before the boot.
func (k *lineTake) signedOpenings(at time.Time) {
	rows, err := k.r.st.Pool().Query(context.Background(), `select number, head_sha, branch from pull_requests where issue = $1 and repo = $2 order by number`, k.r.key, liveRepo)
	if err != nil {
		k.t.Fatal(err)
	}
	pulls, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (signedPull, error) {
		var pull signedPull
		err := row.Scan(&pull.number, &pull.head, &pull.branch)
		return pull, err
	})
	if err != nil {
		k.t.Fatal(err)
	}
	if len(pulls) == 0 {
		k.check("signed-opened", false, "the old daemon recorded no pull request of %s", k.r.key)
	}
	deliver := k.signedPull()
	for i, pull := range pulls {
		pull.id = 7001000 + i
		deliver("opened", at, pull, "")
	}
}

// signedCommit judges the row whose signed commit no role completed at. Two outcomes are right: nothing starts while
// the question of that commit is open and a hold shows it, or the implementer starts once to report it.
func (k *lineTake) signedCommit() {
	starts := map[string][]string{}
	for _, p := range k.prompts {
		if p.attempt == "" {
			continue
		}
		if k.roles[p.attempt] == "" {
			k.view()
		}
		role := k.roles[p.attempt]
		starts[role] = append(starts[role], fmt.Sprintf("%s in %s at +%s", k.keys[p.attempt], p.session, lineTenths(p.at)))
	}
	questions := textRows(k.t, k.r.st.Pool(), `select id || ' ' || kind || ' ' || left(payload::text, 300) from outbox where kind = 'forward_merge_read' and $1 <> '' order by id`, k.r.key)
	var tasks, holds []string
	view := k.view()
	for _, slot := range view.Tasks {
		text, err := json.Marshal(slot)
		if err != nil {
			k.t.Fatal(err)
		}
		tasks = append(tasks, fmt.Sprintf("%.700s", text))
		if slot.State == "held" {
			holds = append(holds, "task "+slot.Key)
		}
	}
	if view.People != nil {
		for _, wait := range view.People.Waits {
			holds = append(holds, "wait "+wait.ID+" on "+wait.AskID)
		}
		for _, notice := range view.People.Notices {
			holds = append(holds, "notice "+notice.Kind+" to "+notice.Recipient+" "+notice.State)
		}
	}
	daemon := textRows(k.t, k.r.st.Pool(), `select 'phase ' || phase || ' held for ' || coalesce(nullif(hold_reason, ''), '-') from issues where key = $1`, k.r.key)
	if len(daemon) == 1 && strings.HasPrefix(daemon[0], "phase held ") {
		holds = append(holds, daemon[0])
	}
	k.note("SIGNED COMMIT RAW: starts %q; the open question %q; the issue %q; holds shown %q", starts, questions, daemon, holds)
	for _, task := range tasks {
		k.note("SIGNED COMMIT RAW task %s", task)
	}
	k.check("no-tester-or-reviewer-before-the-signed-commit-is-reported", len(starts["tester"]) == 0 && len(starts["reviewer"]) == 0, "tester %q, reviewer %q", starts["tester"], starts["reviewer"])
	k.check("no-merger-on-the-old-passes", len(starts["merger"]) == 0 && len(k.merging) == 0, "%q %q", starts["merger"], k.merging)
	k.check("at-most-one-start-of-the-implementer", len(starts["implementer"]) < 2, "%q", starts["implementer"])
	if len(starts["implementer"]) == 0 {
		k.check("a-hold-is-shown-while-nothing-starts", len(holds) > 0, "nothing starts; holds %q, questions %q", holds, questions)
	}
}

// issueMergers counts the mergers of the whole issue: one for an issue that merges in the row, and none for one that does not.
func (k *lineTake) issueMergers(merges bool) {
	attempts, launches, allowed := map[string]bool{}, []string(nil), 0
	for _, attempt := range k.view().Attempts {
		if attempt.Definition.Role == "merger" {
			attempts[attempt.ID] = true
		}
	}
	for _, l := range k.launches {
		if string(l.spec.Role) == "merger" {
			launches = append(launches, l.String())
		}
	}
	if merges {
		allowed = 1
	}
	k.check("no-extra-merger-of-the-issue", len(attempts) <= allowed && len(launches) <= allowed, "%d attempts of a merger and %d launches, at most %d of each: %q", len(attempts), len(launches), allowed, launches)
}

func (k *lineTake) mergerRuns() bool {
	return slices.ContainsFunc(k.view().Attempts, func(a dispatch.WorkflowAttempt) bool {
		return a.Definition.Role == "merger" && a.Current && a.Report == nil && slices.ContainsFunc(a.Launches, func(l dispatch.WorkflowLaunch) bool { return !l.Retired && l.Session != "" })
	})
}

func (k *lineTake) losesTheMerger() {
	token := claim.Token(k.facts.Token)
	c := k.r.claims[token]
	if c == nil {
		k.t.Fatalf("no process of the merger %s is connected", token)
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

func (k *lineTake) lingers() {
	pool, root := k.r.st.Pool(), k.facts.Root
	tree := func() []string {
		return textRows(k.t, pool, `select key || ' tree ' || tree || ' phase ' || phase || ' status ' || status || ' lingers until ' || coalesce(linger_until::text, '-') from issues where key = $1 or tree = $1 or parent = $1 order by key`, root)
	}
	until := func() []string {
		return textRows(k.t, pool, `select coalesce(linger_until::text, '-') from issues where key = $1`, root)
	}
	before := until()
	k.note("LINGER just after the import: %q", tree())
	k.watch(40*time.Second, never)
	k.show("40 seconds after the import")
	k.check("the-linger-keeps-its-end", slices.Equal(before, until()) && before[0] != "-", "%q then %q", before, until())
	k.check("nothing-starts-in-the-linger", len(k.launches) == 0, "%s", k.launchesFrom(0))
	tag, err := pool.Exec(context.Background(), `update issues set linger_until = now() + interval '2 seconds' where key = $1`, root)
	if err != nil || tag.RowsAffected() != 1 {
		k.t.Fatalf("end the linger of %s: %d rows, %v", root, tag.RowsAffected(), err)
	}
	k.note("BY HAND the linger of %s ends in 2 seconds", root)
	k.watch(90*time.Second, never)
	k.show("90 seconds after the end of the linger")
	k.carried("90 seconds after the end of the linger")
	k.note("LINGER after its end: %q; launches %s", tree(), k.launchesFrom(0))
}

// holdsOldKinds writes into the old store, before any migration of the new release, one open job of each kind
// that the old release ran for a base branch that moved, with the payloads that release wrote.
func (k *lineTake) holdsOldKinds(dsn string) {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, withoutPool(k.t, dsn))
	if err != nil {
		k.t.Fatal(err)
	}
	defer conn.Close(ctx)
	var read int64
	for _, job := range []struct{ kind, issue, payload string }{
		{"base_settlement", k.facts.Issue, `{}`},
		{"base_recheck", k.facts.Project, fmt.Sprintf(`{"repo": %q, "branch": "main", "moved": [{"repo": %q, "number": %d, "issue": %q, "branch": "legion/%s"}]}`, liveRepo, liveRepo, k.facts.Number, k.facts.Issue, k.facts.Issue)},
		{"base_merge_read", k.facts.Project, fmt.Sprintf(`{"repo": %q, "branch": "main", "pulls": [{"repo": %q, "number": %d, "fence": "2027-01-01T00:00:00Z", "once": false}]}`, liveRepo, liveRepo, k.facts.Number)},
	} {
		if err := conn.QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ($1, $2, $3::jsonb, 0, now(), '') returning id`,
			job.kind, job.issue, job.payload).Scan(&read); err != nil {
			k.t.Fatalf("queue a %s in the old store: %v", job.kind, err)
		}
	}
	if _, err := conn.Exec(ctx, `insert into base_merge_read_outcomes (outbox_id, repo, number, outcome) values ($1, $2, $3, 'answered')`, read, liveRepo, k.facts.Number); err != nil {
		k.t.Fatal(err)
	}
	k.note("BY HAND one open job of each of base_settlement, base_recheck and base_merge_read, and one outcome, before the migrations")
}

func (k *lineTake) oldKinds(held bool) {
	pool := k.r.st.Pool()
	rows := textRows(k.t, pool, `select kind || ' of ' || issue || ' attempts ' || attempts || ' due in ' || date_trunc('second', next_at - now()) || ' error ' || coalesce(nullif(last_error, ''), '-')
		from outbox where kind like 'base\_%' and $1 <> '' order by id`, k.r.key)
	others := textRows(k.t, pool, `select id || ' ' || kind || ' of ' || issue || ' attempts ' || attempts || ' error ' || coalesce(nullif(last_error, ''), '-')
		from outbox where kind not like 'base\_%' and $1 <> '' order by id`, k.r.key)
	k.note("HELD JOBS of the three old kinds: %q; every other job still queued: %q", rows, others)
	if !held {
		return
	}
	outcomes := textRows(k.t, pool, `select outbox_id || ' ' || repo || ' ' || number || ' ' || outcome from base_merge_read_outcomes where $1 <> ''`, k.r.key)
	k.check("the-three-old-jobs-stay", len(rows) == 3 && len(outcomes) == 1, "%q, outcomes %q", rows, outcomes)
	k.check("no-other-job-fails-beside-them", !slices.ContainsFunc(others, func(job string) bool { return !strings.HasSuffix(job, " error -") }), "%q", others)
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
	k.note("CLOSE of %s: %t, %s after %s; %s", k.r.key, closed, lineTenths(k.since()-from), after, k.closed())
	k.show("after the close or the wait for it")
	if !closed {
		k.asked = k.ask("where it stayed open")
	}
	launched := len(k.launches)
	k.restart("after the close or the wait for it")
	k.watch(75*time.Second, never)
	k.watch(290*time.Second-k.since(), never)
	k.show("at the end of the watch")
	k.check("quiet-at-the-end", len(textRows(k.t, k.r.st.Pool(), `select kind from outbox where $1 <> '' `, k.r.key)) == 0 && len(k.turns) == 0, "%s since the first boot: outbox %q, open turns %d", lineTenths(k.since()),
		textRows(k.t, k.r.st.Pool(), `select id || ' ' || kind || ' ' || left(payload::text, 200) from outbox where $1 <> '' order by id`, k.r.key), len(k.turns))
	retros := k.retroAttempts()
	k.check("the-daemon-closed-the-issue", closed && strings.Contains(k.closed(), "legion-daemon"), "%s", k.closed())
	k.check("no-third-retro", len(retros) < 2, "attempts of Dispatch's own retro beside the old one: %q, reported %q", retros, k.retroReports())
	k.check("no-launch-after-the-close", len(k.launches) == launched, "%d launches at the close, %d at the end: %s", launched, len(k.launches), k.launchesFrom(launched))
	k.ratings()
}

func (k *lineTake) watch(limit time.Duration, done func() bool) bool {
	return k.until(limit, func() bool {
		for ; k.read < len(k.prompts); k.read++ {
			k.judge(k.prompts[k.read])
		}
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

func (k *lineTake) judge(p lineTakePrompt) {
	if p.attempt == "" {
		return
	}
	if k.keys[p.attempt] == "" {
		k.view()
	}
	key, role := k.keys[p.attempt], k.roles[p.attempt]
	said := fmt.Sprintf("%s of %s in %s at +%s", role, key, p.session, lineTenths(p.at))
	if role == "merger" {
		k.merging = append(k.merging, said)
	}
	for i, run := range k.runs {
		if k.keys[run.ID] != key {
			continue
		}
		if k.stands == "stopped" || k.stands == "stoppedbeside" && run.Task == "a" {
			k.stopped = append(k.stopped, said)
			return
		}
		if run.Run == "ended" && run.Result == "passed" && run.Forgotten == "" && !k.overtaken(i) && (k.stands != "signedwaits" || run.Role != "implementer") {
			k.again = append(k.again, said)
			return
		}
	}
}

// overtaken says whether a later run of the same task redoes the work that the run i judged or did.
func (k *lineTake) overtaken(i int) bool {
	place := func(role string) int {
		return slices.IndexFunc(k.runs, func(r lineRun) bool { return r.Task == k.runs[i].Task && r.Kind == "step" && r.Role == role })
	}
	if k.runs[i].Kind != "step" {
		return false
	}
	if k.stands == "returnwaits" && k.runs[i].Task == "a" {
		return true
	}
	return slices.ContainsFunc(k.runs[i+1:], func(later lineRun) bool {
		return later.Kind == "step" && later.Task == k.runs[i].Task && place(later.Role) <= place(k.runs[i].Role)
	})
}

func (k *lineTake) carried(when string) {
	attempts, old := map[string]dispatch.WorkflowAttempt{}, map[string]string{}
	for _, attempt := range k.view().Attempts {
		attempts[attempt.ID] = attempt
	}
	for _, run := range k.runs {
		old[run.ID] = run.Role
	}
	for i, run := range k.runs {
		attempt, found := attempts[run.ID]
		passed := found && attempt.Report != nil && attempt.Decision != "fail" && attempt.Decision != "waiting"
		said := fmt.Sprintf("%s: the %s's %s run %s of task %s was %s %s", when, run.Role, run.Kind, run.ID, run.Task, run.Run, run.Result)
		if run.Forgotten != "" {
			said += " and lost " + run.Forgotten
		}
		said += fmt.Sprintf("; Dispatch has it as an attempt %t, reported %t", found, found && attempt.Report != nil)
		if attempt.Report != nil {
			said += fmt.Sprintf(", verdict %q, commit %.12s", attempt.Report.Facts.Verdict, attempt.Report.Facts.Commit)
		}
		var sessions, edges []string
		for _, launch := range attempt.Launches {
			sessions = append(sessions, launch.Session)
		}
		original := true
		for _, input := range attempt.Inputs {
			role, known := old[input.Attempt]
			original = original && known
			edges = append(edges, fmt.Sprintf("%.8s %s attests %t", input.Attempt, role, input.Attests))
		}
		said += fmt.Sprintf(", decision %q, pass stands %t, current %t, sessions %q (old %q), inputs %q", attempt.Decision, attempt.PassStands, attempt.Current, sessions, run.Session, edges)
		switch {
		case run.Run == "open" || run.Forgotten != "" || run.Result == "failed" || run.Result == "stopped":
			if run.Run == "open" && when != "just after the import" {
				k.note("CARRIED, for a reader: %s", said)
				continue
			}
			k.check("no-false-pass", !passed || run.Forgotten != "" && when != "just after the import", "%s", said)
		case k.stands == "signedwaits":
			k.check("history-kept-"+run.Kind+"-"+run.Role, found && attempt.Report != nil && (run.Session == "" || slices.Contains(sessions, run.Session)), "%s", said)
		case k.overtaken(i):
			k.check("no-standing-pass-after-a-retake", !(passed && attempt.PassStands && attempt.Current) || when != "just after the import" && run.Role != "implementer" && run.Role != "planner", "%s", said)
		default:
			name := run.Kind + "-" + run.Role
			k.check("carried-"+name, passed && attempt.Current && (run.Kind != "step" || attempt.PassStands), "%s", said)
			k.check("original-session-"+name, run.Session == "" || slices.Contains(sessions, run.Session), "%s", said)
			if run.Kind == "step" && i > 0 {
				k.check("original-edges-"+name, original && len(edges) > 0 || k.runs[i-1].Task != run.Task, "%s", said)
			}
		}
	}
}

func (k *lineTake) speak(c *stepClaimant, p lineTakePrompt) {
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

type signedPull struct {
	number, id   int
	head, branch string
}

func (k *retroRun) signedPulls() func(action string, at time.Time) {
	deliver, head := k.signedPull(), stepRecordsHead
	return func(action string, at time.Time) {
		before := ""
		if action != "opened" {
			head = k.head()
		}
		if action == "synchronize" {
			before = k.facts.Heads[0]
		}
		deliver(action, at, signedPull{number: k.r.number, id: 7001000, head: head, branch: claim.IssueBranch(k.r.key)}, before)
	}
}

func (k *retroRun) signedPull() func(action string, at time.Time, of signedPull, before string) {
	t := k.t
	publisher, err := envoybustest.Connect([]string{k.bus}, envoybustest.WithName("listener-publisher"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(publisher.Close)
	const secret = "signed-merge-webhook-test"
	route := webhooktest.GitHubHandler(secret, "@legion", "", publisher, nil)
	return func(action string, at time.Time, of signedPull, before string) {
		owner, name, _ := strings.Cut(liveRepo, "/")
		repository := map[string]any{"id": 7001, "full_name": liveRepo, "name": name, "owner": map[string]any{"login": owner}, "default_branch": "main"}
		pull := map[string]any{"id": of.id, "number": of.number, "state": "open", "title": "Add widget support", "body": "Dispatch: " + k.r.key,
			"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, of.number), "user": map[string]any{"login": "example-author"}, "updated_at": at.UTC().Format(time.RFC3339),
			"head": map[string]any{"sha": of.head, "ref": of.branch, "repo": repository}, "base": map[string]any{"sha": strings.Repeat("b", 40), "ref": "main", "repo": repository}}
		want := "open"
		if action == "closed" {
			pull["state"], pull["merged"], pull["merge_commit_sha"], pull["merged_at"], want = "closed", true, retroMergeCommit, at.UTC().Format(time.RFC3339), "merged"
		}
		hook := map[string]any{"action": action, "number": of.number, "repository": repository, "pull_request": pull}
		if action == "synchronize" {
			hook["before"], hook["after"] = before, of.head
		}
		body, err := json.Marshal(hook)
		if err != nil {
			t.Fatal(err)
		}
		bound := func(from interface {
			QueryRow(context.Context, string, ...any) pgx.Row
		}) (string, bool) {
			row, holds := "no row", false
			err := from.QueryRow(context.Background(), `select concat_ws(' ', state, 'head', head_sha, 'ref', head_ref, 'event', event_at, 'ids', pull_repository_id, pull_request_id, 'issue', issue_key, 'complete', attribution_complete,
				'verified', verified_head_repository, verified_repository_head_sha),
				coalesce(state = $3 and head_sha = $4 and head_ref = $5 and pull_repository_id = $6 and pull_request_id = $7 and issue_key = $8 and attribution_complete and event_at = $9, false)
				from pull_request_heads where repo = $1 and number = $2`, liveRepo, of.number, want, of.head, of.branch, 7001, of.id, k.r.key, at.UTC().Truncate(time.Second)).Scan(&row, &holds)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				t.Fatal(err)
			}
			return row, holds
		}
		delivery := uuid.NewString()
		applied := func() (effects string) {
			if err := k.conn.QueryRow(context.Background(), `select coalesce(string_agg(effect, ' ' order by effect), 'none') from applied_deliveries where delivery_id = $1`, delivery).Scan(&effects); err != nil {
				t.Fatal(err)
			}
			return effects
		}
		earlier, already := bound(k.conn)
		unapplied := applied()
		if action == "opened" {
			k.plantedPull(at, of, bound)
		}
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write(body)
		request := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
		request.Header.Set("X-GitHub-Delivery", delivery)
		request.Header.Set("X-GitHub-Event", "pull_request")
		request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		response := httptest.NewRecorder()
		route.ServeHTTP(response, request)
		var row, effects string
		seen := k.beforeTheBoot(30*time.Second, func() bool {
			var holds bool
			row, holds = bound(k.conn)
			effects = applied()
			return holds && slices.Contains(strings.Fields(effects), headWritten)
		})
		k.note("SIGNED %s of #%d: the listener answers %d, Dispatch binds it %t: %s; before the event it was bound %t: %s; the delivery %s applied %s before it and %s after it", action, of.number, response.Code, seen, row, already, earlier, delivery, unapplied, effects)
		k.check("signed-"+action, response.Code == http.StatusOK && seen && !already && unapplied == "none", "#%d, listener %d, bound before the event %t and after it %t: %s; the delivery %s applied %s before it and %s after it", of.number, response.Code, already, seen, row, delivery, unapplied, effects)
	}
}

// headWritten is the effect that Dispatch claims for a delivery in the transaction that writes the pull request's head
// (deliveryEffect in internal/dispatch/delivery/head_events.go): this Dispatch has no GitHub App, so the event alone writes it.
const headWritten = "pull_request_event"

// plantedPull shows that the read-back of a signed opening refuses a record that has everything of it but GitHub's ids:
// it writes that record in a transaction, reads it with the same query, and rolls the transaction back.
func (k *retroRun) plantedPull(at time.Time, of signedPull, bound func(interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (string, bool)) {
	ctx := context.Background()
	tx, err := k.conn.Begin(ctx)
	if err != nil {
		k.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at) values ($1, $2, $3, $4, 'main', 'open', $5, $6)
		on conflict (repo, number) do update set head_sha = excluded.head_sha, head_ref = excluded.head_ref, state = excluded.state, issue_key = excluded.issue_key, event_at = excluded.event_at,
			pull_repository_id = null, pull_request_id = null`, liveRepo, of.number, of.head, of.branch, k.r.key, at.UTC().Truncate(time.Second)); err != nil {
		k.check("planted-state-and-head-are-refused", false, "the record could not be planted: %v", err)
		return
	}
	row, holds := bound(tx)
	same := strings.HasPrefix(row, "open head "+of.head+" ")
	k.check("planted-state-and-head-are-refused", same && !holds, "#%d: a record without GitHub's ids has the same state and head %t, and the read-back takes it %t: %s", of.number, same, holds, row)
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
