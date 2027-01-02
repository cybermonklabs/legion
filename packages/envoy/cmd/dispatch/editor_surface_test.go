//go:build testhooks

package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestSurfaceEditorCode(t *testing.T) {
	const ready = "dispatch: the editor's code reads, edits and writes the fixed text as Bun does"
	on := map[string]string{"DISPATCH_EDITOR_CODE": "on", "DATABASE_URL": storetest.Open(t).Pool.Config().ConnString()}
	for _, command := range []string{"migrate", "stored-order"} {
		code, out, errOut := runProductionBuild(t, on, command)
		t.Logf("SURFACE %s ends with %d\n%.1500s%.1500s", command, code, out, errOut)
		if code != 0 && !strings.Contains(out, "documents=0") || !strings.Contains(out+errOut, ready) {
			t.Errorf("%s with the setting on ends with %d", command, code)
		}
	}
	process := startProductionServer(t, map[string]string{"DISPATCH_EDITOR_CODE": "on"})
	process.WaitForOutput(t, ready)
	process.createProject(t, "EDIT", "Editor code")
	const spec = "# Seed\n\npg_textsearch, [x] and https://x.test/a_b.\n\n---\n\n- one\n- two\n"
	_, artifactID := process.createIssueIn(t, "EDIT", "A document", spec)
	if got := process.documentText(t, artifactID); got != spec {
		t.Errorf("the document reads\n%q, want\n%q", got, spec)
	}
	code, out, errOut := runProductionBuild(t, map[string]string{"DISPATCH_EDITOR_CODE": "yes"}, "migrate")
	t.Logf("SURFACE migrate with yes ends with %d\n%.800s%.800s", code, out, errOut)
	if code == 0 {
		t.Error("migrate takes the value yes")
	}
}
