package delivery

import "github.com/cybermonklabs/legion/dispatch/internal/api/apicode"

var (
	deliverySettingsInvalidRefusal      = apicode.Refusal{Condition: apicode.DeliverySettingsInvalid, Code: apicode.DeliverySettingsInput}
	deliveryRepositoryUnreadableRefusal = apicode.Refusal{Condition: apicode.DeliveryRepositoryUnreadable, Code: apicode.DeliverySettingsAccess}
)
