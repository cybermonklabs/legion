package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/sjawhar/envoy/internal/dispatch/testcall"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	v1TenfoldHeadServerEnv = "DISPATCH_V1_TENFOLD_HEAD_SERVER"
	v1TenfoldBaseServerEnv = "DISPATCH_V1_TENFOLD_BASE_SERVER"
	v1TenfoldLoadgenEnv    = "DISPATCH_V1_TENFOLD_LOADGEN"
	v1TenfoldOutEnv        = "DISPATCH_V1_TENFOLD_OUT"

	v1PairRoundTrip = "1ms"
	v1PairIssues    = 30000
	v1PairSmallKeys = 500
	v1PairSmallMS   = 2.0
	v1PairIdleSpan  = 5 * time.Second
	v1PairIdleTrips = 200
)

type v1ListForm struct {
	name, query string
	reads       int
	where       string
	arguments   []any
	fullTime    bool
	baseEnds    bool

	listenerDown bool
}

type v1ListRead struct {
	status      int
	keys        int
	firstMS     float64
	wholeMS     float64
	databaseMS  float64
	cut, access string
}

// TestEachV1ListEndsWholeWithNoStatistics reads each of the largest lists five times over Tenfold's
// corpus whose tables hold no statistics, as right after a restore. A list ends whole when its body
// closes with each key once and as many as SQL counts for its filter.
//
// It runs in the load test's Job alone (issue-list-run.sh v1-tenfold), which names the server.
//
//nolint:paralleltest // it times a server's reads over a corpus of 163,710 issues.
func TestEachV1ListEndsWholeWithNoStatistics(t *testing.T) {
	head := os.Getenv(v1TenfoldHeadServerEnv)
	if head == "" {
		t.Skip(v1TenfoldHeadServerEnv + " is unset: issue-list-run.sh v1-tenfold builds the server and sets it")
	}
	database, corpus := seedV1Lists(t, issuelistseed.Tenfold)
	for _, statement := range []string{
		`do $$ declare r record; begin
			for r in select oid::regclass as name from pg_class where relkind = 'r' and relnamespace = 'public'::regnamespace loop
				execute format('alter table %s set (autovacuum_enabled = false)', r.name);
			end loop;
		end $$`,
		`delete from pg_statistic where starelid in (select oid from pg_class where relnamespace = 'public'::regnamespace)`,
		`update pg_class set reltuples = -1, relpages = 0, relallvisible = 0, relallfrozen = 0
			where relnamespace = 'public'::regnamespace and relkind in ('r', 'i')`,
	} {
		if err := storetest.RunScript(t.Context(), database.Pool, statement); err != nil {
			t.Fatalf("clear the statistics: %v", err)
		}
	}
	roster := startV1Roster(t, v1SessionRoutes(t, database))
	server := startV1ListServer(t, database.Pool.Config().ConnString(), dispatchOptions{Binary: head}, roster)
	project := v1Query("project", corpus.LargestProject)
	label := mostCarriedLabel(t, database)
	forms := []v1ListForm{
		{name: "all issues", where: "true"},
		{name: "the largest project", query: project, where: "project_key = $1", arguments: []any{corpus.LargestProject}},
		{name: "the largest project, status=todo", query: project + "&status=todo", where: "project_key = $1 and status = 'todo'", arguments: []any{corpus.LargestProject}},
		{name: "a label", query: v1Query("label", label), where: "$1 = any(labels)", arguments: []any{label}},
		{name: "route_status=live", query: "route_status=live", where: "route = any($1) and closed_at is null", arguments: []any{liveRoutes(t, roster)}},
		{name: "route_status=unknown", query: "route_status=unknown", where: "route is not null and closed_at is null", listenerDown: true},
	}
	report := newV1Report(t, database)
	fmt.Fprintf(report, "| list | issues by SQL | reads whole | first byte ms, highest | full time ms, highest | db_ms, highest |\n|---|---|---|---|---|---|\n")
	for _, form := range forms {
		var want, whole int
		if err := database.Pool.QueryRow(t.Context(), "select count(*) from issues where "+form.where, form.arguments...).Scan(&want); err != nil {
			t.Fatalf("count %s: %v", form.name, err)
		}
		if want == 0 {
			t.Fatalf("%s holds no issue", form.name)
		}
		if form.listenerDown {
			roster.down.Store(true)
			testwait.Until(t, "the server to answer route_status=live 503", func() (string, bool) {
				_, err := server.tryCall(http.MethodGet, "/api/v1/issues?route_status=live", "", http.StatusServiceUnavailable)
				return fmt.Sprint(err), err == nil
			})
		}
		var worst v1ListRead
		const reads = 5
		for try := range reads {
			read := readV1List(t, server, form.query, fmt.Sprintf("v1-no-statistics/%s/%d", strings.ReplaceAll(form.name, " ", "-"), try))
			if read.cut == "" && read.status == http.StatusOK && read.keys == want {
				whole++
			} else {
				t.Errorf("%s: read %d answered %d with %d issues of %d, cut %q: %s", form.name, try, read.status, read.keys, want, read.cut, read.access)
			}
			worst.firstMS, worst.wholeMS, worst.databaseMS = max(worst.firstMS, read.firstMS), max(worst.wholeMS, read.wholeMS), max(worst.databaseMS, read.databaseMS)
		}
		fmt.Fprintf(report, "| %s | %d | %d of %d | %.0f | %.0f | %.0f |\n", form.name, want, whole, reads, worst.firstMS, worst.wholeMS, worst.databaseMS)
	}
	writeV1Report(t, "no-statistics.md", report.String())
}

