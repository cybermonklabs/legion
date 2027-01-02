package apicode

var (
	// SearchRecordMissing is the {id} of a search record (POST
	// /api/v2/search-records/{id}/opened-hits) that names no record the caller may list: no search
	// made it, the caller may not list it (GET /api/v2/search-records), or the search's record is not
	// stored yet, which a hit opened before that store ends meets.
	SearchRecordMissing = shared("search record missing", SearchRecordNotFound)
)

var (
	// SearchAuthorInvalid is a search's author filter that is no one actor id.
	SearchAuthorInvalid = Condition{"search author invalid"}
	// NumberProjectMalformed is a search's number_project that is no project key.
	NumberProjectMalformed = Condition{"number project malformed"}
	// SearchCoverageTimedOut is a search coverage whose one statement ran past its bound.
	SearchCoverageTimedOut = Condition{"search coverage timed out"}
	// SearchCoverageCountsUnfilled is a search coverage asked while the search upkeep is not active
	// and the older count triggers no longer work, so no counts are ready.
	SearchCoverageCountsUnfilled = Condition{"search coverage counts unfilled"}
	// SearchCoverageCountsBehind is a search coverage asked while more marked writes wait to be
	// applied, or more deltas wait to be folded, than the read reads.
	SearchCoverageCountsBehind = Condition{"search coverage counts behind"}
	// SearchCoverageOutOfReach is a search coverage asked by a caller that may not read every
	// project, or by a limited member: the report counts the items of every project, so it is
	// answered only to an open member or the server's own caller that may read them all, and
	// refused as a read nobody holds, 404 NOT_FOUND.
	SearchCoverageOutOfReach = Condition{"search coverage of a caller that may not read every project, or that is a limited member"}
	// SearchAtCapacity is a search that waited for a meaning slot, found none free, and whose
	// keyword search alone found nothing, so its result is unknown.
	SearchAtCapacity = Condition{"meaning search at capacity"}
	// SearchTimedOut is a search whose keyword or meaning statement ran past its bound.
	SearchTimedOut = Condition{"search timed out"}
)

var (
	// OpenedHitNotAtItsRank is an opened hit whose search's record holds no result of the hit's
	// kind and id that the caller may see now at the hit's rank, its place in the answer's results
	// plus the answer's offset.
	OpenedHitNotAtItsRank = Condition{"opened hit not at its rank"}
	// SearchRecordsWindowOverADay is a read of the search records (GET /api/v2/search-records)
	// whose window is no window of at most 24 hours: from or to left out, or to more than 24 hours
	// after from.
	SearchRecordsWindowOverADay = Condition{"search records window over 24 hours"}
)

var (
	// SearchRecordOfAnotherCaller is an opened hit of a search another caller made (POST
	// /api/v2/search-records/{id}/opened-hits), in a record the caller may list: the record's caller
	// kind and id, as the search's access-log line named them, are not those of the caller that
	// reports the hit.
	SearchRecordOfAnotherCaller = Condition{"search record of another caller"}
)

var (
	// SearchIntakeDestinationMoved is a Search capture's first message (POST
	// /api/v2/issues/{key}/search-intake) whose session is not the configured one when the write commits.
	SearchIntakeDestinationMoved = Condition{"the configured search intake session changed"}
	// SearchIntakeReaderUnavailable is a Search capture's first message while the outbox holder is a
	// relay that cannot read the search-intake reason.
	SearchIntakeReaderUnavailable     = Condition{"the outbox holder cannot relay search intake messages"}
	SearchRouteDestinationUnavailable = Condition{"the configured Search route changed, the session holds a controller role, or a controller claim involving it is changing"}
	SearchRouteClaimUnreadable        = Condition{"the controller claim authority is unavailable for the Search route"}
)

var (
	// ReaderUnnamed is a read of a reader's words that names no reader (GET /api/v2/words with
	// no reader).
	ReaderUnnamed = Condition{"reader unnamed"}
	// ReaderWordsOfAnotherPerson is a person signed in at a browser who reads the recorded words
	// of another person.
	ReaderWordsOfAnotherPerson = Condition{"reader words of another person"}
)
