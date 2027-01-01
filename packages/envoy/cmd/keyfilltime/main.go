package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const retryAfter = 5 * time.Minute

type stepTotal struct {
	Step         string         `json:"step"`
	Table        string         `json:"table"`
	Batches      int            `json:"batches"`
	WorkSeconds  float64        `json:"work_seconds"`
	LongestBatch float64        `json:"longest_batch_seconds"`
	WALBytes     int64          `json:"wal_bytes"`
	Filled       int64          `json:"filled"`
	Unsourced    int64          `json:"unsourced"`
	RolledBack   int64          `json:"transactions_rolled_back"`
	Errors       map[string]int `json:"errors_by_sqlstate,omitempty"`
	StartedAt    *time.Time     `json:"started_at"`
	DoneAt       *time.Time     `json:"done_at"`
}

type timer struct {
	database  *store.Store
	steps     map[string]*stepTotal
	current   string
	rollbacks int64
	out       string
}

func (t *timer) step(name string) *stepTotal {
	if t.steps[name] == nil {
		t.steps[name] = &stepTotal{Step: name, Errors: map[string]int{}}
	}
	return t.steps[name]
}

// batch is the store's KeyFillWait: the store calls it after each batch, on the goroutine that fills. The store
// pauses at least as long as the batch took, so an answer of 0 is a duty of 0.5 without a limit on the log.
func (t *timer) batch(ctx context.Context) store.KeyFillWait {
	return func(_ float64, _ int64, elapsed time.Duration, walBytes int64) time.Duration {
		var name string
		var filled, unsourced, rollbacks int64
		var started, done *time.Time
		err := t.database.Pool.QueryRow(ctx, `select k.table_name, coalesce(k.filled, 0), coalesce(k.unsourced, 0), k.started_at, k.done_at,
			(select xact_rollback from pg_stat_database where datname = current_database())
			from public.key_fills k where k.started_at is not null order by age(k.xmin), k.table_name limit 1`).
			Scan(&name, &filled, &unsourced, &started, &done, &rollbacks)
		if err != nil {
			fmt.Printf("%s the step of a batch was not read: SQLSTATE %s\n", stamp(), state(err))
			name = cmp.Or(t.current, "unknown")
		}
		if name != t.current && t.current != "" {
			t.say(t.current)
		}
		t.current = name
		total := t.step(name)
		total.Batches++
		total.WorkSeconds += elapsed.Seconds()
		total.LongestBatch = max(total.LongestBatch, elapsed.Seconds())
		total.WALBytes += walBytes
		if err == nil {
			total.Filled, total.Unsourced, total.StartedAt, total.DoneAt = filled, unsourced, started, done
			total.RolledBack += rollbacks - t.rollbacks
			t.rollbacks = rollbacks
		}
		return 0
	}
}

func (t *timer) say(name string) {
	s := t.step(name)
	fmt.Printf("%s step %s: %d rows, %d without a source, %d batches, %.0f s of work, longest %.2f s, %d bytes of log, %d rolled back, done %t\n",
		stamp(), name, s.Filled, s.Unsourced, s.Batches, s.WorkSeconds, s.LongestBatch, s.WALBytes, s.RolledBack, s.DoneAt != nil)
	t.save()
}

func (t *timer) save() {
	steps := slices.SortedFunc(maps.Values(t.steps), func(a, b *stepTotal) int {
		return cmp.Or(cmp.Compare(b.WorkSeconds, a.WorkSeconds), cmp.Compare(a.Step, b.Step))
	})
	body, err := json.MarshalIndent(steps, "", " ")
	if err == nil {
		err = os.WriteFile(t.out+".new", body, 0o600)
	}
	if err == nil {
		err = os.Rename(t.out+".new", t.out)
	}
	if err != nil {
		fmt.Printf("%s the totals were not written\n", stamp())
	}
}

