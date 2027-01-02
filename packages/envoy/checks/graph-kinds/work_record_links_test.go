package graphkinds

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
)

var relationConstant = regexp.MustCompile(`(?m)^\s*(?:const )?(Relation\w+)\s*=\s*(.+)$`)

func TestEachLinkOfTheWorkRecordsIsADeclaredLink(t *testing.T) {
	found := map[string]string{}
	for _, writer := range []string{"prioritystore", "workflowstore"} {
		files, err := filepath.Glob(filepath.Join("..", "..", "internal", "dispatch", writer, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range files {
			source, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			for _, constant := range relationConstant.FindAllStringSubmatch(string(source), -1) {
				link, err := strconv.Unquote(constant[2])
				if err != nil {
					t.Errorf("%s.%s = %s: want the text of the link, which this test reads", writer, constant[1], constant[2])
				}
				found[link] = writer + "." + constant[1]
			}
		}
	}
	for _, link := range []string{"part_of", "advances", "reports"} {
		if found[link] == "" {
			t.Errorf("no constant Relation… of prioritystore or workflowstore is %q, so this test does not read the links of the work records", link)
		}
	}
	for link, constant := range found {
		if _, declared := graphstore.DeclaredLink(link); !declared {
			t.Errorf("%s is the link %q, which the graph holds too, and internal/dispatch/graphstore/kinds.go declares no link of that name", constant, link)
		}
	}
}
