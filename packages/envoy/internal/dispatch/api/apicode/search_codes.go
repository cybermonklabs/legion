package apicode

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

var (
	InvalidAuthor = both("INVALID_AUTHOR", http.StatusBadRequest)
)

var (
	InvalidKeywordsOnly = both("INVALID_KEYWORDS_ONLY", http.StatusBadRequest)
)

var (
	InvalidNumberProject = both("INVALID_NUMBER_PROJECT", http.StatusBadRequest)
)

var (
	SearchCoverageFoldBehind = both("SEARCH_COVERAGE_FOLD_BEHIND", http.StatusServiceUnavailable)
	SearchCoverageNotFilled  = both("SEARCH_COVERAGE_NOT_FILLED", http.StatusServiceUnavailable)
	SearchCoverageTimeout    = both("SEARCH_COVERAGE_TIMEOUT", http.StatusServiceUnavailable)
	SearchBusy               = both("SEARCH_BUSY", http.StatusServiceUnavailable)
	SearchTimeout            = both("SEARCH_TIMEOUT", http.StatusServiceUnavailable)
)

var (
	// SearchRecordNotFound answers an {id} that names no search record: an id no search made, or
	// the id of a search whose record is not stored yet, since a search stores its record only once
	// it has answered. The command bar sends a hit this refuses once more, a second later, under a
	// new Idempotency-Key.
	SearchRecordNotFound = both("SEARCH_RECORD_NOT_FOUND", http.StatusNotFound)
	// SearchRecordNotYours refuses a hit of a search another caller made: the record's caller kind
	// and id are not the caller's, compared as both are stored: cut as the request's access-log
	// line cuts them, and, where the id holds text a column cannot store, with each run of bytes
	// that are not UTF-8, and each U+0000, replaced by U+FFFD before the cut.
	SearchRecordNotYours = both("SEARCH_RECORD_NOT_YOURS", http.StatusForbidden)
	// OpenedHitNotAtRank refuses a hit the search's record does not hold at its rank: no result of
	// the hit's kind and id at its place in the answer's results plus the answer's offset.
	OpenedHitNotAtRank = both("OPENED_HIT_NOT_AT_RANK", http.StatusConflict)
	// SearchRecordsWindowOver24Hours refuses a read of the search records whose window is no window
	// of at most 24 hours: from or to left out, or to more than 24 hours after from, so no read
	// counts or scans more than one day of records.
	SearchRecordsWindowOver24Hours = both("SEARCH_RECORDS_WINDOW_OVER_24_HOURS", http.StatusBadRequest)
)

var (
	// ReaderWordsForbidden refuses a person who reads another person's recorded words.
	ReaderWordsForbidden = both("READER_WORDS_FORBIDDEN", http.StatusForbidden)
)

var (
	AsOfSearchNotFilled = v1Only(contracts.DispatchAsOfSearchNotFilled, http.StatusConflict)
)
