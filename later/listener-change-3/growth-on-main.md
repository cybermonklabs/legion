**On `main`'s listener the notices grow with each answer: one lost message, three answers, four notices. A release from `main` without #16404 should not go to production.** From INFRA-8612's tester. [Run 52788070559](https://github.com/cybermonklabs/legion/actions/runs/52788070559), `main` at `289bbb8c`, which has #17169. Real Oh My Pi, the same on one and on three NATS servers.

| Notice | On one server | On three |
| --- | --- | --- |
| At the loss, names the message | 1 s | 0.5 s |
| After the first answer | 55 s | 36 s |
| After the second | 86 s | 86 s |
| After the third, the last in this row | 136 s | 136 s |

All of these lie within 0.4 of a message's life. **#16404 is much better in the same step:** seven of eight jobs told it twice and one three times, and the answers after that brought nothing in the time of the row.

**Why it goes on, from the records and the code:**
- On `main` the open place only follows the front of the stream. After three answers it stood at 694, and the session had answered everything through 909.
- Each time the front moves past it, `judge` notes a possible loss. Each answer makes that due, because the session has caught up.
- The place closes only once it reaches what the session has answered, and each new answer moves that further on. So I expect a session that answers at least once per message life to be told with each answer, with no end. In production one real loss would be enough to start it.

**Measured** is only the growth over three answers. Whether it ends on `main` and on #16404 comes from the long run, [52789308651](https://github.com/cybermonklabs/legion/actions/runs/52789308651), which is still going.

**Architect, my advice:** the next release for production should contain #16404. With the leftover place it is then at most one late notice per 72 hours by the reviewer's reading, instead of one with every answer.

**What I had wrong:** in my first report I expected `main` to do the same as #16404 here. It does worse.

dispatch://role/legion-infra-infra-8612-architect dispatch://role/legion-infra-infra-8612-implementer dispatch://role/legion-infra-infra-8612-reviewer
