package main

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

// kitsFile lists the shared kits, under packages/envoy: one package path under packages/envoy on
// each line, sorted. A kit is a package of packages/envoy with importers in two or more products
// that no product owns, which the root module's shared-code move takes to the root internal/.
// dispatch-reaches-envoy-through-public-packages allows Dispatch each kit by name, and nothing else
// names one. The list only shrinks: check --base refuses a name that the base's list does not hold.
const kitsFile = "cmd/dispatch-modules/shared-kits.txt"

// readKits reads the kit list of the repository fsys and returns its names sorted.
func readKits(fsys fs.FS) ([]string, error) {
	data, err := fs.ReadFile(fsys, tables.EnvoyTree+"/"+kitsFile)
	if err != nil {
		return nil, err
	}
	return parseKits(kitsFile, data)
}

// parseKits reads the kit list named name and returns its names sorted. It refuses, naming each
// line, a line that is not one clean package path below packages/envoy's internal/, the one tree
// dispatch-reaches-envoy-through-public-packages denies, and a name twice.
func parseKits(name string, data []byte) ([]string, error) {
	var kits []string
	var problems []error
	seen := map[string]int{}
	number := 0
	for text := range strings.Lines(string(data)) {
		number++
		fields := strings.Fields(text)
		if len(fields) != 1 {
			problems = append(problems, fmt.Errorf("%s:%d: a line holds one package path under packages/envoy's internal/, and this one has %d fields", name, number, len(fields)))
			continue
		}
		kit := fields[0]
		if !fs.ValidPath(kit) || path.Clean(kit) != kit || !strings.HasPrefix(kit, "internal/") {
			problems = append(problems, fmt.Errorf("%s:%d: %q is no package path under packages/envoy's internal/", name, number, kit))
			continue
		}
		if first, ok := seen[kit]; ok {
			problems = append(problems, fmt.Errorf("%s:%d: line %d names the kit %s too", name, number, first, kit))
			continue
		}
		seen[kit] = number
		kits = append(kits, kit)
	}
	if err := errors.Join(problems...); err != nil {
		return nil, err
	}
	slices.Sort(kits)
	return kits, nil
}

// formatKits gives the kit list's text: one name on each line, in the order given.
func formatKits(kits []string) []byte {
	var b strings.Builder
	for _, kit := range kits {
		b.WriteString(kit + "\n")
	}
	return []byte(b.String())
}

// kits fails on a kit of kitsFile that no file of Dispatch's code imports, by the files that
// dispatch-reaches-envoy-through-public-packages of rules matches: the kit list only shrinks, so
// the change that removes a kit's last import deletes the kit.
func (c *checker) kits(m *model, rules []*decided, imports map[string][]string) {
	imported := map[string]bool{}
	for _, d := range rules {
		if d.rule.Name != reachesRule {
			continue
		}
		for file := range d.files {
			for _, imp := range imports[file] {
				imported[imp] = true
			}
		}
	}
	for _, kit := range m.Kits {
		if !imported[c.repo.modulePath+"/"+kit] {
			c.fail("%s: no file of Dispatch's code imports the kit %s, and the kit list only shrinks: a change that removes the last import deletes the kit", kitsFile, kit)
		}
	}
}
