package apicode

// PlanHolderIssueLocked is a write to an issue's plan document that the team of another issue
// holds, made while another request holds the owner lock of that team's issue for longer than the
// write waits for it, answered STATE_STALE.
var PlanHolderIssueLocked = Condition{"plan holder's issue locked past the write's wait"}
