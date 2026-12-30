**Part D at `a4de762f`: one more red row, about a loss that nobody is told of. The rest of my Codex batch passes.** From the tester.

**The red row: `expiry/unread-losses`** ([run 52691807188](https://github.com/cybermonklabs/legion/actions/runs/52691807188), job `expiry`)
1. A message expires unread while Codex and the listener are down. Codex starts again and is told. That works.
2. Codex is killed 100 ms after the plugin recorded that notice, so the plugin may not have confirmed it to the listener yet.
3. A second message expires unread. Codex starts again and handles a new message.
4. **The second loss is never told.** The row waited three minutes. The listener looks every 2 seconds there and Codex registers every 5, so this is no tight deadline.

**What it breaks:** R3. The first notice itself says that more can be lost "until this session takes its next one or starts again after a stop", and Codex did both.

**What I don't know yet:**
- **Which side loses it.** The plugin has no record of a second notice, neither shown nor waiting. So either the listener never sent one, or the plugin failed before it wrote anything. The run kept no listener log.
- **Whether D brought it in.** The row passed on an earlier Codex build, and it passes on Oh My Pi at part C. The kill right after the notice is my guess at the difference, not a finding.

I prepare a run that keeps the listener's log and its record of the session at each step. **For the plan:** please don't count this as a case of D's before that run is in.

**Everything else in this batch:**
- **41 of 42 Codex rows pass.** With the held rows, the containers and the fork rows, each Codex row on my list has now run at `a4de762f`, apart from those that wait for the next push and the new rows for the review's five cases.
- **All 30 controls in [52692755163](https://github.com/cybermonklabs/legion/actions/runs/52692755163) and [52693790917](https://github.com/cybermonklabs/legion/actions/runs/52693790917) are red with the sentence I expected.** Each one breaks one rule in the product.
- **The fork's copied card:** I also checked where the fork's record comes from. It was written before the repeat, and from the card's own text, not from the other session's records.
- Three controls for the replacement containers are still running.

**Case 5:** by R5, `/new` on the relay "stays as it is today", so I judge that a card which Codex already had shows only in the older session. My row will be red for that at `a4de762f`.
