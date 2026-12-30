### One lost message told more than once: #16404, `main` and the next listener change

- **Row:** `expiry/listener-change` with one more step. After one message is really lost, the session goes on answering, and the row counts how often it's told of that loss. The spec's R3 allows one notice.
- **False notices, #16404 at `8ab3fbaa`:** gone in all eight jobs of [52780606998](https://github.com/cybermonklabs/legion/actions/runs/52780606998). Only the new step is red there.

**The short step, three answers:**

| Listener | Run | Notices for one lost message |
| --- | --- | --- |
| #16404 `8ab3fbaa` | [52780606998](https://github.com/cybermonklabs/legion/actions/runs/52780606998) | 2 in seven jobs, 3 in one |
| `main` `289bbb8c` | [52788070559](https://github.com/cybermonklabs/legion/actions/runs/52788070559) | 4 in both jobs |
| The next listener change `12ab13b6`, before its repair | [52788741027](https://github.com/cybermonklabs/legion/actions/runs/52788741027) | 2 in all four jobs |

**The long step, answers until no notice came for longer than a message lives** ([52789308651](https://github.com/cybermonklabs/legion/actions/runs/52789308651), driver `6aa2bfb7862207190ec6aefee47e778668a3d508`):

| Listener | Job | Notices | Last one, in message lives after the loss |
| --- | --- | --- | --- |
| #16404 `8ab3fbaa` | one server | 3 | 1.11 |
| #16404 `8ab3fbaa` | three servers, handed on by `0250dabb` | 3 | 0.25 |
| `main` `a6f21eca` | one server | 10 | 1.29 |
| `main` `a6f21eca` | three servers, handed on by `0250dabb` | 3 | 0.25 |

- **They end in all four jobs.** At the end the session's record holds no open place and no waiting loss.
- **A green long step says only that they end.** It isn't a pass of R3, since each job told one loss at least three times.
- **On `main` it is chance when they end,** by the code and the records: the place closes only when the walk, which brings a proof, sees the moved front before the writer that runs with a registration.
- **Limits:** one job for each line of the long step, and in the three-server pair both listeners came out the same.
- **Next:** the repair in the next listener change has to bring one notice for one lost message.
