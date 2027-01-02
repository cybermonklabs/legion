package apicode

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

var (
	InvalidAuthor = both("INVALID_AUTHOR", http.StatusBadRequest, "A search's author is not one actor id, a person's login or a session id with no white space, within its length limit.")
)

var (
	InvalidKeywordsOnly = both("INVALID_KEYWORDS_ONLY", http.StatusBadRequest, "A search's keywords_only is not true or false.")
)

var (
	InvalidNumberProject = both("INVALID_NUMBER_PROJECT", http.StatusBadRequest, "A search's number_project is not a project key.")
)

var (
	SearchCoverageFoldBehind = both("SEARCH_COVERAGE_FOLD_BEHIND", http.StatusServiceUnavailable, "More writes than a bound are not folded into the search coverage counts yet, so the counts are not served. Try again later.")
	SearchCoverageNotFilled  = both("SEARCH_COVERAGE_NOT_FILLED", http.StatusServiceUnavailable, "The new search coverage counts are not active yet and the database keeps no earlier ones, so no counts are served. Try again later.")
	SearchCoverageTimeout    = both("SEARCH_COVERAGE_TIMEOUT", http.StatusServiceUnavailable, "The search coverage statement did not finish within its time bound, so its counts are unknown, not zero. Try again later.")
	SearchBusy               = both("SEARCH_BUSY", http.StatusServiceUnavailable, "Every meaning-search slot was held and the keywords alone found nothing, so the search's result is unknown, not empty. Retry after the seconds Retry-After gives.")
	SearchTimeout            = both("SEARCH_TIMEOUT", http.StatusServiceUnavailable, "The search did not finish within its time bound, so its result is unknown, not empty; a narrower query may finish inside the bound.")
)

var (
	// SearchRecordNotFound can precede the search record's commit; retry the opened hit once
	// after a second with a new Idempotency-Key.
	SearchRecordNotFound = both("SEARCH_RECORD_NOT_FOUND", http.StatusNotFound, "No search record has the id: no search made it, its record is not stored yet, or it passed the 90 days records are kept. A record not stored yet takes an opened hit sent again a second later, under a new Idempotency-Key.")
	SearchRecordNotYours = both("SEARCH_RECORD_NOT_YOURS", http.StatusForbidden, "The search record is another caller's search; a hit is recorded only for the caller's own search.")

	OpenedHitNotAtRank = both("OPENED_HIT_NOT_AT_RANK", http.StatusConflict, "The search record holds no result of the hit's kind and id at the hit's rank that the caller may see now.")

	SearchRecordsWindowOver24Hours = both("SEARCH_RECORDS_WINDOW_OVER_24_HOURS", http.StatusBadRequest, "A read of the search records names no from or no to, or a window wider than 24 hours.")
)

var (
	ReaderWordsForbidden = v2Only("READER_WORDS_FORBIDDEN", http.StatusForbidden, "A person reads only their own recorded words; an agent's token reads any reader's.")
)

var (
	AsOfSearchNotFilled = both(contracts.DispatchAsOfSearchNotFilled, http.StatusConflict, "A search at a past time reads the keyword index of past text, which is filled up to an earlier time only. Search at the time that Dispatch-As-Of-Filled-Through gives or before, or search again later.")
)
