package runtime

import "cmp"

// IntentTracingVariable switches on the short intent that Oh My Pi asks of a model with each tool
// call and takes off before the tool runs. The live view in Dispatch shows it as the call's title.
const IntentTracingVariable = "PI_INTENT_TRACING"

// IntentTracing is the value an Oh My Pi role starts with: the operator's own, or on. Unset, Oh My
// Pi 19.9 leaves intents off in RPC mode, and there it hands a tool the intent that a model still sends.
func IntentTracing(operator string) string { return cmp.Or(operator, "1") }
