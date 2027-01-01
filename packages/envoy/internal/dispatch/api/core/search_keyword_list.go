package core

import (
	"fmt"

	"strconv"
	"strings"
)

const (
	SearchKeywordListRows     = 300
	SearchKeywordListWideRows = 100000

	SearchKeywordListMatches = 120
	searchKeywordListDeeper  = 4
)

const (
	SearchKeywordListUnwritten  = "unwritten_rows"
	SearchKeywordListAnswered   = "answered_kinds"
	SearchKeywordListPathPrefix = "one-"
	SearchKeywordListReadOrder  = "order by list, first, second, written_at desc, id, kind"
)

type SearchKeywordListDepths struct {
	Rows, Scan, KindRows, KindScan int  `json:"-" dispatch:"private"`
	Again, Counted                 bool `json:"-" dispatch:"private"`
}

func (d SearchKeywordListDepths) Deeper() SearchKeywordListDepths {
	if d.Again {
		d.Scan *= searchKeywordListDeeper
	}
	d.KindScan *= searchKeywordListDeeper
	d.Again = true
	return d
}

const (
	searchKeywordListLengths  = "bm25_lengths"
	searchKeywordListOneChunk = 262144
	SearchKeywordListItemText = "select candidate_text.text from search_items candidate_text where candidate_text.ctid = c.item"
)

func SearchKeywordListLengthSteps() string {
	steps := make([]string, 256)
	for at := range steps {
		step := at
		if at >= 24+8 {
			step = 24 + ((at-24)&7|8)<<((at-24)>>3-1)
		}
		steps[at] = strconv.Itoa(step)
	}
	return searchKeywordListLengths + " as materialized (select '{" + strings.Join(steps, ",") + "}'::int[] as steps)"
}

func SearchKeywordListLengthOf(words string) string {
	const steps = "(select steps from " + searchKeywordListLengths + ")"
	return "(" + steps + ")[width_bucket(" + words + ", " + steps + ")]"
}

func SearchKeywordListCounted(text string) string {
	return fmt.Sprintf(`select tally.lexemes, tally.counts, %[2]s as length
      from (%[1]s) whole
     cross join lateral (select array_agg(part.lexeme) as lexemes, array_agg(part.n) as counts, coalesce(sum(part.n), 0)::int as words
                           from (select u.lexeme, coalesce(array_length(u.positions, 1), 1) as n
                                   from unnest(to_tsvector((select search_items_bm25_config()), whole.text)) u) part) tally
     where octet_length(whole.text) <= %[3]d
    union all
    select tally.lexemes, tally.counts, tally.length
      from (%[1]s) whole cross join lateral search_items_bm25_terms_of(whole.text) tally
     where octet_length(whole.text) > %[3]d`, text, SearchKeywordListLengthOf("tally.words"), searchKeywordListOneChunk)
}

const (
	SearchKeywordListLongText = 65536
	SearchKeywordListOwnProbe = "own_probes"
	SearchKeywordListNoted    = "exists (select from search_items_unwritten u where u.kind = s.kind and u.id = s.id)"
)

func SearchKeywordListOwnProbeOf(kind string) string {
	return "(select own.* from " + SearchKeywordListOwnProbe + " own where own.kind = " + kind + ")"
}

func SearchKeywordListUnseen(probe string) string {
	return "(select coalesce(0.08 * max(probe_error.avgdl) + 24, 0) / 16777216 from " + probe + " probe_error)"
}

const SearchKeywordListUncutText = 131072

var SearchKeywordListOneText = []string{"comment", "ask", "message"}

type SearchKeywordListSources struct {
	Scans         []string `json:"-" dispatch:"private"`
	Scored        string   `json:"-" dispatch:"private"`
	Exact, Unseen string   `json:"-" dispatch:"private"`
	OfKind        bool     `json:"-" dispatch:"private"`
	Rows          int      `json:"-" dispatch:"private"`
	Guesses       bool     `json:"-" dispatch:"private"`
	Counted       bool     `json:"-" dispatch:"private"`
}

func (from SearchKeywordListSources) Among(row string) string {
	if from.OfKind {
		return "partition by " + row + ".kind "
	}
	return ""
}

func SearchKeywordListSettled(rows, exact, only string, ofKind bool) string {
	apart, among := "partition by ", ""
	if ofKind {
		apart, among = "partition by c.kind, ", "partition by c.kind "
	}
	const group = "c.low, c.high, c.words, case when c.words is null then c.kind || c.id end"
	same, beside := "over ("+apart+group+")", "over ("+among+"order by "+group+" groups between "
	return `select c.*, coalesce(c.known, case when c.contested then max(c.found) ` + same + ` else c.low end) as score, c.known is null and not c.contested as rough
           from (select c.*, case when c.contested and c.first = 1 then ` + exact + ` end as found
                   from (select c.*, row_number() ` + same + ` as first,
                                ` + only + `c.known is null and (coalesce(max(c.high) ` + beside + `unbounded preceding and 1 preceding) >= c.low, false)
                                  or coalesce(min(c.low) ` + beside + `1 following and 1 following) <= c.high, false)) as contested
                           from (` + rows + `) c) c
                 offset 0) c`
}

type SearchKeywordListGate struct {
	Source, Holds string `json:"-" dispatch:"private"`
}

func SearchKeywordListHoldsAll(matches string, cutoff int) string {
	return "(select count(*) from " + matches + ") <= " + strconv.Itoa(cutoff)
}

const SearchKeywordListRowsKept = `select coalesce(sum(items), 0) >= $2, coalesce(bool_or(listed), false)
  from search_word_projects where project_key = any($1::text[])`

const SearchKeywordListRowsReached = `select count(*) >= $2
  from (select from search_items s where s.project_key = any($1::text[]) limit $2) counted`

type SearchKeywordLists uint8

const (
	SearchKindLists SearchKeywordLists = iota
	SearchKindListsByOwnRows
	SearchOneKeywordList
)

const SearchKeywordListReadyFailedLine = "dispatch search: read whether the BM25 count fill is finished and search_items_unwritten exists; until a read answers, a search makes a keyword list for each kind"
