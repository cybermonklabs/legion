package engine_test

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const multiKeyTasks = 200

func processPlans(seed uint64) [][]engine.Key {
	rng := rand.New(rand.NewPCG(seed, 0))
	keys := []engine.Key{engine.Tree("a"), engine.Tree("b"), engine.Tree("c"), engine.Tree("d")}
	plans := make([][]engine.Key, multiKeyTasks)
	for i := range plans {
		for _, index := range rng.Perm(len(keys))[:1+rng.IntN(3)] {
			plans[i] = append(plans[i], keys[index])
		}
	}
	return plans
}

// Each worker is a separate process with its own engine and pool. It queues tasks in a known
// order and waits for the parent before allowing any transaction to finish.
func TestMultiKeyWorker(t *testing.T) {
	t.Parallel()
	dsn := os.Getenv("LEGION_ENGINE_TEST_DSN")
	if dsn == "" {
		t.Skip("worker is started by TestMultiKeyTasksKeepOneOrderAndNeverDeadlock")
	}
	id, err := strconv.Atoi(os.Getenv("LEGION_ENGINE_TEST_ID"))
	if err != nil {
		t.Fatal(err)
	}
	seed, err := strconv.ParseUint(os.Getenv("LEGION_ENGINE_TEST_SEED"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	e := newEngine(t, engine.Config{Pool: st.PG(), Workers: 4})
	plans := processPlans(seed)
	gate := make(chan struct{})
	wait := submitInOrder(t, e, len(plans), func(seq int) engine.Task {
		return engine.Task{
			Name: fmt.Sprintf("process %d task %d", id, seq), Keys: plans[seq], Root: engine.NoTree(),
			Open: engine.Write(st.PG(), func(ctx context.Context, tx pg.Tx, _ engine.Turn) (engine.Outcome, error) {
				<-gate
				for _, key := range plans[seq] {
					if _, err := tx.Exec(ctx, pg.Write(`insert into process_order (k, engine_id, seq) values ($1, $2, $3)`, key.String(), id, seq)); err != nil {
						return engine.Outcome{}, err
					}
				}
				return engine.Outcome{}, nil
			}),
		}
	})
	fmt.Println("ENGINE_READY")
	if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	close(gate)
	wait(60 * time.Second)
}

// Two processes share a PostgreSQL database, not an in-process scheduler. The record of every
// committed key must keep each process's submission order, and all 400 transactions must finish.
func TestMultiKeyTasksKeepOneOrderAndNeverDeadlock(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	dsn := testpg.Clone(t, "legion_engine_process")
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if _, err := st.Pool().Exec(ctx, `create table process_order (id bigint generated always as identity primary key, k text not null, engine_id int not null, seq int not null)`); err != nil {
		t.Fatal(err)
	}
	seed := uint64(time.Now().UnixNano())
	t.Logf("seed %d", seed)
	type worker struct {
		cmd    *exec.Cmd
		in     io.WriteCloser
		output *bytes.Buffer
		ready  <-chan error
	}
	workers := make([]worker, 2)
	for id := range workers {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMultiKeyWorker$", "-test.timeout=80s")
		cmd.Env = append(os.Environ(), "LEGION_ENGINE_TEST_DSN="+dsn, fmt.Sprintf("LEGION_ENGINE_TEST_ID=%d", id), fmt.Sprintf("LEGION_ENGINE_TEST_SEED=%d", seed+uint64(id)))
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		output := new(bytes.Buffer)
		cmd.Stderr = output
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		ready := make(chan error, 1)
		go func() {
			reader := bufio.NewReader(out)
			line, err := reader.ReadString('\n')
			if err == nil && line != "ENGINE_READY\n" {
				err = fmt.Errorf("unexpected worker output %q", line)
			}
			ready <- err
			_, _ = io.Copy(io.Discard, reader)
		}()
		workers[id] = worker{cmd, in, output, ready}
	}
	for id, w := range workers {
		if err := testwait.Receive(t, fmt.Sprintf("worker %d queues its tasks", id), w.ready); err != nil {
			t.Fatalf("worker %d: %v", id, err)
		}
	}
	for _, w := range workers {
		if _, err := io.WriteString(w.in, "run\n"); err != nil {
			t.Fatal(err)
		}
		_ = w.in.Close()
	}
	for id, w := range workers {
		if err := w.cmd.Wait(); err != nil {
			t.Fatalf("worker %d failed: %v\n%s", id, err, w.output.String())
		}
	}
	want := map[string]int{}
	for id := range workers {
		for _, keys := range processPlans(seed + uint64(id)) {
			for _, key := range keys {
				want[fmt.Sprintf("%d/%s", id, key)]++
			}
		}
	}
	rows, err := st.Pool().Query(ctx, `select k, engine_id, seq from process_order order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	last, got := map[string]int{}, map[string]int{}
	for rows.Next() {
		var key string
		var id, seq int
		if err := rows.Scan(&key, &id, &seq); err != nil {
			t.Fatal(err)
		}
		name := fmt.Sprintf("%d/%s", id, key)
		if got[name] > 0 && seq <= last[name] {
			t.Fatalf("%s: task %d followed %d (seed %d)", name, seq, last[name], seed)
		}
		last[name], got[name] = seq, got[name]+1
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for name, count := range want {
		if got[name] != count {
			t.Errorf("%s has %d rows, want %d", name, got[name], count)
		}
	}
}
