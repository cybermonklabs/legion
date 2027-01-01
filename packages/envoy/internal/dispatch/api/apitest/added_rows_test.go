//go:build testhooks

package apitest

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestASecondRowOfOneCaseIsRefusedByName(t *testing.T) {
	t.Parallel()
	type row struct{ route, words string }
	route := func(r row) string { return r.route }
	keyed := func(words ...string) []map[string]string {
		var added []map[string]string
		for _, word := range words {
			added = append(added, map[string]string{"GET /held": word})
		}
		return added
	}
	held, other := row{"GET /held", "first"}, row{"GET /other", ""}
	twice := row{"GET /held", "second"}
	for name, add := range map[string]func(){
		"a map that holds the row":            func() { AddRows(keyed("first")[0], "readDrives", keyed("second")...) },
		"a map to which a module adds twice":  func() { AddRows(map[string]string{}, "readDrives", keyed("first", "second")...) },
		"module rows to which two files add":  func() { new(ModuleRows[string]).Add("readDrives", keyed("first", "second")...) },
		"a slice that holds the row":          func() { AppendRows(&[]row{held}, "readDrives", route, []row{other, twice}) },
		"a slice to which a module adds two":  func() { AppendRows(&[]row{other}, "readDrives", route, []row{held, twice}) },
		"a built list whose own part has two": func() { JoinRows("readDrives", route, []row{held, twice}) },
		"a built list and a module":           func() { JoinRows("readDrives", route, []row{held}, []row{other}, []row{twice}) },
		"a built list and two modules":        func() { JoinRows("readDrives", route, []row{other}, []row{held}, []row{twice}) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if said := fmt.Sprint(recover()); said != "readDrives holds two rows for GET /held" {
					t.Errorf("the second row was met with %q, want a panic that names readDrives and GET /held", said)
				}
			}()
			add()
		})
	}
}

func TestModuleRowsFollowTheOrderOfTheModuleNames(t *testing.T) {
	t.Parallel()
	var listed ModuleRows[[]string]
	var built ModuleRows[func(string) []string]
	for _, module := range []string{"posts", "agents", "graph"} {
		listed.Add("listed", map[string][]string{module: {"GET /" + module}})
		built.Add("built", map[string]func(string) []string{module: func(project string) []string { return []string{"GET /" + project + "/" + module} }})
	}
	if got := strings.Join(slices.Concat(listed.Values()...), " "); got != "GET /agents GET /graph GET /posts" {
		t.Errorf("the module rows are %s, want those of agents, graph and posts", got)
	}
	if got := strings.Join(slices.Concat(RowsFor(&built, "TEST")...), " "); got != "GET /TEST/agents GET /TEST/graph GET /TEST/posts" {
		t.Errorf("the built module rows are %s, want those of agents, graph and posts", got)
	}
	var modules []string
	for module := range listed.All() {
		modules = append(modules, module)
	}
	if !slices.Equal(modules, []string{"agents", "graph", "posts"}) {
		t.Errorf("All gives %v, want agents, graph and posts", modules)
	}
}
