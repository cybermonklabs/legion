package bzltestutil

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type hostedRow struct {
	Case     string  `json:"case"`
	Status   string  `json:"status"`
	Seconds  float64 `json:"seconds"`
	Wait     float64 `json:"wait"`
	Complete bool    `json:"complete"`
}

func readHostedRows(t *testing.T, r io.Reader) ([]hostedRow, bool) {
	t.Helper()
	var rows []hostedRow
	dec := json.NewDecoder(r)
	for {
		var row hostedRow
		if err := dec.Decode(&row); err == io.EOF {
			return rows, false
		} else if err != nil {
			t.Fatal(err)
		}
		if row.Complete {
			if err := dec.Decode(&row); err != io.EOF {
				t.Fatalf("data after completion marker: %v", err)
			}
			return rows, true
		}
		if row.Case == "" || row.Wait < 0 || row.Wait > row.Seconds {
			t.Fatalf("invalid case record: %+v", row)
		}
		rows = append(rows, row)
	}
}

func TestHostedClockFrameOrderReplay(t *testing.T) {
	root := os.Getenv("HOSTED_CLOCK_ROOT")
	outPath := os.Getenv("HOSTED_CLOCK_REPLAY")
	if root == "" || outPath == "" {
		t.Fatal("missing replay input or output")
	}
	logs, err := filepath.Glob(filepath.Join(root, "mp-*", "cap-stack-mp-*-evidence", "testlogs", "packages", "envoy", "cmd", "dispatch", "dispatch_multiprocess_test", "shard_*_of_16", "test.log"))
	if err != nil || len(logs) != 48 {
		t.Fatalf("UNKNOWN: found %d shard logs rather than 48: %v", len(logs), err)
	}
	file, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	enc := json.NewEncoder(file)
	casesByTrial := map[string]int{}
	for _, path := range logs {
		dir := filepath.Dir(path)
		reports, err := filepath.Glob(filepath.Join(dir, "test.outputs", "casecap", "go-*.jsonl"))
		if err != nil || len(reports) != 1 {
			t.Fatalf("UNKNOWN: expected one original report at %s; got %d: %v", dir, len(reports), err)
		}
		original, err := os.ReadFile(reports[0])
		if err != nil {
			t.Fatal(err)
		}
		orig, complete := readHostedRows(t, bytes.NewReader(original))
		if !complete || len(orig) == 0 {
			t.Fatalf("UNKNOWN: empty or incomplete original report %s", reports[0])
		}
		log, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		var records bytes.Buffer
		c := NewConverter(io.Discard, "dispatch", Timestamp)
		c.caseCap = newCaseCap(&records, false)
		start := time.Unix(0, 0)
		now := start
		c.caseCap.now = func() time.Time { return now }
		lines := bufio.NewScanner(log)
		lines.Buffer(make([]byte, 64*1024), 4<<20)
		frame, waits := 0, 0
		blocked := make(map[string][]int)
		for lines.Scan() {
			line := lines.Bytes()
			if len(line) == 0 || line[0] != '\x16' {
				continue
			}
			frame++
			if bytes.HasPrefix(line, []byte("\x16=== WAIT  ")) {
				waits++
			}
			now = start.Add(time.Duration(frame) * time.Millisecond)
			c.Write(append(line, '\n'))
			for name, test := range c.caseCap.active {
				if test.blocked {
					blocked[name] = append(blocked[name], frame)
				}
			}
		}
		if err := lines.Err(); err != nil {
			t.Fatal(err)
		}
		if err := log.Close(); err != nil {
			t.Fatal(err)
		}
		c.Close()
		if frame == 0 {
			t.Fatalf("UNKNOWN: %s has no framed lines", path)
		}
		if err := c.caseCap.finish(true); err != nil {
			t.Fatalf("%s (%d frames): %v", path, frame, err)
		}
		replayed, complete := readHostedRows(t, &records)
		if !complete || len(replayed) != len(orig) {
			t.Fatalf("%s: replay produced %d records; expected %d", path, len(replayed), len(orig))
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			t.Fatal(err)
		}
		casesByTrial[rel[:4]] += len(orig)
		for i, row := range replayed {
			if row.Case != orig[i].Case || row.Status != orig[i].Status {
				t.Fatalf("%s: replay %s/%s differs from original %s/%s", path, row.Case, row.Status, orig[i].Case, orig[i].Status)
			}
			if err := enc.Encode(struct {
				Path          string    `json:"path"`
				Original      hostedRow `json:"original"`
				Frames        int       `json:"frames"`
				WaitFrames    int       `json:"wait_frames"`
				BlockedFrames []int     `json:"blocked_frames"`
			}{rel, orig[i], frame, waits, blocked[row.Case]}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, trial := range []string{"mp-1", "mp-2", "mp-3"} {
		if count := casesByTrial[trial]; count != 71 {
			t.Fatalf("UNKNOWN: %s had %d case records, want 71", trial, count)
		}
	}
}
