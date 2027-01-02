package store

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestZZWhatEachStepOfTheKeyFillLocksAndNames(t *testing.T) {
	word := regexp.MustCompile(`[a-z_][a-z0-9_]*`)
	steps := 0
	for _, fill := range RowSecurityClasses.keyFills() {
		step := fill.progress
		if step == "" {
			step = fill.table
		}
		own := fill.walksItsTable()
		texts := []string{fill.over, fill.statement, fill.firstUses, fill.places}
		if fill.render != nil {
			rendered, err := fill.render(RowSecurityClasses)
			if err != nil {
				t.Fatalf("%s: %v", step, err)
			}
			texts = append(texts, rendered)
		}
		if own {
			follow, _, err := RowSecurityClasses.followers(fill.table)
			if err != nil {
				t.Fatalf("%s: %v", step, err)
			}
			batch, err := RowSecurityClasses.batchStatement(fill.table)
			if err != nil {
				t.Fatalf("%s: %v", step, err)
			}
			texts = append(texts, batch, fmt.Sprintf("%+v", follow))
		}
		if fill.unsourced != "" {
			texts = append(texts, fill.countUnsourced())
		}
		for _, counted := range fill.counts {
			texts = append(texts, counted, RowSecurityClasses.unsourcedRow(counted))
		}
		guard := RowSecurityClasses.guardKeyFill(fill.table, own, fill.writes...)
		named := map[string]bool{}
		for _, found := range word.FindAllString(strings.Join(texts, "\n"), -1) {
			if _, table := RowSecurityClasses[found]; table {
				named[found] = true
			}
		}
		steps++
		t.Logf("ZZSTEP %s|%s|%s|%s|%t", step, fill.table, strings.Join(slices.Sorted(maps.Keys(guard.fed)), ","), strings.Join(slices.Sorted(maps.Keys(named)), ","), fill.waitsFor != nil)
	}
	t.Logf("ZZSTEPS %d, and key_fills lists %s", steps, strings.Join(keyFillSteps(), ","))
}
