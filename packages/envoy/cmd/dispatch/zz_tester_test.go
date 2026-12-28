package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

func envInt(name string, or int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return or
}

var zzNastyLabels = []string{`a,b`, `"quoted"`, `{brace}`, `back\slash`, `NULL`, `null`, `ÄÖÜ`, `İstanbul`, `straße`, `ſharp`, `K`, `two words`, `tab	in`, `Ω mega`, `'single'`, `(paren)`, `e::text`, `%like_`, "nb\u00a0sp", `😀`}

var zzPresent = regexp.MustCompile(`present time, [0-9T:.Z-]+`)

type zzRig struct {
	database *store.Store
	corpus   issuelistseed.Corpus
	roster   *v1Roster
	pair     *v1Pair
	fixture  v1Fixture
	keys     []string
	labels   []string
	parents  []string
}

func zzStart(t *testing.T, profile issuelistseed.Profile) *zzRig {
	ctx := context.Background()
	base := os.Getenv(v1CompareBaseServerEnv)
	if base == "" {
		t.Skip("no base")
	}
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, profile)
	if err != nil {
		t.Fatal(err)
	}
	fillV1IssueFields(t, database)
	writeV1RosterNeeds(t, database, corpus.PinnedBy)
	for i, label := range zzNastyLabels {
		execV1(t, database, "label", `update issues set labels = array_append(labels, $1) where number % 37 = $2 and cardinality(labels) < 18`, label, i)
	}
	execV1(t, database, "analyze", `analyze`)
	rig := &zzRig{database: database, corpus: corpus, fixture: readV1Fixture(t, database, corpus)}
	rig.roster = startV1Roster(t, rig.fixture.sessionRoutes)
	rig.pair = startV1ListPair(t, database.Pool.Config().ConnString(), base, rig.roster, corpus.PinnedBy)
	rows, err := database.Pool.Query(ctx, `select key from issues order by md5(key) limit 3000`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var k string
		_ = rows.Scan(&k)
		rig.keys = append(rig.keys, k)
	}
	rows, err = database.Pool.Query(ctx, `select distinct parent_key from issues where parent_key is not null limit 500`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var k string
		_ = rows.Scan(&k)
		rig.parents = append(rig.parents, k)
	}
	rig.labels = append(slices.Clone(rig.fixture.labels), zzNastyLabels...)
	return rig
}

