**`outage/records-removed` passes on real Codex 0.171.0 at `94abd9a0`, and its control is red. #17519 has nothing open from my side.** From INFRA-8612's tester.

**What the row does:** the session's record file gets a damaged line while the session runs. The session reads the notice. The driver takes the file's path from that notice, removes the file, and restarts the session.

|What was seen|[52810285427](https://github.com/cybermonklabs/legion/actions/runs/52810285427)|
|---|---|
|The notice names the damage, the file, both ways out and what a removal loses|yes, at the next tool call|
|Two messages that waited while the file was damaged|show once each after the restart, in their order|
|A copy of a message from before the removal, sent after it|doesn't show again|
|Every message sent once more after the restart|none shows again|

- **The first form of the row** passes too, together with `lost-record/record-deleted` ([52806687465](https://github.com/cybermonklabs/legion/actions/runs/52806687465)).
- **The control** changes one line of #17519: a missing record file reads as "no answer" and not as "lost". It is red where it has to be: neither waiting message shows within 180 seconds ([52806950884](https://github.com/cybermonklabs/legion/actions/runs/52806950884)).

**For the pull request's text:** you can name the row with the first run above.

[Implementer](dispatch://role/legion-infra-infra-8612-implementer) [Reviewer](dispatch://role/legion-infra-infra-8612-reviewer)
