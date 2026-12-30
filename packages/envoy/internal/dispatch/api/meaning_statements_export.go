package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MeaningStatements is what main sends for a search by meaning, the meaning arms of the
// related-item check of one project and the check's leg to other projects, with the settings their
// transactions open with. Cut is the literal that stands in each past-time statement for its cut.
type MeaningStatements struct {
	Settings   []string          `json:"settings"`
	Cut        string            `json:"cut"`
	Statements map[string]string `json:"statements"`
}

// WrittenMeaningStatements answers them by name: a search's by its form and kinds ("scoped all",
// "every issue"), a past-time search's by whether it ranks its words' matches first, as an
// unfiltered one does ("past every all ranked"), or keeps every row its filters pass ("past every
// all whole"), and the check's as its opener and arms alone, with the credential it reads as at
// $16.
func WrittenMeaningStatements() MeaningStatements {
	const checkSeen = 16
	texts := map[string]string{
		"related other projects": relatedOtherProjectsSQL,
		"related scoped":         relatedQOpener(checkSeen) + searchMeaningArms(checkSeen, meaningOneProject, searchSince, searchMeaningUnindexedKinds),
	}
	all := searchKinds(0).statements()
	texts["joined all"] = all.meaningJoined
	texts["several all"] = all.meaningSeveral
	texts["several joined all"] = all.meaningSeveralJoined
	texts["joined until all"] = all.meaningJoinedUntil
	texts["several joined until all"] = all.meaningSeveralJoinedUntil
	versions := store.TextVersions{Cut: time.Date(2001, time.February, 3, 4, 5, 6, 7000, time.UTC)}
	texts["past every all whole"] = searchAsOfMeaningQuery(versions, false, 0)
	texts["past scoped all whole"] = searchAsOfMeaningScopedQuery(versions, false, 0)
	sets := map[string]searchKinds{"all": 0}
	for index, kind := range searchIndexedKinds {
		sets[kind] = searchNoKind &^ (1 << index)
	}
	for name, set := range sets {
		texts["every "+name] = set.statements().meaningEvery
		texts["scoped "+name] = set.statements().meaningScoped
		if set.hasMeaningArm() {
			texts["past every "+name+" ranked"] = searchAsOfMeaningQuery(versions, true, set)
			texts["past scoped "+name+" ranked"] = searchAsOfMeaningScopedQuery(versions, true, set)
		}
	}
	return MeaningStatements{Settings: searchMeaningScan, Cut: searchAsOfLiteral(versions), Statements: texts}
}
