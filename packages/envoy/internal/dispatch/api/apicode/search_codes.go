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
	// SearchRecordNotFound can precede the search record's commit; retry the opened hit once
	// after a second with a new Idempotency-Key.
	SearchRecordNotFound = both("SEARCH_RECORD_NOT_FOUND", http.StatusNotFound)
	SearchRecordNotYours = both("SEARCH_RECORD_NOT_YOURS", http.StatusForbidden)

	OpenedHitNotAtRank = both("OPENED_HIT_NOT_AT_RANK", http.StatusConflict)

	SearchRecordsWindowOver24Hours = both("SEARCH_RECORDS_WINDOW_OVER_24_HOURS", http.StatusBadRequest)
)

var (
	ReaderWordsForbidden = both("READER_WORDS_FORBIDDEN", http.StatusForbidden)
)

var (
	AsOfSearchNotFilled = v1Only(contracts.DispatchAsOfSearchNotFilled, http.StatusConflict)
)
