package daemon

import (
	"context"
	"encoding/base64"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

var probeCounts sync.Map

type probeCounter struct {
	mu     sync.Mutex
	counts map[string]int
}

var probeSegment = regexp.MustCompile(`^(P[0-9A-F]{9}-\d+|[0-9a-f]{8}-[0-9a-f-]{27}|\d+|ses_.*|[A-Za-z0-9_-]{40,})$`)

func probeNormal(path string) string {
	path, _, _ = strings.Cut(path, "?")
	parts := strings.Split(path, "/")
	for i, part := range parts {
		if probeSegment.MatchString(part) {
			parts[i] = "{}"
		}
	}
	return strings.Join(parts, "/")
}

func probeCount(t testing.TB, what string) {
	name := t.Name()
	if parts := strings.Split(name, "/"); len(parts) > 1 {
		name = parts[0] + "/" + parts[1]
	}
	held, _ := probeCounts.LoadOrStore(name, &probeCounter{counts: map[string]int{}})
	counter := held.(*probeCounter)
	counter.mu.Lock()
	counter.counts[what]++
	counter.mu.Unlock()
}

func probeReportCounts(t *testing.T) {
	held, ok := probeCounts.Load(t.Name())
	if !ok {
		t.Logf("PROBECOUNT %s none", t.Name())
		return
	}
	counter := held.(*probeCounter)
	counter.mu.Lock()
	defer counter.mu.Unlock()
	keys := make([]string, 0, len(counter.counts))
	for key := range counter.counts {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b string) int { return counter.counts[b] - counter.counts[a] })
	for _, key := range keys {
		t.Logf("PROBECOUNT %s | %s | %d", t.Name(), key, counter.counts[key])
	}
}

func probeProxy(t *testing.T, base string) string {
	target, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	direct := proxy.Director
	proxy.Director = func(r *http.Request) {
		direct(r)
		r.Host = target.Host
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probeCount(t, "daemon->dispatch "+r.Method+" "+probeNormal(r.URL.Path))
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

var probePgBaseline = map[string]float64{}

func probePostgres() map[string]float64 {
	out := map[string]float64{}
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		s := string(raw)
		open, end := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
		if open < 0 || end < 0 || end+2 > len(s) || s[open+1:end] != "postgres" {
			continue
		}
		fields := strings.Fields(s[end+2:])
		if len(fields) < 15 {
			continue
		}
		cmd, _ := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		title := strings.TrimSpace(strings.ReplaceAll(string(cmd), "\x00", " "))
		label := title
		if words := strings.Fields(title); len(words) >= 4 && words[0] == "postgres:" && strings.Contains(words[3], "(") {
			label = "db " + words[2]
		} else if len(words) >= 2 && words[0] == "postgres:" {
			label = strings.Join(words[1:], " ")
		} else {
			label = "postmaster"
		}
		own := 0.0
		for _, i := range []int{11, 12} {
			v, _ := strconv.ParseFloat(fields[i], 64)
			own += v
		}
		out[label+"#"+e.Name()] = own / 100
		if label == "postmaster" {
			reaped := 0.0
			for _, i := range []int{13, 14} {
				v, _ := strconv.ParseFloat(fields[i], 64)
				reaped += v
			}
			out["postmaster-exited-children#"+e.Name()] = reaped / 100
		}
	}
	return out
}

func probeReportPostgres(t *testing.T) {
	byLabel := map[string]float64{}
	for key, v := range probePostgres() {
		label, _, _ := strings.Cut(key, "#")
		if strings.HasPrefix(label, "db ") {
			label = "db " + strings.TrimRight(strings.TrimPrefix(label, "db "), "0123456789abcdef_")
		}
		byLabel[label] += v - probePgBaseline[key]
	}
	var lines []string
	for label, v := range byLabel {
		if v >= 0.05 {
			lines = append(lines, fmt.Sprintf("%s=%.2fs", label, v))
		}
	}
	slices.Sort(lines)
	t.Logf("PROBEPG %s at %s: %s", t.Name(), time.Now().UTC().Format("15:04:05.000"), strings.Join(lines, " "))
}

func probeDBNames(dsns ...string) []string {
	var names []string
	for _, dsn := range dsns {
		if parsed, err := url.Parse(dsn); err == nil && parsed.Path != "" {
			names = append(names, strings.TrimPrefix(parsed.Path, "/"))
		} else {
			for _, word := range strings.Fields(dsn) {
				if name, ok := strings.CutPrefix(word, "dbname="); ok {
					names = append(names, name)
				}
			}
		}
	}
	return names
}

func probeReportOwnPostgres(t *testing.T, row func(sql string, args ...any) func(...any) error, dsns ...string) {
	names := probeDBNames(dsns...)
	byDB := map[string]float64{}
	for key, v := range probePostgres() {
		label, _, _ := strings.Cut(key, "#")
		db, ok := strings.CutPrefix(label, "db ")
		if !ok || !slices.Contains(names, db) {
			continue
		}
		byDB[db] += v - probePgBaseline[key]
	}
	t.Logf("PROBEPGOWN %s: live backend CPU %v (names %v)", t.Name(), byDB, names)
	for _, name := range names {
		var commits, returned, fetched, written, hit int64
		err := row(`select xact_commit, tup_returned, tup_fetched, tup_inserted + tup_updated + tup_deleted, blks_hit
			from pg_stat_database where datname = $1`, name)(&commits, &returned, &fetched, &written, &hit)
		t.Logf("PROBEPGSTAT %s | %s | commits %d returned %d fetched %d written %d blks_hit %d (err %v)", t.Name(), name, commits, returned, fetched, written, hit, err)
	}
}

func probeLap(t *testing.T, what string, since time.Time) {
	t.Logf("PROBE %s | %s | %.3fs | %s", t.Name(), what, time.Since(since).Seconds(), time.Now().UTC().Format("15:04:05.000"))
}

func probeProcesses() map[string]float64 {
	out := map[string]float64{}
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		s := string(raw)
		open, end := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
		if open < 0 || end < 0 || end+2 > len(s) {
			continue
		}
		fields := strings.Fields(s[end+2:])
		if len(fields) < 15 {
			continue
		}
		var sum float64
		for _, i := range []int{11, 12, 13, 14} {
			v, _ := strconv.ParseFloat(fields[i], 64)
			sum += v
		}
		out[s[open+1:end]+"#"+e.Name()] = sum / 100
	}
	return out
}

