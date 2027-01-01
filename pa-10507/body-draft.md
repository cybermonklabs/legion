**Outcome:** once a read has learned from GitHub that a repository is private, a reader without access no longer gets the lines which that read fetched, whatever other reads stored meanwhile.

**Why:** reads of files of one repository can overlap, and the repository can turn private between their answers. The store kept one of the answers by the reads' start times, or dropped the private one, and kept every file. The file of the read that had learned "private" then stood under another read's "public" for everyone. This is task `private-answer` of INFRA-10507, a fault found in the review of #20141.

**Change:**

- When a read learns another visibility than one that was stored while it ran, nobody knows which of the two is newer. `Publish` then ends the repository's evidence in the same transaction, as an event of GitHub does. Every Dispatch process asks GitHub again before it sends lines, also after an error of GitHub or the end of a process.
- Every answer is stored, also one that another answer or an event has overtaken. It then counts as ended evidence, and a third read that overlaps both still finds the difference. An answer counts as current only if GitHub gave it after the last different answer was stored.
- A reader whose last check finds that the evidence has ended asks again until the 30 seconds of the read are over, and no longer gives up after two checks that other reads ended.
- An answer of GitHub without the repository's id is not stored and sends no lines. Before, its file was stored whatever visibility it named.
- The four inline points of [the review of #20141](https://github.com/cybermonklabs/legion/pull/20141#pullrequestreview-6583406275): `takeHold` returns the take's time itself; `ReadClaim` keeps its claim in a private field; the claims' name prefix is one constant and the API tests count claims with one helper; the test hook that ends claims passes over lapsed ones.

No rule about who may see what changes.

**Proven by:** the store and route tests named below, and one program that tries every order of three overlapping reads.

The program sends three reads through the snippet route on three Dispatch servers over one database. It lets one step at a time happen: a claim, a request to GitHub, a store, a last check, a change of the repository, an event, a failed request. It follows each order to its end and checks three rules: a read that learned "private" gives its lines to nobody without access, that answer is not forgotten, and a reader who may have the lines gets them or asks again. Orders that lead to the same state are followed once from there, because the number of orders is too large to run one by one.

There are 15 settings: three files, one file by branch and by commit, one file whose claims lapse, readers with and without access, a file in the memory of a process, and another repository under the same name. In each, the repository changes at every possible moment:

| What happens besides the three reads | `b19a5b59` (before) | This head |
|---|---|---|
| The repository changes once | 69,555 states, 1.3e13 orders: 14 of 15 settings break a rule | 339,552 states, 1.0e20 orders: **no order breaks a rule** |
| It changes once, and one event comes | 1,153,501 states, 1.5e19 orders: 14 of 15 settings break a rule | part of the last row |
| It changes up to twice, and one request fails | 183,523 states, 2.7e14 orders: 14 of 15 settings break a rule | @@FAIL@@ |
| It changes up to twice, and one event comes | not run | EVENT |

At `b19a5b59` the program finds findings 1, 2 and 3 of the review. The 15th setting, where both repositories are public, breaks nothing at either commit. One in eight arrivals at a known state repeats a step, to check that following it once loses nothing: at this head, none of those repeats led elsewhere.

The program is not in the repository. The orders that failed at `b19a5b59` are, as small tests:

- `TestOverlappingReadsThatDisagreeMakeEveryReaderAskGitHubAgain` (store, nine orders), `TestAPublicAnswerStoredAfterTwoPrivateReadsOpensNeitherFile` (route) and the two "GitHub fails afterwards" rows of `TestAReadThatLearnsItsRepositoryIsPrivateSendsNobodyWithoutAccessItsLines` (route).
- `TestAReadOfAReopenedRepositorySendsItsLinesThoughAnEarlierReadOfTheSameFileStoredPrivate` (route).
- `TestAReadSendsItsLinesThoughItsEvidenceEndsAtEveryRequestToGitHub` (route): the count of checks has to start again.

**Not proven:**

- While two releases run together, a process of the older one still overwrites and drops answers as before, until the rollout ends.
- @@COMBINED@@

## Verification

Run with `"$LEGION_REMOTE_TEST" --ref <commit> --bazel <label>` on the tree of this head:

- `//packages/envoy/internal/dispatch/github:github_test`, `//packages/envoy/internal/dispatch/api/tests/github:github_test`, `//packages/envoy/internal/dispatch/duty:duty_test`, `//packages/envoy/internal/dispatch/duty:duty_alone_test`, `//packages/envoy:go_vet_linux`, `//:gazelle_test`, `//:changelog_fragments_test` and `//tools/uncomment:uncomment_test` pass.
- `//packages/dispatch:e2e_verified_github_events_1` to `_6`, `//packages/dispatch:typecheck_e2e` and `//packages/dispatch:lint` pass. The first six hold `github-snippet-cache.multiprocess.e2e.ts`, whose case "a dead read claimant cannot publish after replacement" failed at `b19a5b59`.
- `bun scripts/semantic-line-breaks.ts packages/envoy/ARCHITECTURE.md` reports nothing.
- The program: runs @@RUNS@@ on the build cluster.

`Larger package tests / ci`, which is not required, can be red for a reason that is not in this change: three cases of `//packages/envoy/internal/dispatch/api/tests/routes` take longer than the limit of 60 s, on `main` too.

Checks: `dispatch results --issue INFRA-10507` at `HEAD`. No check of the issue names this pull request.
