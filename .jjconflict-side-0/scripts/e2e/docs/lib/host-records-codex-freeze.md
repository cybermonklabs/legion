# lib/host-records-codex-freeze.ts

A standalone first-row watcher used by the Codex capture schedules in the [relay proof](../host-records-relay.md).
It has no [pod proof](../host-records-pod-kind.md) placement.

```sh
bun scripts/e2e/lib/host-records-codex-freeze.ts ROLLOUT OFFSET WORDS PID
```

The caller supplies an existing rollout, its starting byte offset, a unique message marker and the real Codex engine PID.
The helper reports `ready`, reads newly appended bytes synchronously, and sends `SIGSTOP` when a complete newline-terminated portion contains the marker.
It then reports `stopped`, the time and the observed offset.
An incomplete last line cannot trigger the signal.

The tight read loop targets the interval between a user row and its companion row, about 2 ms, which is too short for a timer or a file watch.
It has no independent deadline.
The caller owns its process, timeout and cleanup, and must inspect the rollout afterwards to prove that the companion row is absent.
The helper's stopped report alone is not evidence of that absence.
