//go:build testhooks

package inbox

import (
	_ "embed"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
)

func TestMain(m *testing.M) { storetest.Main(m) }

//go:embed zz_old_every.sql
var oldEvery string

//go:embed zz_old_seen.sql
var oldSeen string

func median(times []time.Duration) float64 {
	sorted := slices.Sorted(slices.Values(times))
	middle := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return float64(sorted[middle].Microseconds()) / 1000
	}
	return float64((sorted[middle-1] + sorted[middle]).Microseconds()) / 2000
}

func TestZZTime(t *testing.T) {
	db := storetest.Open(t)
	pooled, err := db.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pooled.Exec(t.Context(), "set statement_timeout = 0"); err != nil {
		t.Fatal(err)
	}
	sizes := listseed.TestSizes()
	sizes.Sessions, sizes.SessionEvents, sizes.Asks, sizes.IssueComments, sizes.IssueEvents, sizes.DocumentComments = 10000, 20, 40, 60, 20, 20
	few := sizes.People[2]
	largest, many := few, few
	largest.Threads, largest.ThreadSessions = 412, 412
	many.Threads, many.ThreadSessions = 10000, 10000
	sizes.People = []listseed.Person{few, largest, many}
	corpus, err := listseed.Seed(t.Context(), pooled.Conn(), sizes)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pooled.Exec(t.Context(), "vacuum (analyze)"); err != nil {
		t.Fatal(err)
	}
	config := pooled.Conn().Config().Copy()
	pooled.Release()
	const rounds = 20
	state := func(when string) {
		rows, err := db.Pool.Query(t.Context(), `select format('%s live %s, changed since analyze %s, vacuum %s / auto %s, analyze %s / auto %s, pages %s, tuples %s',
			s.relname, s.n_live_tup, s.n_mod_since_analyze, s.last_vacuum::time, s.last_autovacuum::time, s.last_analyze::time, s.last_autoanalyze::time, c.relpages, c.reltuples)
			from pg_stat_user_tables s join pg_class c on c.oid = s.relid where s.relname in ('user_agents', 'user_agent_read', 'user_agent_state', 'user_agent_pin', 'user_agent_reply_read', 'comments') order by 1`)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("STATE %s at %s\n%s", when, time.Now().UTC().Format(time.TimeOnly), strings.Join(lines, "\n"))
	}
	state("after the seed")
	for index, agents := range []int{10, 412, 10000} {
		login := corpus.People[index].Login
		viewer := access.VisibilityArgument(model.Viewer{Person: login, Sees: []string{listseed.ListsProject, listseed.SecondProject}})
		for _, form := range []struct {
			name, old, fixed string
			args             []any
		}{
			{"no private project", oldEvery, everyUserAgentStates, []any{login, login, nil}},
			{"one private project", oldSeen, seenUserAgentStates, []any{login, login, nil, viewer}},
		} {
			held := strings.Replace(form.fixed, "direct_marks as (", "direct_marks as materialized (", 1)
			if held == form.fixed {
				t.Fatal("the fixed form has no list to hold")
			}
			conn, err := pgx.ConnectConfig(t.Context(), config)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Exec(t.Context(), "set statement_timeout = 0"); err != nil {
				t.Fatal(err)
			}
			builds := []struct{ name, text string }{{"main", form.old}, {"fixed", form.fixed}, {"held", held}}
			took, answer := map[string][]time.Duration{}, map[string]string{}
			literal := func(text string) string {
				for index, arg := range form.args {
					value := "null"
					if said, ok := arg.(string); ok {
						value = store.QuoteLiteral(said)
					}
					text = strings.ReplaceAll(text, fmt.Sprintf("$%d", index+1), value)
				}
				return text
			}
			for round := range rounds {
				if agents == 10000 && round < 8 {
					state(fmt.Sprintf("before round %d", round))
					for _, build := range builds {
						rows, err := db.Pool.Query(t.Context(), "explain "+literal(build.text))
						if err != nil {
							t.Fatal(err)
						}
						lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
						if err != nil {
							t.Fatal(err)
						}
						t.Logf("PLANNED round %d, %s, %s\n%s", round, form.name, build.name, strings.Join(lines, "\n"))
					}
				}
				turn := slices.Clone(builds)
				if round%2 == 1 {
					slices.Reverse(turn)
				}
				for _, build := range turn {
					began := time.Now()
					rows, err := conn.Query(t.Context(), build.text, form.args...)
					if err != nil {
						t.Fatal(err)
					}
					read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
						values, err := row.Values()
						return fmt.Sprint(values...), err
					})
					if err != nil {
						t.Fatal(err)
					}
					took[build.name] = append(took[build.name], time.Since(began))
					t.Logf("ROUND %d, agents=%d, %s, %s: %.1f ms", round, agents, form.name, build.name, float64(time.Since(began).Microseconds())/1000)
					answer[build.name] = strings.Join(read, "\n")
				}
			}
			for _, build := range builds {
				times := took[build.name]
				t.Logf("TIME agents=%d, %s, %-5s: median of %d %8.1f ms, first five %8.1f, later %8.1f, least %8.1f, most %8.1f; rows %d, answer as main %t",
					agents, form.name, build.name, len(times), median(times), median(times[:5]), median(times[5:]),
					median([]time.Duration{slices.Min(times)}), median([]time.Duration{slices.Max(times)}),
					strings.Count(answer[build.name], "\n")+1, answer[build.name] == answer["main"])
			}
			for _, plan := range []string{"force_custom_plan", "force_generic_plan"} {
				if _, err := conn.Exec(t.Context(), "set plan_cache_mode = "+plan); err != nil {
					t.Fatal(err)
				}
				for _, build := range builds {
					rows, err := conn.Query(t.Context(), "explain (analyze, buffers, timing off) "+build.text, form.args...)
					if err != nil {
						t.Fatal(err)
					}
					lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
					if err != nil {
						t.Fatal(err)
					}
					t.Logf("PLAN agents=%d, %s, %s, %s\n%s", agents, form.name, plan, build.name, strings.Join(lines, "\n"))
				}
			}
			if err := conn.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
}
