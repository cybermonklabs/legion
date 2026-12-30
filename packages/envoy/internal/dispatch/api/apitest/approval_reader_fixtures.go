//go:build testhooks

package apitest

import (
	"bytes"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"testing"
	"time"
)

var (
	readerUUIDPattern     = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	readerTimePattern     = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`)
	readerCounterPattern  = regexp.MustCompile(`"(id|opened_event_id|seq)":(\d+)`)
	readerEventIDsPattern = regexp.MustCompile(`"event_ids":\[([0-9,]+)\]`)
)

func readerNumbering(member []byte) string {
	if string(member) == "seq" {
		return "seq"
	}
	return "id"
}

type readerNormalizer struct {
	ids      map[string]string
	times    map[string]string
	counters map[string]map[string]string
}

func NewReaderNormalizer(t *testing.T, answers [][]byte) readerNormalizer {
	t.Helper()
	normalizer := readerNormalizer{ids: map[string]string{}, times: map[string]string{}, counters: map[string]map[string]string{}}
	instants := map[string]int64{}
	counted := map[string]map[int64]bool{}
	count := func(numbering string, value int64) {
		if counted[numbering] == nil {
			counted[numbering] = map[int64]bool{}
		}
		counted[numbering][value] = true
	}
	for _, answer := range answers {
		for _, id := range readerUUIDPattern.FindAll(answer, -1) {
			if _, seen := normalizer.ids[string(id)]; !seen {
				normalizer.ids[string(id)] = fmt.Sprintf("00000000-0000-4000-8000-%012d", len(normalizer.ids)+1)
			}
		}
		for _, text := range readerTimePattern.FindAll(answer, -1) {
			at, err := time.Parse(time.RFC3339Nano, string(text))
			if err != nil {
				t.Fatalf("read the time %q of an answer: %v", text, err)
			}
			instants[string(text)] = at.UnixNano()
		}
		for _, match := range readerCounterPattern.FindAllSubmatch(answer, -1) {
			value, err := strconv.ParseInt(string(match[2]), 10, 64)
			if err != nil {
				t.Fatalf("read the %s %q of an answer: %v", match[1], match[2], err)
			}
			count(readerNumbering(match[1]), value)
		}
		for _, match := range readerEventIDsPattern.FindAllSubmatch(answer, -1) {
			for _, id := range bytes.Split(match[1], []byte(",")) {
				value, err := strconv.ParseInt(string(id), 10, 64)
				if err != nil {
					t.Fatalf("read the event id %q of an answer's event_ids: %v", id, err)
				}
				count(readerNumbering([]byte("id")), value)
			}
		}
	}
	ranks := map[int64]int{}
	for _, instant := range instants {
		ranks[instant] = 0
	}
	ordered := slices.Sorted(maps.Keys(ranks))
	for rank, instant := range ordered {
		ranks[instant] = rank + 1
	}
	base := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	for text, instant := range instants {
		normalizer.times[text] = base.Add(time.Duration(ranks[instant]) * time.Second).Format(time.RFC3339Nano)
	}
	for name, values := range counted {
		normalizer.counters[name] = map[string]string{}
		for rank, value := range slices.Sorted(maps.Keys(values)) {
			normalizer.counters[name][strconv.FormatInt(value, 10)] = strconv.Itoa(rank + 1)
		}
	}
	return normalizer
}

func (n readerNormalizer) Apply(answer []byte) []byte {
	answer = readerUUIDPattern.ReplaceAllFunc(answer, func(id []byte) []byte { return []byte(n.ids[string(id)]) })
	answer = readerTimePattern.ReplaceAllFunc(answer, func(text []byte) []byte { return []byte(n.times[string(text)]) })
	answer = readerCounterPattern.ReplaceAllFunc(answer, func(match []byte) []byte {
		parts := readerCounterPattern.FindSubmatch(match)
		return []byte(`"` + string(parts[1]) + `":` + n.counters[readerNumbering(parts[1])][string(parts[2])])
	})
	return readerEventIDsPattern.ReplaceAllFunc(answer, func(match []byte) []byte {
		ids := bytes.Split(readerEventIDsPattern.FindSubmatch(match)[1], []byte(","))
		for index, id := range ids {
			ids[index] = []byte(n.counters[readerNumbering([]byte("id"))][string(id)])
		}
		return slices.Concat([]byte(`"event_ids":[`), bytes.Join(ids, []byte(",")), []byte("]"))
	})
}
