package apicode

import (
	"net/http"
)

var (
	DeliveryNotConfigured  = both("DELIVERY_NOT_CONFIGURED", http.StatusNotFound)
	DeliverySettingsAccess = both("DELIVERY_SETTINGS_ACCESS", http.StatusConflict)
	DeliverySettingsInput  = both("DELIVERY_SETTINGS_INPUT", http.StatusBadRequest)
)
