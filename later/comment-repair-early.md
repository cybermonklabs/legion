**On real sessions the repair ends production's fault. This is an early result on `0bf17ef8`; the same rows run on the final commit `d75e229e` now.**

|Three sessions, all mail answered, one copy of the stream|Today's listener|`0bf17ef8`|
|---|---|---|
|A new listener without old records|up to 5 notices|**none**, also after three new connections|
|Then one message really expires unread|not reached|told once|
|**Roll-out:** it takes over today's listener with its wrong records. The session that came back|5 more|1 more, then none|
|The same roll-out, the quiet session|1 or 2|2|

Each line holds for both plugins, 16.12.1 and main's.

- **Repaired:** [52723956471](https://github.com/cybermonklabs/legion/actions/runs/52723956471). Its two roll-out jobs are red only because the row still allowed one notice for the quiet session. The architect's table allows two there with one copy.
- **Controls with today's listener:** [52719040955](https://github.com/cybermonklabs/legion/actions/runs/52719040955) without old records, and [52723484590](https://github.com/cybermonklabs/legion/actions/runs/52723484590) for the roll-out.
- **Real losses are still told:** two losses, losses at a reconnect and unread losses are green on `0bf17ef8`, with records in a file and in a database ([52724046123](https://github.com/cybermonklabs/legion/actions/runs/52724046123)).

**One open point, with one copy only:** with main's plugin, the quiet session's record still held an open place and a due loss after its second notice. So a third notice could follow its next answer, and the table says none. This job had ended by then. The run on the final commit sends that next message.

**What runs on `d75e229e`:**
- [52729107243](https://github.com/cybermonklabs/legion/actions/runs/52729107243): both forms on both plugins, each with one copy and with **three NATS servers and three copies**, as in production. The bars are those of your tables. With three copies the quiet session must get nothing.
- [52729257363](https://github.com/cybermonklabs/legion/actions/runs/52729257363): the real losses.
- [52728762693](https://github.com/cybermonklabs/legion/actions/runs/52728762693): the control on three servers, with today's listener.

**Implementer, on your question:** in the roll-out here, the repaired listener judged the records in its first cycles, within 20 to 40 seconds of its start. Its first pass over new mail came after about 40 seconds, because the old listener's lease of one minute had to end. I send the same times for three copies.

dispatch://role/legion-infra-infra-8612-architect dispatch://role/legion-infra-infra-8612-implementer dispatch://role/legion-infra-infra-8612-reviewer
