package bzltestutil

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

type liveLine struct {
	MS   int64
	Line []byte
}

// Review probe for PR #13379: capture a real test binary's framed stdout with
// arrival times (LIVE_BIN, LIVE_ARGS, CAPTURE_OUT), or replay a capture
// (CAPTURE_IN) through this copy's converter with the recorded clock.
func TestReviewLive(t *testing.T) {
	var lines []liveLine
	if in := os.Getenv("CAPTURE_IN"); in != "" {
		data, err := os.ReadFile(in)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &lines); err != nil {
			t.Fatal(err)
		}
	} else {
		bin := os.Getenv("LIVE_BIN")
		if bin == "" {
			t.Skip("no LIVE_BIN or CAPTURE_IN")
		}
		cmd := exec.Command(bin, strings.Fields(os.Getenv("LIVE_ARGS"))...)
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		r := bufio.NewReader(out)
		for {
			b, err := r.ReadBytes('\n')
			if len(b) > 0 {
				lines = append(lines, liveLine{time.Since(start).Milliseconds(), b})
			}
			if err != nil {
				break
			}
		}
		if err := cmd.Wait(); err != nil {
			t.Fatalf("binary: %v", err)
		}
		data, _ := json.Marshal(lines)
		if err := os.WriteFile(os.Getenv("CAPTURE_OUT"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var records bytes.Buffer
	c := NewConverter(io.Discard, "test", Timestamp)
	c.caseCap = newCaseCap(&records, false)
	base := time.Unix(0, 0)
	now := base
	c.caseCap.now = func() time.Time { return now }
	for _, l := range lines {
		now = base.Add(time.Duration(l.MS) * time.Millisecond)
		if bytes.HasPrefix(l.Line, []byte("\x16")) && !bytes.Contains(l.Line, []byte("ATTR")) {
			t.Logf("FRAME %6d ms %s", l.MS, strings.TrimSpace(string(l.Line[1:])))
		}
		c.Write(l.Line)
	}
	c.Close()
	if err := c.caseCap.finish(true); err != nil {
		t.Fatal(err)
	}
	for _, rec := range strings.Split(strings.TrimSpace(records.String()), "\n") {
		t.Logf("RECORD %s", rec)
	}
}
