package apicode

// WholeEventLogRestricted is a read of the whole event log by a restricted member, who may read the events
// of one issue or one document at the same address (GET /api/v2/events), answered RESTRICTED_MEMBER.
var WholeEventLogRestricted = Condition{"whole event log asked for by a restricted member"}
