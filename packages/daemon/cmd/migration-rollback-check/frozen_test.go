//go:build cgo

package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func frozenValues(flow *goFlow, key flowNode, n int) string {
	var parts []string
	for _, o := range flow.memo[key].sorted() {
		text := o.text
		if len(text) > 70 {
			text = text[:70] + "..."
		}
		parts = append(parts, fmt.Sprintf("%d:%q@%s", o.kind, text, flow.program.position(o.pos)))
	}
	total := len(parts)
	if len(parts) > n {
		parts = parts[len(parts)-n:]
	}
	return fmt.Sprintf("n=%d last=[%s]", total, strings.Join(parts, " | "))
}

// TestFrozenNodes is a scratch diagnosis for INFRA-10310 PR 1 (not for merge): it scans a real
// release with the round bound raised and prints, for each late round, the nodes that still grow.
func TestFrozenNodes(t *testing.T) {
	t.Chdir("../../../..")
	sources, err := releaseSources("refs/tags/legion-v41.29.0")
	if err != nil {
		t.Fatal(err)
	}
	code, err := shippedSources(sources)
	if err != nil {
		t.Fatal(err)
	}
	data := map[string]string{}
	for _, file := range code.embedded {
		data[file.path] = file.text
	}
	started := time.Now()
	debugRound = func(flow *goFlow, round int) {
		keys := make([]flowNode, 0, len(flow.growing))
		for key := range flow.growing {
			keys = append(keys, key)
		}
		slices.SortFunc(keys, func(a, b flowNode) int {
			return strings.Compare(flow.program.position(a.pos), flow.program.position(b.pos))
		})
		fmt.Printf("ROUND %d growing=%d at %v\n", round, len(keys), time.Since(started).Round(time.Second))
		if round >= 24 {
			for i, key := range keys {
				if i >= 60 {
					break
				}
				fmt.Printf("GROW %d what=%d %s %T %s\n", round, key.what, flow.program.position(key.pos), key.key, frozenValues(flow, key, 3))
			}
		}
	}
	flow, err := scanGoSQL(code.files, code.modules, goScope{data: data, conforming: conformingScope(code.conforming)})
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("DONE rounds=%d frozen=%d bounded=%q took %v\n", flow.number+1, len(flow.frozen), flow.bounded, time.Since(started).Round(time.Second))
}
