package main

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type lintFinding struct {
	Linter, Path, Text string
	Line               int
}

type findingKey struct{ linter, path, text string }
type findingCount struct {
	count, maximum int
	measured       bool
	findings       []lintFinding
}

var measures = map[string]*regexp.Regexp{
	"funlen":                   regexp.MustCompile(`\(([0-9]+) > [0-9]+\)`),
	"gocognit":                 regexp.MustCompile(`^cognitive complexity ([0-9]+) of `),
	"revive:file-length-limit": regexp.MustCompile(`^file-length-limit: file length is ([0-9]+) lines,`),
}

func findingParts(f lintFinding) (findingKey, int, bool, error) {
	key := findingKey{f.Linter, f.Path, f.Text}
	re, measured := measures[f.Linter]
	if !measured {
		return key, 0, false, nil
	}
	match := re.FindStringSubmatchIndex(f.Text)
	if match == nil {
		return key, 0, true, fmt.Errorf("cannot read measurement from %s: %s", f.Linter, f.Text)
	}
	value, err := strconv.Atoi(f.Text[match[2]:match[3]])
	if err != nil {
		return key, 0, true, err
	}
	key.text = f.Text[:match[2]] + "{n}" + f.Text[match[3]:]
	return key, value, true, nil
}

func collectFindings(findings []lintFinding) (map[findingKey]*findingCount, error) {
	out := make(map[findingKey]*findingCount)
	for _, f := range findings {
		key, value, measured, err := findingParts(f)
		if err != nil {
			return nil, err
		}
		if strings.ContainsAny(key.linter+key.path+key.text, "\t\r\n") || key.linter == "" || key.path == "" || key.text == "" {
			return nil, fmt.Errorf("invalid finding key: %+v", key)
		}
		item := out[key]
		if item == nil {
			item = &findingCount{measured: measured}
			out[key] = item
		}
		item.count++
		item.maximum = max(item.maximum, value)
		item.findings = append(item.findings, f)
	}
	return out, nil
}

func sortedKeys[V any](m map[findingKey]V) []findingKey {
	keys := make([]findingKey, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b findingKey) int {
		return strings.Compare(a.linter+"\t"+a.path+"\t"+a.text, b.linter+"\t"+b.path+"\t"+b.text)
	})
	return keys
}

func encodeBaseline(findings []lintFinding) (string, error) {
	collected, err := collectFindings(findings)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	for _, key := range sortedKeys(collected) {
		item := collected[key]
		label, value := "n", item.count
		if item.measured {
			label, value = "max", item.maximum
		}
		fmt.Fprintf(&out, "%s\t%s\t%s\t%s=%d\n", key.linter, key.path, key.text, label, value)
	}
	return out.String(), nil
}

func parseBaseline(data string) (map[findingKey]findingCount, error) {
	out := make(map[findingKey]findingCount)
	for i, line := range strings.Split(strings.TrimSuffix(data, "\n"), "\n") {
		if line == "" && data == "" {
			break
		}
		parts := strings.Split(line, "\t")
		if len(parts) != 4 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
			return nil, fmt.Errorf("invalid baseline line %d", i+1)
		}
		key := findingKey{parts[0], parts[1], parts[2]}
		kind, text, ok := strings.Cut(parts[3], "=")
		value, err := strconv.Atoi(text)
		if !ok || err != nil || value < 0 || (kind != "n" && kind != "max") || (kind == "n" && value == 0) {
			return nil, fmt.Errorf("invalid baseline value on line %d", i+1)
		}
		_, knownMeasured := measures[key.linter]
		if (kind == "max") != knownMeasured || (knownMeasured && !strings.Contains(key.text, "{n}")) {
			return nil, fmt.Errorf("invalid baseline measurement on line %d", i+1)
		}
		if _, exists := out[key]; exists {
			return nil, fmt.Errorf("duplicate baseline line %d", i+1)
		}
		item := findingCount{measured: knownMeasured}
		if knownMeasured {
			item.maximum = value
		} else {
			item.count = value
		}
		out[key] = item
	}
	return out, nil
}

func compareBaseline(baseline string, findings []lintFinding, golangciFindings int) (int, string) {
	old, err := parseBaseline(baseline)
	if err != nil {
		return 1, err.Error() + "\n"
	}
	if len(old) > 0 && golangciFindings == 0 {
		return 3, "golangci-lint reported no findings; result is unknown\n"
	}
	current, err := collectFindings(findings)
	if err != nil {
		return 1, err.Error() + "\n"
	}
	var out strings.Builder
	status := 0
	for _, key := range sortedKeys(current) {
		item := current[key]
		limit, found := old[key]
		if !found || (!item.measured && item.count > limit.count) || (item.measured && item.maximum > limit.maximum) {
			status = 1
			for _, f := range item.findings {
				fmt.Fprintf(&out, "%s:%d: %s: %s\n", f.Path, f.Line, f.Linter, f.Text)
			}
		}
	}
	for _, key := range sortedKeys(old) {
		if _, ok := current[key]; !ok {
			fmt.Fprintf(&out, "warning: stale baseline: %s\t%s\t%s\n", key.linter, key.path, key.text)
		}
	}
	return status, out.String()
}
