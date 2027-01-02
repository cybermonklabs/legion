package main

import (
	"fmt"
	"os"
	"sort"

	"golang.org/x/tools/go/packages"
)

func main() {
	tags := os.Args[1]
	cfg := &packages.Config{
		Mode:       packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedDeps | packages.NeedImports,
		Tests:      true,
		BuildFlags: []string{"-tags=" + tags},
	}
	pkgs, err := packages.Load(cfg, os.Args[2:]...)
	if err != nil {
		fmt.Println("LOAD-ERROR", err)
		os.Exit(2)
	}
	seen := map[string]bool{}
	var lines []string
	packages.Visit(pkgs, nil, func(p *packages.Package) {
		for _, e := range p.Errors {
			line := fmt.Sprintf("%s: %s", e.Pos, e.Msg)
			if !seen[line] {
				seen[line] = true
				lines = append(lines, line)
			}
		}
	})
	sort.Strings(lines)
	for _, line := range lines {
		fmt.Println("TC", tags, line)
	}
	fmt.Printf("TC-COUNT %s %d packages loaded, %d errors\n", tags, len(pkgs), len(lines))
}
