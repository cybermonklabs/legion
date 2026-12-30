package apicode

// OutageEffectReused is a join or an end of a Legion outage whose item and effect name an effect
// already written with other content (POST /api/v2/projects/{key}/legion-outages), answered
// KEY_REUSED, as a repeated key with another body is.
var OutageEffectReused = Condition{"outage effect reused with other content"}
