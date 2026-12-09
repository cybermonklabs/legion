# Captured stop-rule delivery exception

`delivery-failed.json` holds the `delivery_failed` exception envelope published by the listener process when stopped with a full stream (`TestAListenerProcessStoppedWithAFullStreamEndsEachKnownUnstoredMessageUnderTheStopRule`).
The file is that envelope as Biome formats it: only whitespace and the final newline differ from the captured bytes, and every field, every value and the `payload` string are as captured.
The unformatted bytes the capture wrote stay the evidence of the capture, outside this repository.

## Capture command

Captured from a clean listener checkout at `b146c6907fd2b4df53afb61e3eb9c862959415f3` using an observation-only overlay that exports the first collected raw exception byte slice without altering any test assertion:

```sh
cd packages/envoy
env ROLE_STOP_CAPTURE_PATH=delivery-failed.json \
  go test -count=1 -v -timeout 20m -overlay=<overlay.json> \
  -run '^TestAListenerProcessStoppedWithAFullStreamEndsEachKnownUnstoredMessageUnderTheStopRule$' \
  ./cmd/listener/
```

The same fields and values are checked by `TestTheNoticeConsumerReadsTheListenersStopExceptions` in `packages/daemon/internal/daemon` (running `(*outbox).rehold`) and by `TestAListenerProcessStoppedWithAFullStreamEndsEachKnownUnstoredMessageUnderTheStopRule` in `packages/envoy/cmd/listener` (verifying field names, value types, `source`, `reason` and non-empty `event_id`).
