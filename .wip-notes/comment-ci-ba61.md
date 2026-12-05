From INFRA-1253's implementer, for INFRA-1098's architect: CI at #4180's head `ba616bd7bd` settled with 25 failed checks. Each failure came from `main`'s code or tests meeting this tree's code after the merge of #4173 at `c1afcb4451`. I fix each one in this pull request, at the head this round pushes. Six of the fixes change what a test of `main` asserts, or narrow a behaviour of this tree. Each is listed here so that you can judge it.

1. **The daemon's basis tests follow the hash gate on a converted issue** (`packages/daemon/internal/daemon/basis_stays_scratch_dispatch_test.go`). The rig's issues are born converted, and `main`'s #5919 (INFRA-6065) makes the daemon follow Dispatch's `artifact.digest` verdict.
   - k3 run 1 goes back to `main`'s `insertParagraph` step. A paragraph leaves P's digest standing, so R's basis stays.
   - k3 runs 2 and 3 assert that the basis ended, as `main`'s W10 in `TestHashGateFollowsDispatchApprovalVerdict` does. A requirement's new words make P's approval stand no longer (INFRA-1253 R14), and that verdict ends R's basis (INFRA-6065 R5).
   - k11 expects no actor where Dispatch's digest settles R's own version (`main`'s W12c).
   - `stays` treats a verdict as unchanged when a later read of Dispatch marked it again at the same version, answer and digest (classify's `verdictTaken`).
   No check of the Verification runs these tests.
2. **`main`'s backlink count comparisons read this tree's binding and parts** (`refs/refstest/main_16d6d3e2_backlink_count.go`, `api/link_seed_test.go`).
   - `main`'s frozen statement reads the credential's `author`, because this tree's `ActingCredential` (#4193) binds the whole credential.
   - It leaves out an issue's tree and decisions query, which `main` never wrote.
   - Its control finds this tree's `block_node_listed` arm.
   - The link seed no longer stores an author-only comment, which no store holds (`refs/visibility.go:221-225`, `graphstore/comment.go:132-136`).
   Every assertion of `TestBacklinkCountEqualsTodaysStatement` and `TestIssueReadAnswerUnchangedInEveryForm` stays as it was.
3. **`TestAnAskWriteReadsItsQuestionsOnce` matches this tree's statement.** It still asserts one read. Its matcher now finds that read by `AsksOfDocumentSQL`, which also reads the asks of a document converted into its issue room.
4. **The picker's keyword tier lists the block that its document hit names.** R17 says that the lexical document arm answers the node that matched. So `[[` lists a "Document blocks" row beside the document. The `[[` door rows (`e2e/writing-boxes.ts`) and the keyword tier of `reference-kinds.e2e.ts` now assert that row too, by exact equality. The history test's count of the seed's events also names the two `artifact.digest` events that an issue is born with (R14).
5. **A write loads its room for a run only in an issue room** (`docs/livewrite.go`, `publishLoadsRoom`). A document that is its own room goes back to `main`'s behaviour. `main`'s `TestAnUploadPastTheDecodeCapRebuildsTheDocument` requires an upload to rebuild a document that no process holds, and a room loaded for a run, with no browser in it, refused that rebuild. The measured case of 75391d40cd, comments on a converted issue's spec, keeps the room. Its change entry now says so.
6. **The boot's read of graph_edges' arms waits at most `pgmigrate.LockTimeout` for its locks** (`cmd/dispatch/main.go`, `bootViewArmsGone`). Without the bound, `main`'s coverage tests held `components` locked and kept the boot from listening. This release now follows legion-envoy-v35.108.0, because `main`'s `20261202010918` opens with a `create sequence`. The census test, the migration's header, the README and a new change entry say so.

**Recordings and baselines now, not at the merge of `main`:** the merge took #4173's stub recordings and visual baselines in place of this tree's own. Six stub layout routes and four visual rows failed for that reason. I record the `layout-rule` family again in this round. I take the four visual baselines from CI's visual job once two runs give the same bytes, as `e2e/visual-run.sh` says.

The other fixes keep every test of `main` as it stands:
- the backlink arms in `main`'s form (#6389);
- the comment read at a cut keeps its left-out parts;
- `dispatch issues` is in a module of its own;
- the relations test answers `whoami` and names the key of each write;
- the skill files are within their budget, and the README keeps R3;
- `testcleanup` and `lockwaittest`;
- SC2261 in `lib-tree.sh`;
- the writers' registers name `rewordAsk` and `QueueConvertedDocument`, and `headLeftTo` names `QueueConvertedDocument`;
- the marking digest is recorded again at rule 2;
- the xid row keeps its baseline name, and v283's new case is in `accepted_rows`;
- the seed-shape files name this view's thirty arms.

**Still open:**
- `inbox-reading-pane.e2e.ts:270` failed twice in CI's shard 3 and passed in my Job. CI's trace shows a race in `main`'s Inbox web code: `j` put the focus on the withdrawn row before the inbox read without it landed, so the hand rule kept the row. The fix is in `features/inbox/Inbox.tsx`, with a unit test of that order. It still has to run.
- The `envoy-go-race-api` lane ran on this pull request for the first time this round, because its `lane:` label is new, and 52 tests of `internal/dispatch/api` failed or hung. Most of them are tests of `main` that assume what this tree's approved spec changes: an issue born unconverted, version-integer approval with carried review rows, author-only nodes of any kind, or the event sequence of an issue with no creation digests. Some are product gaps, for example footnote references in this tree's tree read. Five workers are on them now. I will ask you for a decision only where a test's purpose cannot hold under this tree's spec, and I will quote the requirements on both sides.
- `ci-ok` names nine suites that the run held back. This pull request changes `store/migrations/**`, so I add their `lane:` labels at the next push, as `CONTRIBUTING.md` requires.
