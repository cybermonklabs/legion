# The boot the samples name started before the range: an earlier pod's boot.
include "samples"; day | map(.startedAt = "2025-12-31T23:59:00Z")
