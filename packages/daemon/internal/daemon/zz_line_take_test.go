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
	root    *rootTake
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
	{"m1a", "mergeowner", "control of the rig on main: as m1, and the implementer's agents, and so Dispatch's own retro, run by command", "command"},
	{"m1r", "mergeowner", "control of the rig on main: as m1, and the daemon restarts before the start of Dispatch's own retro", "heldstart"},
	{"m7r", "retroopen", "as m7, and the daemon restarts between the import and the start of the old retro", "heldstart"},
	{"m7a", "retroopen", "as m7, and the implementer's agents, and so the retro's, run by command", "command"},
	{"ml", "retrolive", "as m1, and the old agent is still in the retro's turn, which it reports after the move", ""},
	{"mle", "retrolive", "as ml, and the old agent reports within seconds of the boot", "early"},
	{"mla", "retrolive", "as ml, and the implementer's new agents run by command", "command"},
	{"mg", "retromerged", "the old retro is open, and the merge after it was delivered before the move", ""},
	{"mq", "retroqueued", "as m7, and the retro's text waits behind a turn of its agent's own", ""},
	{"ms", "retrostopped", "the owner stopped the task while its retro was open", ""},
	{"mn", "retronosource", "control: as m7, and the work that the retro serves has no record anywhere", ""},
	{"n1", "ownnamestep", "control: a plan's own role is only named retro, and its step is open", ""},
	{"n2", "ownnameboth", "control: a plan's own role that is only named retro has passed, and the real retro is open", ""},
	{"e1", "sealedopen", "as m7, and the release without the repair sealed the import and could not start the retro", ""},
	{"e2", "sealedlive", "as ml, and the release without the repair sealed the import while the old agent was in its retro's turn", ""},
	{"e3", "sealeddone", "as m1, and the release without the repair sealed the import of the finished retro", ""},
	{"z1", "retroopen", "this release seals the import of m7, and the row leaves the store sealedopen", "seal:sealedopen"},
	{"z2", "retrolive", "this release seals the import of ml, and the row leaves the store sealedlive", "seal:sealedlive"},
	{"z3", "mergeowner", "this release seals the import of m1, and the row leaves the store sealeddone", "seal:sealeddone"},
	{"g2", "reopened", "the retro of generation 1 is done, the issue was closed and a person reopened it; generation 2 plans", ""},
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
	{"w3", "signedwaits", "the owner signed the only task off at a commit that its tester and its reviewer have not read, and it waits for a later check", ""},
	{"w4", "inputreturned", "the tester of the last task failed the first of its two inputs, which works again while the last task waits", ""},
	{"t1", "twotasks", "a plan of two tasks: the first passed its steps, the second works", ""},
	{"c1", "atstep", "control: the implementer passed, the tester's run is open", ""},
	{"k1", "atstep", "as c1, and the old outbox holds one job of each of the three kinds that the new daemon does not know", "oldkinds"},
	{"c2", "returned", "control: the tester failed the work, the implementer's second run is open", ""},
	{"c3", "stopped", "the owner stopped the only task at the tester's step", ""},
	{"q1", "rootwaits", "A1: the root waits for its child at work and has no step of its own begun; straight stop and start", ""},
	{"q2", "rootwaitspaused", "A2: as q1, and the project was paused before the stop and is resumed after the start", ""},
	{"q3", "rootplanned", "B1: the root's planner passed, as the real tool reports, and the root waits for its child at work; straight", ""},
	{"q4", "rootplannedpaused", "B2: as q3, and the project was paused before the stop and is resumed after the start", ""},
	{"q5", "rootplanstopped", "B1, second variant: the wait stopped the root's planner in its turn; straight", ""},
	{"q6", "rootplannednohead", "as q3, and the planner's report had no head, so it went with no commit", ""},
	{"q7", "rootwaits", "as q1, and a person puts the label legion on the child in Dispatch after the old daemon stopped and before the new one boots", "labelchild"},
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
	k := &lineTake{retroRun: &retroRun{live: true, refused: map[string]string{}, keys: map[string]string{}, roles: map[string]string{}, takeRun: &takeRun{t: t, id: id,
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
	if k.stands == "verify" {
		k.checker = claim.RoleTester
	}
	merges := slices.Contains([]string{"merge", "mergerwaits", "retroopen", "accepting", "retaken", "retrolive", "retroqueued", "ownnamestep", "ownnameboth"}, k.stands)
	k.mute = !merges && k.stands != "verify" && k.stands != "retromerged"
	k.movesRetros(restart)
	if k.stands == "linger" {
		k.linger = 2 * time.Hour
	}
	k.every = k.speak
	if rootStands(k.stands) {
		k.rootPrepare()
	}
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
		if rootStands(k.stands) {
			if restart == "labelchild" {
				status, body := k.r.dispatchRequest(http.MethodPatch, "/api/v1/issues/"+k.r.key, map[string]any{"labels": []string{"legion"}}, "X-Dispatch-User", "step-records")
				k.note("ROOT LABEL a person puts the label legion on the child %s before the boot: %d %.300s", k.r.key, status, body)
				if status != http.StatusOK {
					t.Fatalf("the label on %s = %d %s", k.r.key, status, body)
				}
			}
			k.rootFacts("before the boot")
			return
		}
		if slices.Contains([]string{"twotasks", "stoppedbeside", "returnwaits", "passedwaits", "inputreturned", "linger"}, k.stands) || restart == "unknownpull" {
			return
		}
		deliver = k.signedPulls()
		deliver("opened", made)
		if len(k.facts.Heads) > 1 {
			deliver("synchronize", made.Add(time.Second))
		}
		if k.stands == "verify" || k.stands == "reopened" || k.stands == "retromerged" {
			k.r.github.merged(k.r.number)
			deliver("closed", time.Now().UTC())
		}
	}
	k.note("SCENARIO %s", name)
	holdFirst := k.before
	var release func()
	k.before = func() {
		holdFirst()
		if restart == "heldstart" {
			k.startsHeld, release = true, k.r.holdSpawns()
		}
	}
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
	k.resultsFromRecords()
	k.carried("just after the import")
	k.retroRows("just after the import")
	k.sealedPayload()
	if as, sealing := strings.CutPrefix(restart, "seal:"); sealing {
		k.seals(as)
		return
	}
	if release != nil {
		k.restartsBeforeTheStart(release)
	}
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
			again := slices.ContainsFunc(k.prompts, func(p takePrompt) bool { return p.attempt != "" && k.roles[p.attempt] == "tester" })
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
	case k.stands == "retromerged":
		k.watch(75*time.Second, never)
		k.show("75 seconds after the import")
		k.carried("75 seconds after the import")
		k.closes(k.since(), "the import")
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
			return slices.ContainsFunc(k.prompts, func(p takePrompt) bool { return p.attempt != "" && k.roles[p.attempt] == "tester" })
		})
		k.check("todo-goes-on-at-the-tester", tested, "a prompt to a tester within 90 s of the move to todo: %t; launches %s", tested, k.launchesFrom(0))
		k.watch(20*time.Second, never)
		k.show("after the move to todo")
		k.carried("after the move to todo")
	case rootStands(k.stands):
		k.rootWaits()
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
	if k.stands == "stopped" || k.stands == "stoppedbeside" || k.stands == "retrostopped" {
		k.check("the-stopped-task-starts-nothing", len(k.stopped) == 0, "%q", k.stopped)
	}
	k.retroRows("at the end")
	k.judgeMoved()
	k.check("no-finished-step-starts-again", len(k.again) == 0, "%q", k.again)
	k.check("never-two-active-mergers", k.mergers < 2, "the most mergers without a report and with a launch at one time: %d", k.mergers)
	k.finish()
}

