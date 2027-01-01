import json,sys
v=json.load(open("body-values.json"))
head=v["head"]
print(open("body-new.md").read().rstrip()+f"""

**Proven by:** the store and route tests named below, and one program that tries every order of three overlapping reads.

The program sends three reads through the snippet route on three Dispatch servers over one database. It lets one step happen at a time: a claim, a request to GitHub, a store, a last check, a change of the repository, an event, a failed request. It follows each order to its end and checks three rules: a read that learned "private" gives its lines to nobody without access, that answer is not forgotten, and a reader who may have the lines gets them or asks again. Orders that lead to the same state are followed once from there, because there are too many to run one by one.

There are 15 settings: three files, one file by branch and by commit, one file whose claims lapse, readers with and without access, a file in the memory of a process, and another repository under the same name. In each, the repository changes at every possible moment:

| What happens besides the three reads | `b19a5b59` (before) | `61b28de2` (this change without the last three points) |
|---|---|---|
| The repository changes once | 15 settings, 69,555 states, 1.3e13 orders: **14 settings break a rule** | 15 settings, 339,552 states, 1.0e20 orders: no order breaks a rule |
| It changes up to twice, and one request fails | 15 settings, 183,523 states, 2.7e14 orders: **14 settings break a rule** | 15 settings, 1,511,933 states, 2.5e24 orders: no order breaks a rule |
| It changes once, and one event comes | 15 settings, 1,153,501 states, 1.5e19 orders: **14 settings break a rule** | 6 settings, 1,183,513 states, 2.0e27 orders: no order breaks a rule |
| It changes up to twice, and one event comes | not run | 7 settings, 2,271,798 states, 9.5e19 orders: no order breaks a rule |

Each of the 13 settings that can have an event is in one of the last two rows. In the other two, a claim lapses instead, and the second row holds them.

At `b19a5b59` the program finds findings 1, 2 and 3 of the review.

For a name that passes to another repository, the program now puts the repository's id into the lines and checks three more rules: no line of a private repository goes to a reader without access, no line of another repository than the newest answer names goes to anyone, and no answer from before an event of its repository counts as current. Only the settings with another repository ran again:

| What happens besides the three reads | `b19a5b59` (before) | This head's tree |
|---|---|---|
{v["id_rows"]}

One in eight arrivals at a known state repeats a step, to check that following it once loses nothing. None of those repeats led elsewhere.

Each step of the program is a whole transaction. So it cannot see two stores that wait for each other: `TestALostReadAndTheReadThatTookOverBothStoreTheirAnswersAtOnce` covers that.

The program is not in the repository. The orders that failed are, as small tests, and each one fails when the part of the repair that it covers is taken out:

- `TestOverlappingReadsThatDisagreeMakeEveryReaderAskGitHubAgain` (store), `TestAPublicAnswerStoredAfterTwoPrivateReadsOpensNeitherFile` and `TestAReadThatLearnsItsRepositoryIsPrivateSendsNobodyWithoutAccessItsLines` (route).
- `TestAReadOfAReopenedRepositorySendsItsLinesThoughAnEarlierReadOfTheSameFileStoredPrivate` and `TestAReadSendsItsLinesThoughItsEvidenceEndsAtEveryRequestToGitHub` (route).
- `TestANameThatPassesToAnotherRepositoryTakesNoFileAlong` (store) and `TestALinkGivesNoLineOfTheRepositoryThatHadTheNameBefore` (route): the old file in the database, in a process's memory, and held by a request while the name passes on.
- `TestAnAnswerWithoutTheRepositorysIDConfirmsNoRepository` (the client of GitHub).

**Not proven:**

- While two releases run together, a process of the older one still overwrites and drops answers as before, and gives old lines of a name that passed on, until the rollout ends.
- {v["not_proven"]}

## Verification

Run with `"$LEGION_REMOTE_TEST" --ref <commit> --bazel <label>` on the tree of this head:

- `//packages/envoy/internal/dispatch/github:github_test`, `//packages/envoy/internal/dispatch/githubapp:githubapp_test`, `//packages/envoy/internal/dispatch/api/tests/github:github_test`, `//packages/envoy/internal/dispatch/duty:duty_test`, `//packages/envoy/internal/dispatch/duty:duty_alone_test`, `//packages/envoy:go_vet_linux`, `//:gazelle_test`, `//:changelog_fragments_test` and `//tools/uncomment:uncomment_test` pass.
- `//packages/dispatch:e2e_verified_github_events_1` to `_6`, `//packages/dispatch:typecheck_e2e` and `//packages/dispatch:lint` pass. The first six hold `github-snippet-cache.multiprocess.e2e.ts`, whose case "a dead read claimant cannot publish after replacement" failed at `b19a5b59`.
- `bun scripts/semantic-line-breaks.ts packages/envoy/ARCHITECTURE.md` reports nothing.
- Runs on the build cluster: {v["runs"]}.

`Larger package tests / ci`, which is not required, was red at `61b28de2` for two reasons outside this change: four cases of `//packages/envoy/internal/dispatch/api/tests/routes` take longer than their limit of 60 s, and `inbox-reply-focus.e2e.ts` timed out once in WebKit. Its shard passes at the same commit on the build cluster.

Checks: `dispatch results --issue INFRA-10507` at `{head}`. No check of the issue names this pull request.""")
