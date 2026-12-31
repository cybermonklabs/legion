package apicode

import "net/http"

// RUMIntakeUnavailable is a browser's RUM batch that Dispatch could not forward, since the RUM
// intake did not answer.
var RUMIntakeUnavailable = v2Only("RUM_INTAKE_UNAVAILABLE", http.StatusBadGateway, "The RUM intake did not answer, so Dispatch could not forward the browser's batch.")
