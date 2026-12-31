package graph

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/words", Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight: routing.SightOpenOnly,
		Read:  core.ReadNoHistory,
		Description: "The words one person asked about, the person reader names by their login, one page " +
			"of them: {items, total, limit, offset}, items limit words (1 to 200, default 50) from offset, the most recently " +
			"asked first, and total how many words the person asked about. Each word is {word, times, last}, listed once as " +
			"the person last wrote it, however its case differs, with how many of their records name it and when they last " +
			"asked. A record is a Define use of theirs (POST /definitions). While a project is private, a word counts " +
			"only where the caller sees the question or the document that it was asked about, and that document is not " +
			"deleted. A query that names no reader is 400 " +
			"INVALID_QUERY. Any agent's token reads any reader's words, and a person signed in at a browser their own: " +
			"another person's are 403 READER_WORDS_FORBIDDEN.",
		Handler:  (&Server{Server: s}).getReaderWords,
		Resource: "words", Kind: routing.KindCollection,
		Query:       readerWordsQuery{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[store.ReaderWord]{}},
		Refusals:    core.ListRefusals(readerUnnamedRefusal, readerWordsForbiddenRefusal),
		RefusalForm: routing.RefusalProblem,
	}
})
