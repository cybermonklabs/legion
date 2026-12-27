package main

import (
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

const kitsFile = "cmd/dispatch-modules/shared-kits.txt"

var partName = regexp.MustCompile(`^[a-z]+(-[a-z]+)+$`)

func readKits(fsys fs.FS) ([]string, error) {
	data, err := fs.ReadFile(fsys, tables.EnvoyTree+"/"+kitsFile)
	if err != nil {
		return nil, err
	}
	return parseKits(kitsFile, data)
}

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
		if !fs.ValidPath(kit) || !strings.HasPrefix(kit, "internal/") {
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
	slices.Sort(kits)
	return kits, errors.Join(problems...)
}

func formatKits(kits []string) []byte {
	if len(kits) == 0 {
		return nil
	}
	return []byte(strings.Join(kits, "\n") + "\n")
}
