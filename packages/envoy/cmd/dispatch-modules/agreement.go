package main

import (
	"fmt"
	"slices"
	"strings"
)

var outsideImports = []string{"fmt", "net/http", "net/http/httptest", "github.com/jackc/pgx/v5", "google.golang.org/grpc"}

func (c *checker) agreement(pol *policy, rules []*decided, files []string, imports map[string][]fileImport) {
	const made, noted = "model.go with depguard.go", "policy.go"
	reported := map[string]bool{}
	report := func(rule, format string, args ...any) {
		reported[rule] = true
		c.fail("the two readings of the module notes in cmd/dispatch-modules differ on the rule %s: %s; correct the reading that is wrong, since no module note can",
			rule, fmt.Sprintf(format, args...))
	}

	names := pol.Rules()
	for _, d := range rules {
		if !slices.Contains(names, d.rule.Name) {
			report(d.rule.Name, "%s gives it, and %s does not", made, noted)
		}
	}
	for _, name := range names {
		if !slices.ContainsFunc(rules, func(d *decided) bool { return d.rule.Name == name }) {
			report(name, "%s gives it, and %s does not", noted, made)
		}
	}

	asked := c.askedImports(pol, rules, imports)
	allowed := make([][]bool, len(rules))
	for i, d := range rules {
		allowed[i] = make([]bool, len(asked))
		for j, imp := range asked {
			allowed[i][j] = d.compiled.allows(imp)
		}
	}
	for _, file := range files {
		for j, imp := range asked {
			want, err := pol.Refusals(file, imp)
			if err != nil {
				break
			}
			for i, d := range rules {
				name := d.rule.Name
				refuses := d.files[file] && !allowed[i][j]
				if refuses == slices.Contains(want, name) || reported[name] {
					continue
				}
				if refuses {
					report(name, "%s refuses the import of %s in %s, and %s allows it", made, imp, file, noted)
				} else {
					report(name, "%s refuses the import of %s in %s, and %s allows it", noted, imp, file, made)
				}
			}
		}
	}
}

func (c *checker) askedImports(pol *policy, rules []*decided, imports map[string][]fileImport) []string {
	asked := slices.Clone(outsideImports)
	for _, found := range imports {
		for _, imp := range found {
			asked = append(asked, imp.path)
		}
	}
	for dir := range pol.importable {
		asked = append(asked, envoyImportPath(c.repo.modulePath, dir))
	}
	for _, d := range rules {
		for _, entry := range slices.Concat(d.rule.Allow, d.rule.Deny) {
			if entry == gostd {
				continue
			}
			imp, exact := strings.CutSuffix(entry, "$")
			if !exact {
				imp = strings.TrimSuffix(entry, "/") + "/zz"
			}
			asked = append(asked, imp)
		}
	}
	slices.Sort(asked)
	return slices.Compact(asked)
}
