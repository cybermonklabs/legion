package sandbox

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const startFrameGoldenVariable = "LEGION_TEST_START_FRAMES"

func startFrameShapes() []struct {
	name string
	spec func(*testing.T) runtime.SpawnSpec
} {
	return []struct {
		name string
		spec func(*testing.T) runtime.SpawnSpec
	}{
		{name: "claude-fresh", spec: claudeWorkerSpec},
		{name: "claude-resume", spec: claudeResumeSpec},
		{name: "omp-fresh", spec: workerSpec},
		{name: "omp-root", spec: rootSpec},
		{name: "omp-trailer", spec: trailerSpec},
		{name: "controller", spec: controllerSpec},
	}
}

func trailerSpec(t *testing.T) runtime.SpawnSpec {
	t.Helper()
	spec := workerSpec(t)
	spec.IssueTrailer = spec.Issue
	return spec
}

// TestAStartOfTodaysWayIsTheSameToTheByte renders the whole start frame of six launches of today's
// way and holds each to the bytes the code rendered before a launcher ran an agent program of its
// own. With LEGION_TEST_START_FRAMES naming a directory it writes them there instead of comparing;
// the committed files were written that way, the first four by commit
// 72f241f1cab617e5f797cf0875386617547137c2 and omp-trailer and controller at commit
// 9fd0a2911a8308018aec8d227252318e25018df1, before rolestart.AgentEnvironment existed. The session
// ID of a Claude Code launch is drawn anew each time, so a fixed word stands in its place.
func TestAStartOfTodaysWayIsTheSameToTheByte(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	out := os.Getenv(startFrameGoldenVariable)
	for _, shape := range startFrameShapes() {
		t.Run(shape.name, func(t *testing.T) {
			l := launchOf(t, r, shape.spec(t))
			start := launcherCommand(l, r)
			var rendered bytes.Buffer
			encoder := json.NewEncoder(&rendered)
			encoder.SetEscapeHTML(false)
			encoder.SetIndent("", "  ")
			if err := encoder.Encode(start); err != nil {
				t.Fatal(err)
			}
			frame := rendered.Bytes()
			if l.claude.session != "" {
				frame = bytes.ReplaceAll(frame, []byte(l.claude.session), []byte("the-session-of-this-launch"))
			}
			path := filepath.Join("testdata", "start-frames", shape.name+".json")
			if out != "" {
				if err := os.MkdirAll(out, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(out, shape.name+".json"), frame, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			committed, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(committed, frame) {
				t.Errorf("the start frame of %s is not the one %s holds:\ncommitted:\n%s\nrendered:\n%s",
					shape.name, path, committed, frame)
			}
		})
	}
}

// TestAgentEnvironmentIsTheAgentVariablesOfEachCommittedStartFrame holds rolestart.AgentEnvironment
// to the record a pod's launch wrote before it existed: for each committed start frame, its kind
// part and then its role part are the frame's LEGION_CONTROLLER, LEGION_TREE, LEGION_ISSUE,
// LEGION_ISSUE_TRAILER, LEGION_ROLE, LEGION_GENERATION and LEGION_PROJECT, in the frame's order.
func TestAgentEnvironmentIsTheAgentVariablesOfEachCommittedStartFrame(t *testing.T) {
	t.Parallel()
	names := []string{"LEGION_CONTROLLER", "LEGION_TREE", "LEGION_ISSUE", "LEGION_ISSUE_TRAILER", "LEGION_ROLE", "LEGION_GENERATION", "LEGION_PROJECT"}
	for _, shape := range startFrameShapes() {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			body, err := os.ReadFile(filepath.Join("testdata", "start-frames", shape.name+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var frame shimwire.LauncherStart
			if err := json.Unmarshal(body, &frame); err != nil {
				t.Fatal(err)
			}
			var told []string
			for _, pair := range frame.Env {
				if name, _, _ := strings.Cut(pair, "="); slices.Contains(names, name) {
					told = append(told, pair)
				}
			}
			kind, role := rolestart.AgentEnvironment(shape.spec(t))
			if got := slices.Concat(kind, role); !slices.Equal(got, told) {
				t.Errorf("AgentEnvironment = %q then %q, and the committed %s frame tells the agent %q", kind, role, shape.name, told)
			}
		})
	}
}
