# One line of a minute past the end of the range.
include "day"; day | .[500].jsonPayload.minute = "2026-01-02T00:00:00Z"
