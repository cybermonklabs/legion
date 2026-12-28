package apicode

import (
	"net/http"
)

var (
	DeliveryNotConfigured  = both("DELIVERY_NOT_CONFIGURED", http.StatusNotFound)
	DeliverySettingsAccess = both("DELIVERY_SETTINGS_ACCESS", http.StatusConflict)
	DeliverySettingsInput  = both("DELIVERY_SETTINGS_INPUT", http.StatusBadRequest)
)

// MergeBotWorkflowUnconfigured refuses a shadow report that needs GitHub runs when the group workflow is unset.
var MergeBotWorkflowUnconfigured = v2Only("MERGE_BOT_WORKFLOW_UNCONFIGURED", http.StatusServiceUnavailable)