func (rig *zzRig) query(r *rand.Rand) string {
	q := []string{}
	add := func(k, v string) { q = append(q, k+"="+url.QueryEscape(v)) }
	pick := func(p float64) bool { return r.Float64() < p }
	of := func(v ...string) string { return v[r.Intn(len(v))] }
	if pick(.45) {
		p := rig.corpus.Projects[r.Intn(len(rig.corpus.Projects))].Key
		add("project", of(p, p, rig.corpus.LargestProject, rig.corpus.LargestProject, " "+p+" ", strings.ToLower(p), "", "NEEDROUTE", "NEEDCLAIM", "NEEDNONE"))
	}
	for pick(.3) {
		add("status", of("triage", "icebox", "backlog", "todo", "in_progress", "testing", "needs_review", "retro", "done", "", "TODO", "nope"))
	}
	if pick(.15) {
		add("parent", of(rig.parents[r.Intn(len(rig.parents))], rig.parents[r.Intn(len(rig.parents))], rig.corpus.ParentOf20, rig.corpus.Subtree869, "NOPE-1", "x' or 1=1"))
	}
	for pick(.25) {
		l := rig.labels[r.Intn(len(rig.labels))]
		add("label", of(l, strings.ToUpper(l), strings.ToLower(l), " "+l+" "))
	}
	for pick(.3) {
		add("priority", of("0", "1", "2", "3", "none", "0", "1", "2", "3", "none", "0", "1", "2", "3", "none", "4", "-1", ""))
		if pick(.7) {
			break
		}
	}
	for pick(.35) {
		add("advances", of(rig.corpus.Priorities[r.Intn(len(rig.corpus.Priorities))].ID, rig.corpus.Priorities[0].ID, "none", "any", "00000000-0000-4000-8000-000000000000"))
		if pick(.7) {
			break
		}
	}
	if pick(.25) {
		add("own", of("true", "true", "false", "1"))
	}
	if pick(.3) {
		add("open", of("true", "true", "false", "1", "TRUE"))
	}
	if pick(.12) {
		add("moved", of("true", "false"))
	}
	if pick(.1) {
		add("pinned", of("true", "false"))
	}
	if pick(.15) {
		add("route_status", of("live", "holder_unresponsive", "no_holder", "unknown", "live", "holder_unresponsive", "no_holder", "unknown", "live", "holder_unresponsive", "no_holder", "unknown", "nope"))
	}
	moment := func() string {
		return v1Moment(issuelistseed.Epoch.Add(time.Duration(r.Int63n(int64(360 * 24 * time.Hour)))))
	}
	if pick(.1) {
		add("updated_since", of(moment(), moment(), moment(), moment(), moment(), moment(), "yesterday"))
	}
	if pick(.12) {
		add("closed_since", moment())
	}
	if pick(.12) {
		add("closed_before", moment())
	}
	if pick(.4) {
		add("order", of("rank", "rank", "rank", "rank", "rank", "rank", "status", "status", " rank ", "nope"))
	}
	if pick(.45) {
		add("limit", of("1", "2", "7", "50", "99", "249", "250", "1", "2", "7", "50", "99", "249", "250", "7", "50", "250", "251", "0", "-1", "x", ""))
	}
	if pick(.35) {
		add("offset", of("0", "1", "49", "50", "250", "700", "3999", "4000", "17000", "99999", "0", "1", "49", "50", "250", "2", "3", "-1", "x"))
	}
	if pick(.02) {
		add("unknown_key", "1")
	}
	if pick(.08) {
		add("as_of", of(v1CompareCut, v1CompareCut, v1CompareCut, v1CompareCut, moment(), "never"))
	}
	return strings.Join(q, "&")
}

func (rig *zzRig) one(t *testing.T, r *rand.Rand, query string, tally map[string]int, bad *[]string) {
	t.Helper()
	path := "/api/v1/issues"
	if query != "" {
		path += "?" + query
	}
	read := v1CompareRead{name: path, path: path, trees: r.Intn(3) == 0, gzip: r.Intn(3) == 0}
	switch r.Intn(4) {
	case 0:
		read.login = "person-1"
	case 1:
		read.login = "person-10"
	}
	c := rig.pair.compare(t, read, nil)
	tally["all"]++
	tally[fmt.Sprintf("status %d", c.base.status)]++
	if c.base.status == 200 {
		if bytes.Contains(c.base.body, []byte(`"key"`)) {
			tally["non-empty 200"]++
		}
		if !strings.Contains(query, "limit") && !strings.Contains(query, "offset") {
			tally["unpaged 200"]++
		}
	}
	c.head.body, c.base.body = zzPresent.ReplaceAll(c.head.body, []byte("present time")), zzPresent.ReplaceAll(c.base.body, []byte("present time"))
	if d := c.difference(); d != "" {
		*bad = append(*bad, d+" as "+read.login)
	}
}

func zzReport(t *testing.T, what string, tally map[string]int, bad []string) {
	t.Helper()
	encoded, _ := json.Marshal(tally)
	fmt.Printf("ZZ %s: %s; %d differ\n", what, encoded, len(bad))
	for i, b := range bad {
		if i == 15 {
			break
		}
		fmt.Printf("ZZ %s DIFF %.900s\n", what, b)
	}
	if len(bad) > 0 {
		t.Errorf("%s: %d differ", what, len(bad))
	}
}

