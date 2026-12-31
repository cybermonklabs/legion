//go:build testhooks

package core

// SearchKeptTextsForZZ is each text of the keyword read, at each depth, with its count and its ways.
func SearchKeptTextsForZZ(p SearchParameters) map[string]string {
	texts := map[string]string{"way-new": searchKeywordListRowsKept, "way-new-recount": searchKeywordListRowsReached, "count-new": p.bm25Count(), "engine": searchEngineReadingSQL}
	depths := searchKeywordListProductionDepths
	for at := range 4 {
		wide, narrow := []string{"1001", "4004", "16016", "64064"}[at], []string{"120", "480", "1920", "7680"}[at]
		for _, form := range []struct {
			name  string
			path  searchBM25Path
			parts searchQueryParts
			total bool
		}{
			{"new-wide-" + wide, searchBM25Wide, searchWordsAlone, true},
			{"new-narrow-" + narrow, searchBM25Narrow, searchWordsAlone, true},
			{"new-quoted-" + narrow, searchBM25Narrow, searchQueryParts{words: true, conditions: true}, true},
			{"new-restricted-" + narrow, searchBM25Narrow, searchQueryParts{words: true, conditions: true}, false},
			{"new-newest-" + narrow, searchBM25Narrow, searchQueryParts{conditions: true}, true},
		} {
			texts[form.name], _ = searchKeywordListReadSQL(searchOneProject, searchSince, p.Kinds.candidateKinds(), 0, form.path, depths, form.parts, form.total)
		}
		depths = depths.deeper()
	}
	return texts
}
