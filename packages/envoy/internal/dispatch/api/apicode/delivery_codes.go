package apicode

import (
	"net/http"
)

var (
	DeliverySettingsAccess = v2Only("DELIVERY_SETTINGS_ACCESS", http.StatusConflict, "The GitHub App cannot read the delivery settings' repository or its workflows: it has no key, is not installed there, or cannot read its contents.")
	DeliverySettingsInput  = v2Only("DELIVERY_SETTINGS_INPUT", http.StatusBadRequest, "The delivery settings are invalid: a workflow path is missing or not found in the repository, no population author is named, or a production job name is refused.")
)

// MergeBotStopUnconfirmed is a change of PATCH /api/v2/settings that left an operator's stop of the
// merge bot standing and committed, whose request ended before no send that the bot began before the
// stop could begin anything more.
var MergeBotStopUnconfirmed = v2Only("MERGE_BOT_STOP_UNCONFIRMED", http.StatusServiceUnavailable, "The operator's stop of the merge bot was saved and stands, but the request ended before Dispatch confirmed that no merge call or merge-bot success post that the bot began before the stop can still begin. Read the settings: 65 seconds after a read that shows the stop, none can. Or send the stop again, which changes nothing and waits again.")
