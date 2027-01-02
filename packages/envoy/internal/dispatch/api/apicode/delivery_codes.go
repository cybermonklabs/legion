package apicode

import (
	"net/http"
)

var (
	DeliverySettingsAccess = v2Only("DELIVERY_SETTINGS_ACCESS", http.StatusConflict, "The GitHub App cannot read the delivery settings' repository or its workflows: it has no key, is not installed there, or cannot read its contents.")
	DeliverySettingsInput  = v2Only("DELIVERY_SETTINGS_INPUT", http.StatusBadRequest, "The delivery settings are invalid: a workflow path is missing or not found in the repository, no population author is named, or a production job name is refused.")
)

// MergeBotStopUnconfirmed reports a saved change whose stop could not be confirmed.
var MergeBotStopUnconfirmed = v2Only("MERGE_BOT_STOP_UNCONFIRMED", http.StatusServiceUnavailable,
	"Dispatch saved the merge bot settings change but could not confirm that every earlier send had settled and every registered build follows the stop. Read GET /api/v2/settings?include=merge_bot for the current settings. Check the merge bot journal and GitHub for sends.")
