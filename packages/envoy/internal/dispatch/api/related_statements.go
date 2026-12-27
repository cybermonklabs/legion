package api

import "fmt"

const (
	relatedKeywordSeen          = 11
	relatedKeywordExcludingSeen = 12
	relatedMeaningSeen          = 14
	relatedMeaningExcludingSeen = 15
)

var (
	relatedKeywordLegs           = searchKeywordLegs(relatedCoordinationRank)
	relatedKeywordQuery          = relatedQOpener(relatedKeywordSeen) + relatedTermWeights(9) + searchQueryBody(relatedKeywordLegs, relatedFusedSQL, "", relatedKeywordSeen)
	relatedKeywordExcludingQuery = relatedQOpener(relatedKeywordExcludingSeen) + relatedTermWeights(9) +
		searchQueryBody(relatedKeywordLegs, relatedFusedSQL, relatedExcludedOwners(11), relatedKeywordExcludingSeen)
	relatedMeaningQuery = relatedQOpener(relatedMeaningSeen) + relatedTermWeights(12) +
		searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, "", relatedMeaningSeen, meaningEveryProject)
	relatedMeaningScopedQuery = relatedQOpener(relatedMeaningSeen) + relatedTermWeights(12) +
		searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, "", relatedMeaningSeen, meaningOneProject)
	relatedMeaningJoinedQuery = relatedQOpener(relatedMeaningSeen) + relatedTermWeights(12) +
		searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, "", relatedMeaningSeen, meaningOneProjectJoined)
	relatedMeaningExcludingQuery = relatedQOpener(relatedMeaningExcludingSeen) + relatedTermWeights(12) +
		searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, relatedExcludedOwners(14), relatedMeaningExcludingSeen, meaningEveryProject)
	relatedMeaningScopedExcludingQuery = relatedQOpener(relatedMeaningExcludingSeen) + relatedTermWeights(12) +
		searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, relatedExcludedOwners(14), relatedMeaningExcludingSeen, meaningOneProject)
	relatedMeaningJoinedExcludingQuery = relatedQOpener(relatedMeaningExcludingSeen) + relatedTermWeights(12) +
		searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, relatedExcludedOwners(14), relatedMeaningExcludingSeen, meaningOneProjectJoined)
	relatedKeywordStatement       = relatedStatement{plain: relatedKeywordQuery, excluding: relatedKeywordExcludingQuery}
	relatedMeaningStatement       = relatedStatement{plain: relatedMeaningQuery, excluding: relatedMeaningExcludingQuery}
	relatedMeaningScopedStatement = relatedStatement{plain: relatedMeaningScopedQuery, excluding: relatedMeaningScopedExcludingQuery}
	relatedMeaningJoinedStatement = relatedStatement{plain: relatedMeaningJoinedQuery, excluding: relatedMeaningJoinedExcludingQuery}
)

type relatedStatement struct {
	plain     string
	excluding string
}

func relatedCoordinationRank(searchColumn string) string {
	return "((select sum(w.idf) from term_weights w where " + searchColumn + " @@ w.tq) + 0.001 * ts_rank_cd(" + searchColumn + ", q.tsq, 32))"
}

func relatedTermWeights(lexemes int) string {
	return fmt.Sprintf(`term_weights as (
  select quote_literal(w.lexeme)::tsquery as tq, w.idf from unnest($%d::text[], $%d::float8[]) w(lexeme, idf)
),
`, lexemes, lexemes+1)
}

const relatedFusedSQL = `fused as (
  select kind, id, bool_or(own) as own_lead, sum(1.0 / ($8 + pos)) as score
    from legs group by kind, id
),
`
