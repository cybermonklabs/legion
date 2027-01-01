//go:build twobuild && testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type lookCount struct {
	mu      sync.Mutex
	codes   map[string]map[string]int
	longest map[string]time.Duration
	sample  map[string]string
}

var lookCode = regexp.MustCompile(`"code":"([A-Z_0-9]+)"`)

func (c *lookCount) note(kind, code, body string, took time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.codes[kind] == nil {
		c.codes[kind] = map[string]int{}
	}
	c.codes[kind][code]++
	c.longest[kind] = max(c.longest[kind], took)
	if !strings.HasPrefix(code, "2") && c.sample[kind+" "+code] == "" {
		c.sample[kind+" "+code] = fmt.Sprintf("%.260s", body)
	}
}

type lookCreate struct {
	title, project, parent, blocker, key string
	number, status                       int
}

// TestCreatesGoOnBesideTheBoardMovesOfTheirProject is the tester's traffic in the place of the author's load: new issues of
// four kinds in two projects, beside board moves, changed parents and blockers, closed and reopened parents and changed
// priorities, each sent to either of two servers.
//
//nolint:paralleltest // each pair of processes is counted with nothing beside it
func TestCreatesGoOnBesideTheBoardMovesOfTheirProject(t *testing.T) {
	if os.Getenv("DISPATCH_RANK_LOAD") == "" {
		t.Skip("DISPATCH_RANK_LOAD is unset")
	}
	for _, row := range []struct {
		name string
		old  bool
	}{{"beside the older release", true}, {"both this build", false}} {
		t.Run(row.name, func(t *testing.T) {
			builds := newTwoBuilds(t)
			one := builds.startNamed(t, row.old, "look-one")
			two := builds.startNamed(t, false, "look-two")
			fed, plain := uniqueProjectKey(t, "LKA"), uniqueProjectKey(t, "LKB")
			projects := []string{fed, plain}
			two.createProject(t, fed, "Look, with a controller")
			two.createProject(t, plain, "Look, without one")
			ctx := testwait.Context(t)
			var anchors, cards, parents, middles [2][]string
			for side, project := range projects {
				for index := range 3 {
					key, _ := two.createIssueIn(t, project, fmt.Sprintf("Anchor %d", index), "A spec.\n")
					anchors[side] = append(anchors[side], key)
				}
				setRankAcrossCards(t, ctx, builds.database, [][2]string{{anchors[side][0], "C"}, {anchors[side][1], "M"}, {anchors[side][2], "Y"}})
				for index := range 4 {
					card, _ := two.createIssueIn(t, project, fmt.Sprintf("Card %d", index), "A spec.\n")
					parent, _ := two.createIssueIn(t, project, fmt.Sprintf("Parent %d", index), "A spec.\n")
					middle, _ := two.createIssueIn(t, project, fmt.Sprintf("Middle %d", index), "A spec.\n")
					cards[side], parents[side], middles[side] = append(cards[side], card), append(parents[side], parent), append(middles[side], middle)
				}
			}
			apitest.PublishControllers(t, builds.database, fed)
			allParents, allMiddles := slices.Concat(parents[0], parents[1]), slices.Concat(middles[0], middles[1])

			count := &lookCount{codes: map[string]map[string]int{}, longest: map[string]time.Duration{}, sample: map[string]string{}}
			send := func(kind, method, path string, body map[string]any) (int, []byte) {
				raw, err := json.Marshal(body)
				if err != nil {
					panic(err)
				}
				process, side := one, "one"
				if rand.IntN(2) == 0 {
					process, side = two, "two"
				}
				limited, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				began := time.Now()
				answer, err := process.trySendWithin(limited, method, path, string(raw), asUser(dispatchTestLogin))
				took := time.Since(began)
				if err != nil {
					count.note(kind, "NO ANSWER from "+side, err.Error(), took)
					return 0, nil
				}
				code := fmt.Sprint(answer.status)
				if answer.status >= 300 {
					if found := lookCode.FindSubmatch(answer.body); found != nil {
						code += " " + string(found[1])
					}
					if answer.status >= 500 {
						code += " from " + side
					}
				}
				count.note(kind, code, string(answer.body), took)
				return answer.status, answer.body
			}
			pick := func(of []string) string { return of[rand.IntN(len(of))] }
			loading, stop := context.WithTimeout(t.Context(), time.Minute)
			defer stop()
			var writers sync.WaitGroup
			var mu sync.Mutex
			var created []lookCreate
			for writer := range 10 {
				writers.Go(func() {
					for turn := 0; loading.Err() == nil; turn++ {
						made := lookCreate{title: fmt.Sprintf("Look %d of %d", turn, writer), project: pick(projects)}
						body := map[string]any{"project": made.project, "title": made.title, "spec": "A spec.\n", "force": true}
						kind := "create plain"
						switch rand.IntN(4) {
						case 1:
							kind, made.parent = "create child", pick(allParents)
							body["parent"] = made.parent
						case 2:
							kind, made.blocker = "create blocked", pick(allMiddles)
							body["blocked_by"] = []string{made.blocker}
						case 3:
							kind, made.number = "import", 1+rand.IntN(400)
							body["external"] = fmt.Sprintf("acme/widgets#%d", made.number)
							body["project"], made.project = fed, fed
						}
						status, answer := send(kind, http.MethodPost, "/api/v1/issues", body)
						var issue struct{ Key string }
						if status/100 == 2 {
							_ = json.Unmarshal(answer, &issue)
						}
						made.status, made.key = status, issue.Key
						mu.Lock()
						created = append(created, made)
						mu.Unlock()
					}
				})
			}
			background := func(kind string, next func() (string, map[string]any)) {
				writers.Go(func() {
					for loading.Err() == nil {
						issue, body := next()
						send(kind, http.MethodPatch, "/api/v1/issues/"+issue, body)
						time.Sleep(time.Duration(10+rand.IntN(40)) * time.Millisecond)
					}
				})
			}
			for side := range 2 {
				background("board move", func() (string, map[string]any) {
					gap := rand.IntN(2)
					return pick(cards[side]), map[string]any{"rank": map[string]any{"after": anchors[side][gap], "before": anchors[side][gap+1]}}
				})
				background("change of parent", func() (string, map[string]any) { return pick(allMiddles), map[string]any{"parent": pick(allParents)} })
				background("change of blocker", func() (string, map[string]any) {
					return pick(allParents), map[string]any{"blocked_by": []string{pick(anchors[1-side])}}
				})
				background("status", func() (string, map[string]any) {
					return pick(allParents), map[string]any{"status": pick([]string{"todo", "in_progress", "done"})}
				})
				background("priority", func() (string, map[string]any) {
					return pick(slices.Concat(allMiddles, cards[side])), map[string]any{"priority": rand.IntN(4)}
				})
			}
			writers.Wait()

			name := row.name
			for _, kind := range slices.Sorted(maps.Keys(count.codes)) {
				fmt.Printf("LOOK [%s] %s: %v, the longest %s\n", name, kind, count.codes[kind], count.longest[kind].Round(time.Millisecond))
			}
			for _, what := range slices.Sorted(maps.Keys(count.sample)) {
				fmt.Printf("LOOK [%s] SAID %s: %s\n", name, what, strings.ReplaceAll(count.sample[what], "\n", " "))
			}
			pool := builds.database.Pool
			type stored struct {
				Key, Title, Project, Parent, Blockers string
				Links                                 int
			}
			rows, err := pool.Query(ctx, `select i.key, i.title, i.project_key, coalesce(i.parent_key, ''),
				coalesce((select string_agg(l.target_key, ',') from issue_links l where l.issue_key = i.key and l.kind = 'blocked_by'), ''),
				(select count(*) from issue_external_links x where x.issue_key = i.key)::int
				from issues i where i.project_key = any($1) and i.title like 'Look %'`, projects)
			if err != nil {
				t.Fatal(err)
			}
			issues, err := pgx.CollectRows(rows, pgx.RowToStructByPos[stored])
			if err != nil {
				t.Fatal(err)
			}
			byTitle, byKey := map[string][]stored{}, map[string]stored{}
			for _, issue := range issues {
				byTitle[issue.Title] = append(byTitle[issue.Title], issue)
				byKey[issue.Key] = issue
			}
			lost, twice, wrong, unasked := 0, 0, 0, 0
			imports := map[int]map[string]bool{}
			for _, made := range created {
				found := byTitle[made.title]
				switch {
				case made.number > 0:
					if made.status/100 == 2 {
						if imports[made.number] == nil {
							imports[made.number] = map[string]bool{}
						}
						imports[made.number][made.key] = true
						if _, held := byKey[made.key]; !held {
							lost++
						}
					}
					if len(found) > 1 {
						twice++
					}
				case made.status == http.StatusCreated:
					switch {
					case len(found) == 0:
						lost++
					case len(found) > 1:
						twice++
					case found[0].Key != made.key || found[0].Parent != made.parent || found[0].Blockers != made.blocker || found[0].Project != made.project:
						wrong++
						fmt.Printf("LOOK [%s] WRONG asked %+v stored %+v\n", name, made, found[0])
					}
				case made.status != 0 && len(found) > 0:
					unasked++
					fmt.Printf("LOOK [%s] REFUSED BUT STORED %+v stored %+v\n", name, made, found[0])
				}
			}
			split := 0
			for _, keys := range imports {
				if len(keys) != 1 {
					split++
				}
			}
			one1 := func(statement string, args ...any) (text string) {
				if err := pool.QueryRow(ctx, statement, args...).Scan(&text); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
				return text
			}
			fmt.Printf("LOOK [%s] stored: %d new issues of %d sent; lost %d, stored twice %d, with other values %d, refused but stored %d; %d GitHub issues imported, %d of them as more than one issue\n",
				name, len(issues), len(created), lost, twice, wrong, unasked, len(imports), split)
			fmt.Printf("LOOK [%s] numbers (issues, highest, next): %s; GitHub links held by two issues: %s; created events per new issue not 1: %s\n", name,
				one1(`select string_agg(p.key || ' ' || n.held || ' ' || n.top || ' ' || p.next_number, '; ') from projects p,
					lateral (select count(*) held, max(number) top from issues where project_key = p.key) n where p.key = any($1)`, projects),
				one1(`select count(*)::text from (select url from issue_external_links group by url having count(*) > 1) two`),
				one1(`select count(*)::text from issues i where i.project_key = any($1) and (select count(*) from events e where e.issue_key = i.key and e.type = 'issue.created') <> 1`, projects))
			fmt.Printf("LOOK [%s] PostgreSQL counted %s deadlocks; the servers logged %d and %d\n", name,
				one1(`select pg_stat_force_next_flush()::text || deadlocks::text from pg_stat_database where datname = current_database()`),
				len(loggedDeadlocks(one.Output.String())), len(loggedDeadlocks(two.Output.String())))
			lookDeadlocks(t, pool, name, projects)
			for side, process := range map[string]*dispatchProcess{"one": one, "two": two} {
				said := map[string]int{}
				message := regexp.MustCompile(`(?:level=(?:WARN|ERROR) msg=("(?:[^"\\]|\\.)*"|\S+)|"severity":"(?:WARNING|ERROR)","message":("(?:[^"\\]|\\.)*"))`)
				for line := range strings.Lines(process.Output.String()) {
					if strings.Contains(line, "API handler failed") || strings.Contains(line, "40P01") {
						fmt.Printf("LOOK [%s] WHOLE %s %.900s\n", name, side, strings.TrimSpace(line))
					}
					if found := message.FindStringSubmatch(line); found != nil {
						said[fmt.Sprintf("%.120s", found[1]+found[2])]++
					}
				}
				for _, what := range slices.Sorted(maps.Keys(said)) {
					fmt.Printf("LOOK [%s] LOG %s %dx %s\n", name, side, said[what], what)
				}
			}
			if lost+twice+wrong+unasked+split > 0 {
				t.Errorf("lost %d, twice %d, wrong %d, refused but stored %d, split imports %d", lost, twice, wrong, unasked, split)
			}
		})
	}
}

