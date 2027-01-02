package apicode

// RunReportCallerProvesNoSession is a call of a route that a run's worker or a Legion daemon alone
// may call, from a bearer credential that proves no session, answered ACTOR_KIND before the check
// of the launch's worker or the issue's daemon.
var RunReportCallerProvesNoSession = Condition{"run report caller proves no session"}
