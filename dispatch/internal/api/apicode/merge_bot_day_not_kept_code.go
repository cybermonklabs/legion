package apicode

import "net/http"

// MergeBotDayNotKept refuses a UTC day wholly before the merge bot's retention cutoff.
var MergeBotDayNotKept = v2Only("MERGE_BOT_DAY_NOT_KEPT", http.StatusGone, "The merge bot group history asked for is no longer kept: the UTC day, or the start of the readiness window, is before the merge bot's retention cutoff.")
