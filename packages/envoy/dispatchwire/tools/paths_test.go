package tools_test

import (
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/tools"
)

func TestEachCommandPathHasTheVerbRuleOfTheDispatchTree(t *testing.T) {
	var checked int
	for _, decl := range tools.All() {
		for _, cmd := range decl.Commands {
			checked++
			if err := clikit.CheckPath("dispatch", cmd.Path); err != nil {
				t.Errorf("%s: %v", decl.Tool, err)
			}
		}
	}
	if checked == 0 {
		t.Fatal("UNKNOWN: the catalogue declares no command path, so no path was checked")
	}
	t.Logf("checked %d command paths", checked)
}
