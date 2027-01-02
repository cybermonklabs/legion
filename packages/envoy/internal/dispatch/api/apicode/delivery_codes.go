package apicode

import (
	"net/http"
)

var (
	DeliverySettingsAccess = v2Only("DELIVERY_SETTINGS_ACCESS", http.StatusConflict, "The GitHub App cannot read the delivery settings' repository or its workflows: it has no key, is not installed there, or cannot read its contents.")
	DeliverySettingsInput  = v2Only("DELIVERY_SETTINGS_INPUT", http.StatusBadRequest, "The delivery settings are invalid: a workflow path is missing or not found in the repository, no population author is named, or a production job name is refused.")
)
