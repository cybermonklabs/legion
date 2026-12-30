# One sample whose GitHub lastHandledAt is 121 s after its at.
include "samples"; day | .[700].consumers[1].lastHandledAt = (1767225600 + 700 * 60 + 30 + 121 | strftime("%Y-%m-%dT%H:%M:%SZ"))