// TestNoV1ListTakesMoreDatabaseTimeThanTheBase reads each list in turns from a server of the head
// and one of the base, over v1PairIssues issues with statistics. Each server reaches PostgreSQL
// through a proxy of its own that adds v1PairRoundTrip to each round trip and counts them, as the
// load test's stack does: over a network a list pays for each. A list passes when the upper end of
// the 99% confidence interval of its mean paired difference in db_ms, head less base, is below a
// tenth of the base's mean, or below v1PairSmallMS for a list that fits in one block. A list that
// does not pass is read once more, and that reading alone counts. The list of one priority is held
// to the same rule on its full time. The lists of the largest priority are read again once one
// project is private: from then on the server judges each answer by its reader, who owns that
// project and still sees every issue.
//
// The reads start once neither server makes more than v1PairIdleTrips round trips a second of its
// own over v1PairIdleSpan. The server of the head starts first and takes most of the work that a new
// corpus leaves to a server, and a list it answers meanwhile takes longer for that.
//
// It runs in the load test's Job alone (issue-list-run.sh v1-tenfold), which names the servers.
//
//nolint:paralleltest // it times two servers' reads in turns.
func TestNoV1ListTakesMoreDatabaseTimeThanTheBase(t *testing.T) {
	compareV1Lists(t, issuelistseed.Sized(v1PairIssues), "pairs.md")
}

// TestNoV1TenfoldListTakesMoreDatabaseTimeThanTheBase compares the same lists over Tenfold's corpus,
// where a list the base does not answer whole is read no further and no full time is judged. Its
// PostgreSQL needs room for one lock for each issue of the corpus (max_locks_per_transaction), so it
// is a test of its own, which issue-list-run.sh runs once it has raised that value.
//
//nolint:paralleltest // it times two servers' reads in turns.
func TestNoV1TenfoldListTakesMoreDatabaseTimeThanTheBase(t *testing.T) {
	compareV1Lists(t, issuelistseed.Tenfold, "pairs-tenfold.md")
}