func probeFile(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err.Error()
	}
	return strings.ReplaceAll(strings.TrimSpace(string(raw)), "\n", "; ")
}

func probeStart(t *testing.T) {
	began := time.Now()
	procs := probeProcesses()
	stat, pressure := probeFile("/sys/fs/cgroup/cpu.stat"), probeFile("/sys/fs/cgroup/cpu.pressure")
	var self, children syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &self)
	_ = syscall.Getrusage(syscall.RUSAGE_CHILDREN, &children)
	probePgBaseline = probePostgres()
	f, err := os.Create(filepath.Join(t.TempDir(), "cpu.pprof"))
	if err != nil {
		t.Fatal(err)
	}
	if err := pprof.StartCPUProfile(f); err != nil {
		t.Fatal(err)
	}
	parallel := flag.Lookup("test.parallel")
	t.Logf("PROBE start %s GOMAXPROCS %d NumCPU %d test.parallel %v cpu.max %s", time.Now().UTC().Format("15:04:05.000"),
		runtime.GOMAXPROCS(0), runtime.NumCPU(), parallel.Value, probeFile("/sys/fs/cgroup/cpu.max"))
	t.Cleanup(func() {
		pprof.StopCPUProfile()
		_ = f.Close()
		wall := time.Since(began).Seconds()
		probeReportPostgres(t)
		var self2, children2 syscall.Rusage
		_ = syscall.Getrusage(syscall.RUSAGE_SELF, &self2)
		_ = syscall.Getrusage(syscall.RUSAGE_CHILDREN, &children2)
		secs := func(a, b syscall.Timeval) float64 {
			return float64(b.Sec-a.Sec) + float64(b.Usec-a.Usec)/1e6
		}
		t.Logf("PROBE end wall %.2fs; test process user %.2fs sys %.2fs; reaped children user %.2fs sys %.2fs", wall,
			secs(self.Utime, self2.Utime), secs(self.Stime, self2.Stime), secs(children.Utime, children2.Utime), secs(children.Stime, children2.Stime))
		t.Logf("PROBE cgroup cpu.stat before: %s", stat)
		t.Logf("PROBE cgroup cpu.stat after: %s", probeFile("/sys/fs/cgroup/cpu.stat"))
		t.Logf("PROBE cgroup cpu.pressure before: %s", pressure)
		t.Logf("PROBE cgroup cpu.pressure after: %s", probeFile("/sys/fs/cgroup/cpu.pressure"))
		after := probeProcesses()
		byComm := map[string]float64{}
		for key, v := range after {
			comm, _, _ := strings.Cut(key, "#")
			byComm[comm] += v - procs[key]
		}
		comms := make([]string, 0, len(byComm))
		for comm := range byComm {
			comms = append(comms, comm)
		}
		slices.SortFunc(comms, func(a, b string) int {
			switch {
			case byComm[a] > byComm[b]:
				return -1
			case byComm[a] < byComm[b]:
				return 1
			}
			return strings.Compare(a, b)
		})
		var lines []string
		for _, comm := range comms {
			if byComm[comm] >= 0.05 {
				lines = append(lines, fmt.Sprintf("%s=%.2fs", comm, byComm[comm]))
			}
		}
		t.Logf("PROBE process CPU during the test (utime+stime+cutime+cstime deltas): %s", strings.Join(lines, " "))
		raw, err := os.ReadFile(f.Name())
		if err != nil {
			t.Logf("PROBE read the profile: %v", err)
			return
		}
		encoded := base64.StdEncoding.EncodeToString(raw)
		var b strings.Builder
		b.WriteString("PPROF-BEGIN\n")
		for len(encoded) > 0 {
			n := min(len(encoded), 120)
			b.WriteString(encoded[:n])
			b.WriteByte('\n')
			encoded = encoded[n:]
		}
		b.WriteString("PPROF-END\n")
		_, _ = os.Stdout.WriteString(b.String())
	})
}

