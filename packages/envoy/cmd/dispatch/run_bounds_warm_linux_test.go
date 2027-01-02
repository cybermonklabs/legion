//go:build memory && testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const warmRoundsBound = 100

const warmFence = `select 'c29 warm-up fence'`

var warmSettings = [][2]string{{"log_statement", "'all'"}, {"log_line_prefix", "'%m [%p] '"}}

var warmPoolNames = []string{"requests", "system"}

var warmRecordStart = regexp.MustCompile(`^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d(?:\.\d+)? \S+ \[(\d+)\] `)

var warmStatement = regexp.MustCompile(`(?s)^LOG:  (?:[0-9A-Z]{5}: )?(?:statement|execute [^:]*): (.*)$`)

type warmRecord struct {
	pid  int
	text string
}

type warmLog struct {
	file *os.File
	rest string
}

func (l *warmLog) statements() ([]warmRecord, error) {
	read, err := io.ReadAll(l.file)
	if err != nil {
		return nil, err
	}
	l.rest += string(read)
	type start struct{ pid, at int }
	var starts []start
	at := 0
	for line := range strings.Lines(l.rest) {
		if match := warmRecordStart.FindStringSubmatch(line); match != nil {
			pid, err := strconv.Atoi(match[1])
			if err != nil {
				return nil, err
			}
			starts = append(starts, start{pid, at})
		}
		at += len(line)
	}
	if len(starts) == 0 {
		return nil, nil
	}
	var records []warmRecord
	for i, from := range starts[:len(starts)-1] {
		entry := l.rest[from.at:starts[i+1].at]
		entry = entry[warmRecordStart.FindStringIndex(entry)[1]:]
		if match := warmStatement.FindStringSubmatch(entry); match != nil {
			records = append(records, warmRecord{from.pid, strings.TrimSuffix(match[1], "\n")})
		}
	}
	l.rest = l.rest[starts[len(starts)-1].at:]
	return records, nil
}

type warmPool struct {
	name       string
	open, most int
}

func (s *runServer) warmPools(t *testing.T) []warmPool {
	t.Helper()
	answer := s.send(t, http.MethodGet, "/metrics", "", nil, http.Header{})
	if answer.status != http.StatusOK {
		t.Fatalf("GET /metrics: %d", answer.status)
	}
	var pools []warmPool
	for _, name := range warmPoolNames {
		label := `{pool="` + name + `"}`
		if most := int(metricSample(t, string(answer.body), "dispatch_db_pool_max_conns"+label)); most > 0 {
			pools = append(pools, warmPool{name, int(metricSample(t, string(answer.body), "dispatch_db_pool_open_conns"+label)), most})
		}
	}
	if len(pools) == 0 {
		t.Fatalf("/metrics names none of the pools %v", warmPoolNames)
	}
	return pools
}

type warmBackend struct {
	application string
	started     time.Time
}

func (s *runServer) warmLive(t *testing.T) map[int]warmBackend {
	t.Helper()
	rows, err := s.memory.database.Pool.Query(testwait.Context(t), `select pid, application_name, backend_start from pg_stat_activity
		where datname = current_database() and backend_type = 'client backend'`)
	if err != nil {
		t.Fatalf("read pg_stat_activity: %v", err)
	}
	defer rows.Close()
	live := map[int]warmBackend{}
	for rows.Next() {
		var pid int
		var backend warmBackend
		if err := rows.Scan(&pid, &backend.application, &backend.started); err != nil {
			t.Fatalf("read pg_stat_activity: %v", err)
		}
		live[pid] = backend
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read pg_stat_activity: %v", err)
	}
	return live
}