func never() bool { return false }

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
	k.note("CLOSE of %s: %t, %s after %s; %s", k.r.key, closed, tenths(k.since()-from), after, k.closed())
	k.show("after the close or the wait for it")
	if !closed {
		k.asked = k.ask("where it stayed open")
	}
	launched := len(k.launches)
	k.restart("after the close or the wait for it")
	k.watch(75*time.Second, never)
	k.watch(290*time.Second-k.since(), never)
	k.show("at the end of the watch")
	owed := `select kind from outbox where $1 <> ''`
	if k.closed() == "" {
		owed += ` and kind <> 'goal_check_due'`
	}
	k.check("quiet-at-the-end", len(textRows(k.t, k.r.st.Pool(), owed, k.r.key)) == 0 && len(k.turns) == 0, "%s since the first boot: outbox %q, open turns %d", tenths(k.since()),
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

func (k *lineTake) judge(p takePrompt) {
	if p.attempt == "" {
		return
	}
	if k.keys[p.attempt] == "" {
		k.view()
	}
	key, role := k.keys[p.attempt], k.roles[p.attempt]
	said := fmt.Sprintf("%s of %s in %s at +%s", role, key, p.session, tenths(p.at))
	if role == "merger" {
		k.merging = append(k.merging, said)
	}
	for i, run := range k.runs {
		if k.keys[run.ID] != key {
			continue
		}
		if k.stands == "stopped" || k.stands == "retrostopped" || k.stands == "stoppedbeside" && run.Task == "a" {
			k.stopped = append(k.stopped, said)
			return
		}
		if run.Run == "ended" && run.Result == "passed" && run.Forgotten == "" && !k.overtaken(i) {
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
	t, head := k.t, stepRecordsHead
	publisher, err := envoybustest.Connect([]string{k.bus}, envoybustest.WithName("listener-publisher"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(publisher.Close)
	const secret = "signed-merge-webhook-test"
	route := webhooktest.GitHubHandler(secret, "@legion", "", publisher, nil)
	return func(action string, at time.Time) {
		owner, name, _ := strings.Cut(liveRepo, "/")
		if action != "opened" {
			head = k.head()
		}
		repository := map[string]any{"id": 7001, "full_name": liveRepo, "name": name, "owner": map[string]any{"login": owner}, "default_branch": "main"}
		pull := map[string]any{"id": 7001000, "number": k.r.number, "state": "open", "title": "Add widget support", "body": "Dispatch: " + k.r.key,
			"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, k.r.number), "user": map[string]any{"login": "example-author"}, "updated_at": at.UTC().Format(time.RFC3339),
			"head": map[string]any{"sha": head, "ref": claim.IssueBranch(k.r.key), "repo": repository}, "base": map[string]any{"sha": strings.Repeat("b", 40), "ref": "main", "repo": repository}}
		want := "open"
		if action == "closed" {
			pull["state"], pull["merged"], pull["merge_commit_sha"], pull["merged_at"], want = "closed", true, retroMergeCommit, at.UTC().Format(time.RFC3339), "merged"
		}
		hook := map[string]any{"action": action, "number": k.r.number, "repository": repository, "pull_request": pull}
		if action == "synchronize" {
			hook["before"], hook["after"] = k.facts.Heads[0], head
		}
		body, err := json.Marshal(hook)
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
			var state, stored string
			err := k.conn.QueryRow(context.Background(), `select state, head_sha, concat_ws(' ', state, 'head', head_sha, 'ref', head_ref, 'event', event_at, 'ids', pull_repository_id, pull_request_id, 'issue', issue_key, 'complete', attribution_complete,
				'verified', verified_head_repository, verified_repository_head_sha) from pull_request_heads where repo = $1 and number = $2`, liveRepo, k.r.number).Scan(&state, &stored, &row)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				t.Fatal(err)
			}
			return state == want && stored == head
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
