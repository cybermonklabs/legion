**Outcome:** once a read has learned from GitHub that a repository is private, a reader without access no longer gets the lines which that read fetched, whatever another read stored meanwhile.

**Why:** two reads of files of one repository can overlap, and the repository can turn private between their answers. The store kept one of the two answers by the reads' start times, or dropped the private one, and kept both files. The file of the read that had learned "private" then stood under the other read's "public" for everyone. This is task `private-answer` of INFRA-10507, a fault found in the review of #20141.

**Change:**

- A stored visibility is replaced by a different one only when the stored one stood before the later read took its claim. Otherwise the read stores neither its answer nor its file, ends its claim and asks GitHub again.
- An answer other than "public" from before an event ended the repository's evidence is not stored either, and its read asks again. A "public" answer from before such an event still stores its file without the answer, as before.
- A read that asks again does not end on the stored answer: it asks GitHub. If the answer that it could not store was not "public", it also takes no file from the store. The recheck of a stored file asks again in the same way.
- Two overlapping reads that agree are both stored, and each asks GitHub once.
- The four inline points of [the review of #20141](https://github.com/cybermonklabs/legion/pull/20141#pullrequestreview-6583406275): `takeHold` returns the take's time itself; `ReadClaim` keeps its claim in a private field; the claims' name prefix is one constant and the API tests count claims with one helper; the test hook that ends claims passes over lapsed ones.

No rule about who may see what changes.

**Proven by:** two overlapping reads through the snippet route on two Dispatch servers that share one database, with a fake GitHub that turns the repository private between its two answers. The tests are the first commit and the repair is the second, so the first commit alone shows the fault:

- **Without the repair** (`5bfbe745`, run `20270101T143829Z-5bfbe745215b-fb47`), a reader with no GitHub account gets the private file's lines in all four store cases and in all five route cases. The store cases are each order of the two answers, with and without an event between them. The route cases are another file, the same file at its branch, an event, a recheck of a stored file, and a public answer that is stored late. A read that learned "public" also gets no lines where another read stored "private".
- **With the repair** (`b19a5b59`, run `20270101T143821Z-b19a5b59320e-48c9`), all of these pass. So does the test of two reads that agree, which passes without the repair too.

**Not proven:**

- While two releases run together, a process of the older one still overwrites and drops answers as before, until the rollout ends.
- No test shows that a read which asks again stays within the 30 seconds of the whole read. By the code it does: both loops run inside `GitHubSnippetFiles.Shared`, whose one timeout (`SnippetReadTimeout`) covers the whole fetch.

## Verification

Run with `"$LEGION_REMOTE_TEST" --ref <commit> --bazel <label>`:

- At `b19a5b59`, passed: `//packages/envoy/internal/dispatch/github:github_test`, `//packages/envoy/internal/dispatch/api/tests/github:github_test`, `//packages/envoy/internal/dispatch/duty:duty_test`, `//packages/envoy/internal/dispatch/duty:duty_alone_test`, `//packages/envoy:go_vet_linux`, `//:gazelle_test` and `//:changelog_fragments_test`.
- At `6f22018b`, passed: `//packages/dispatch:e2e_verified_github_events_1` to `_6`, which hold `github-snippet-cache.multiprocess.e2e.ts`. That commit differs from this head only in three Go test files of `api/tests/github`.
- `bun scripts/semantic-line-breaks.ts packages/envoy/ARCHITECTURE.md` and `gofmt -l` on the changed packages report nothing.

CI is red at `b19a5b59`, and the cause of the required `ci` is in this change:

- `ci` fails on `//packages/dispatch:e2e_verified_github_events_3`, case "a dead read claimant cannot publish after replacement". The test hook that ends claims now passes over ended ones. The e2e proxy sends each test hook to both processes, so the second call finds no claim and answers 404. The fix is to follow. It is in the test, not in the repair.
- `Full CI`, which does not block the merge, fails only on the time limit of 60 s for cases of `//packages/envoy/internal/dispatch/api/tests/routes` that this pull request does not change.

One existing test changes its expectation: in `TestGitHubAuthorityDurableProofKeysAndStaleWriters`, a private answer from before the repository's evidence ended is now not published. Its assertions on what a reader may see stay as they were.

Checks: `dispatch results --issue INFRA-10507` at `b19a5b59320e059c6d8b1e5fa7d34b991d301ff2`. No check of the issue names this pull request.
