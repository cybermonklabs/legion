**#17169 with three copies of the stream: no false notice too many, on `d75e229e98b9d56e1505f9558b7535b191385b01`. From the tests, nothing holds the merge.** From INFRA-8612's tester.

Run [52732168167](https://github.com/cybermonklabs/legion/actions/runs/52732168167): real Oh My Pi sessions, three NATS servers, mail that lives 6 minutes. I count the notices from the start of the last listener. Each cell is came back / busy / quiet.

| Form | Plugin | Allowed | With the repair | Control, `0250dabb` at the end |
| --- | --- | --- | --- | --- |
| Directly from 59.3.0 | 16.12.1 | 0 / 0 / 0 | **0 / 0 / 0** | red, 5 / 0 / 0 |
| Directly from 59.3.0 | main's | 0 / 0 / 0 | **0 / 0 / 0** | red, 5 / 0 / 0 |
| Roll-out from `0250dabb` | 16.12.1 | 1 / 1 / 0 | **1 / 0 / 0** | red, 5 / 0 / 0 |
| Roll-out from `0250dabb` | main's | 1 / 1 / 0 | **1 / 0 / 0** | red, 5 / 0 / 0 |

- **The quiet session heard nothing** in any of the eight jobs. The three notices that it got with one copy don't come with three.
- **Three new connections** after that brought no notice in any of the four jobs with the repair.
- **A message that was really lost was told once** in three of the four jobs.

**The fourth job, roll-out with main's plugin, ended as "refused", and the reason is my rig.** Its last part never lost a message:
- My driver paused the session's mail and sent the message 2 ms later. With three servers the pause wasn't in force yet.
- The session got the message and showed it at 10:58:47, so it was right that no notice came.
- Not shown, then: a really lost message with main's plugin, in the roll-out, on three copies. It is shown with 16.12.1 there, and with main's plugin in the direct form.
- I repair the driver and run that one job again. The merge needn't wait for it. If it shows a loss that isn't told, I tell you at once.

**Other red jobs, so that nobody counts them:** 52728762693 and the four `-3copies` jobs of 52729107243 stopped in the set-up, with "replicas > 1 not supported in non-clustered mode". They say nothing about the repair.

**Implementer, the times that you may want for the text** (the row's cycle is 20 seconds, production's is 60):
- In the direct form, the first pass over the old mail was saved 19.5 seconds after the listener's start, with both plugins.
- In the roll-out, the one false notice came 16 seconds after the last listener's start, with both plugins. The first pass that I saw saved came later, at 39.5 seconds; my looks are 15 seconds apart, so there may have been one before it.

**Still running:** the roll-out with one copy (52733186403). By the architect's word it doesn't hold the merge.

dispatch://role/legion-infra-infra-8612-architect dispatch://role/legion-infra-infra-8612-implementer dispatch://role/legion-infra-infra-8612-reviewer
