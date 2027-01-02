package acpview

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
)

type recordedLine struct {
	Session string          `json:"sessionId"`
	Update  json.RawMessage `json:"update"`
}

func readRecorded(t *testing.T, path string) (lines []recordedLine) {
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	reader := bufio.NewScanner(file)
	reader.Buffer(nil, 64<<20)
	for reader.Scan() {
		var line recordedLine
		if err := json.Unmarshal(reader.Bytes(), &line); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, line)
	}
	return lines
}

func withoutTitle(raw json.RawMessage) string {
	var update map[string]any
	if json.Unmarshal(raw, &update) != nil || update["sessionUpdate"] != "subagent_update" {
		return string(raw)
	}
	delete(update, "title")
	made, _ := json.Marshal(update)
	return string(made)
}

func TestRecordedRuns(t *testing.T) {
	paths, _ := filepath.Glob("testdata/recorded/*.jsonl")
	if len(paths) == 0 {
		t.Fatal("no recorded run")
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			lines := readRecorded(t, path)
			l := startLauncher(t)
			for _, line := range lines {
				l.say(line.Session, string(line.Update))
			}
			whole := newScreen(t).apply(watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames)
			t.Logf("SCREEN\n%s", whole.text())
			for kind, state := range whole.state {
				text, _ := json.Marshal(state)
				t.Logf("STATE %s %.1500s", kind, text)
			}
			nameless := startLauncher(t)
			for _, line := range lines {
				nameless.say(line.Session, withoutTitle(line.Update))
			}
			nameless.say(programSession, turnEnded("the last one", "end_turn"))
			partsGiveTheWhole(t, nameless)

			live := startLauncher(t)
			source := newSource(t, live, agentstream.NewMemory())
			viewer := watch(t, source)
			got := newScreen(t).apply(viewer.replay().Frames)
			for _, line := range lines {
				live.say(line.Session, string(line.Update))
			}
			viewer.waitFor("the view has every line", got, func() bool {
				v := source.view(dispatchSession)
				v.mu.Lock()
				defer v.mu.Unlock()
				return v.sent == int64(len(lines))
			})
			got.apply(viewer.live())
			got.want(whole.text())
		})
	}
}
