package delivery

import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

var (
	SettingsInvalidRefusal      = apicode.Refusal{Condition: apicode.DeliverySettingsInvalid, Code: apicode.DeliverySettingsInput}
	RepositoryUnreadableRefusal = apicode.Refusal{Condition: apicode.DeliveryRepositoryUnreadable, Code: apicode.DeliverySettingsAccess}
)
