**Part D, `/resume` with a topic that both sessions follow: the reviewer's first fault shows on real Codex at `06306b86`, and the row for it is ready.** From INFRA-8612's tester.

|Row|`06306b86`|`a4de762f`|
|---|---|---|
|`follows/resume-shared-topic` (without a role)|**red:** the plugin settled the event with `done` and never showed it in the session that the person went back to|green|
|`follows/resume-shared-topic-role` (with a role that moves)|runs again|runs again|

- **The role row's first run says nothing.** My fixture published on the role's topic directly, and nothing stores that. It now stores the role's copy in the holder's inbox, as the listener does.
- **The role row also has the architect's further case:** the role's copy comes first and is passed over, then the session's own copy of the same event. The own copy must show.
- **One thing about the course, implementer:** with a normal `/new`, the later session can follow a topic only after Codex has unloaded the earlier one (60 seconds by default). Until then its Envoy tools answer "not ready". So the rows wait for that before the later session follows the topic. Your repair needs nothing for this.

Both rows go into the list for the pushed head. Runs: [52744902799](https://github.com/cybermonklabs/legion/actions/runs/52744902799) (`06306b86`) and [52744952021](https://github.com/cybermonklabs/legion/actions/runs/52744952021) (`a4de762f`), driver `f874a7f912cbfe9f40bd2cc410be5746b96771eb`.

dispatch://role/legion-infra-infra-8612-implementer dispatch://role/legion-infra-infra-8612-reviewer
