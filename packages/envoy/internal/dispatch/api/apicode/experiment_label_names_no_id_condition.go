package apicode

// ExperimentLabelNamesNoID is the {label} of GET /api/v2/projects/{key}/activity/experiments/{label}
// that is not the experiment label prefix followed by an ID of the required form, answered
// INVALID_QUERY.
var ExperimentLabelNamesNoID = Condition{"experiment label names no id"}