func (s *runServer) warmLogging(ctx context.Context, on bool) error {
	pool := s.memory.database.Pool
	for _, setting := range warmSettings {
		statement := "alter system reset " + setting[0]
		if on {
			statement = "alter system set " + setting[0] + " = " + setting[1]
		}
		if _, err := pool.Exec(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	_, err := pool.Exec(ctx, `select pg_reload_conf()`)
	return err
}

func (s *runServer) warmLoggingTaken(t *testing.T, want string) {
	t.Helper()
	testwait.Until(t, "Postgres to take log_statement = "+want, func() (string, bool) {
		var taken string
		if err := s.memory.database.Pool.QueryRow(testwait.Context(t), `show log_statement`).Scan(&taken); err != nil {
			t.Fatalf("show log_statement: %v", err)
		}
		return taken, taken == want
	})
}

func warmRound(ctx context.Context, client *http.Client, url string, reads int) error {
	start := make(chan struct{})
	failures := make([]error, reads)
	var together sync.WaitGroup
	for index := range reads {
		together.Go(func() {
			<-start
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			if err != nil {
				failures[index] = err
				return
			}
			request.Header.Set("X-Dispatch-User", "alice")
			answer, err := client.Do(request)
			if err != nil {
				failures[index] = err
				return
			}
			_, _ = io.Copy(io.Discard, answer.Body)
			_ = answer.Body.Close()
			if answer.StatusCode != http.StatusOK {
				failures[index] = fmt.Errorf("GET %s: %d", url, answer.StatusCode)
			}
		})
	}
	close(start)
	together.Wait()
	return errors.Join(failures...)
}

func warmCover(texts []string, ran map[string]map[int]bool, pools []warmPool, live map[int]warmBackend) (string, map[int]time.Time, []string) {
	var missing []string
	held := 0
	for _, pool := range pools {
		held += pool.most
		if pool.open != pool.most {
			missing = append(missing, fmt.Sprintf("the %s pool holds %d of its %d connections", pool.name, pool.open, pool.most))
		}
	}
	applications := map[string]bool{}
	for _, text := range texts {
		for pid := range ran[text] {
			if backend, found := live[pid]; found {
				applications[backend.application] = true
			}
		}
	}
	if len(applications) != 1 {
		return "", nil, append(missing, fmt.Sprintf("the read's statements ran on live backends of %d application names %q", len(applications), slices.Sorted(maps.Keys(applications))))
	}
	application := slices.Collect(maps.Keys(applications))[0]
	backends := map[int]time.Time{}
	for pid, backend := range live {
		if backend.application == application {
			backends[pid] = backend.started
		}
	}
	if len(backends) != held {
		missing = append(missing, fmt.Sprintf("Postgres lists %d backends named %q, and the pools %v hold %d connections", len(backends), application, pools, held))
	}
	group := make([]int, len(texts))
	for index := range group {
		group[index] = index
	}
	var root func(int) int
	root = func(index int) int {
		if group[index] != index {
			group[index] = root(group[index])
		}
		return group[index]
	}
	for pid := range backends {
		first := -1
		for index, text := range texts {
			if !ran[text][pid] {
				continue
			}
			if first < 0 {
				first = index
			} else {
				group[root(index)] = root(first)
			}
		}
	}
	served := map[int]map[int]bool{}
	for index, text := range texts {
		if served[root(index)] == nil {
			served[root(index)] = map[int]bool{}
		}
		for pid := range ran[text] {
			if _, found := backends[pid]; found {
				served[root(index)][pid] = true
			}
		}
	}
	if len(served) != len(pools) {
		missing = append(missing, fmt.Sprintf("the read's statements ran on %d disjoint sets of backends, and it reads from %d pools", len(served), len(pools)))
	}
	covered := map[int]bool{}
	for _, pids := range served {
		maps.Copy(covered, pids)
	}
	var idle []int
	for pid := range backends {
		if !covered[pid] {
			idle = append(idle, pid)
		}
	}
	if len(idle) > 0 {
		slices.Sort(idle)
		missing = append(missing, fmt.Sprintf("%d backends of the pools ran no statement of the read, first %d", len(idle), idle[0]))
	}
	var pairs []string
	for index, text := range texts {
		for _, pid := range slices.Sorted(maps.Keys(served[root(index)])) {
			if !ran[text][pid] {
				pairs = append(pairs, fmt.Sprintf("%.100q on backend %d", text, pid))
			}
		}
	}
	if len(pairs) > 0 {
		missing = append(missing, fmt.Sprintf("%d pairs of a statement of the read and a backend of its pool are missing, first %s", len(pairs), pairs[0]))
	}
	return application, backends, missing
}

type warmth struct {
	application string
	backends    map[int]time.Time
}

func (s *runServer) warmUp(t *testing.T, path string) warmth {
	t.Helper()
	ctx := testwait.Context(t)
	reads := 0
	for _, pool := range s.warmPools(t) {
		reads = max(reads, pool.most)
	}
	logPath := filepath.Join(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), fmt.Sprintf("postgres-%d.log", s.memory.database.Pool.Config().ConnConfig.Port))
	file, err := os.Open(logPath)
	if err != nil {
		t.Fatalf("open Postgres's log, which names the backend of each statement of the warm-up: %v", err)
	}
	defer func() { _ = file.Close() }()
	if _, err := file.Seek(0, io.SeekEnd); err != nil {
		t.Fatal(err)
	}
	logging := true
	t.Cleanup(func() {
		if logging {
			cleanup, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if err := s.warmLogging(cleanup, false); err != nil {
				t.Errorf("turn Postgres's statement log off: %v", err)
			}
		}
	})
	if err := s.warmLogging(ctx, true); err != nil {
		t.Fatalf("turn Postgres's statement log on for the warm-up: %v", err)
	}
	s.warmLoggingTaken(t, "all")
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: reads}}
	defer client.CloseIdleConnections()
	logged := &warmLog{file: file}
	ran := map[string]map[int]bool{}
	round := func(count int) map[string]int {
		if err := warmRound(ctx, client, s.base+path, count); err != nil {
			t.Fatalf("a read of the warm-up: %v", err)
		}
		if _, err := s.memory.database.Pool.Exec(ctx, warmFence); err != nil {
			t.Fatal(err)
		}
		records, err := logged.statements()
		if err != nil {
			t.Fatalf("read Postgres's log: %v", err)
		}
		counts := map[string]int{}
		for _, record := range records {
			counts[record.text]++
			if ran[record.text] == nil {
				ran[record.text] = map[int]bool{}
			}
			ran[record.text][record.pid] = true
		}
		return counts
	}
	round(0)
	alone := round(1)
	var texts []string
	for rounds := 1; ; rounds++ {
		counts := round(reads)
		if rounds == 1 {
			for text, times := range alone {
				if counts[text] >= reads*times {
					texts = append(texts, text)
				}
			}
			slices.Sort(texts)
			if len(texts) == 0 {
				t.Fatalf("Postgres's log holds no statement of the read %s", path)
			}
		}
		application, backends, missing := warmCover(texts, ran, s.warmPools(t), s.warmLive(t))
		if len(missing) == 0 {
			if err := s.warmLogging(ctx, false); err != nil {
				t.Fatalf("turn Postgres's statement log off after the warm-up: %v", err)
			}
			s.warmLoggingTaken(t, "none")
			logging = false
			t.Logf("c29 warm-up: by Postgres's log, %d rounds of %d reads at once ran each of the read's %d statements on each of the %d connections of its pools",
				rounds, reads, len(texts), len(backends))
			for _, text := range texts {
				t.Logf("c29 warm-up, a statement of the read: %.160q", text)
			}
			return warmth{application, backends}
		}
		if rounds == warmRoundsBound {
			t.Fatalf("after %d rounds of %d reads at once, the warm-up has not run each statement of the read on each connection of its pools: %s",
				rounds, reads, strings.Join(missing, "; "))
		}
	}
}

func (s *runServer) warmChanges(t *testing.T, warm warmth) (added, gone int) {
	t.Helper()
	live := s.warmLive(t)
	for pid, backend := range live {
		if started, found := warm.backends[pid]; backend.application == warm.application && (!found || !started.Equal(backend.started)) {
			added++
		}
	}
	for pid, started := range warm.backends {
		if backend, found := live[pid]; !found || backend.application != warm.application || !backend.started.Equal(started) {
			gone++
		}
	}
	return added, gone
}
