# Fixtures of the tab-work measure

Captured from the real server by one run of

```bash
cd packages/dispatch
DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin bun e2e/tools/capture-live.ts --out e2e/__tests__/fixtures/tab-work
```

on 2026-12-04T09:01:51.886Z, at the head f68152fa3b907ae57cacc1349ded1f9ffd4ed7e0 with the changes of INFRA-7690's W5 in the working copy, seeded at the `ci` shape.
`e2e/tools/capture-live.ts` says what the run does; these files are its output, laid out by the repository's formatter (biome) and otherwise unedited.

- `frames.json`: every frame each `/ws/live` socket of `alice` sent and received, in order, and each socket's close.
- `answers/<name>.<equal|unequal>.json`: two answers of one read and what came between them; the file name says how the measure's compare judges them.
- `subjects.json`: the subjects file `dispatch-seed --subjects` wrote.

Frame shapes captured:

- received events_start
- received event
- received heartbeat
- received ended
- received error
- received agent responder
- received agent replay
- received agent frame
- sent subscribe
- sent unsubscribe

Socket closes captured: 4001, 1000.

Frame shapes not captured, which no row reads:

- received snapshot: the run subscribes no delivery view, and only a delivery view is sent it
- received delta: the run subscribes no delivery view, and only a delivery view is sent it
- received freshness: the run subscribes no delivery view, and only a delivery view is sent it
