package apicode

// LegionOutageInputInvalid is a Legion outage write whose item or effect is not positive, whose join
// lacks its obligation kind, subject or positive episode, whose end carries an obligation or a start
// error, or whose action is neither join nor end (POST /api/v2/projects/{key}/legion-outages),
// answered INVALID_BODY.
var LegionOutageInputInvalid = Condition{"legion outage input invalid"}
