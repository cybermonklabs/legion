The [Bun timeout ratchet](https://github.com/cybermonklabs/legion/pull/13367) treats a changed caller of an unreadable registration as a possible timeout change. `label-features.test.ts` and `own-group.ts` imported setup or polling helpers from modules that register timeouts, even though neither caller uses those registrations. Moving the helpers and adding the ratchet in the same pull request still exposes those imports on the comparison base.

Move host-tool bin setup and the predicate wait into separate modules before the ratchet lands. `label-features.test.ts` calls `hostTool("git")` directly and no longer needs `tree-key-fixtures.ts`, its only importer on main. The unused fixture is removed, and the wait documentation points at `lib/until-true.ts`. `rig-rpc.test.ts` keeps its current import and timer. Neither moved function body changes; no timeout or exception changes.

Tracks [the test timeout work](https://dispatch.tail12ec1c.ts.net/issues/INFRA-9347).

## Verification

- Bun 1.4.4: three direct helper smoke cases pass (tool symlinks, predicate success and expiry, child startup and reap).
- Biome 2.5.15 reported no warnings across the seven changed source and package files that remain. Token comparison found both moved functions unchanged.
- After deleting the unused fixture, `bun test --timeout 60000 packages/pi-legion/scripts/skill-scenarios/label-features.test.ts` passed all 7 tests with 66 assertions. `SKILL_SCENARIOS_LABEL_FEATURES_PROGRAM` pointed to a binary built from `label-features.go`.
- An integrated source replay of #13367 plus this extraction accepts independent edits to `legion.test.ts`, `label-features.test.ts`, and `own-group.ts`.
- Before-and-after merge-tree checks found no new conflicts for [#6249](https://github.com/cybermonklabs/legion/pull/6249), and [#12752](https://github.com/cybermonklabs/legion/pull/12752) still merges cleanly. [#4230](https://github.com/cybermonklabs/legion/pull/4230) already conflicts with main: the public export adds `packages/test-fixtures/package.json`, increasing its conflict count from 234 to 235.