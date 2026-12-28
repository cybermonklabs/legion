//go:build catchupload

package loadrun

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// fullPipeRows are far more rows than a pipe holds that nobody reads. It keeps the process that writes them waiting, as a
// disk does that stands still.
const fullPipeRows = 20_000

// fullRowPipe makes the table lost of process a pipe in dir. The answer reads the first column of each row, and what it
// reads first is the head of the table: the write of the rows is then under way.
func fullRowPipe(t *testing.T, dir, process string) *bufio.Scanner {
	t.Helper()
	path := filepath.Join(dir, "lost-"+process+".tsv")
	must(0, syscall.Mkfifo(path, 0o600))
	pipe := must(os.OpenFile(path, os.O_RDWR, 0))
	t.Cleanup(func() { _ = pipe.Close() })
	return bufio.NewScanner(pipe)
}

// fullReadRows takes the rows out of the pipe until the last of count is there or none comes any more.
func fullReadRows(t *testing.T, lines *bufio.Scanner, count int) {
	t.Helper()
	got := make(chan string, count)
	go func() {
		for lines.Scan() {
			first, _, _ := strings.Cut(lines.Text(), "\t")
			got <- first
		}
	}()
	for i := range count {
		select {
		case first := <-got:
			if first != strconv.Itoa(i) {
				t.Fatalf("row %d of the table is the one that was noted as %s", i, first)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("the table has %d of the %d rows that were noted", i, count)
		}
	}
}

// TestFullRowsGoOn notes a row while the disk stands still in the middle of the ones before it.
func TestFullRowsGoOn(t *testing.T) {
	dir := t.TempDir()
	lines := fullRowPipe(t, dir, "rules")
	rows := &fullRows{dir: dir, process: "rules", files: map[string]*fullTable{}}
	for i := range fullPipeRows {
		rows.row("lost", i, i, i, i)
	}
	var writes sync.WaitGroup
	writes.Go(rows.flush)
	if !lines.Scan() {
		t.Fatal(lines.Err())
	}
	noted := make(chan struct{})
	go func() {
		rows.row("lost", fullPipeRows, 0, 0, 0)
		close(noted)
	}()
	select {
	case <-noted:
	case <-time.After(5 * time.Second):
		t.Error("a row waits for the disk")
	}
	writes.Go(rows.flush)
	fullReadRows(t, lines, fullPipeRows+1)
	writes.Wait()
}

// TestFullRowsOpen notes the first row of a table while the disk keeps its new file waiting, as a pipe does that has no
// reader yet.
func TestFullRowsOpen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lost-rules.tsv")
	must(0, syscall.Mkfifo(path, 0o600))
	rows := &fullRows{dir: dir, process: "rules", files: map[string]*fullTable{}}
	noted := make(chan struct{})
	go func() {
		rows.row("lost", 0, 0, 0, 0)
		close(noted)
	}()
	select {
	case <-noted:
	case <-time.After(5 * time.Second):
		t.Error("the first row of a table waits for the disk")
	}
	pipe := must(os.OpenFile(path, os.O_RDWR, 0))
	defer func() { _ = pipe.Close() }()
	<-noted
	rows.flush()
	lines := bufio.NewScanner(pipe)
	if !lines.Scan() {
		t.Fatal(lines.Err())
	}
	fullReadRows(t, lines, 1)
}

// TestFullRowsProcess is the writer of TestFullRowsKept, and does nothing in an ordinary run.
func TestFullRowsProcess(t *testing.T) {
	dir := os.Getenv("FULL_ROWS_KEPT")
	if dir == "" {
		return
	}
	w := &fullWriter{rows: newFullRows(dir, "kept")}
	for i := range fullPipeRows {
		w.rows.row("lost", i, i, i, i)
	}
	go w.rows.flush()
	_, _ = os.Stdout.WriteString(plainReady + "\n")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	w.rows.row("lost", fullPipeRows, 0, 0, 0)
	w.stand()
}

// TestFullRowsKept kills a writer that stood still in the middle of a write of its rows. Each row that it had noted is in
// the table.
func TestFullRowsKept(t *testing.T) {
	dir := t.TempDir()
	lines := fullRowPipe(t, dir, "kept")
	writer := startPlainProcess(t, "kept", "TestFullRowsProcess", dir, "FULL_ROWS_KEPT="+dir)
	if !lines.Scan() {
		t.Fatal(lines.Err())
	}
	must(writer.input.Write([]byte("\n")))
	stands := func(within time.Duration) bool {
		for until := time.Now().Add(within); time.Now().Before(until); time.Sleep(10 * time.Millisecond) {
			stat := must(os.ReadFile("/proc/" + strconv.Itoa(writer.cmd.Process.Pid) + "/stat"))
			if _, after, _ := strings.Cut(string(stat), ") "); strings.HasPrefix(after, "T") {
				return true
			}
		}
		return false
	}
	// A writer that does not wait for its rows stands still while the pipe is full, and what it had not written is lost.
	kill := func() {
		writer.signal(t, syscall.SIGKILL)
		<-writer.ended
	}
	if stands(500 * time.Millisecond) {
		kill()
		fullReadRows(t, lines, fullPipeRows+1)
		return
	}
	var read sync.WaitGroup
	read.Go(func() {
		if !stands(20 * time.Second) {
			t.Error("the writer does not stand still once its rows are written")
		}
		kill()
	})
	fullReadRows(t, lines, fullPipeRows+1)
	read.Wait()
}

func TestFullReportRowWrites(t *testing.T) {
	r := fullRulesRun(t)
	from := time.Now()
	for process, writes := range map[string][][2]float64{"writer01": {{-1, 5}, {1, 0.2}, {2, 0.3}, {10, 7}}, "driver": {{1, 9}}} {
		rows := newFullRows(r.rowsDir, process+"-of-the-rules")
		for _, each := range writes {
			rows.row("rows-written", fullSeconds(from, each[0]), int(each[1]*1e9))
		}
		rows.close()
	}
	r.reportRowWrites("rules", from, fullSeconds(from, 10))
	if len(r.checks) != 2 || r.checks[0].Got != 0.3 || r.checks[1].Got != 0.5 {
		t.Errorf("the longest of two writes is 0.3 s and both take 0.5 s, and the report says %+v", r.checks)
	}
}
