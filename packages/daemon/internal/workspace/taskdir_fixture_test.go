package workspace

//ci:reads packages/contracts/fixtures/daemon-api/task-dirs.json TestTheTaskDirFixture reads the task directory answers checked by both plugins

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var updateTaskDirs = flag.Bool("update", false, "rewrite the TaskDir fixture that the plugins read")

type taskDirCase struct {
	Name      string `json:"name"`
	Workspace string `json:"workspace"`
	Branch    string `json:"branch"`
	Dir       string `json:"dir,omitempty"`
	Refused   bool   `json:"refused,omitempty"`
}

// TestTheTaskDirFixture keeps the plugins' directory derivation tied to the daemon's TaskDir.
func TestTheTaskDirFixture(t *testing.T) {
	t.Parallel()
	const workspace = "/state/workspaces/acme/widgets/widgets-42"
	const own = "legion/WIDGETS-42"
	fixture := struct {
		Cases []taskDirCase `json:"cases"`
	}{Cases: []taskDirCase{
		{Name: "no branch", Workspace: workspace},
		{Name: "the issue's own branch", Workspace: workspace, Branch: own},
		{Name: "a slug's first give", Workspace: workspace, Branch: own + ".b"},
		{Name: "a slug's second give", Workspace: workspace, Branch: own + ".b.2"},
		{Name: "a give past nine", Workspace: workspace, Branch: own + ".b.10"},
		{Name: "a slug of digits and a hyphen", Workspace: workspace, Branch: own + ".t-0a"},
		{Name: "a slug of forty characters", Workspace: workspace, Branch: own + "." + strings.Repeat("s", 40)},
		{Name: "a slug of forty-one characters", Workspace: workspace, Branch: own + "." + strings.Repeat("s", 41)},
		{Name: "a branch of another issue", Workspace: workspace, Branch: "legion/WIDGETS-43.b"},
		{Name: "a branch of no issue", Workspace: workspace, Branch: "main"},
		{Name: "a key in lower case", Workspace: workspace, Branch: "legion/widgets-42.b"},
		{Name: "a slug in upper case", Workspace: workspace, Branch: own + ".B"},
		{Name: "a part that leaves the directory", Workspace: workspace, Branch: own + ".d/../x"},
		{Name: "an empty part", Workspace: workspace, Branch: own + "."},
		{Name: "a slug that begins with a hyphen", Workspace: workspace, Branch: own + ".-b"},
		{Name: "the word lock", Workspace: workspace, Branch: own + ".lock"},
		{Name: "the word removing", Workspace: workspace, Branch: own + ".removing"},
		{Name: "the word join", Workspace: workspace, Branch: own + ".join"},
		{Name: "a later give of the word join", Workspace: workspace, Branch: own + ".join.2"},
		{Name: "a first give written with its number", Workspace: workspace, Branch: own + ".b.1"},
		{Name: "a give written with a leading zero", Workspace: workspace, Branch: own + ".b.02"},
		{Name: "a working copy in upper case", Workspace: "/state/workspaces/acme/widgets/WIDGETS-42", Branch: own + ".b"},
		{Name: "a working copy with a trailing slash", Workspace: workspace + "/", Branch: own + ".b"},
		{Name: "a working copy outside the directory of workspaces", Workspace: "/state/elsewhere/acme/widgets/widgets-42", Branch: own + ".b"},
		{Name: "a working copy too shallow for the layout", Workspace: "/widgets-42", Branch: own + ".b"},
		{Name: "a working copy of an owner GitHub refuses", Workspace: "/state/workspaces/-acme/widgets/widgets-42", Branch: own + ".b"},
		{Name: "a working copy of a name GitHub refuses", Workspace: "/state/workspaces/acme/wid gets/widgets-42", Branch: own + ".b"},
		{Name: "a working copy of a name ending in .git", Workspace: "/state/workspaces/acme/widgets.git/widgets-42", Branch: own + ".b"},
		{Name: "the working copy of an issue in another repository", Workspace: "/state/workspaces/acme/gadgets/widgets-42", Branch: own + ".b"},
	}}
	var refused int
	for i := range fixture.Cases {
		row := &fixture.Cases[i]
		dir, err := TaskDir(row.Workspace, row.Branch)
		if err != nil {
			row.Refused = true
			refused++
		} else {
			row.Dir = dir
		}
	}
	if refused == 0 || refused == len(fixture.Cases) {
		t.Fatalf("TaskDir refused %d of %d cases; want both answers and refusals", refused, len(fixture.Cases))
	}
	encoded, err := json.MarshalIndent(fixture, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	encoded = append(encoded, '\n')
	path := filepath.Join("..", "..", "..", "contracts", "fixtures", "daemon-api", "task-dirs.json")
	if *updateTaskDirs {
		if err := os.WriteFile(path, encoded, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(encoded, want) {
		t.Fatalf("task-dirs.json is stale: TaskDir now answers\n%s\nwant\n%s", encoded, want)
	}
}