func TestZZTesterFuzz(t *testing.T) {
	rig := zzStart(t, issuelistseed.Production)
	seed := int64(envInt("ZZ_SEED", 7548))
	r := rand.New(rand.NewSource(seed))
	tally, bad := map[string]int{}, []string{}
	for range envInt("ZZ_N", 600) {
		rig.one(t, r, rig.query(r), tally, &bad)
	}
	zzReport(t, "random filters", tally, bad)

	private := "P02"
	_ = rig.database.Pool.QueryRow(context.Background(), `select above.project_key from issues i join issues above on above.key = i.parent_key
			where above.project_key not in (i.project_key, $1) group by 1 order by count(*) desc, 1 limit 1`, rig.corpus.LargestProject).Scan(&private)
	execV1(t, rig.database, "private", `update projects set visibility = 'private' where key = $1`, private)
	time.Sleep(3 * time.Second)
	tally, bad = map[string]int{}, []string{}
	for range envInt("ZZ_N", 600) / 2 {
		rig.one(t, r, rig.query(r), tally, &bad)
	}
	zzReport(t, "random filters with "+private+" private", tally, bad)

	// HEAD
	for _, q := range []string{"", "?advances=" + rig.corpus.Priorities[0].ID, "?limit=5", "?route_status=live"} {
		var got []string
		for _, p := range []*dispatchProcess{rig.pair.head, rig.pair.base} {
			a, err := p.trySend(http.MethodHead, "/api/v1/issues"+q, "", asUser("person-0"))
			got = append(got, fmt.Sprintf("%d len %q type %q err %v", a.status, a.header.Get("Content-Length"), a.header.Get("Content-Type"), err))
		}
		fmt.Printf("ZZ HEAD %q: head %s | base %s\n", q, got[0], got[1])
	}
}

func TestZZTesterWrites(t *testing.T) {
	rig := zzStart(t, issuelistseed.Production)
	r := rand.New(rand.NewSource(int64(envInt("ZZ_SEED", 99))))
	tally, bad, writes := map[string]int{}, []string{}, map[string]int{}
	key := func() string { return rig.keys[r.Intn(len(rig.keys))] }
	quote := strconv.Quote
	pr := func() string { return rig.corpus.Priorities[r.Intn(len(rig.corpus.Priorities))].ID }
	for round := range envInt("ZZ_ROUNDS", 250) {
		p := rig.pair.head
		if r.Intn(3) == 0 {
			p = rig.pair.base
		}
		k := key()
		if r.Intn(2) == 0 {
			k = rig.parents[r.Intn(len(rig.parents))]
		}
		kinds := []string{"parent", "noparent", "priority", "nopriority", "status", "advances", "noadvances", "labels", "rank", "blocked", "repo", "components", "create", "claim", "route", "due"}
		kind := kinds[r.Intn(len(kinds))]
		method, path, body := http.MethodPatch, "/api/v1/issues/"+k, ""
		switch kind {
		case "parent":
			body = `{"parent":` + quote(key()) + `}`
		case "noparent":
			body = `{"parent":null}`
		case "priority":
			body = fmt.Sprintf(`{"priority":%d}`, r.Intn(4))
		case "nopriority":
			body = `{"priority":null}`
		case "status":
			body = `{"status":` + quote([]string{"triage", "icebox", "backlog", "todo", "in_progress", "testing", "done"}[r.Intn(7)]) + `}`
		case "advances", "noadvances":
			var issue struct {
				Revision int64 `json:"advances_revision"`
			}
			a, _ := p.trySend(http.MethodGet, path, "", asUser("person-0"))
			_ = json.Unmarshal(a.body, &issue)
			ids := `[]`
			if kind == "advances" {
				ids = `[` + quote(pr()) + `]`
			}
			body = fmt.Sprintf(`{"advances":%s,"advances_revision":%d}`, ids, issue.Revision)
		case "labels":
			body = `{"labels":[` + quote(rig.labels[r.Intn(len(rig.labels))]) + `,"zz"]}`
		case "rank":
			body = `{"rank":{"after":` + quote(key()) + `}}`
		case "blocked":
			body = `{"blocked_by":[` + quote(key()) + `,` + quote(key()) + `]}`
		case "repo":
			body = `{"repo":` + []string{`"owner/zz"`, `null`}[r.Intn(2)] + `}`
		case "components":
			body = `{"components":` + []string{`{"mode":"none","reason":"no part"}`, `{"mode":"inherit"}`}[r.Intn(2)] + `}`
		case "create":
			method, path = http.MethodPost, "/api/v1/issues"
			body = fmt.Sprintf(`{"project":%s,"title":"ZZ %d","force":true,"parent":%s}`, quote(rig.corpus.LargestProject), round, quote(k))
		case "claim":
			method, path, body = http.MethodPost, path+"/claim", `{}`
		case "route":
			body = `{"route":` + []string{`"role:implementer"`, `"role:nobody"`, `""`}[r.Intn(3)] + `}`
		case "due":
			body = `{"due_date":` + []string{`"2027-01-02"`, `null`}[r.Intn(2)] + `}`
		}
		a, err := p.trySend(method, path, body, asUser("person-0"))
		if err != nil {
			t.Fatal(err)
		}
		writes[fmt.Sprintf("%s %d", kind, a.status)]++
		if a.status >= 400 && writes["said "+kind] == 0 {
			writes["said "+kind]++
			fmt.Printf("ZZ write %s %s -> %d %.200s\n", kind, body, a.status, a.body)
		}
		project, _, _ := strings.Cut(k, "-")
		qs := []string{
			"parent=" + url.QueryEscape(k), "project=" + project + "&priority=" + []string{"0", "1", "2", "3", "none"}[r.Intn(5)],
			"project=" + project + "&advances=" + []string{"any", "none", pr()}[r.Intn(3)], "advances=" + pr() + "&open=true", "project=" + project + "&order=rank&limit=250",
		}
		if round%10 == 0 {
			qs = append(qs, "", "order=rank", "advances="+rig.corpus.Priorities[0].ID)
		}
		for _, q := range qs {
			rig.one(t, r, q, tally, &bad)
		}
	}
	encoded, _ := json.Marshal(writes)
	fmt.Printf("ZZ writes %s\n", encoded)
	zzReport(t, "after each write", tally, bad)

	ctx := context.Background()
	var stale int
	_ = rig.database.Pool.QueryRow(ctx, `select count(*) from issues i where not exists (select 1 from issue_resolved r where r.issue_key = i.key)`).Scan(&stale)
	fmt.Printf("ZZ issues without a resolved row after the writes: %d\n", stale)

	// a missing resolved row
	victim := rig.keys[0]
	vp, _, _ := strings.Cut(victim, "-")
	execV1(t, rig.database, "drop a resolved row", `delete from issue_resolved where issue_key = $1`, victim)
	for _, q := range []string{"project=" + vp, "project=" + vp + "&limit=250", "project=NEEDNONE", "", "priority=none&project=" + vp, "limit=5", "order=rank"} {
		c := rig.pair.compare(t, v1CompareRead{name: q, path: "/api/v1/issues?" + q}, nil)
		fmt.Printf("ZZ no resolved row of %s, %q: head %d %d bytes cut %v %.160s | base %d %d bytes\n", victim, q, c.head.status, len(c.head.body), c.head.cut, zzTail(c.head), c.base.status, len(c.base.body))
	}
}

