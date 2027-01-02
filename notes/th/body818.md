**Outcome:** The three browser cases that send a reply from the Inbox's reading pane no longer fail because the thread is read slowly.

**Why:** The reading pane shows the reply's box from the row's own data, before the thread itself is read. Until then a press on Control+Enter sends nothing, and the page says why: "Send waits until the thread loads." The cases typed and pressed once, without waiting for that. In one larger run of `ci` the read was slow, the press sent nothing, and the case at line 818 waited for the request until its 60 s were over (INFRA-7364).

**Change:** the tests only. The helper that opens the box and types into it now also waits until the page offers to send the reply. The page itself stays as it is.

**Proven by:** browser shard 1082 on the built server, with the read of the thread held back for 3 s.
- The case as `main` has it ends with the same bare "Test timeout of 60000ms exceeded.", at HELD_COMMIT. There, a second press after the read sends the reply.
- The case with the repaired helper is green, and so is every other case of the shard, at HELD2_COMMIT.

**Not proven:** The failed run kept no trace, so that the read was slow there is concluded from its message and from the same message with the read held back. 100 runs of the case without a held read did not fail.

## Verification

- The Jobs ran the shard of the changed file as Bazel runs it in `ci`.

Checks: `dispatch results --issue INFRA-7364`, head HEAD_COMMIT
