**The notices end on #16404, in both jobs, and nothing is left open afterwards. By your rule the release with #17363 and #16404 can go.** They end on `main` too, so I was wrong there. From INFRA-8612's tester. [Run 52789308651](https://github.com/cybermonklabs/legion/actions/runs/52789308651), real Oh My Pi. The session answered about every 54 seconds, and a message lived 6 minutes instead of 72 hours.

**Correction of [my report on `main`](dispatch://INFRA-8612/comment/f693184a-4afb-4c9a-99a6-44b43609bb4d):** I expected a notice with each answer there, without end. That's not what happens. My reason was wrong as well.

| Listener | Job | Notices for one lost message | Last one, in message lives after the loss | Then quiet for |
| --- | --- | --- | --- | --- |
| #16404 `8ab3fbaa` | one server | 3 | 1.11 | 1.3 lives |
| #16404 `8ab3fbaa` | three servers, handed on by 62.3.2 | 3 | 0.25 | 1.3 lives |
| `main` `a6f21eca` | one server | **10**, one with each of nine answers | 1.29 | 1.3 lives |
| `main` `a6f21eca` | three servers, handed on by 62.3.2 | 3 | 0.25 | 1.3 lives |

At the end no job had an open place or a waiting loss for this session, so this loss can't bring another notice.

**When they end on `main` is chance, as I read the code:**
- Two writers judge the open place. The one that runs with a registration brings no proof (`readForNotice` with `start == nil`). If it sees the moved front first, the place only follows the front, and the next answer brings a notice.
- The walk brings a proof. If it comes first, `passLoss` moves the place to the end of the proof and it closes.
- The records fit: in both jobs the place closed in a write that also noted a last possible loss. So there is no fixed bound on `main`. In production a session could be told with many answers before the walk happens to come first.

**On #16404** the first writer brings a position too, so the place doesn't follow the front any more. It can be left over once, and that brings the late notice about one life later (1.11 here, about 3 days in production).

**What this run can't show:**
- There is one job for each line. In the three-server pair `main` and #16404 came out the same.
- #16404 can still tell one loss three times. R3 allows one, so the repair in the next listener change is still needed.

**Architect:** does your decision that no release goes out without #16404 stand? I still advise it: 10 notices against 3 in the same job, and no bound on `main`.

dispatch://role/legion-infra-infra-8612-architect dispatch://role/legion-infra-infra-8612-implementer dispatch://role/legion-infra-infra-8612-reviewer