var lookLock = regexp.MustCompile(`advisory lock \[(\d+),(\d+),(\d+),(\d+)\]`)

// lookDeadlocks prints what PostgreSQL logged of each deadlock of this database, with the names of the locks.
func lookDeadlocks(t *testing.T, pool *store.Pool, name string, projects []string) {
	t.Helper()
	var database string
	if err := pool.QueryRow(t.Context(), `select oid::text from pg_database where datname = current_database()`).Scan(&database); err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query(t.Context(), `
		with names as (
			select unnest(array['project:' || p, 'issue-rank:' || p, p]) as name from unnest($1::text[]) p
			union all
			select unnest(array['issue:' || p || '-' || n, p || '-' || n]) from unnest($1::text[]) p, generate_series(1, 3000) n
		) select (case when hashtext(name) < 0 then hashtext(name)::bigint + 4294967296 else hashtext(name)::bigint end)::text || ' ' || name from names`, projects)
	if err != nil {
		t.Fatal(err)
	}
	pairs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}
	for _, pair := range pairs {
		hash, of, _ := strings.Cut(pair, " ")
		names[hash] = of
	}
	logs, _ := filepath.Glob(filepath.Join(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), "postgres-*.log"))
	fmt.Printf("LOOK [%s] %d PostgreSQL logs at %q\n", name, len(logs), os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"))
	for _, path := range logs {
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(text), "\n")
		for at, line := range lines {
			if !strings.Contains(line, "deadlock detected") {
				continue
			}
			for _, detail := range lines[at:min(at+16, len(lines))] {
				if detail != line && !strings.Contains(detail, "rocess ") && !strings.Contains(detail, "STATEMENT") && !strings.Contains(detail, "CONTEXT") {
					continue
				}
				detail = lookLock.ReplaceAllStringFunc(detail, func(lock string) string {
					part := lookLock.FindStringSubmatch(lock)
					if part[1] != database {
						return lock + " of another database"
					}
					if of := names[part[3]]; of != "" {
						return "LOCK<" + of + ">"
					}
					return lock
				})
				fmt.Printf("LOOK [%s] PG %.420s\n", name, strings.TrimSpace(detail))
			}
		}
	}
}
