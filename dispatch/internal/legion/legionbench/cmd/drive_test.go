package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The bench drives the base's build and the head's (r8.sh reads server-main.log and
// server-head.log), and a build writes its log as slog's text or as one JSON object a line, so
// readRecomputes reads the hub's recompute line in each form: the lines a local start of one tree
// wrote with one legion-view subscription, built once with each handler.
func TestReadRecomputesReadsTheTextAndTheJSONLine(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		log  string
		want []recompute
	}{
		{"server-text.stderr", []recompute{{Cause: "subscribe", ElapsedMs: 10}, {Cause: "change", ElapsedMs: 7}}},
		{"server-json.stderr", []recompute{{Cause: "subscribe", ElapsedMs: 8}, {Cause: "change", ElapsedMs: 5}}},
	} {
		path := filepath.Join("testdata", form.log)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		got, err := readRecomputes(path, 0, info.Size())
		if err != nil {
			t.Fatalf("read the recomputes of %s: %v", form.log, err)
		}
		if !slices.Equal(got, form.want) {
			t.Errorf("the recomputes of %s = %+v, want %+v", form.log, got, form.want)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var logLines []string
		for line := range strings.Lines(string(raw)) {
			if strings.Contains(line, "dispatch: delivery live recompute") {
				logLines = append(logLines, line)
			}
		}
		if len(logLines) != len(form.want) {
			t.Fatalf("%s holds %d recompute lines, want %d", form.log, len(logLines), len(form.want))
		}
		changed := strings.Replace(logLines[0], "dispatch: delivery live recompute", "not dispatch: delivery live recompute", 1)
		window := "before the window\n" + changed + logLines[0] + strings.TrimSuffix(logLines[1], "\n")
		windowPath := filepath.Join(t.TempDir(), "window.stderr")
		if err := os.WriteFile(windowPath, []byte(window), 0600); err != nil {
			t.Fatal(err)
		}
		windowLines, err := readRecomputes(windowPath, int64(len("before the window\n")), int64(len(window)))
		if err != nil || !slices.Equal(windowLines, form.want[:1]) {
			t.Errorf("%s: a different message or cut last line read as %+v, %v; want %+v", form.log, windowLines, err, form.want[:1])
		}
		if _, err := readRecomputes(filepath.Join(t.TempDir(), "absent.stderr"), 0, 1); err == nil {
			t.Error("reading an absent log returned no error")
		}
	}
}

func TestJudgeBodyFailsTheHeadArmAboveTheFirstPayloadBound(t *testing.T) {
	t.Parallel()
	for _, body := range []struct {
		arm       string
		gzipBytes int
		failed    int
	}{
		{"head", firstPayloadBound, 0},
		{"head", firstPayloadBound + 1, 1},
		{"main", firstPayloadBound + 1, 0},
	} {
		r := &report{prefix: "r8 arm=" + body.arm}
		judgeBody(r, body.arm, body.gzipBytes)
		if r.failed != body.failed {
			t.Errorf("a body of %d bytes on the %s arm gave %d FAIL lines, want %d", body.gzipBytes, body.arm, r.failed, body.failed)
		}
	}
}