func probeSampleActivity(t *testing.T, dsn string, dbs ...string) func() {
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Logf("PROBEACT connect: %v", err)
		return func() {}
	}
	counts := map[string]int{}
	samples := 0
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			rows, err := conn.Query(context.Background(), `select datname, state, coalesce(wait_event_type, ''),
				coalesce(left(regexp_replace(query, '\s+', ' ', 'g'), 220), '')
				from pg_stat_activity where state in ('active', 'idle in transaction') and pid <> pg_backend_pid() and datname = any($1)`, dbs)
			if err != nil {
				continue
			}
			samples++
			for rows.Next() {
				var db, state, wait, query string
				if rows.Scan(&db, &state, &wait, &query) == nil {
					kind := "daemon"
					if strings.HasPrefix(db, "dispatch") {
						kind = "dispatch"
					}
					counts[kind+" | "+state+" | "+wait+" | "+query]++
				}
			}
			rows.Close()
		}
	}()
	return func() {
		close(stop)
		<-done
		_ = conn.Close(context.Background())
		keys := make([]string, 0, len(counts))
		for key := range counts {
			keys = append(keys, key)
		}
		slices.SortFunc(keys, func(a, b string) int { return counts[b] - counts[a] })
		t.Logf("PROBEACT %s: %d samples", t.Name(), samples)
		for i, key := range keys {
			if i >= 60 {
				break
			}
			t.Logf("PROBEACT %d | %s", counts[key], key)
		}
	}
}

var probeMethod = regexp.MustCompile(`\b(GET|POST|PUT|PATCH|DELETE)\b`)
var probePath = regexp.MustCompile(`(/api/[^\s"?&\\]+|/legion/[^\s"?&\\]+)`)

func probeAccess(t *testing.T, out string) {
	counts := map[string]int{}
	var shown []string
	total := 0
	for line := range strings.SplitSeq(out, "\n") {
		path := probePath.FindString(line)
		if path == "" {
			continue
		}
		total++
		if len(shown) < 4 {
			shown = append(shown, line)
		}
		counts[probeMethod.FindString(line)+" "+probeNormal(path)]++
	}
	keys := make([]string, 0, len(counts))
	for key := range counts {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b string) int { return counts[b] - counts[a] })
	t.Logf("PROBEACCESS %s: %d lines with a path of %d; samples:\n%s", t.Name(), total, strings.Count(out, "\n"), strings.Join(shown, "\n"))
	for i, key := range keys {
		if i >= 50 {
			break
		}
		t.Logf("PROBEACCESS %d | %s", counts[key], key)
	}
}
