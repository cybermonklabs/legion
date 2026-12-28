package apicode

import "net/http"

// GitHubLinkOutcomeUnknown is a GitHub link completion whose write the database neither confirmed
// nor refused: the account may be linked.
var GitHubLinkOutcomeUnknown = server("GITHUB_LINK_OUTCOME_UNKNOWN", http.StatusInternalServerError, "The database neither confirmed nor refused the write of the GitHub link, so the account may be linked. Settings shows whether it is.")
