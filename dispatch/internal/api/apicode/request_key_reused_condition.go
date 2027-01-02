package apicode

// RequestKeyReused is a write under a key that an earlier write with other content took: an
// Idempotency-Key, or the item and effect of a Legion outage's join or end.
var RequestKeyReused = shared("request key reused with other content", KeyReused)
