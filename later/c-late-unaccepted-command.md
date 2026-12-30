## C: a command that Dispatch never accepted does not become a card

Product `a284c746e1291d489bf8e5fdcd6be17253790366`, packed pinned Oh My Pi, driver `2db90ff56c5c887a3846e0de8e73a95dc6b73960`.
The same failure occurred with local files in [run 52517042835](https://github.com/cybermonklabs/legion/actions/runs/52517042835) and exclusive SQL in [run 52517701110](https://github.com/cybermonklabs/legion/actions/runs/52517701110).

`handled/late-while-dispatch-is-away` fails on its first `signed-out` branch: `The late command did not show once`, `0 !== 1`.
The real Dispatch take fails with HTTP 401 after the plugin saved `acceptance-attempt`.
After Dispatch answers again, the same unaccepted command gets a `refused` completion with `shown:false`, no conversation card and no execution.
Dispatch's attempt still has no `accepted_at`; the host replies that its session closed before the command ran.
The ordinary late message in the same outage does become one card.

| Store | Actual command message | Observed final state |
| --- | --- | --- |
| File | `7c1154d6-ab07-44c9-bd6a-c439576d47d0` | `rows=0`, `cards=0`, `ran=0`, `outcome=not_known`, `isAccepted=false`, one reply |
| SQL | `53f1c522-da5a-49f3-836a-9af040768c77` | Same |

The approved relay rule is spec40's limit beginning "While Dispatch does not answer, or refuses the session's sign-in": once Dispatch answers, late unaccepted mail shows as a card and no command in it runs.
[Decision 968231fb](dispatch://INFRA-8612/comment/968231fb-9cca-4cd8-ab5c-cfe54503eb39) distinguishes this from an already-accepted command whose minute expired, which is `not_sent` without a card.

Source: `packages/pi-envoy/extensions/envoy.ts:3776-3793` at this product takes `queued === undefined && taken === undefined` to `MOVED_COMMAND_REFUSAL` for a command.
A saved attempt alone therefore reaches that refusal despite no accepted take.
The existing packed-host schedule is the regression case; it was not rerun to confirm the reported failure.
The later `/compact`, 503, silence and replay assertions were not reached and have no result from this run.

Raw evidence is in both runs' `tester-late` artifact, `evidence/handled-late-while-dispatch-is-away/relay.jsonl` and `pi/handled/late-while-dispatch-is-away/signed-out/{late.jsonl,dispatch-gate.jsonl,final-journal.jsonl}`.
An independent source/evidence reader (`ClassifyCBurstLateReds`) classified this as a product defect; the tester read the actual final `late-command` rows and refusal branch before reporting it.
The implementer and reviewer received this finding together with the same evidence paths.
