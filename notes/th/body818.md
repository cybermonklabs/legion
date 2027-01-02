**Outcome:** Two browser tests of Dispatch no longer fail because the server or the machine is slow: the reply cases of the typing hold, and the document in a hidden tab.

**Why:** INFRA-7364. Each test acted on the page before the page was ready, and each failed once in a larger run.
- **The reply cases** (`typing-hold.e2e.ts`): the reading pane shows the reply's box before it has read the thread. Until then a press on Control+Enter sends nothing, and the page says "Send waits until the thread loads." The cases pressed once and then waited for the request until their 60 s were over.
- **The hidden tab** (`doc.e2e.ts`): the page writes the `id` of a document's heading by itself at the opening, and waits for the server's answer. The test hid the page and moved its clock on by a minute. Where the answer had not come yet, the page took its live connection for a dead one and opened a second.

**Change:** the tests only.
- The helper that opens the reply's box and types into it also waits until the page offers to send.
- The document of the hidden tab has no heading, so the page writes nothing by itself.

**Proven by:** browser shards 1082 and 1050 on the built server.
- **The reply cases**, with the read of the thread held back for 3 s: the case as `main` has it ends with the same bare "Test timeout of 60000ms exceeded.", and a second press after the read sends the reply (at 9f49079bc49e4789c5558c1d2a25cb44dbc40993). With the repaired helper it is green, and so is the rest of the shard (at ac42cd8f015bc7923852e0735d49a287dd9c35a8).
- **The hidden tab**, with all of the server's answers held back until the first minute is over (at ac42cd8f015bc7923852e0735d49a287dd9c35a8): with a heading, the page opened a second connection in 3 of 5 runs. Without one, it kept its connection in 5 of 5. With the answer to a typed edit held back instead, it opened a second one in 5 of 5: what counts is a write that waits.

**Not proven:**
- I did not see the slow answers in the two failed runs themselves. I conclude them from the failures' messages, which are the same with the answers held back. With nothing held back, neither case failed: 100 runs of the reply case and 50 of the hidden tab.
- With a heading, 2 of the 5 runs kept their connection although the answers were held back. I did not find out why.
- A real hidden page that waits for an answer longer than 30 s still opens a new connection. That is intended, and this changes nothing about it.

## Verification

- The Jobs ran the two shards of the changed files as Bazel runs them in `ci`, with the cases above added.

Checks: `dispatch results --issue INFRA-7364`, head HEAD_COMMIT
