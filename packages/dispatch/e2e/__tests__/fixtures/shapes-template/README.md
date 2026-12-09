# Held shape-template hand-offs

`made.json` and `found.json` are reduced hand-offs captured from the built `dispatch-seed` CLI on a check's own PostgreSQL server.
Their matching `.stdout` files keep the held ready line.
The capture driver keeps stdin open through that line, verifies that `holder_pid` is the seed process's pid, closes stdin and requires exit 0, then runs the same command again for the found case.
The hand-off's `slot_holder_pid` reports the current lock owner that the existing connection budget resolved: a valid outer holder, or the seed itself when no outer holder owns a slot.

From `packages/dispatch`, with `D` a private directory and the CLI built at `$D/dispatch-seed`:

```sh
bun run shapes:counts -- --shape ci --out "$D/ci.json"
# The command run by capture.py, with stdin held open until readiness:
dispatch-seed --counts "$D/ci.json" --template-on "$LEGION_TEST_PG_DSN" --shape ci --template-out "$D/template.json" --hold
python3 e2e/__tests__/fixtures/shapes-template/capture.py "$D/dispatch-seed" "$D/ci.json" "$LEGION_TEST_PG_DSN"
```

The driver prints the full raw output and original JSON before each reduced fixture.
It normalizes only the process pids and generated database suffixes, retaining field names and value types.
`holder_pid` becomes 12345; `slot_holder_pid` becomes 12345 where it equals `holder_pid`, as in these captures, where the seed took its own budget slot, and 23456 where a distinct outer process owns the slot.
The stored output omits progress and timing lines rather than changing them.
The capture runs in a builds Job, never on the issue pod's shared Postgres.
Pass `--check` after the server URL to require the freshly reduced hand-offs and ready lines to match these stored files.
`harness-shape.test.ts` reads these files through the harness's hand-off parser; the real-process Go and harness rows prove lease lifetime and release.
