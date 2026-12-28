package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

func zzCommand(t *testing.T, url string, args ...string) (int, string, string) {
	t.Helper()
	command := exec.Command(os.Getenv(v1CompareHeadServerEnv), args...)
	command.Env = append(slices.DeleteFunc(os.Environ(), func(e string) bool { return strings.HasPrefix(e, "DATABASE_URL=") }), "DATABASE_URL="+url)
	if url == "" {
		command.Env = command.Env[:len(command.Env)-1]
	}
	var out, errOut bytes.Buffer
	command.Stdout, command.Stderr = &out, &errOut
	err := command.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("%v: %v", args, err)
	}
	return command.ProcessState.ExitCode(), out.String(), errOut.String()
}

func zzWithoutTriggers(t *testing.T, database *store.Store, statements ...string) int64 {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var rows int64
	for _, s := range append([]string{`set local session_replication_role = replica`}, statements...) {
		tag, err := tx.Exec(ctx, s)
		if err != nil {
			fmt.Printf("ZC THE DATABASE REFUSES %.90s: %v\n", s, err)
			return -1
		}
		rows += tag.RowsAffected()
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return rows
}

var (
	zzNamed    = regexp.MustCompile(`issue=([^ ]+)`)
	zzCounters = regexp.MustCompile(`(missing|differing|unexpected|fields_differing|issue_gone)=[0-9,]+`)
)

func zzSummary(out string) string {
	var parts []string
	for _, c := range zzCounters.FindAllString(out, -1) {
		if !strings.HasSuffix(c, "=0") {
			parts = append(parts, c)
		}
	}
	return strings.Join(parts, " ")
}

func TestZZCensusLies(t *testing.T) {
	rig := zzStart(t, issuelistseed.Sized(envInt("ZZ_ISSUES", 3000)))
	database, url := rig.database, rig.database.Pool.Config().ConnString()
	one := func(sql string) string {
		t.Helper()
		var v string
		if err := database.Pool.QueryRow(t.Context(), sql).Scan(&v); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return v
	}
	priority := one(`select priority_id from priority_members group by 1 order by count(*) desc limit 1`)
	paths := []string{"", "?order=rank", "?open=true", "?project=" + rig.corpus.LargestProject, "?advances=" + priority, "?advances=" + priority + "&open=true", "?advances=" + priority + "&order=rank",
		"?advances=" + priority + "&own=true", "?advances=any", "?advances=none", "?advances=any&own=true&limit=250", "?priority=0", "?priority=1", "?priority=2", "?priority=3", "?priority=none",
		"?advances=" + priority + "&limit=50&order=rank", "?priority=2&limit=50&order=rank", "?limit=50", "?advances=" + priority + "&closed_since=2026-01-01T00:00:00Z"}
	lists := func(p *dispatchProcess) []string {
		answers := make([]string, len(paths))
		for i, q := range paths {
			a := rig.pair.reader.read(t, p, v1CompareRead{name: q, path: "/api/v1/issues" + q})
			answers[i] = fmt.Sprintf("%d %v %s", a.status, a.cut, a.body)
		}
		return answers
	}
	changed := func(a, b []string) (names []string) {
		for i := range a {
			if a[i] != b[i] {
				names = append(names, fmt.Sprintf("%q(%.3s)", paths[i], a[i]))
			}
		}
		return names
	}
	whole := func() {
		execV1(t, database, "resolve every issue again", `select public.issue_resolved_recompute(array(select key from issues), false)`)
		execV1(t, database, "write every member again", `select public.priority_members_recompute(array(select key from issues), null, false)`)
		execV1(t, database, "delete the members of no issue", `delete from priority_members m where not exists (select from issues i where i.key = m.issue_key)`)
		zzWithoutTriggers(t, database, `delete from issue_resolved r where not exists (select from issues i where i.key = r.issue_key)`)
	}
	code, out, errOut := zzCommand(t, url, "census", "--issue-lists")
	fmt.Printf("ZC as seeded: exit %d %s\n%s%s", code, zzSummary(out), out, errOut)
	if code != 0 {
		t.Fatal("a database its triggers wrote is refused")
	}
	head, base := lists(rig.pair.head), lists(rig.pair.base)
	fmt.Printf("ZC as seeded, head beside base: %d of %d lists differ %v\n", len(changed(head, base)), len(paths), changed(head, base))

	tally := map[string]int{}
	try := func(name string, plant func() int64) {
		t.Helper()
		n := plant()
		if n < 0 {
			tally["refused by the database"]++
			return
		}
		if n == 0 {
			fmt.Printf("ZC PLANTED NOTHING %s\n", name)
			tally["planted nothing"]++
			return
		}
		code, out, errOut := zzCommand(t, url, "census", "--issue-lists")
		before := lists(rig.pair.head)
		rounds, last := 0, code
		var left string
		for ; last == 1 && rounds < 4; rounds++ {
			_, named, _ := zzCommand(t, url, "census", "--issue-lists")
			var keys []string
			for _, m := range zzNamed.FindAllStringSubmatch(named, -1) {
				keys = append(keys, m[1])
			}
			slices.Sort(keys)
			keys = slices.Compact(keys)
			execV1(t, database, "the guide's first statement", `select issue_resolved_recompute($1::text[], false)`, keys)
			execV1(t, database, "the guide's second statement", `select priority_members_recompute($1::text[], null, false)`, keys)
			execV1(t, database, "the guide's third statement", `delete from priority_members m where not exists (select from issues i where i.key = m.issue_key)`)
			last, left, _ = zzCommand(t, url, "census", "--issue-lists")
		}
		repaired := lists(rig.pair.head)
		whole()
		truth := lists(rig.pair.head)
		wrong := changed(before, truth)
		verdict := "found"
		switch {
		case code == 0 && len(wrong) > 0:
			verdict = "LIE"
			t.Errorf("%s: the census says ok, and %d lists are wrong: %v", name, len(wrong), wrong)
		case code == 0:
			verdict = "ok, no list wrong"
		case code != 1:
			verdict = fmt.Sprintf("exit %d", code)
			t.Errorf("%s: exit %d %s", name, code, errOut)
		case len(wrong) == 0:
			verdict = "found, no list wrong"
		}
		if last != 0 {
			verdict += "; THE GUIDE'S REPAIR DOES NOT END IT (" + zzSummary(left) + ")"
			t.Errorf("%s: still exit %d after %d rounds of the guide's repair: %s", name, last, rounds, zzSummary(left))
		} else if d := changed(repaired, truth); len(d) > 0 {
			verdict += "; LISTS WRONG AFTER THE GUIDE'S REPAIR"
			t.Errorf("%s: wrong after the guide's repair: %v", name, d)
		}
		tally[verdict]++
		fmt.Printf("ZC %-62s exit %d [%s] rounds %d, wrong lists %d %.160v: %s\n", name, code, zzSummary(out), rounds, len(wrong), wrong, verdict)
	}
	sql := func(statement string) func() int64 {
		return func() int64 { return zzWithoutTriggers(t, database, statement) }
	}
	x := one(`select i.key from issues i join issue_resolved r on r.issue_key = i.key where i.priority is not null and i.closed_at is null and i.repo is null
		and exists (select from issues c join issue_resolved cr on cr.issue_key = c.key where c.parent_key = i.key and cr.priority_source is not null)
		and exists (select from priority_members m where m.issue_key = i.key and m.priority_id = '` + priority + `') order by i.key limit 1`)
	y := one(`select c.key from issues c join issue_resolved r on r.issue_key = c.key where c.parent_key = '` + x + `' and r.priority_source is not null order by c.key limit 1`)
	parted := one(`select issue_key from issue_resolved where component_owner is not null and component_owner <> issue_key order by issue_key limit 1`)
	lone := one(`select i.key from issues i where not exists (select from priority_members m where m.issue_key = i.key and m.priority_id = '` + priority + `') and i.parent_key is not null order by i.key limit 1`)
	leaf := func() string {
		return one(`select i.key from issues i where not exists (select from issues c where c.parent_key = i.key) and not exists (select from artifacts a where a.issue_key = i.key) and exists (select from priority_members m where m.issue_key = i.key and m.priority_id = '` + priority + `') order by i.key desc limit 1`)
	}
	fmt.Printf("ZC x=%s y=%s parted=%s lone=%s priority=%s\n", x, y, parted, lone, priority)
	member := ` where priority_id = '` + priority + `' and issue_key = '` + y + `'`
	for _, f := range [][2]string{
		{"resolved: row deleted", `delete from issue_resolved where issue_key = '` + y + `'`},
		{"resolved: priority another", `update issue_resolved set priority = (coalesce(priority, 0) + 1) % 4 where issue_key = '` + y + `'`},
		{"resolved: priority null", `update issue_resolved set priority = null where issue_key = '` + y + `'`},
		{"resolved: source null", `update issue_resolved set priority_source = null where issue_key = '` + y + `'`},
		{"resolved: source another issue", `update issue_resolved set priority_source = '` + lone + `' where issue_key = '` + y + `'`},
		{"resolved: repo another", `update issue_resolved set repo = 'other/repo' where issue_key = '` + y + `'`},
		{"resolved: repo null where one is, or empty where none", `update issue_resolved set repo = case when repo is null then '' end where issue_key = '` + y + `'`},
		{"resolved: repo too deep", `update issue_resolved set repo_too_deep = true where issue_key = '` + y + `'`},
		{"resolved: component owner null", `update issue_resolved set component_owner = null where issue_key = '` + parted + `'`},
		{"resolved: component owner itself", `update issue_resolved set component_owner = issue_key where issue_key = '` + parted + `'`},
		{"resolved: a row of no issue, priority 2", `insert into issue_resolved (issue_key, repo_too_deep, priority) values ('P01-999999', false, 2)`},
		{"members: row deleted", `delete from priority_members` + member},
		{"members: own flipped", `update priority_members set own = not own` + member},
		{"members: inherited flipped", `update priority_members set inherited = not inherited` + member},
		{"members: neither own nor inherited", `update priority_members set own = false, inherited = false` + member},
		{"members: project another", `update priority_members set project_key = 'P02'` + member},
		{"members: project null", `update priority_members set project_key = null` + member},
		{"members: status another", `update priority_members set status = case status when 'done' then 'todo' else 'done' end` + member},
		{"members: status null", `update priority_members set status = null` + member},
		{"members: closed_at moved", `update priority_members set closed_at = case when closed_at is null then now() end` + member},
		{"members: claimed flipped", `update priority_members set claimed = not claimed` + member},
		{"members: last_seq", `update priority_members set last_seq = last_seq + 1` + member},
		{"members: last_event_at by a microsecond", `update priority_members set last_event_at = last_event_at + interval '1 microsecond'` + member},
		{"members: last_event_at_seq", `update priority_members set last_event_at_seq = last_event_at_seq + 1` + member},
		{"members: rank", `update priority_members set rank = rank || 'zz'` + member},
		{"members: rank null", `update priority_members set rank = null` + member},
		{"members: created_at by a microsecond", `update priority_members set created_at = created_at + interval '1 microsecond'` + member},
		{"members: a member that advances nothing", `insert into priority_members select (jsonb_populate_record(m, jsonb_build_object('issue_key', i.key, 'project_key', i.project_key, 'status', i.status, 'closed_at', i.closed_at, 'claimed', i.claimed_by is not null, 'last_seq', i.last_seq, 'last_event_at', i.last_event_at, 'last_event_at_seq', i.last_event_at_seq, 'rank', i.rank, 'created_at', i.created_at))).* from priority_members m, issues i where i.key = '` + lone + `' and m.priority_id = '` + priority + `' and m.issue_key = '` + y + `'`},
		{"members: a row of no issue", `insert into priority_members select (jsonb_populate_record(m, jsonb_build_object('issue_key', 'P01-999999'))).* from priority_members m` + member},
		{"members: a row of no priority", `insert into priority_members select (jsonb_populate_record(m, jsonb_build_object('priority_id', 'zz-none'))).* from priority_members m` + member},
		{"both: every row of the largest project deleted", `delete from issue_resolved where issue_key like '` + rig.corpus.LargestProject + `-%'`},
		{"issue: parent taken away", `update issues set parent_key = null where key = '` + y + `'`},
		{"issue: parent another", `update issues set parent_key = '` + x + `' where key = '` + lone + `'`},
		{"issue: priority of a parent", `update issues set priority = (priority + 1) % 4 where key = '` + x + `'`},
		{"issue: priority of a parent null", `update issues set priority = null where key = '` + x + `'`},
		{"issue: repo of a parent", `update issues set repo = 'zz/repo' where key = '` + x + `'`},
		{"issue: status", `update issues set status = 'testing' where key = '` + y + `'`},
		{"issue: closed", `update issues set status = 'done', closed_at = now() where key = '` + x + `'`},
		{"issue: claimed", `update issues set claimed_by = '{"kind":"user","id":"person-0"}', claimed_at = now() where key = '` + y + `'`},
		{"issue: last_seq", `update issues set last_seq = last_seq + 1 where key = '` + y + `'`},
		{"issue: last_event_at", `update issues set last_event_at = last_event_at + interval '1 day' where key = '` + y + `'`},
		{"issue: rank", `update issues set rank = rank || 'zz' where key = '` + y + `'`},
		{"issue: created_at", `update issues set created_at = created_at - interval '1 day' where key = '` + y + `'`},
		{"issue: written without its rows", `insert into issues (key, project_key, number, title, created_by, rank, parent_key) values ('` + rig.corpus.LargestProject + `-888888', '` + rig.corpus.LargestProject + `', 888888, 'no rows', '{"kind":"user","id":"person-0"}', 'zzz', '` + x + `')`},
		{"advances: stated without its members", `insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values ('issue', '` + lone + `', 'advances', 'priority', '` + priority + `', now(), '{"kind":"user","id":"person-0"}', 0)`},
		{"advances: retracted without its members", `insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values ('issue', '` + lone + `', 'advances', 'priority', '` + priority + `', now(), '{"kind":"user","id":"person-0"}', 0, false)`},
		{"priority: gone from the live ones", `update priority_nodes set state = 'retired' where id = '` + priority + `'`},
		{"priority: live again", `update priority_nodes set state = 'live' where id = '` + priority + `'`},
		{"components: a parent's taken away", `delete from issue_components where issue_key = (select component_owner from issue_resolved where issue_key = '` + parted + `')`},
	} {
		try(f[0], sql(f[1]))
	}
	gone := leaf()
	try("issue: deleted, both rows left ("+gone+")", sql(`delete from issues where key = '`+gone+`'`))
	try("45 rows of each table wrong", func() int64 {
		return zzWithoutTriggers(t, database, `update issue_resolved set priority = (coalesce(priority, 0) + 1) % 4 where issue_key in (select issue_key from issue_resolved order by md5(issue_key) limit 45)`,
			`update priority_members set status = case status when 'done' then 'todo' else 'done' end where (priority_id, issue_key) in (select priority_id, issue_key from priority_members order by md5(issue_key) limit 45)`)
	})

	r := rand.New(rand.NewSource(7548))
	cells := [][2]string{{"issue_resolved", "repo"}, {"issue_resolved", "repo_too_deep"}, {"issue_resolved", "priority"}, {"issue_resolved", "priority_source"}, {"issue_resolved", "component_owner"},
		{"priority_members", "own"}, {"priority_members", "inherited"}, {"priority_members", "project_key"}, {"priority_members", "status"}, {"priority_members", "closed_at"}, {"priority_members", "claimed"},
		{"priority_members", "last_seq"}, {"priority_members", "last_event_at"}, {"priority_members", "last_event_at_seq"}, {"priority_members", "rank"}, {"priority_members", "created_at"},
		{"issues", "parent_key"}, {"issues", "priority"}, {"issues", "repo"}, {"issues", "status"}, {"issues", "claimed_by"}, {"issues", "last_event_at"}, {"issues", "closed_at"}}
	for i := range envInt("ZZ_RANDOM", 120) {
		c := cells[r.Intn(len(cells))]
		table, column := c[0], c[1]
		from, to := r.Int63(), r.Int63()
		pick := func(seed int64, more string) string {
			return fmt.Sprintf(`(select ctid from %s %s order by md5(ctid::text || '%d') limit 1)`, table, more, seed)
		}
		try(fmt.Sprintf("random %d: %s.%s takes another row's", i, table, column), func() int64 {
			return zzWithoutTriggers(t, database, fmt.Sprintf(`update %[1]s t set %[2]s = s.%[2]s from %[1]s s where s.ctid = %[4]s and t.ctid = %[3]s and t.%[2]s is distinct from s.%[2]s`, table, column,
				pick(from, ""), pick(to, fmt.Sprintf(`where %[1]s is distinct from (select %[1]s from %[2]s where ctid = %[3]s)`, column, table, pick(from, "")))))
		})
	}
	for k, n := range tally {
		fmt.Printf("ZC TALLY %s: %d\n", k, n)
	}
}

func TestZZCensusShapesAndWriters(t *testing.T) {
	rig := zzStart(t, issuelistseed.Sized(envInt("ZZ_ISSUES", 3000)))
	database, url := rig.database, rig.database.Pool.Config().ConnString()
	execV1(t, database, "project", `insert into projects (key, name, default_assignee) values ('DEEP', 'Deep', 'person-0')`)
	execV1(t, database, "project", `insert into projects (key, name, default_assignee) values ('RING', 'Ring', 'person-0')`)
	execV1(t, database, "a chain of 40", `insert into issues (key, project_key, number, title, created_by, rank, parent_key, priority, repo)
		select 'DEEP-' || n, 'DEEP', n, 'link', '{"kind":"user","id":"person-0"}', 'd' || lpad(n::text, 4, '0'), case when n > 1 then 'DEEP-' || (n - 1) end, case when n = 1 then 1 end, case when n = 1 then 'deep/repo' end from generate_series(1, 40) n order by n`)
	execV1(t, database, "its top's part", `insert into issue_components (issue_key, mode) values ('DEEP-1', 'explicit')`)
	writeV1Priority(t, database, "zz-deep", "DEEP-1", "DEEP-20")
	execV1(t, database, "three alone", `insert into issues (key, project_key, number, title, created_by, rank, priority) select 'RING-' || n, 'RING', n, 'ring', '{"kind":"user","id":"person-0"}', 'r' || n, case when n = 2 then 3 end from generate_series(1, 4) n`)
	writeV1Priority(t, database, "zz-ring", "RING-1")
	for _, s := range [][2]string{{"a ring of three", `update issues set parent_key = 'RING-' || (number % 3 + 1) where project_key = 'RING' and number <= 3`}, {"its own parent", `update issues set parent_key = key where key = 'RING-4'`}} {
		if _, err := database.Pool.Exec(t.Context(), s[1]); err != nil {
			fmt.Printf("ZC the database refuses %s: %.150v\n", s[0], err)
		}
	}
	code, out, _ := zzCommand(t, url, "census", "--issue-lists")
	fmt.Printf("ZC chain of 40 and rings: exit %d [%s]\n", code, zzSummary(out))
	if code != 0 {
		t.Errorf("a false alarm: %s", out)
	}
	execV1(t, database, "the ring opens", `update issues set parent_key = null where project_key = 'RING'`)

	var stop atomic.Bool
	var writes, failed atomic.Int64
	var slowest [2]atomic.Int64
	var census atomic.Int32
	var group sync.WaitGroup
	for w := range 8 {
		group.Go(func() {
			r := rand.New(rand.NewSource(int64(w)))
			for !stop.Load() {
				k, p := rig.keys[r.Intn(len(rig.keys))], rig.keys[r.Intn(len(rig.keys))]
				s := []string{
					`update issues set priority = ` + []string{"0", "1", "2", "3", "null"}[r.Intn(5)] + ` where key = '` + k + `'`,
					`update issues set parent_key = '` + p + `' where key = '` + k + `' and number > (select number from issues where key = '` + p + `')`,
					`update issues set parent_key = null where key = '` + k + `'`,
					`update issues set status = '` + []string{"todo", "in_progress", "testing"}[r.Intn(3)] + `', last_seq = last_seq + 1, last_event_at = now() where key = '` + k + `' and closed_at is null`,
					`update issues set repo = 'r/` + fmt.Sprint(r.Intn(9)) + `' where key = '` + k + `'`,
					`insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values ('issue', '` + k + `', 'advances', 'priority', '` + rig.corpus.Priorities[r.Intn(len(rig.corpus.Priorities))].ID + `', now(), '{"kind":"user","id":"person-0"}', 0, ` + []string{"true", "false"}[r.Intn(2)] + `)`,
				}[r.Intn(6)]
				start := time.Now()
				if _, err := database.Pool.Exec(context.Background(), s); err != nil {
					failed.Add(1)
				}
				took := time.Since(start).Milliseconds()
				if at := &slowest[census.Load()]; took > at.Load() {
					at.Store(took)
				}
				writes.Add(1)
			}
		})
	}
	time.Sleep(10 * time.Second)
	exits := map[int]int{}
	census.Store(1)
	for end := time.Now().Add(60 * time.Second); time.Now().Before(end); {
		code, out, errOut := zzCommand(t, url, "census", "--issue-lists")
		exits[code]++
		if code != 0 && exits[code] < 3 {
			fmt.Printf("ZC beside writers: exit %d %.600s%s\n", code, out, errOut)
		}
	}
	stop.Store(true)
	group.Wait()
	fmt.Printf("ZC beside 8 writers: exits %v, %d writes, %d refused, slowest write %d ms without the census and %d ms beside it\n", exits, writes.Load(), failed.Load(), slowest[0].Load(), slowest[1].Load())
	if len(exits) != 1 || exits[0] == 0 {
		t.Error("the census is not 0 beside writers")
	}
}

func TestZZCensusCommand(t *testing.T) {
	rig := zzStart(t, issuelistseed.Sized(1200))
	database, url := rig.database, rig.database.Pool.Config().ConnString()
	show := func(name string, want int, url string, args ...string) {
		t.Helper()
		start := time.Now()
		code, out, errOut := zzCommand(t, url, args...)
		fmt.Printf("ZC command, %s: exit %d (want %d) in %d ms, out %d bytes %q, err %.330q\n", name, code, want, time.Since(start).Milliseconds(), len(out), out[:min(len(out), 160)], errOut)
		if code != want {
			t.Errorf("%s: exit %d, want %d", name, code, want)
		}
		if strings.Contains(out+errOut, "sekret") {
			t.Errorf("%s: the password is printed", name)
		}
	}
	show("clean", 0, url, "census", "--issue-lists")
	show("no DATABASE_URL", 2, "", "census", "--issue-lists")
	show("a URL that does not parse", 2, "postgres://u:sekret@h:port/x", "census", "--issue-lists")
	show("nobody listens", 2, "postgres://u:sekret@127.0.0.1:1/x?connect_timeout=3", "census", "--issue-lists")
	show("switched off", 2, url, "census", "--issue-lists=false")
	show("an argument more", 2, url, "census", "--issue-lists", "now")
	show("both censuses", 2, url, "census", "--store", "--issue-lists")
	show("verbose", 2, url, "census", "--issue-lists", "--verbose")
	show("no flag", 2, url, "census")
	if _, err := database.Pool.Exec(t.Context(), `do $$ begin create role zz_reader login; exception when duplicate_object then null; end $$`); err != nil {
		fmt.Printf("ZC no role: %v\n", err)
	} else {
		execV1(t, database, "grant", `grant select on all tables in schema public to zz_reader`)
		as := strings.Replace(url, "?", "?options=-c%20role%3Dzz_reader&", 1)
		if as == url {
			as += "?options=-c%20role%3Dzz_reader"
		}
		show("a role that may only read", 0, as, "census", "--issue-lists")
		execV1(t, database, "revoke", `revoke select on priority_members from zz_reader`)
		show("a role that may not read priority_members", 2, as, "census", "--issue-lists")
		execV1(t, database, "revoke", `revoke select on all tables in schema public from zz_reader`)
	}
	execV1(t, database, "a wrong row", `update priority_members set status = 'zz' where ctid = (select ctid from priority_members limit 1)`)
	show("a wrong row in the second table alone", 1, url, "census", "--issue-lists")
	execV1(t, database, "no table", `alter table priority_members rename to priority_members_away`)
	show("the second table gone", 2, url, "census", "--issue-lists")
	execV1(t, database, "the table", `alter table priority_members_away rename to priority_members`)
	execV1(t, database, "empty", `truncate priority_members`)
	show("the second table empty", 1, url, "census", "--issue-lists")
	execV1(t, database, "empty", `truncate issue_resolved`)
	show("both empty", 1, url, "census", "--issue-lists")
}

func TestZZCensusTime(t *testing.T) {
	for _, profile := range []issuelistseed.Profile{issuelistseed.Sized(30000), issuelistseed.Tenfold} {
		database, _ := seedV1Lists(t, profile)
		execV1(t, database, "analyze", `analyze`)
		url := database.Pool.Config().ConnString()
		temp := func() (n int64) {
			time.Sleep(1500 * time.Millisecond)
			_ = database.Pool.QueryRow(t.Context(), `select temp_bytes from pg_stat_database where datname = current_database()`).Scan(&n)
			return n
		}
		for range 3 {
			before, start := temp(), time.Now()
			code, _, errOut := zzCommand(t, url, "census", "--issue-lists")
			took := time.Since(start)
			fmt.Printf("ZC %s: exit %d in %d ms, %d MB of temporary files %s\n", profile, code, took.Milliseconds(), (temp()-before)>>20, errOut)
		}
		for _, s := range [][2]string{{"issue_resolved", `select issue_resolved_recompute(array(select key from issues), false)`}, {"priority_members", `select priority_members_recompute(array(select key from issues), null, false)`}} {
			start := time.Now()
			_, err := database.Pool.Exec(t.Context(), s[1])
			fmt.Printf("ZC %s: every row of %s written again by the guide's function in %d ms: %v\n", profile, s[0], time.Since(start).Milliseconds(), err)
		}
		execV1(t, database, "a wrong cell in each row", `update issue_resolved set priority = (coalesce(priority, 0) + 1) % 4`)
		execV1(t, database, "a wrong cell in each row", `update priority_members set status = 'zz'`)
		start := time.Now()
		code, out, _ := zzCommand(t, url, "census", "--issue-lists")
		fmt.Printf("ZC %s, every row wrong: exit %d in %d ms [%s], %d lines\n", profile, code, time.Since(start).Milliseconds(), zzSummary(out), strings.Count(out, "\n"))
	}
}
