package apicode

// DeliverySettingsInvalid is delivery settings with a blank workflow path, no population
// author, or no production job name, a blank one or one named twice.
var DeliverySettingsInvalid = Condition{"delivery settings input invalid"}
