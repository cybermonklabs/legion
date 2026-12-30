package apicode

// RunReportCallerProvesNoSession is a call of a Legion run's launch or report routes (under
// /issues/{key}/runs/{run}) from a bearer credential that proves no session, answered ACTOR_KIND
// before the check of the launch's worker or the issue's daemon.
var RunReportCallerProvesNoSession = Condition{"run report caller proves no session"}
