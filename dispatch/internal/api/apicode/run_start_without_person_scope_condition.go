package apicode

// RunStartWithoutPersonScope is a run start under a personal credential that does not hold the
// person scope, which the run grant's gate (gateRunGrant) refuses in front of the handler.
var RunStartWithoutPersonScope = Condition{"run start without the person scope"}
