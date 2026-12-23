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
	relatedMeaningQuery, relatedMeaningScopedQuery, relatedMeaningJoinedQuery,
	relatedMeaningExcludingQuery, relatedMeaningScopedExcludingQuery, relatedMeaningJoinedExcludingQuery = relatedMeaningQueries(nil)
	relatedKeywordStatement  = relatedStatement{plain: relatedKeywordQuery, excluding: relatedKeywordExcludingQuery}
	relatedMeaningStatements = relatedStatements{
		meaning:       relatedStatement{plain: relatedMeaningQuery, excluding: relatedMeaningExcludingQuery},
		meaningScoped: relatedStatement{plain: relatedMeaningScopedQuery, excluding: relatedMeaningScopedExcludingQuery},
		meaningJoined: relatedStatement{plain: relatedMeaningJoinedQuery, excluding: relatedMeaningJoinedExcludingQuery},
	}
)

func relatedMeaningQueries(extra []searchCommentArm) (plain, scoped, joined, excluding, scopedExcluding, joinedExcluding string) {
	query := func(exclude string, seen int, scope meaningProjectScope) string {
		return relatedQOpener(seen) + relatedTermWeights(12) +
			buildSearchMeaningBody(relatedKeywordLegs, relatedFusedSQL, exclude, seen, scope, searchSince, 0, extra)
	}
	return query("", relatedMeaningSeen, meaningEveryProject),
		query("", relatedMeaningSeen, meaningOneProject),
		query("", relatedMeaningSeen, meaningOneProjectJoined),
		query(relatedExcludedOwners(14), relatedMeaningExcludingSeen, meaningEveryProject),
		query(relatedExcludedOwners(14), relatedMeaningExcludingSeen, meaningOneProject),
		query(relatedExcludedOwners(14), relatedMeaningExcludingSeen, meaningOneProjectJoined)
}

type relatedStatements struct {
	meaning, meaningScoped, meaningJoined relatedStatement
}

func newRelatedStatements(extra []searchCommentArm) relatedStatements {
	plain, scoped, joined, excluding, scopedExcluding, joinedExcluding := relatedMeaningQueries(extra)
	return relatedStatements{
		meaning:       relatedStatement{plain: plain, excluding: excluding},
		meaningScoped: relatedStatement{plain: scoped, excluding: scopedExcluding},
		meaningJoined: relatedStatement{plain: joined, excluding: joinedExcluding},
	}
}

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
