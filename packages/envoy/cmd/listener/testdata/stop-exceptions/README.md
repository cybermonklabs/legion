# Captured stop-rule delivery exception

`delivery-failed.json` is an exact copy of `packages/daemon/internal/daemon/testdata/stop-exceptions/delivery-failed.json`, captured from `TestAListenerProcessStoppedWithAFullStreamEndsEachKnownUnstoredMessageUnderTheStopRule` at `b146c6907fd2b4df53afb61e3eb9c862959415f3`.
Like that file, it is the captured envelope as Biome formats it: only whitespace and the final newline differ from the captured bytes.

Row 2 compares every published stop exception's JSON field names and value types against this fixture, requiring `source == "envoy"`, `reason == "delivery_failed"` and non-empty `event_id`.
