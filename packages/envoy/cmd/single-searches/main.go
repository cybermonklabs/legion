//go:build testhooks

// Command single-searches times whole searches of this build on a database that exists: one search at a time, by servers
// whose sessions are read only. It writes numbers alone, never a text, a word or a project's key.
package main

import (
	"context"
	_ "embed"
	"fmt"
	"io"
	"log/slog"
	"os"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const usageText = `usage: single-searches try | run
  try  one search of each kind in each form, once untimed and once timed, then the end: shows that everything is there
  run  SINGLE_EACH searches of each kind in each form, once untimed and then in SINGLE_ROUNDS timed rounds
It reads DATABASE_URL, and writes nothing to that database. Each of these settings may be left out:
  SINGLE_MINUTES  the time after which no search starts (run: 75, try: 10); the program ends at most two minutes later
  SINGLE_EACH     searches of each kind (run: 100)
  SINGLE_ROUNDS   timed rounds (run: 2)
  SINGLE_FORMS    forms to run, with commas (all that the database can serve)
  SINGLE_SHARES   shares of every, one-large and one-small in the mixture (68,31,1)
  SINGLE_SEED     the draw of the searches (9502)
  SINGLE_EMBED_MS how long the stand-in of the embedding waits (400)
  SINGLE_WORDS_ONLY any value: search by words alone
Times are in milliseconds. In the form off the page holds the search by meaning too. In the form on, walks is what the search still waited for
its graph walks once its words and the embedding were there, slowest_walk is the slowest single walk, and second is the second round.
exit 0: every search ran. 3: a search was stopped or failed, or the time ran out. 4: something is missing. 1: another fault.
`

// forms are the servers that the program compares. A second form of the read by words is one more entry here.
var forms = []struct {
	name string
	// graphs says that the form finds items by meaning in the new tables.
	graphs bool
	set    func(*apitest.SearchTestOptions)
}{
	{"off", false, func(*apitest.SearchTestOptions) {}},
	{"on", true, func(o *apitest.SearchTestOptions) { o.MeaningVectorArms = core.MeaningVectorArmsOn }},
}

//go:embed draw-searches.sql
var drawSQL string

func number(name string, otherwise int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil && n >= 0 {
		return n
	}
	return otherwise
}

var (
	field = regexp.MustCompile(`^(?:-|-?\d+(?:\.\d+)?(?:kB|MB|GB|TB|ms|s|min)?|\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ|[0-9a-f]{12}|SQLSTATE_\w{5})$`)
	name  = regexp.MustCompile(`^[a-z][a-z0-9_]{0,40}$`)
	said  = func() map[string]bool {
		known := map[string]bool{}
		for _, one := range strings.Fields(`every one-large one-small mixed all wide narrow author builtin one-wide one-narrow one-author none on off auto try run yes no proc busy warm first timed
			ok canceled by_words no_embedding in_part marked failed not_reached ran hard_stop words embed walks slowest_walk second page whole cpu io
			busy_less_io unknown search_word_changes session_rule_parallel_safe meaning_vectors embeddings search_items issue ask message`) {
			known[one] = true
		}
		for _, form := range forms {
			known[form.name] = true
		}
		return known
	}()
)

// say writes one line of the result. A line that holds anything but names, numbers and times stays unwritten.
func say(what string, fields ...any) {
	line := what
	for i := 0; i+1 < len(fields); i += 2 {
		value := fmt.Sprint(fields[i+1])
		if f, ok := fields[i+1].(float64); ok {
			value = strconv.FormatFloat(f, 'f', 1, 64)
		}
		if key := fmt.Sprint(fields[i]); !name.MatchString(key) || !said[value] && !field.MatchString(value) {
			fmt.Printf("STAYS: a field of a line %s has another form\n", what)
			return
		}
		line += fmt.Sprintf(" %s=%s", fields[i], value)
	}
	fmt.Println(line)
}

// code is all that a line may hold of an error: its text can name a project's table, or a word of a search.
func code(err error) string {
	if err == nil {
		return "no error"
	}
	if os.Getenv("SINGLE_WHOLE_ERRORS") != "" {
		return err.Error()
	}
	return strings.TrimSpace(regexp.MustCompile(`SQLSTATE \w+`).FindString(err.Error()) + fmt.Sprintf(" %T", err))
}

func leave(exit int, format string, args ...any) {
	fmt.Printf(format+"\n", args...)
	os.Exit(exit)
}

func flagged(is bool) int {
	if is {
		return 1
	}
	return 0
}

func main() {
	if len(os.Args) != 2 || os.Args[1] != "try" && os.Args[1] != "run" {
		fmt.Fprint(os.Stderr, usageText)
		os.Exit(2)
	}
	address := os.Getenv("DATABASE_URL")
	if address == "" {
		leave(4, "DATABASE_URL is missing")
	}
	accesslog.SetOutput(io.Discard)
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	if os.Getenv("SINGLE_LOOKED") == "" {
		time.AfterFunc(5*time.Minute, func() { leave(3, "end state=hard_stop") })
		look(address)
	}
	minutes := number("SINGLE_MINUTES", map[string]int{"try": 10, "run": 75}[os.Args[1]])
	until := time.Now().Add(time.Duration(minutes) * time.Minute)
	time.AfterFunc(time.Until(until)+2*time.Minute, func() { leave(3, "end state=hard_stop") })
	testing.Main(func(string, string) (bool, error) { return true, nil }, []testing.InternalTest{{Name: "single searches", F: func(t *testing.T) {
		measure(t, address, os.Args[1] == "try", until)
	}}}, nil, nil)
}

// look reads what the database has, says it, and starts the program anew: the server's statements are made before main runs, so what
// they must leave out has to stand in the environment of a new process.
func look(address string) {
	ctx := context.Background()
	db, err := pgx.Connect(ctx, address)
	if err != nil {
		leave(4, "open the database: %s", code(err))
	}
	for _, setting := range []string{"set default_transaction_read_only = on", "set statement_timeout = '2min'", "set client_connection_check_interval = '1s'"} {
		if _, err := db.Exec(ctx, setting); err != nil {
			leave(4, "open the database: %s", code(err))
		}
	}
	var version int
	var changes, vectors, safe, done, queued bool
	var large, small, items, listed, notes int64
	if err := db.QueryRow(ctx, `select current_setting('server_version_num')::int, to_regclass('public.search_word_changes') is not null, to_regclass('public.meaning_vectors') is not null,
		(select bool_and(proparallel = 's') from pg_proc where pronamespace = 'public'::regnamespace and proname in ('session_clause_visible', 'session_content_visible')),
		exists (select from public.search_items_queue), (select count(*) from (select from public.search_items_unwritten limit 5001) noted)`).Scan(&version, &changes, &vectors, &safe, &queued, &notes); err != nil {
		leave(4, "read what the database has: %s", code(err))
	}
	if err := db.QueryRow(ctx, `select count(*) filter (where items >= $1), count(*) filter (where items between 1 and $1 - 1), coalesce(sum(items), 0), count(*) filter (where listed) from public.search_word_projects`, core.SearchKeywordListWideRows).Scan(&large, &small, &items, &listed); err != nil {
		leave(4, "read the projects' counts: %s", code(err))
	}
	commit := os.Getenv("LOADTEST_CLUSTER_COMMIT")
	say("head", "at", time.Now().UTC().Format(time.RFC3339), "commit", commit[:min(12, len(commit))]+map[bool]string{true: "-"}[commit == ""], "server_version", version)
	say("projects", "one_large", large, "one_small", small, "counted_items", items, "counts_not_ready", listed, "rows_wait_to_be_indexed", flagged(queued), "rows_noted_unwritten", notes)
	say("has", "name", "search_word_changes", "there", flagged(changes))
	say("has", "name", "session_rule_parallel_safe", "there", flagged(safe))
	environment := append(os.Environ(), "SINGLE_LOOKED=1")
	if !changes {
		environment = append(environment, "SINGLE_NO_WORD_CHANGES=1")
	}
	if vectors {
		if done, err = store.ReadMeaningVectorsFillDone(ctx, db); err != nil {
			leave(4, "read whether the new tables are filled: %s", code(err))
		}
		graphs, err := store.ReadMeaningVectorIndexes(ctx, db, nil)
		if err != nil {
			leave(4, "read the graphs: %s", code(err))
		}
		loaded, blocks := 0, int64(0)
		for _, graph := range graphs {
			loaded, blocks = loaded+flagged(graph.Resident), blocks+graph.Blocks
		}
		var rows int64
		if err := db.QueryRow(ctx, `select coalesce(sum(greatest(c.reltuples, 0)), 0)::bigint from pg_inherits h join pg_class c on c.oid = h.inhrelid where h.inhparent = 'public.meaning_vectors'::regclass`).Scan(&rows); err != nil {
			leave(4, "read the size of the new tables: %s", code(err))
		}
		say("has", "name", "meaning_vectors", "there", 1, "rows_estimated", rows, "filled", flagged(done), "graphs", len(graphs), "graphs_noted_in_memory", loaded, "graphs_gb", float64(blocks)*8192/1e9)
		environment = append(environment, fmt.Sprintf("SINGLE_GRAPHS=%d", len(graphs)))
		if !done {
			environment = append(environment, "SINGLE_FILL_DONE=1")
		}
		if loaded < len(graphs) {
			environment = append(environment, "SINGLE_ALL_GRAPHS=1")
		}
		say("treated", "filled", 1, "graphs_noted_in_memory", len(graphs))
	} else {
		say("has", "name", "meaning_vectors", "there", 0)
	}
	rows, err := db.Query(ctx, `select name, setting || case when unit in ('8kB', 'kB', 'ms', 's', 'min', 'MB') and unit <> '8kB' then unit else '' end, coalesce(unit = '8kB', false) from pg_settings
		where name in ('max_parallel_workers', 'max_parallel_workers_per_gather', 'max_worker_processes', 'shared_buffers', 'work_mem', 'effective_cache_size', 'random_page_cost', 'track_io_timing', 'max_locks_per_transaction', 'jit', 'huge_pages_status') order by name`)
	if err != nil {
		leave(4, "read the settings: %s", code(err))
	}
	var key, value string
	var pages bool
	if _, err := pgx.ForEachRow(rows, []any{&key, &value, &pages}, func() error {
		if n, err := strconv.ParseInt(value, 10, 64); pages && err == nil {
			value = fmt.Sprintf("%dMB", n/128)
		}
		say("setting", key, value)
		return nil
	}); err != nil {
		leave(4, "read the settings: %s", code(err))
	}
	_ = db.Close(ctx)
	program, err := os.Executable()
	if err != nil {
		leave(1, "start the program anew: %s", code(err))
	}
	err = syscall.Exec(program, os.Args, environment)
	leave(1, "start the program anew: %s", code(err))
}