func compareV1Lists(t *testing.T, profile issuelistseed.Profile, name string) {
	t.Helper()
	head, base, loadgen := os.Getenv(v1TenfoldHeadServerEnv), os.Getenv(v1TenfoldBaseServerEnv), os.Getenv(v1TenfoldLoadgenEnv)
	if head == "" || base == "" || loadgen == "" {
		t.Skip(v1TenfoldHeadServerEnv + ", " + v1TenfoldBaseServerEnv + " or " + v1TenfoldLoadgenEnv + " is unset: issue-list-run.sh v1-tenfold builds each and sets them")
	}
	database, corpus := seedV1Lists(t, profile)
	report := newV1Report(t, database)
	fmt.Fprintf(report, "| corpus | list | issues | reading | pairs | time | head p50 | head p95 | base p50 | base p95 | base mean | head less base, mean | 99%% interval | most allowed | round trips, head | round trips, base |\n|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	t.Run(profile.String(), func(t *testing.T) {
		if _, err := database.Pool.Exec(t.Context(), "vacuum (analyze)"); err != nil {
			t.Fatal(err)
		}
		roster := startV1Roster(t, v1SessionRoutes(t, database))
		pair := v1ListPair{corpus: profile.String(), report: report}
		for side, build := range []dispatchOptions{{Binary: head}, {Binary: base, EarlierBuild: true}} {
			pair.proxies[side] = startV1Proxy(t, loadgen, database)
			pair.servers[side] = startV1ListServer(t, pair.proxies[side].databaseURL, build, roster)
		}
		pair.waitIdle(t)
		tenfold := profile == issuelistseed.Tenfold
		small := 200
		if tenfold {
			small = 20
		}
		priority := v1Query("advances", corpus.Priorities[0].ID)
		readForms := func(forms []v1ListForm) {
			for _, form := range forms {
				if tenfold && form.baseEnds && !pair.baseAnswersWhole(t, form) {
					continue
				}
				if again := pair.read(t, form, 1); again > 0 {
					form.reads = again
					if pair.read(t, form, 2) > 0 {
						t.Errorf("%s: %s takes more time than the base's twice", profile, form.name)
					}
				}
			}
		}
		readForms([]v1ListForm{
			{name: "all issues", reads: 20, baseEnds: true},
			{name: "open=true", query: "open=true", reads: 20, baseEnds: true},
			{name: "the largest project", query: v1Query("project", corpus.LargestProject), reads: 20, baseEnds: true},
			{name: "advances=any", query: "advances=any", reads: 20},
			{name: "advances=none", query: "advances=none", reads: 20},
			{name: "the largest priority", query: priority, reads: 20, fullTime: !tenfold},
			{name: "the largest priority, open=true", query: priority + "&open=true", reads: 20, fullTime: !tenfold},
			{name: "one parent's children", query: v1Query("parent", corpus.ParentOf20), reads: small},
			{name: "the smallest project", query: v1Query("project", smallestProject(t, corpus)), reads: small},
			{name: "a label in the largest project", query: v1Query("project", corpus.LargestProject) + "&" + v1Query("label", mostCarriedLabel(t, database)), reads: 20},
			{name: "pinned=true", query: "pinned=true", reads: small},
		})
		if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = (
				select project_key from issues where project_key <> $1 group by 1 order by count(*) desc, 1 limit 1)`, corpus.LargestProject); err != nil {
			t.Fatalf("make the second largest project private: %v", err)
		}
		readForms([]v1ListForm{
			{name: "the largest priority, one project private", query: priority, reads: 20, fullTime: !tenfold},
			{name: "the largest priority, open=true, one project private", query: priority + "&open=true", reads: 20, fullTime: !tenfold},
			{name: "advances=any, one project private", query: "advances=any", reads: 20},
		})
	})
	writeV1Report(t, name, report.String())
}

type v1ListPair struct {
	corpus  string
	servers [2]*dispatchProcess
	proxies [2]v1Proxy
	report  *strings.Builder
}

func (pair v1ListPair) waitIdle(t *testing.T) {
	t.Helper()
	t.Log(testwait.Until(t, "both servers to end the work of their start", func() (string, bool) {
		var before, perSecond [2]float64
		for side, proxy := range pair.proxies {
			before[side] = proxy.roundTrips(t)
		}
		testwait.Pause(v1PairIdleSpan)
		for side, proxy := range pair.proxies {
			perSecond[side] = (proxy.roundTrips(t) - before[side]) / v1PairIdleSpan.Seconds()
		}
		return fmt.Sprintf("%.0f round trips a second of the head's server and %.0f of the base's", perSecond[0], perSecond[1]), max(perSecond[0], perSecond[1]) <= v1PairIdleTrips
	}))
}

func (pair v1ListPair) baseAnswersWhole(t *testing.T, form v1ListForm) bool {
	t.Helper()
	read := readV1List(t, pair.servers[1], form.query, "v1-pair/"+pair.corpus+"/"+strings.ReplaceAll(form.name, " ", "-")+"/whole")
	if read.status == http.StatusOK && read.cut == "" {
		return true
	}
	fmt.Fprintf(pair.report, "| %s | %s | | | | the base answers %d after %.0f ms, cut %q | | | | | | | | | | |\n", pair.corpus, form.name, read.status, read.wholeMS, read.cut)
	return false
}

func (pair v1ListPair) read(t *testing.T, form v1ListForm, reading int) (again int) {
	t.Helper()
	var database, full, trips [2][]float64
	var keys [2]int
	for try := range form.reads + 1 {
		for turn := range pair.servers {
			side := (turn + try) % len(pair.servers)
			before := pair.proxies[side].roundTrips(t)
			read := readV1List(t, pair.servers[side], form.query, fmt.Sprintf("v1-pair/%s/%s/%d/%d", pair.corpus, strings.ReplaceAll(form.name, " ", "-"), reading, try))
			made := pair.proxies[side].roundTrips(t) - before
			if read.status != http.StatusOK || read.cut != "" {
				t.Fatalf("%s: server %d answered %d, cut %q: %s", form.name, side, read.status, read.cut, read.access)
			}
			if try == 0 {
				keys[side] = read.keys
				continue
			}
			if read.keys != keys[side] || read.keys != keys[1-side] {
				t.Fatalf("%s: server %d answered %d issues, and the first two reads %v", form.name, side, read.keys, keys)
			}
			database[side], full[side], trips[side] = append(database[side], read.databaseMS), append(full[side], read.wholeMS), append(trips[side], made)
		}
	}
	for _, timed := range []struct {
		name   string
		sides  [2][]float64
		judged bool
	}{{"db_ms", database, true}, {"full time", full, form.fullTime}} {
		baseMean, half := mean(timed.sides[1]), mean(timed.sides[1])/20
		if keys[0] <= v1PairSmallKeys {
			half = v1PairSmallMS / 2
		}
		difference, margin, deviation := pairedInterval(timed.sides[0], timed.sides[1])
		fmt.Fprintf(pair.report, "| %s | %s | %d | %d | %d | %s | %.1f | %.1f | %.1f | %.1f | %.1f | %+.2f | %+.2f to %+.2f | %.2f | %.0f | %.0f |\n", pair.corpus, form.name, keys[0], reading, form.reads, timed.name,
			quantile(timed.sides[0], 50), quantile(timed.sides[0], 95), quantile(timed.sides[1], 50), quantile(timed.sides[1], 95), baseMean, difference, difference-margin, difference+margin, 2*half, quantile(trips[0], 50), quantile(trips[1], 50))
		if timed.judged && difference+margin >= 2*half {
			again = max(again, form.reads, pairsWithin(deviation, half))
		}
	}
	return again
}

func seedV1Lists(t *testing.T, profile issuelistseed.Profile) (*store.Store, issuelistseed.Corpus) {
	t.Helper()
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(t.Context(), database.Pool, profile)
	if err != nil {
		t.Fatalf("seed %s: %v", profile, err)
	}
	return database, corpus
}

type v1Proxy struct{ databaseURL, stats string }

var v1ProxyAddresses = regexp.MustCompile(`proxy stats on (\S+)\n(?s:.*)proxy listening (\S+) `)

func startV1Proxy(t *testing.T, loadgen string, database *store.Store) v1Proxy {
	t.Helper()
	target, err := url.Parse(database.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("read the database's address: %v", err)
	}
	log := filepath.Join(t.TempDir(), "proxy.log")
	output, err := os.Create(log)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = output.Close() }()
	proxy := exec.Command(loadgen, "proxy", "-listen", "127.0.0.1:0", "-target", target.Host, "-rtt", v1PairRoundTrip, "-stats", "127.0.0.1:0")
	proxy.Stdout, proxy.Stderr = output, output
	if err := proxy.Start(); err != nil {
		t.Fatalf("start the latency proxy: %v", err)
	}
	t.Cleanup(func() {
		_ = proxy.Process.Kill()
		_ = proxy.Wait()
	})
	var addresses []string
	testwait.Until(t, "the latency proxy to listen", func() (string, bool) {
		written, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		addresses = v1ProxyAddresses.FindStringSubmatch(string(written))
		return string(written), addresses != nil
	})
	target.Host = addresses[2]
	return v1Proxy{databaseURL: target.String(), stats: addresses[1]}
}

func (proxy v1Proxy) roundTrips(t *testing.T) float64 {
	t.Helper()
	response, err := http.Get(proxy.stats)
	if err != nil {
		t.Fatalf("read the proxy's counts: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	var counts struct {
		RoundTrips *float64 `json:"round_trips"`
	}
	if err := json.NewDecoder(response.Body).Decode(&counts); err != nil || counts.RoundTrips == nil {
		t.Fatalf("read the proxy's count of round trips: %v", err)
	}
	return *counts.RoundTrips
}

func startV1ListServer(t *testing.T, databaseURL string, build dispatchOptions, roster *v1Roster) *dispatchProcess {
	t.Helper()
	build.SigningKey, build.Env = v1CompareSigningKey, map[string]string{"ENVOY_URL": roster.server.URL}
	server := startDispatchProcessWith(t, databaseURL, build)
	server.waitHealthy(t)
	return server
}

func smallestProject(t *testing.T, corpus issuelistseed.Corpus) string {
	t.Helper()
	smallest := issuelistseed.ProjectSize{}
	for _, project := range corpus.Projects {
		if project.Issues > 0 && (smallest.Issues == 0 || project.Issues < smallest.Issues) {
			smallest = project
		}
	}
	if smallest.Issues == 0 {
		t.Fatal("the corpus holds no project with an issue")
	}
	return smallest.Key
}

func mostCarriedLabel(t *testing.T, database *store.Store) string {
	t.Helper()
	var label string
	if err := database.Pool.QueryRow(t.Context(), `
		select label from issues, unnest(labels) as label group by label order by count(*) desc, label limit 1
	`).Scan(&label); err != nil {
		t.Fatalf("read the label the most issues carry: %v", err)
	}
	return label
}

func liveRoutes(t *testing.T, roster *v1Roster) []string {
	t.Helper()
	var sessions []struct {
		ID    string   `json:"session_id"`
		Roles []string `json:"roles"`
		State string   `json:"state"`
	}
	if err := json.Unmarshal(roster.sessions, &sessions); err != nil {
		t.Fatalf("decode the roster: %v", err)
	}
	var routes []string
	for _, session := range sessions {
		if session.State != "live" {
			continue
		}
		routes = append(routes, "session:"+session.ID)
		for _, role := range session.Roles {
			routes = append(routes, "role:"+role)
		}
	}
	return routes
}

func readV1List(t *testing.T, server *dispatchProcess, query, agent string) v1ListRead {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Second)
	defer cancel()
	request, err := testcall.NewRequestWithContext(ctx, http.MethodGet, server.url(strings.TrimSuffix("/api/v1/issues?"+query, "?")), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Dispatch-User", issuelistseed.Login(0))
	request.Header.Set("Accept-Encoding", "identity")
	request.Header.Set("User-Agent", agent)
	began := time.Now()
	since := func() float64 { return float64(time.Since(began).Microseconds()) / 1000 }
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", request.URL, err)
	}
	defer func() { _ = response.Body.Close() }()
	read := v1ListRead{status: response.StatusCode}
	body := &firstByteReader{Reader: response.Body, at: func() { read.firstMS = since() }}
	if read.status == http.StatusOK {
		read.keys, err = countKeysOnce(body)
	}
	if err == nil {
		_, err = io.Copy(io.Discard, body)
	}
	if err != nil {
		read.cut = err.Error()
	}
	read.wholeMS = since()
	testwait.Until(t, "the access line of "+agent, func() (string, bool) {
		for _, line := range accesslogtest.Lines(server.Output.String()) {
			if accesslogtest.Field(line, "user_agent") == agent {
				read.access = line
				return "", true
			}
		}
		return "no line yet", false
	})
	if read.databaseMS, err = strconv.ParseFloat(accesslogtest.Field(read.access, "db_ms"), 64); err != nil {
		t.Fatalf("db_ms of %q: %v", read.access, err)
	}
	return read
}

type firstByteReader struct {
	io.Reader
	at func()
}

func (r *firstByteReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n > 0 && r.at != nil {
		r.at()
		r.at = nil
	}
	return n, err
}

func countKeysOnce(body io.Reader) (int, error) {
	decoder := json.NewDecoder(body)
	if _, err := decoder.Token(); err != nil {
		return 0, err
	}
	seen := map[string]bool{}
	for decoder.More() {
		var issue struct {
			Key string `json:"key"`
		}
		if err := decoder.Decode(&issue); err != nil {
			return len(seen), err
		}
		if issue.Key == "" || seen[issue.Key] {
			return len(seen), fmt.Errorf("the key %q after %d issues is empty or repeated", issue.Key, len(seen))
		}
		seen[issue.Key] = true
	}
	_, err := decoder.Token()
	return len(seen), err
}

func pairedInterval(head, base []float64) (difference, margin, deviation float64) {
	differences := make([]float64, len(head))
	for at := range head {
		differences[at] = head[at] - base[at]
	}
	difference = mean(differences)
	square := 0.0
	for _, one := range differences {
		square += (one - difference) * (one - difference)
	}
	deviation = math.Sqrt(square / float64(len(head)-1))
	return difference, studentUpper995(len(head)-1) * deviation / math.Sqrt(float64(len(head))), deviation
}

func pairsWithin(deviation, half float64) int {
	pairs := 20
	for studentUpper995(pairs-1)*deviation/math.Sqrt(float64(pairs)) > half {
		pairs++
	}
	return pairs
}

func studentUpper995(degrees int) float64 {
	const (
		z  = 2.5758293
		z3 = z * z * z
		z5 = z3 * z * z
		z7 = z5 * z * z
	)
	v := float64(degrees)
	return z + (z3+z)/(4*v) + (5*z5+16*z3+3*z)/(96*v*v) + (3*z7+19*z5+17*z3-15*z)/(384*v*v*v)
}

func mean(values []float64) float64 {
	sum := 0.0
	for _, value := range values {
		sum += value
	}
	return sum / float64(len(values))
}

func quantile(values []float64, percent int) float64 {
	sorted := slices.Sorted(slices.Values(values))
	return sorted[(len(sorted)*percent+99)/100-1]
}

func newV1Report(t *testing.T, database *store.Store) *strings.Builder {
	t.Helper()
	var locks string
	if err := database.Pool.QueryRow(t.Context(), "show max_locks_per_transaction").Scan(&locks); err != nil {
		t.Fatalf("read max_locks_per_transaction: %v", err)
	}
	report := &strings.Builder{}
	fmt.Fprintf(report, "PostgreSQL ran with max_locks_per_transaction = %s.\n\n", locks)
	return report
}

func writeV1Report(t *testing.T, name, report string) {
	t.Helper()
	t.Log("\n" + report)
	if out := os.Getenv(v1TenfoldOutEnv); out != "" {
		if err := os.WriteFile(filepath.Join(out, name), []byte(report), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
