package apicode

import (
	"net/http"
)

var (
	DeliveryNotConfigured  = both("DELIVERY_NOT_CONFIGURED", http.StatusNotFound, "A live socket asks for a delivery view (its timeline, measures or pipeline) while no delivery settings are set.")
	DeliverySettingsAccess = both("DELIVERY_SETTINGS_ACCESS", http.StatusConflict, "The GitHub App cannot read the delivery settings' repository or its workflows: it has no key, is not installed there, or cannot read its contents.")
	DeliverySettingsInput  = both("DELIVERY_SETTINGS_INPUT", http.StatusBadRequest, "The delivery settings are invalid: a workflow path is missing or not found in the repository, no population author is named, or a production job name is refused.")
)

// MergeBotWorkflowUnconfigured refuses a shadow report that needs GitHub runs when the group workflow is unset.
var MergeBotWorkflowUnconfigured = v2Only("MERGE_BOT_WORKFLOW_UNCONFIGURED", http.StatusServiceUnavailable, "A merge bot shadow report needs GitHub runs while the merge bot's group workflow (ENVOY_MERGE_BOT_STAGING_WORKFLOW) is not set.")
