//go:build testhooks

package clikit_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func TestLookupBeforeParsingEndsPanics(t *testing.T) {
	settings := clikit.NewSettings(func(name string) (string, bool) { return "value of " + name, true })
	func() {
		defer func() {
			if r := recover(); r == nil || !strings.Contains(r.(string), "read of TOOL_URL before argument parsing ended") {
				t.Fatalf("early lookup recovered %v, want a panic naming TOOL_URL", r)
			}
		}()
		settings.Lookup("TOOL_URL")
	}()
	var read string
	tl := newTool([]string{"item", "send"}, func(*cobra.Command, []string) error {
		read, _ = settings.Lookup("TOOL_URL")
		return nil
	}, declaration())
	tl.program.Settings = settings
	if exit := tl.run("item", "send", "a"); exit != 0 || read != "value of TOOL_URL" {
		t.Fatalf("lookup in the command: exit %d, read %q, stderr %q", exit, read, tl.stderr.String())
	}
}
