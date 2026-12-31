package apicode

// OutageCallerProvesNoSession is a join or an end of a Legion outage from a bearer credential that
// proves no session, which the body has no actor to name (POST
// /api/v2/projects/{key}/legion-outages), answered ACTOR_KIND before the check of the project's
// daemon.
var OutageCallerProvesNoSession = Condition{"outage caller proves no session"}