func zzTail(a v1Answer) string {
	if a.status == 200 {
		return ""
	}
	return string(a.body)
}

func TestZZTesterClients(t *testing.T) {
	rig := zzStart(t, issuelistseed.Production)
	ctx := context.Background()
	idle := func() (n int) {
		_ = rig.database.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and state like 'idle in transaction%'`).Scan(&n)
		return n
	}
	head := rig.pair.head
	get := func(ctx context.Context, q, agent string, gz bool) (*http.Response, error) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, head.url("/api/v1/issues"+q), nil)
		req.Header.Set("X-Dispatch-User", "person-0")
		req.Header.Set("User-Agent", agent)
		if !gz {
			req.Header.Set("Accept-Encoding", "identity")
		}
		return (&http.Client{Transport: &http.Transport{}}).Do(req)
	}
	big := "?advances=" + rig.corpus.Priorities[0].ID
	// clients that leave in the middle, many at once
	var wg sync.WaitGroup
	for i := range 120 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, cancel := context.WithCancel(ctx)
			defer cancel()
			q := []string{"", big, "?order=rank", "?route_status=no_holder", "?project=" + rig.corpus.LargestProject}[i%5]
			resp, err := get(c, q, "zz-leaver", i%2 == 0)
			if err != nil {
				return
			}
			_, _ = io.CopyN(io.Discard, resp.Body, int64(1000+i*3000))
			cancel()
			_ = resp.Body.Close()
		}()
	}
	wg.Wait()
	deadline := time.Now().Add(15 * time.Second)
	for idle() > 0 && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
	}
	lines := head.logLines(`msg="dispatch: request"`, " user_agent=zz-leaver")
	count := map[string]int{}
	for _, l := range lines {
		for _, f := range strings.Fields(l) {
			if strings.HasPrefix(f, "status=") || strings.HasPrefix(f, "stream_end=") || strings.HasPrefix(f, "aborted=") {
				count[f]++
			}
		}
	}
	fmt.Printf("ZZ 120 clients that leave: idle in transaction after: %d, lines %d %v\n", idle(), len(lines), count)

	// slow clients that hold the pool, and what the other requests wait
	hold, release := context.WithCancel(ctx)
	var held []*http.Response
	for range 60 {
		c, stop := context.WithTimeout(hold, 5*time.Second)
		_ = stop
		resp, err := get(hold, "", "zz-slow", false)
		stop()
		_ = c
		if err != nil {
			break
		}
		held = append(held, resp)
		if len(held) >= envInt("ZZ_SLOW", 40) {
			break
		}
	}
	time.Sleep(time.Second)
	start := time.Now()
	quick, qerr := head.trySend(http.MethodGet, "/api/v1/issues?limit=5", "", asUser("person-0"))
	fmt.Printf("ZZ %d slow clients held, idle in transaction %d; a page answered %d in %v (%v)\n", len(held), idle(), quick.status, time.Since(start).Round(time.Millisecond), qerr)
	release()
	for _, h := range held {
		_ = h.Body.Close()
	}
	deadline = time.Now().Add(15 * time.Second)
	for idle() > 0 && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
	}
	fmt.Printf("ZZ after they left: idle in transaction %d\n", idle())

	// writes while a stream is read slowly: the body is the one of its start
	before := rig.pair.reader.read(t, rig.pair.base, v1CompareRead{name: "before", path: "/api/v1/issues" + big})
	resp, err := get(ctx, big, "zz-snapshot", false)
	if err != nil {
		t.Fatal(err)
	}
	part, _ := io.ReadAll(io.LimitReader(resp.Body, 20000))
	execV1(t, rig.database, "change every issue", `update issues set title = title || ' zz', status = case when status = 'done' then status else 'todo' end`)
	rest, rerr := io.ReadAll(resp.Body)
	got := append(part, rest...)
	fmt.Printf("ZZ a stream read across writes: %v, %d bytes, equal to the list before the writes: %v\n", rerr, len(got), bytes.Equal(got, before.body))
}

func TestZZTesterAsOf(t *testing.T) {
	database, corpus := seedV1Lists(t, issuelistseed.Tenfold)
	roster := startV1Roster(t, v1SessionRoutes(t, database))
	cut := url.QueryEscape(corpus.AfterEveryUpdate.UTC().Format(time.RFC3339))
	for _, side := range []struct{ name, binary string }{{"head", os.Getenv(v1CompareHeadServerEnv)}, {"base", os.Getenv(v1CompareBaseServerEnv)}} {
		server := startV1ListServer(t, database.Pool.Config().ConnString(), side.binary, roster)
		for _, q := range []string{"limit=50&as_of=" + cut, "project=" + corpus.LargestProject + "&as_of=" + cut, "as_of=" + cut} {
			start := time.Now()
			read := readV1List(t, server, q, "zz-as-of/"+side.name+"/"+strconv.Itoa(len(q)))
			fmt.Printf("ZZ as_of %s %s: status %d, %d issues, first byte %.0f ms, whole %.0f ms, db_ms %.0f, cut %q, wall %v: %.400s\n",
				side.name, q, read.status, read.keys, read.firstMS, read.wholeMS, read.databaseMS, read.cut, time.Since(start).Round(time.Millisecond), read.access)
		}
	}
}

func zzCensus(t *testing.T, database *store.Store, when string) int64 {
	t.Helper()
	report, err := graphcensus.CensusIssueResolved(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("ZZ census of issue_resolved %s: %d stored, %d walked, %d only stored, %d only walked %.300v\n", when, report.TableCount, report.WalkCount, report.OnlyInTable, report.OnlyInWalk, report.ReportedOnlyInWalk)
	return max(report.OnlyInTable, report.OnlyInWalk)
}

func TestZZTesterConcurrentWrites(t *testing.T) {
	rig := zzStart(t, issuelistseed.Production)
	ctx := context.Background()
	zzCensus(t, rig.database, "before the writes")
	var mu sync.Mutex
	writes := map[string]int{}
	stop := time.Now().Add(time.Duration(envInt("ZZ_SECONDS", 60)) * time.Second)
	var wg sync.WaitGroup
	hot := rig.parents[:min(60, len(rig.parents))]
	for worker := range 24 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := rand.New(rand.NewSource(int64(1000 + worker)))
			for time.Now().Before(stop) {
				p := rig.pair.head
				if worker%3 == 0 {
					p = rig.pair.base
				}
				k := hot[r.Intn(len(hot))]
				method, path, body, kind := http.MethodPatch, "/api/v1/issues/"+k, "", ""
				switch r.Intn(6) {
				case 0:
					kind, body = "priority", fmt.Sprintf(`{"priority":%d}`, r.Intn(4))
				case 1:
					kind, body = "nopriority", `{"priority":null}`
				case 2:
					kind, body = "parent", `{"parent":`+strconv.Quote(hot[r.Intn(len(hot))])+`}`
				case 3:
					kind, body = "noparent", `{"parent":null}`
				case 4:
					kind, method, path = "create", http.MethodPost, "/api/v1/issues"
					body = fmt.Sprintf(`{"project":%s,"title":"ZZ","force":true,"parent":%s}`, strconv.Quote(rig.corpus.LargestProject), strconv.Quote(k))
				case 5:
					kind, body = "repo", `{"repo":`+[]string{`"owner/zz"`, `null`}[r.Intn(2)]+`}`
				}
				a, err := p.trySend(method, path, body, asUser("person-0"))
				mu.Lock()
				if err != nil {
					writes[kind+" error"]++
				} else {
					writes[fmt.Sprintf("%s %d", kind, a.status)]++
				}
				mu.Unlock()
			}
		}()
	}
	// readers beside the writers: no list may fail
	var reads, failed int
	var first string
	r := rand.New(rand.NewSource(5))
	for time.Now().Before(stop) {
		q := []string{"", "?order=rank", "?priority=3", "?priority=none&limit=250", "?advances=any", "?project=" + rig.corpus.LargestProject}[r.Intn(6)]
		a := rig.pair.reader.read(t, rig.pair.head, v1CompareRead{name: q, path: "/api/v1/issues" + q})
		reads++
		if a.status != 200 || a.cut != nil || !json.Valid(a.body) {
			failed++
			if first == "" {
				first = fmt.Sprintf("%s: %d %v %.300s", q, a.status, a.cut, a.body)
			}
		}
	}
	wg.Wait()
	encoded, _ := json.Marshal(writes)
	fmt.Printf("ZZ concurrent writes %s; %d lists read beside them, %d failed %s\n", encoded, reads, failed, first)
	if failed > 0 {
		t.Errorf("%d lists failed", failed)
	}
	if after := zzCensus(t, rig.database, "after the concurrent writes"); after != 0 {
		t.Errorf("%d stored rows are stale", after)
	}
	var stale string
	if err := rig.database.Pool.QueryRow(ctx, `update issue_resolved set priority = 2 where issue_key = (select min(issue_key) from issue_resolved where priority = 1) returning issue_key`).Scan(&stale); err != nil {
		t.Fatal(err)
	}
	if planted := zzCensus(t, rig.database, "with the stored priority of "+stale+" made wrong"); planted != 1 {
		t.Errorf("the census names %d rows for one planted, want 1", planted)
	}
	if _, err := rig.database.Pool.Exec(ctx, `update issue_resolved set priority = 1 where issue_key = $1`, stale); err != nil {
		t.Fatal(err)
	}
	tally, bad := map[string]int{}, []string{}
	for _, q := range []string{"", "order=rank", "priority=0", "priority=1", "priority=2", "priority=3", "priority=none", "advances=any", "advances=none", "project=" + rig.corpus.LargestProject + "&priority=2", "priority=1&limit=250&offset=250"} {
		rig.one(t, r, q, tally, &bad)
	}
	zzReport(t, "after concurrent writes", tally, bad)
}
