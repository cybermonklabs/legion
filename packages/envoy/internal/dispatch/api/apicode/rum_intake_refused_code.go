package apicode

// RUMIntakeRefused is a browser's RUM batch that the RUM intake refused. Its status is the
// intake's, so the browser's RUM library sends the batch again where it would for the intake's own
// answer.
var RUMIntakeRefused = v2OnlyStatusFromCall("RUM_INTAKE_REFUSED", "RUM Intake Refused", "The RUM intake refused the browser's batch. It answers with the status that the intake answered.")
