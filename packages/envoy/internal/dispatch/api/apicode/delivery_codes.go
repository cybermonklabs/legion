package apicode

import (
	"net/http"
)

var (
	// DeliveryNotConfigured refuses a live socket's Delivery view (its timeline, measures or
	// pipeline) while no delivery settings are set.
	DeliveryNotConfigured  = both("DELIVERY_NOT_CONFIGURED", http.StatusNotFound)
	DeliverySettingsAccess = both("DELIVERY_SETTINGS_ACCESS", http.StatusConflict)
	DeliverySettingsInput  = both("DELIVERY_SETTINGS_INPUT", http.StatusBadRequest)
)
