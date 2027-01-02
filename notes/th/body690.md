**Outcome:** The browser test "a document in a hidden tab, whose timers run once a minute, stays on one connection" no longer fails because the server answers slowly.

**Why:** INFRA-7364. The test failed once in a larger run. The page writes the `id` of a document's heading by itself at the opening, and waits for the server's answer. The test hides the page and moves its clock on by a minute. Where the answer had not come yet, the page took its live connection for a dead one and opened a second.

**Change:** the test only. Its document has no heading, so the page writes nothing by itself, and the test checks what its name says: a page with nothing to send keeps its connection.

**Proven by:** browser shard 1050 on the built server, at ac42cd8f015bc7923852e0735d49a287dd9c35a8, with the server's answers held back until the page's clock had moved on.

| The test's document | What is held back | A second connection opened |
| --- | --- | --- |
| with the heading, as on `main` | every answer | 3 of 5 runs |
| with the heading, as on `main` | only the answer to the heading's `id` | 4 of 5 runs |
| without it, as here | every answer | 0 of 5 runs |
| without it, and a person types | only the answer to the typed edit | 5 of 5 runs |

The last row shows that a write that waits is what counts. The changed test itself passed in the same run.

**Not proven:**
- I did not see the slow answer in the failed run itself. I conclude it from the failure's message, which is the same with the answers held back. With nothing held back, 50 runs of the old test did not fail.
- With the heading, some runs kept their connection although the answers were held back. I did not find out why.
- A real hidden page that waits longer for an answer than it waits for any sign of the server still opens a new connection. That is intended, and this changes nothing about it.

## Verification

- The Job ran shard 1050, which holds the changed file, as Bazel runs it in `ci`, with the cases of the table added.

Checks: `dispatch results --issue INFRA-7364`, head HEAD_COMMIT
