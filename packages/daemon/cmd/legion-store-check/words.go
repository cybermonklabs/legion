package main

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const noWord = "none"

var literal = regexp.MustCompile(`'\{?([A-Za-z0-9_,-]+)\}?'`)

var listed = sync.OnceValue(func() map[string]bool {
	names := map[string]bool{}
	if all, err := migrations.All(); err == nil {
		for _, migration := range all {
			for _, match := range literal.FindAllStringSubmatch(statements(migration), -1) {
				for name := range strings.SplitSeq(match[1], ",") {
					names[name] = true
				}
			}
		}
	}
	if m, err := loadManifest(reviewedJSON); err == nil {
		for _, name := range m.named() {
			names[name] = true
		}
	}
	return names
})

func (m *manifest) named() []string {
	named := slices.Clone(m.Words)
	for _, entry := range m.Changes {
		for _, side := range []map[string]words{entry.Match, entry.To} {
			for _, allowed := range side {
				named = append(named, allowed...)
			}
		}
		for _, column := range entry.Columns {
			if _, field, nested := strings.Cut(column, "."); nested {
				named = append(named, field)
			}
		}
	}
	return named
}

func field(name string) string {
	if listed()[name] {
		return name
	}
	return "(no field name)"
}

type place struct{ table, column, value string }

type unlistedWord struct {
	number int
	at     place
}

type wordList struct {
	numbers map[string]int
	rows    map[unlistedWord]map[string]int64
}

func (l *wordList) name(at place, stage, word string, rows int64) string {
	switch {
	case word == "":
		return noWord
	case listed()[word]:
		return word
	}
	if l.numbers == nil {
		l.numbers, l.rows = map[string]int{}, map[unlistedWord]map[string]int64{}
	}
	if l.numbers[word] == 0 {
		l.numbers[word] = len(l.numbers) + 1
	}
	unlisted := unlistedWord{l.numbers[word], at}
	if l.rows[unlisted] == nil {
		l.rows[unlisted] = map[string]int64{}
	}
	l.rows[unlisted][stage] += rows
	return fmt.Sprintf("(unlisted word %d)", unlisted.number)
}

func (l *wordList) explained() []string {
	unlisted := slices.SortedFunc(maps.Keys(l.rows), func(a, b unlistedWord) int {
		return cmp.Or(cmp.Compare(a.number, b.number), cmp.Compare(a.at.table, b.at.table), cmp.Compare(a.at.column, b.at.column), cmp.Compare(a.at.value, b.at.value))
	})
	lines := make([]string, 0, len(unlisted))
	for _, word := range unlisted {
		lines = append(lines, fmt.Sprintf("unlisted word %d: %s.%s, %d row(s). Neither the migrations nor the review list name this word, so it is not printed. "+
			"To read it, run on a copy of the store: select %s, count(*) from %s group by 1",
			word.number, word.at.table, word.at.column, slices.Max(slices.Collect(maps.Values(l.rows[word]))), word.at.value, word.at.table))
	}
	return lines
}
