//go:build testhooks

package closes_test

import (
	"encoding/json"
	"net/http"
	"os"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/issuestatetest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

func TestReleasedDispatch3522ManagingParentParkAndResume(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../testdata/managing-park-v35.2.2.json")
	if err != nil {
		t.Fatal(err)
	}
	var commands [][]struct {
		Method string         `json:"method"`
		Path   string         `json:"path"`
		Body   map[string]any `json:"body"`
	}
	if err := json.Unmarshal(raw, &commands); err != nil {
		t.Fatal(err)
	}
	if len(commands) != 2 || len(commands[0]) != 2 || len(commands[1]) != 2 {
		t.Fatalf("want the two recorded commands with one read and one write each, got %+v", commands)
	}
	rig := testserver.ChildStatusRig(t)
	parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	child := rig.Issue(t, nil, parent, "in_progress")
	architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	for index, status := range []string{"backlog", "todo"} {
		read, write := commands[index][0], commands[index][1]
		if read.Method != http.MethodGet || read.Path != "/api/v1/issues/"+child+"?referenced_by_count=none" ||
			write.Method != http.MethodPatch || write.Path != "/api/v1/issues/"+child || write.Body["status"] != status {
			t.Fatalf("the retained %s requests do not target %s: %+v", status, child, commands[index])
		}
		apitest.RequireTaken(t, "the retained command reads the child", architect.Send(t, read.Method, read.Path, read.Body), http.StatusOK)
		first := architect.Send(t, write.Method, write.Path, write.Body)
		apitest.RequireTaken(t, "the retained command writes "+status, first, http.StatusOK)
		if got := apitest.DecodeBody[model.Issue](t, first); got.Status != status || got.Parent == nil || *got.Parent != parent {
			t.Fatalf("the retained command got %s with parent %v, want %s under %s", got.Status, got.Parent, status, parent)
		}
		committed := issuestatetest.ChildStatusSnapshotOf(t, rig, child, parent)
		apitest.RequireTaken(t, "the retained command retries "+status, architect.Send(t, write.Method, write.Path, write.Body), http.StatusOK)
		issuestatetest.RequireChildStatusUnchanged(t, rig, committed, child, parent)
	}
}
