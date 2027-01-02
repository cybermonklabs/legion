package clikit_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func named(program string, path []string, decl clikit.Declaration) *clikit.Program {
	root := &cobra.Command{Use: program, Short: "A test program"}
	p := &clikit.Program{Root: root, Version: "1.2.3", Build: "build-a", Settings: &clikit.Settings{}}
	parent := root
	for _, word := range path[:len(path)-1] {
		group := &cobra.Command{Use: word, Short: "Group " + word}
		parent.AddCommand(group)
		parent = group
	}
	use := path[len(path)-1]
	if len(decl.Arguments) != 0 {
		use += " " + decl.Arguments[0].Name
	}
	leaf := &cobra.Command{Use: use, Short: "Send one item.", RunE: done}
	clikit.AddOutputFlags(leaf)
	parent.AddCommand(leaf)
	p.Declare(leaf, decl)
	return p
}

func TestATwoWordPathTakesAGroupingNounThatIsAlsoAVerb(t *testing.T) {
	for _, tc := range []struct {
		name    string
		program string
		path    []string
		want    string
	}{
		{name: "entity word that is also a verb", program: "dispatch", path: []string{"check", "create"}},
		{name: "entity word that is no verb", program: "dispatch", path: []string{"statement", "create"}},
		{name: "root verb of the program", program: "dispatch", path: []string{"read", "create"}, want: "must be a fixed grouping noun"},
		{name: "verb as a namespace of three words", program: "dispatch", path: []string{"check", "item", "create"}, want: "must be a fixed grouping noun"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := named(tc.program, tc.path, declaration()).Check()
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("%s %s fails the check: %v", tc.program, strings.Join(tc.path, " "), err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("%s %s gives %v, want a problem that holds %q", tc.program, strings.Join(tc.path, " "), err, tc.want)
			}
		})
	}
}
