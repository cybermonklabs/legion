## Accepted command becomes a card after a short restart

Pinned Claude Code `2.1.311`, product `ca10871684dcb8448c7228ff380c0e92161795f7`, [tester run 52481302378](https://github.com/cybermonklabs/legion/actions/runs/52481302378). Both the terminal and bridge short positive controls accepted a supported `/hr-delay-<marker>` command, killed and resumed the real host before its start, then saved the command as a conversation card rather than executing it once. Spec v37 requires the short positive control to execute and requires accepted commands that cannot start within a minute to return `not_sent`, not become cards.

- Terminal: message `93c0338c-14b8-4332-9a5e-db4c8cc535d1`, marker `b921d2bf-ca58-4f9a-81e6-fcd05a1e13ad`, `acceptedAt=1798533114337`; confirmed conversation completion at `1798533115918`. No `command-state` record or counted shell execution.
- Bridge: message `6e26f81c-56b1-4613-9ad0-b25d8d2c4b51`, marker `65420275-1d6d-4df6-9c3e-9ca30ab5cffc`, `acceptedAt=1798533214903`; conversation completion at `1798533216448`. No `command-state` record or counted shell execution.
- Reproduction: packed-host `handled/command-delay-restart`, and `handled/command-delay-restart-by-bridge`. The first short control is enough; no two-minute wait is needed.
- Captures: `tester-delay-restart` and `tester-delay-restart-bridge` artifacts, `command-delay.jsonl`, `final-records.jsonl`, `final-transcript.jsonl`, model input and executable termination records.

The source recovery branch in `packages/claude-envoy/src/user-turn-router.ts` returns `undefined` for an accepted `shown.body.startsWith('/')` when an acceptance-attempt record exists and no turn was reconstructed. That path explains the observed card [INFERENCE]; the captured conversation outcome is observed.

The driver originally waited for `command_outcome` on a message thread, which omits the field, and hid this fault behind a timeout. The lookup now uses the existing agent-answers endpoint. The original run still proves the wrong-card behavior; no rerun was used to confirm it. Store and running-turn short controls did execute; the ten-minute and two-minute long cases were not reached.
