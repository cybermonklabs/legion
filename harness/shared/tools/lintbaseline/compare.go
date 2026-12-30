package lintbaseline

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

func check(entries map[key]int, findings []finding, forbid, update string, out io.Writer) int {
	seen := make(map[key]int)
	result := 0
	minimum := levelRank(forbid)
	for _, f := range findings {
		seen[f.key]++
		if seen[f.key] > entries[f.key] {
			fmt.Fprintf(out, "new: %s:%d %s %s\n", f.path, f.line, f.rule, messageLine.Replace(f.message))
			result = 1
		}
		if minimum > 0 && levelRank(f.level) >= minimum {
			fmt.Fprintf(out, "forbidden: %s:%d %s at %s\n", f.path, f.line, f.rule, f.level)
			result = 1
		}
	}
	stale := false
	for _, k := range slices.SortedFunc(maps.Keys(entries), compareKey) {
		if count := entries[k]; seen[k] < count {
			fmt.Fprintf(out, "stale: %s %s (list %d, found %d)\n", k.path, k.rule, count, seen[k])
			result, stale = 1, true
		}
	}
	if stale {
		fmt.Fprintln(out, "update:", update)
	}
	return result
}

func compareKey(a, b key) int {
	return cmp.Or(cmp.Compare(a.path, b.path), cmp.Compare(a.rule, b.rule), cmp.Compare(a.nativeKey, b.nativeKey))
}

var messageLine = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ")

func levelRank(s string) int {
	switch s {
	case "style", "hint":
		return 1
	case "info", "information", "message":
		return 2
	case "warning", "warn":
		return 3
	case "error":
		return 4
	case "fatal":
		return 5
	}
	return 0
}
