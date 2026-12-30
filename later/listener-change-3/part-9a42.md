### The next listener change with its repair, `9a42dc12`

**One lost message brings one notice in all eight jobs of [52800081070](https://github.com/cybermonklabs/legion/actions/runs/52800081070).** The released plugin `pi-envoy` 16.12.1 ran the short step, with three more answers. `main`'s plugin ran the long step, with nine more answers over almost one and a half message lives. Each ran with one copy and with three, started directly and handed on by `0250dabb`. The message was lost after the last handover in each. No open place and no waiting loss was left.

**Two of the eight are red for something else:** one copy, handed on by `0250dabb`. There the quiet session, which had lost nothing, was told twice.

| Step | Short job | Long job |
| --- | --- | --- |
| `0250dabb` notes a false loss, before the handover | 17:32:12 | before 17:33:41 |
| `9a42dc12` moves the open place to the end of the stream, and tells the inherited loss | 32 to 289 | 34 to 288 |
| The session answers newer messages, and the place stays | up to 541 | up to 551 |
| The front reaches the place, and the session is told again | 17:39:04 | seen at 17:45:51 |

- **The cause, by the code:** the place gets the time of the stream's oldest message, because the relay's proof has no time when it has taken no message yet. So no later answer can move it.
- **It isn't new:** `12ab13b6` did the same in [52788741027](https://github.com/cybermonklabs/legion/actions/runs/52788741027).
- **With three copies, as in production, the quiet session got no notice.** The repair comes in the same listener change ([decision](dispatch://INFRA-8612/comment/051f5001-eb72-4b4a-9630-76fe29eac269)). Both red jobs and `expiry/two-losses-quiet-control` run again on it.

**Really lost mail with `9a42dc12`:**

| Host | Rows | Result |
| --- | --- | --- |
| Oh My Pi, files and database | all six | green, [52800152967](https://github.com/cybermonklabs/legion/actions/runs/52800152967) |
| Codex 0.171.0, part D's plugin | `expiry/two-losses-quiet-control`, `expiry/reconnect-losses`, `expiry/unread-losses` | green, [52800218114](https://github.com/cybermonklabs/legion/actions/runs/52800218114) |
| Claude Code 2.1.358, part E at `f2c62462` | `expiry/two-losses-quiet-control`, `expiry/unread-losses` | green, [52803993203](https://github.com/cybermonklabs/legion/actions/runs/52803993203) |

**Jobs that count for nothing, by the tester's own mistakes:** `claude-losses` in 52800218114 used part D's plugin, which keeps no records for Claude Code. In 52803993203 the driver had no locked package for 2.1.355, and it didn't know the record file of the second session in `expiry/reconnect-losses`.
