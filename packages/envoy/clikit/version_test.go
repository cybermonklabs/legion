package clikit_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
)

func TestVersionJSONPrintsTheDefaultObject(t *testing.T) {
	tl := newTool([]string{"item", "send"}, done, declaration())
	for _, args := range [][]string{{"--version", "--json"}, {"--json", "--version"}} {
		if exit := tl.run(args...); exit != clikit.Done || tl.stdout.String() != `{"name":"tool","version":"1.2.3"}`+"\n" || tl.stderr.Len() != 0 {
			t.Errorf("%q: exit %d, stdout %q, stderr %q; want the default object", args, exit, tl.stdout.String(), tl.stderr.String())
		}
	}
	if exit := tl.run("--version"); exit != clikit.Done || tl.stdout.String() != "tool 1.2.3\n" {
		t.Errorf("--version: exit %d, stdout %q; want the text form", exit, tl.stdout.String())
	}
}

func TestVersionJSONPrintsTheProgramsValue(t *testing.T) {
	tl := newTool([]string{"item", "send"}, done, declaration())
	tl.program.VersionJSON = func() any {
		return map[string]any{"name": "tool", "version": "1.2.3", "protocol": "2025-06-18"}
	}
	if exit := tl.run("--version", "--json"); exit != clikit.Done || tl.stdout.String() != `{"name":"tool","protocol":"2025-06-18","version":"1.2.3"}`+"\n" {
		t.Errorf("exit %d, stdout %q, stderr %q; want the value of VersionJSON", exit, tl.stdout.String(), tl.stderr.String())
	}
}

func TestVersionFormsRefuseOtherWords(t *testing.T) {
	tl := newTool([]string{"item", "send"}, done, declaration())
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--json"}, "tool --version --json"},
		{[]string{"--version", "extra"}, "tool --version --json"},
		{[]string{"--version", "--help"}, "tool --version --json"},
		{[]string{"--version", "--json", "extra"}, "tool --version --json"},
		{[]string{"-v", "item"}, "tool --version --json"},
	} {
		if exit := tl.run(tc.args...); exit != clikit.BadUsage || tl.stdout.Len() != 0 || !strings.Contains(tl.stderr.String(), tc.want) {
			t.Errorf("%q: exit %d, stdout %q, stderr %q; want exit 2 that names %s", tc.args, exit, tl.stdout.String(), tl.stderr.String(), tc.want)
		}
	}
	if exit := tl.run("help", "--json"); exit != clikit.Done || !strings.Contains(tl.stdout.String(), `"schema"`) {
		t.Errorf("help --json: exit %d, stdout %q; want the catalogue", exit, tl.stdout.String())
	}
}
