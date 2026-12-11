package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/lint/layers"
)

func generateModuleOrder(modules map[string]int) string {
	var out strings.Builder
	names := slices.Sorted(maps.Keys(modules))
	for _, module := range names {
		fmt.Fprintf(&out, "module-order-%s:\n  list-mode: lax\n  files:\n    - '**/internal/domain/%s/**'\n    - '!$test'\n  deny:\n", module, module)
		for _, other := range names {
			if other != module && modules[other] >= modules[module] {
				fmt.Fprintf(&out, "    - pkg: %s%s\n", layers.DomainRoot, other)
			}
		}
	}
	return out.String()
}

func checkModuleOrder(section string, modules map[string]int) error {
	if section != generateModuleOrder(modules) {
		return fmt.Errorf("generated module order differs from layer table")
	}
	return nil
}

const (
	moduleBegin = "        # Module order begin"
	moduleEnd   = "        # Module order end"
)

func writeModuleSection(config string, modules map[string]int) (string, error) {
	if strings.Count(config, moduleBegin) != 1 || strings.Count(config, moduleEnd) != 1 {
		return "", fmt.Errorf("expected exactly one module-order marker pair")
	}
	begin := strings.Index(config, moduleBegin) + len(moduleBegin)
	end := strings.Index(config, moduleEnd)
	if begin >= end || config[begin] != '\n' {
		return "", fmt.Errorf("module-order markers are malformed")
	}
	var section strings.Builder
	section.WriteByte('\n')
	for _, line := range strings.Split(strings.TrimSuffix(generateModuleOrder(modules), "\n"), "\n") {
		section.WriteString("        ")
		section.WriteString(line)
		section.WriteByte('\n')
	}
	return config[:begin] + section.String() + config[end:], nil
}

func checkModuleSection(config string, modules map[string]int) error {
	want, err := writeModuleSection(config, modules)
	if err != nil {
		return err
	}
	if want != config {
		return fmt.Errorf("generated module-order section differs from layer table")
	}
	return nil
}