// watch passes every record of the fill to the private log and keeps from it the names of steps and tables and the
// SQLSTATE of an error, never its text.
type watch struct {
	slog.Handler
	t *timer
}

func (w watch) Handle(ctx context.Context, record slog.Record) error {
	var table, step, code string
	record.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case "table":
			table = a.Value.String()
		case "step":
			step = a.Value.String()
		case "error":
			if err, ok := a.Value.Any().(error); ok {
				code = state(err)
			}
		}
		return true
	})
	if step != "" {
		w.t.step(step).Table = table
	}
	if code != "" {
		name := cmp.Or(w.t.current, table)
		w.t.step(name).Errors[code]++
		fmt.Printf("%s an error at step %s of table %s: SQLSTATE %s\n", stamp(), name, table, code)
	}
	return w.Handler.Handle(ctx, record)
}

func state(err error) string {
	if s := store.ReadSQLState(err).PgError(); s != nil {
		return s.Code
	}
	return "none"
}

func stamp() string { return time.Now().UTC().Format("2006-01-02T15:04:05Z") }

func main() {
	dsnFile := flag.String("dsn-file", "", "file that holds the DSN of the copy")
	private := flag.String("private-log", "", "file for the fill's own log, which can hold text of a row")
	out := flag.String("out", "", "file for the totals of each step, as JSON")
	flag.Parse()
	if *dsnFile == "" || *private == "" || *out == "" {
		flag.Usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *dsnFile, *private, *out); err != nil {
		fmt.Printf("%s ENDED WITH AN ERROR: SQLSTATE %s\n", stamp(), state(err))
		os.Exit(1)
	}
}

func run(ctx context.Context, dsnFile, private, out string) error {
	dsn, err := os.ReadFile(dsnFile)
	if err != nil {
		return err
	}
	logFile, err := os.OpenFile(private, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	raw := slog.NewJSONHandler(logFile, nil)
	slog.SetDefault(slog.New(raw))
	database, err := store.Open(ctx, strings.TrimSpace(string(dsn)))
	if err != nil {
		slog.Error("open the copy", "error", err)
		return err
	}
	defer database.Pool.Close()
	if err := database.NameKeyFillSteps(ctx); err != nil {
		slog.Error("name the steps", "error", err)
		return err
	}
	t := &timer{database: database, steps: map[string]*stepTotal{}, out: out}
	if err := database.Pool.QueryRow(ctx, `select xact_rollback from pg_stat_database where datname = current_database()`).Scan(&t.rollbacks); err != nil {
		return err
	}
	began := time.Now()
	fmt.Printf("%s the fill starts\n", stamp())
	saidPaused := false
	for {
		err := database.FillKeysInBackground(ctx, slog.New(watch{raw, t}), clock.Real(), t.batch(ctx))
		if t.current != "" {
			t.say(t.current)
		}
		switch {
		case ctx.Err() != nil:
			fmt.Printf("%s stopped from outside\n", stamp())
			return ctx.Err()
		case err == nil:
			done, err := database.KeyFillsDone(ctx)
			if err != nil {
				return err
			}
			var work float64
			for _, s := range t.steps {
				work += s.WorkSeconds
			}
			fmt.Printf("%s THE FILL ENDED: done %t, %d steps with a batch, %.0f s of work, %.0f s in all\n", stamp(), done, len(t.steps), work, time.Since(began).Seconds())
			return nil
		case errors.Is(err, store.ErrKeyFillPaused):
			if !saidPaused {
				fmt.Printf("%s the fill is paused\n", stamp())
				saidPaused = true
			}
			if err := clock.Real().Sleep(ctx, 10*time.Second); err != nil {
				return err
			}
		default:
			saidPaused = false
			slog.Error("a round of the fill failed", "error", err)
			fmt.Printf("%s a round failed: SQLSTATE %s; the next one in %s\n", stamp(), state(err), retryAfter)
			if err := clock.Real().Sleep(ctx, retryAfter); err != nil {
				return err
			}
		}
	}
}
