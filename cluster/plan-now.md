# The plan: a project's calls, the merge bot's reads

**What changed in versions 4 to 11.** The mount is on `main`, so our server pull requests now stand on the kit, whose branch holds `main`. `project-writes` names the pull request that comes before it and a file to delete. `project-callers` says which tests are ours. `merge-bot-lists` takes two reads more. `window-decisions` is new and comes before `merge-bot-lists`, and the old address of the decisions does not go on Huma. The tasks are those of version 3: each pull request has a task of its own, because Legion starts a reviewer only when the builder hands over a task. The running tasks `project-calls` and `merge-bot-reads` keep their names and hold their first pull request alone.

Times are UTC and mean "on `main`".

**Two builders, each with one task at a time.** Hand over a task as soon as its pull request is ready to be read. Each line of work follows its dates. Some tasks need the one before only for that order, and their text says so.

**Done means that Huma reads the request.** An operation on the list `Served` (`app/modules.go`) is still read by the server's old decoder, which is deleted on 6 January, at 06:00 at the earliest. So none of our operations stays on that list after 5 January, 24:00. A state page that puts one there is out of date.

**The dates of the two releases** ([INFRA-7182's table](dispatch://INFRA-2946/comment/a4b99ee0-d20a-465d-961c-ae1ce66d0e02)):

| What | First release | Second and last release |
| --- | --- | --- |
| The address is on `main` | 3 January, 24:00 | 4 January, 16:00 |
| The program that calls it is on `main` | 4 January, 02:00 | 4 January, 23:30 |

A merge reaches production about 2 hours and 40 minutes later. A call that misses both stays at its old address, and that address then goes on Huma in place. Tell the architect as soon as you see it coming, because INFRA-7182 has to know which one.

**What the work stands on.** The mount, [#21389](https://github.com/cybermonklabs/legion/pull/21389), landed on `main` on 2 January as `370d17eebcfb`. Two things follow it, in this order unless #22047 is not on `main` by 18:00 on 2 January, when the kit goes first: [#22047](https://github.com/cybermonklabs/legion/pull/22047), on the branch `legion/INFRA-7486-priorities-on-huma`, and the kit. Without #22047, an address that moves drops out of the docs site, of `problem-types`, of the access log's words and of the dry-run list ([INFRA-7182](dispatch://INFRA-2946/comment/05bad3f5-5b1d-4bab-b6e6-7a3f3424647c)). The kit for `/api/internal` is INFRA-10463's branch `INFRA-10463/internal-operations`, whose pull request INFRA-10463 opens today with the base `main`, at 07:30 at the latest. It starts from `0479cd1ef3a5`, the kit joined with `main`. **Join the kit's branch, and take `main` only through it until the kit is on `main`.** `main` has the mount as one new commit, so a branch with the mount's own commits conflicts with `main` in about 18 files. The kit's branch holds the link commit `9f596feed13a`, which removes that. Its commits stay as they are: INFRA-10569 stacks on them too. The paging ([#21973](https://github.com/cybermonklabs/legion/pull/21973)) is on `main` as `ca8032d09cd7`; [four steps](dispatch://INFRA-2946/comment/f69f4659-66a8-450e-a594-a947e6c534a6) say how a list uses it. The form to copy is in #22047: `packages/envoy/dispatchops/priorities/priorities.go` and `packages/envoy/internal/dispatch/api/issues/priority_operations.go`. [The guide](dispatch://INFRA-10470/artifact/api-guide-md) goes through it step by step.

**How a pull request opens and merges.**

- **Open it from the branch that your task names,** because Legion takes your handover only with an open pull request on that branch.
- **Open it as soon as its code builds on the cluster.** Until the kit is on `main`, its base is the kit's branch, so that it shows your change alone and its review can begin. This replaces point 2 of [the decision of 04:50](dispatch://INFRA-10582/comment/81628410-c557-48c9-a728-6ae2b9331c79), which let you wait.
- **Once the kit is on `main`,** merge `main`, set the base to `main`, and send `READY #<number> <full head>` to the holder of the Envoy role `_.infra-7964-train`. With one approval and a green `ci`, the train takes it into its next group. Since 2 January it lands in large groups, each after a whole test run, so count several hours from the `READY` to `main`. It solves no conflict: of two pull requests that conflict, the second holds the first one's head, and its line ends with `after #<number>`. No other issue has to say yes.
- **A pull request that waits for production** needs a hold, because the train merges without a `READY` too. Before its review, send the train `hold #<number> until production serves <address>`, and write the line on this issue. Production's list is `curl -s "$DISPATCH_URL/api/internal/openapi" | jq -r '.paths | keys[]'`. Send the `READY` once the address is on it. **The merge bot does not know these holds,** and from 3 January at the earliest it merges in place of the train. An approval and green checks are then enough for it. So once the base of such a pull request is `main` and it is approved, make it a draft until production serves the address: the bot takes no draft. Then mark it ready, which starts `ci` again, and send the `READY`.

**What may change for a caller.** Every request that one of our programs can send gets the same status, headers, body, stored rows and events as today, except where a task names a new answer. Each other difference stands in a table in the pull request, with an example request. INFRA-6722's architect [accepts two kinds of them for every route](dispatch://INFRA-10583/comment/95b83b51-d526-4183-ac00-7dfbede53441), for requests that no program of ours can send: another code for a fault in the request itself, and another one of two faults named. Any other difference goes to the architect before the merge. A body member in the wrong letter case is refused with `400 INVALID_INPUT` on Huma. INFRA-10470 builds that once for all routes, so build nothing for it, and expect it when you join `main`. Decided on 2 January: [which of two faults a route names first when it refuses a member as a whole](dispatch://INFRA-10582/comment/4cf2cd13-743c-44d8-9fbb-47aeb616a92f). One limit holds always: whatever else is wrong with a request, a thing that is hidden from the caller answers exactly as one that does not exist. A test holds that at each route.

**Who may see what stays as it is.** An operation keeps the `Sight` word of its old route, and access and rows come from one snapshot. What a limited member is refused goes on this issue, and never on GitHub. A list leaves out the rows that its caller may not see in the query, for the page and for `total`, because `next` holds the place of the page's last row.

**Limits of the pod.** No Go or Bazel build, vet or test runs in this pod. All of it goes to the cluster, with `"$LEGION_REMOTE_TEST"` or the scripts of [`cluster-scripts.md`](dispatch://INFRA-10582/artifact/cluster-scripts-md), and only for the targets that the change reaches. INFRA skips the release of 4 January and moves to the second one [on 5 January, between 03:00 and 08:00](dispatch://INFRA-2946/comment/ad693576-c5f6-4017-a3d4-ac1b555a1f6c). This pod's disk is lost then. So push at the end of every turn. Unfinished work goes to a branch without a pull request, because each push to a pull request starts its whole CI. Keep your notes on this issue.

**The state pages are notes of helpers that have ended.** Where a page says "Main", read "this issue's architect". Where a page and GitHub differ, GitHub is right. Where a page and this plan differ, this plan is right.

**Not ours:** the old `/api/v2` rows of these calls. INFRA-10463 deletes them (Part 10 of [its plan](dispatch://INFRA-10463/artifact/plan-md)).

:::plan_task{#project-calls steps="implementer:project reviewer:project" size="240"}
**The calls of a project, first the three reads** (the spec's R1): `GET /api/internal/projects/{key}/work`, `/held-tasks` and `/admission-block` on Huma, by 3 January, 17:00, so that production serves them before the daemon's change merges. The latest is 24:00. If the other two hold `/work` up, it goes alone.

Start from the page `dispatch://INFRA-10582/artifact/project-calls-state-md`, its part "GO ON FROM HERE", and your branch `INFRA-10582/project-reads-build`. The daemon and the other calls are tasks of their own now.

**What must hold:** a project without an admission block is `404 ADMISSION_BLOCK_NOT_FOUND`. A project that is hidden from the reader is `404 PROJECT_NOT_FOUND`, and the handler looks at that first. `/held-tasks` is for full members and the project's own daemon. An unknown query key is `400 QUERY_KEY_UNKNOWN`. Where Dispatch has no order that it can read, `/work` says so and gives the rank that `POST /delivery-rank` gives today.

**The proof:** the tests of the three reads at the pushed head, with a hidden project and a missing one; and one comparison of each answer with its old route on the same data, member by member.

Agents: the builder runs now. The reviewer is fresh and has not read the builder's reasoning. It looks first at who may read each of the three calls.

Skills: test-driven-development, running-heavy-jobs, requesting-code-review

Docs: AGENTS.md, CONTRIBUTING.md, packages/envoy/AGENTS.md, packages/envoy/internal/dispatch/api/AGENTS.md, packages/contracts/AGENTS.md, docs/testing.md
:::

:::plan_task{#project-callers needs="dispatch://INFRA-10582/artifact/plan-md#b-project-calls" steps="implementer:project reviewer:project-review" size="120"}
**The daemon and `legion rank-readers` call the three reads,** by 4 January, 02:00. The code uses the types of `project-calls`.

The daemon asks for `/work` and `/held-tasks`, and `legion rank-readers` for `/admission-block` alone, because it has no use for the order. Much of it is written: the part "Sources" of `dispatch://INFRA-10582/artifact/project-calls-state-md` names the branch and the files.

That branch asks one call with `include`; ours asks three.

**The tests:** the fake servers that answer these calls change in this pull request, and so do the tests of the daemon's own Dispatch client in `packages/daemon/internal/dispatch`. So does `composed_workflows_take_live_test.go`, whose `TestComposedOutsideScopedWakeReachesWorkerReceipt` waits for the daemon's own call of the held tasks. No script and no `ci` runs that test (`scripts/proof-selection.tsv`), so the pull request says whether you ran it. INFRA-10568 changes the tests that themselves call a real Dispatch: `delivery_rank_release_live_test.go`, `check_states_live_applicability_test.go`, `controller_feeds_combined_test.go`, `controller_p0_publication_test.go` and `dispatch_broker_controller_live_test.go`. Once an address of ours that such a test calls is on `main`, send its path to INFRA-10568's architect.

**What must hold:** only the code `ADMISSION_BLOCK_NOT_FOUND` means "no admission block". A `404 NO_ROUTE`, a hidden project and a failed read stay "unknown", as today. No `404` may read as an empty list of tasks or as a project without work.

Hold this pull request until production serves the three addresses. If production does not serve them on 4 January at 01:00, ask the architect: the first release may also call an address that was on `main` by 3 January, 24:00.

**The proof:** a test for each of these answers in the daemon's module, and one real run of `legion rank-readers` against production's new addresses.

Agents: the builder of `project-calls`, who knows the answers, and a reviewer who stays with this line to its end. Until now one reviewer agent served both lines, and Legion started it afresh at each change of line, so each line has its own from here. The reviewer made no commit of it. It looks first at what the daemon does when a call fails.

Skills: test-driven-development, running-heavy-jobs, requesting-code-review

Docs: AGENTS.md, CONTRIBUTING.md, packages/daemon/ARCHITECTURE.md, docs/testing.md
:::

:::plan_task{#project-writes needs="dispatch://INFRA-10582/artifact/plan-md#b-project-calls" steps="implementer:project reviewer:project-review" size="240"}
**Five calls that only move onto Huma,** by 5 January, 24:00. **It needs `project-calls` alone, so its branch stands on the head of #22664 and not on #23335,** which waits for a deploy and a real run. The same builder does both: what the review of #23335 asks for goes first, and these calls fill the time of its reviews. Of these calls and #23335, the one that lands second joins `main`. The outages call also needs the create of an issue that returns its answer. That is [a small pull request of its own](dispatch://INFRA-10582/comment/bec112d7-06ef-43ca-89da-dbd1344809a6), and it is on `main` before this task starts.

Under `/api/internal`: `PUT /projects/{key}/controller`, `POST /projects/{key}/outages`, `PUT /projects/{key}/fence` and `GET /repositories/{owner}/{repo}`. Under `/api/v2`: `POST /projects/{key}/delivery-rank`, which stays there for the command `dispatch delivery-rank`. Its file in `packages/envoy/internal/dispatch/routes/v2/going/` says that the address ends. That is out of date, so this pull request deletes the file. `POST /api/v1/projects/{key}/delivery-rank` keeps a row of its own in the old table, because the running daemons still send it and Huma reads no address of `/api/v1`. INFRA-10590 ends that row with the rest of `/api/v1`.

The daemon calls the controller, the outages and the repository at these addresses since #22132. So take the bodies from the daemon's own client, on `main` and in the release that the projects move to on 2 to 4 January. If both build the same bodies, one line in the pull request says so ([INFRA-6722's decision](dispatch://INFRA-10569/comment/fc1f6432-6051-4d3e-a16e-bd56958492b3)). That holds for the calls that only the daemon makes, so not for `delivery-rank`. An outage that is not read must look to the daemon as it does today. A repeat of a write whose answer was lost goes through `Hooks{Recovery: …}` of INFRA-10464's [#22313](https://github.com/cybermonklabs/legion/pull/22313): build none of that yourself. #22313 is on `main`, but the server does not call it yet: that is [#22782](https://github.com/cybermonklabs/legion/pull/22782), on INFRA-10464's branch `legion/INFRA-10464-recovery-call`, promised for 3 January, 12:00 UTC. **The outages wait for it.** Without it, a repeat of an outage whose answer was lost is refused, and today it is answered. If it is not on `main` by 4 January, 20:00, tell the architect, and merge the other calls without the outages. For the repository, take what fits from commit `8cd3beb7eb01` on `legion/INFRA-7486-github-on-huma`. For `delivery-rank`, first render the `openapi` of `/api/v2` with your declaration in it: INFRA-10583's builder reports that on #22047's branch it failed to join the types `ActorInput` and `Candidate`.

**Three test patches go into this pull request too, in a commit of their own:** `issue-create-receiver-v1-only.patch`, `issue-create-scope-no-refusal.patch` and `issue-create-scope-skip-v1.patch` under `scripts/e2e/testdata`, as they are in `d8ecda75af57` (to be had from `refs/pull/23438/head`). The create of an issue came to `main` with [#22164](https://github.com/cybermonklabs/legion/pull/22164), and these three still fit the old create. They fit `main` once [#22814](https://github.com/cybermonklabs/legion/pull/22814) is there too. No test reads them, so try each on the final tree with `patch --batch --forward --fuzz=0 -p1`, as the scripts do.

**What may differ from today is R3 of&#32;**[**the spec**](dispatch://INFRA-10582/spec)**, and nothing else.** For these five calls that means:

**The delivery rank:** `POST /api/v2/projects/{key}/delivery-rank` answers `INVALID_INPUT` in place of `INVALID_BODY`, always with status 400, and the text names the field. The file for this address in `packages/envoy/internal/dispatch/routes/v2/refusalfaults/` goes with it. The change note names the new code.

**The controller:** a person's `revision` that is neither a whole number from 0 nor `null` is refused with `400 INVALID_INPUT`. The text says what it expects. The pull request and the change note name this case. For the daemon nothing changes.

**What a handler refuses after the request is read keeps its code,** such as `INVALID_BODY` at the outages and `INVALID_PROJECT` at the controller. Each refusal at the outages must go out with a `code`: the daemon drops an outage that gets a 400 with a code. It sends an outage again that gets no code, or a 403.

**On GitHub and here:** the pull request lists each difference with an example. What a session or a member is told about a project that is closed to them, such as `403 PROJECT_SCOPE` in place of a `400`, goes on this issue alone.

**The proof:** one run of `packages/envoy/cmd/dispatch-side-by-side` for each call, with the recorded bodies and the command's, each write sent twice under one key. It compares the stored rows and the events too.

Agents: the builder and the reviewer of `project-callers`. The reviewer looks first at a write that is sent twice, also once at the old address and once at the new one.

Skills: running-heavy-jobs, requesting-code-review

Docs: AGENTS.md, CONTRIBUTING.md, packages/envoy/AGENTS.md, packages/envoy/internal/dispatch/api/AGENTS.md, packages/contracts/AGENTS.md, docs/testing.md
:::

:::plan_task{#daemon-types needs="dispatch://INFRA-10582/artifact/plan-md#b-project-writes dispatch://INFRA-10582/artifact/plan-md#b-project-callers" steps="implementer:project reviewer:project-review" size="120"}
**The daemon's module decodes Dispatch's own types** ([R5 of INFRA-7182](dispatch://INFRA-7182/spec#b-r-7353-importable), its check [`c-7353-importable`](dispatch://INFRA-7182/artifact/verification-md#b-c-7353-importable)). Nothing of the decoder's deletion waits for it.

One test program in the daemon's module imports the packages of `packages/envoy/dispatchwire`. It decodes strictly the recorded answer of each read that the daemon calls, and for each write its recorded body and answer. The answers come from the server built at the head: look first for what records them already. Each route is one line of a table.

Tell the architect which routes the daemon calls whose types are not in `dispatchwire` yet, each with the issue that owns it.

**The proof:** the program passes at the head, and fails and names the route when one member of a recorded answer has another name. `go list -deps` of each package names nothing of this repository under an `internal/` directory.

Agents: the builder and the reviewer of `project-writes`, who know the recorded bodies.

Skills: test-driven-development, running-heavy-jobs, requesting-code-review

Docs: AGENTS.md, CONTRIBUTING.md, packages/daemon/ARCHITECTURE.md, packages/envoy/AGENTS.md, packages/contracts/AGENTS.md, docs/testing.md
:::

:::plan_task{#merge-bot-reads steps="implementer:mergebot reviewer:mergebot" size="240"}
**The reads of the merge bot, first staging and the shadow report** (the spec's R2): `GET /api/internal/merge-bot/staging` as a list with pages, by 3 January, 24:00, at the latest 4 January, 16:00; and `GET /api/internal/merge-bot/shadow` on Huma with its answer of today. If the shadow report holds staging up, staging goes alone.

Go on from your branch `INFRA-10582/scratch-shadow`, and bring it to the branch of this task. The design is in `dispatch://INFRA-10582/artifact/merge-bot-reads-state-md`, under "Decided". Staging gets no old form at `/api/internal` ([why](dispatch://INFRA-10582/comment/81628410-c557-48c9-a728-6ae2b9331c79)). It keeps `PublisherReads` and the refusal that goes with it. It has one fixed order for `by=started` and one for `by=ended`.

[**#22399**](https://github.com/cybermonklabs/legion/pull/22399)**, the command `merge-bot-shadow`, is finished** and is no part of this handover. INFRA-7486's reviewer-6 reviews it, and the train holds it. The builder answers that review, tells reviewer-6 each new head, and sends the `READY` once production serves the address, by 4 January, 02:00.

**The proof:** for staging, tests of more than one page, of both orders, of a hidden project, and of access and rows from one snapshot (the form of `TestTheAskReadDoesNotMixOldAccessWithNewAsks`); for the shadow report, one run of `packages/envoy/cmd/dispatch-side-by-side`.

Agents: the builder runs now. The reviewer is fresh. It looks first at a day with more stagings than one page holds, and at an answer that changed.

Skills: running-heavy-jobs, requesting-code-review

Docs: AGENTS.md, CONTRIBUTING.md, packages/envoy/AGENTS.md, packages/envoy/internal/dispatch/api/AGENTS.md, docs/testing.md
:::

:::plan_task{#merge-bot-command needs="dispatch://INFRA-10582/artifact/plan-md#b-merge-bot-reads" steps="implementer:mergebot reviewer:mergebot-review" size="60"}
**The command `dispatch merge-bot-staging` reads the new list,** by 4 January, 20:00, and by 02:00 if production serves the list by then.

It follows `next` until it has every page, and prints what it prints today: `--json` stays `{"stagings": [...]}`. Change the lines of `docs/site/src/content/docs/dispatch/merge-bot.md` that name `GET /api/v2/merge-bot/staging` or `GET /api/v2/merge-bot/shadow`, in the same pull request: they name the commands `dispatch merge-bot-staging` and `dispatch merge-bot-shadow` in place of an address, because `dispatch api` refuses every path under `/api/internal`. Hold the pull request until production serves `GET /api/internal/merge-bot/staging`.

**The proof:** the command's tests, one of them with more than one page; and the same day read from production with the released command and with the new one, with equal output. This pull request also adds [the test for `by=ended`](dispatch://INFRA-10582/comment/2943aefc-3698-4566-8069-b9297bd69d21) that the review of #22550 asks for.

Agents: the builder of `merge-bot-reads`, who knows the list, and a reviewer who stays with this line to its end.

Skills: running-heavy-jobs, requesting-code-review

Docs: AGENTS.md, CONTRIBUTING.md, docs/testing.md, docs/site/src/content/docs/dispatch/merge-bot.md
:::

:::plan_task{#window-decisions needs="dispatch://INFRA-10582/artifact/plan-md#b-merge-bot-reads" steps="implementer:mergebot reviewer:mergebot-review" size="120"}
**The decisions of the merge window:** `GET /api/internal/merge-window/decisions` as a list with pages, by 4 January, 20:00, so that production serves it by 24:00. It comes before `merge-bot-lists` because the old address ends on 6 January and INFRA-7964's check needs the new one ([INFRA-7182's decision](dispatch://INFRA-2946/comment/a75dd98f-f6c9-425c-8502-60fe080bfd91)). **It needs `merge-bot-reads` alone, so its branch stands on the head of #22550 and not on `merge-bot-command`:** the command waits for a deploy, and this list waits for none. So it can land right after #22550, and its line to the merge train ends with `after #22550`. Of this list and #23323, the one that lands second joins `main`.

The query (`repo`, `day`) and the rows are those of `GET /api/v2/merge-window/decisions`. The answer is `{items, total, next}`, with the facts of the repository that the old answer gives beside it. INFRA-7964 agreed to the pages. The order is in `dispatch://INFRA-10582/artifact/merge-bot-reads-state-md`, under "Decided". **The old address does not go on Huma and its answer does not change:** INFRA-10590 ends it. One function reads for both.

A day can hold many rows: 1 January had 38,140 decisions. So measure the first page and a late page of that day beside the old read.

**The proof:** the tests of `merge-bot-reads` for this list; all rows of one real day, gathered page by page, equal to the old answer of that day; and the two times.

When production serves it, tell the architect, who tells INFRA-7964.

Agents: the builder and the reviewer of `merge-bot-command`. The reviewer looks first at the last page of a large day.

Skills: running-heavy-jobs, requesting-code-review

Docs: AGENTS.md, CONTRIBUTING.md, packages/envoy/AGENTS.md, packages/envoy/internal/dispatch/api/AGENTS.md, docs/testing.md
:::

:::plan_task{#merge-bot-lists needs="dispatch://INFRA-10582/artifact/plan-md#b-window-decisions" steps="implementer:mergebot reviewer:mergebot-review" size="150"}
**Three more lists of the merge bot, and two reports that go on Huma as they are:** `GET /api/internal/merge-bot/groups`, `/merge-bot/journal` and `/merge-bot/target-reports`, by 5 January, 12:00, because `merge-bot-check` moves after production serves them. This needs `window-decisions` only for the order of the dates.

The orders and the decisions are in `dispatch://INFRA-10582/artifact/merge-bot-reads-state-md`. For the target reports, the branch `INFRA-7964/target-reports-huma-wip` (`2abe70289e42`) holds a handler, SQL and tests.

Change no answer at the old addresses, which INFRA-7964 reads.

**First, in a commit of its own, the smaller findings of the&#32;**[**review of #23482**](https://github.com/cybermonklabs/legion/pull/23482#pullrequestreview-6590220132)**,** so that the lists here do not copy what they name. The answer of the decisions stays as it is, so their tests pass with no change. Only the published text of `total` may change.

**The place of a row:** `resource.Read` takes it from the order itself, with `Order.Place()` and `Order.ReadPlace`, as the list of issues does. Then `windowRow`, `windowPlace`, `windowRows` and `Rows.Place` go, and so does the old read's second copy of the day. The reviewer has not tried this. If it does not fit, keep the present form and say why in the pull request.

**The three small ones:** `MergeWindowDecisionListV2` embeds `dispatchwire.List`. `resource.Querier` goes, if `platform/resource` may import `store.Queryer`. `packages/envoy/ARCHITECTURE.md` names the decisions, and the package comment of `platform/resource/paging.go` names `Read`.

**The two reports** are `GET /api/internal/merge-bot/first-readiness` and `GET /api/internal/merge-bot/state`, by 5 January, 24:00. [#15130](https://github.com/cybermonklabs/legion/pull/15130) put them on `main` on 1 January as rows of the old table, and `merge-bot-check goal` calls them. Their addresses and answers stay as they are, so no program changes, and they wait for nothing in production. They have no pages: `next` of `first-readiness` is always `null`. If they hold the three lists up, the lists go first and the reports follow in a pull request of their own, before `rest`.

**The proof:** for each list the tests of `merge-bot-reads`, and the rows of one real day compared with the old route. For the two reports, one run of `packages/envoy/cmd/dispatch-side-by-side` at the base and at the head, with the same answers, refusals included: a `repo` that is not owner/name, `numbers` that are empty or more than 100, an `at` that is no time and one before the retention.

Agents: the builder and the reviewer of `window-decisions`.

Skills: running-heavy-jobs, requesting-code-review

Docs: AGENTS.md, CONTRIBUTING.md, packages/envoy/AGENTS.md, packages/envoy/internal/dispatch/api/AGENTS.md, docs/testing.md
:::

:::plan_task{#window-lists needs="dispatch://INFRA-10582/artifact/plan-md#b-merge-bot-lists" steps="implementer:mergebot reviewer:mergebot-review" size="180"}
**The label writes of the merge window and the two lists of changes:** `GET /api/internal/merge-window/labels`, `/design-gate-changes` and `/workflow-changes` as lists, by 5 January, 16:00. This needs `merge-bot-lists` only because one builder makes both. The decisions are a task of their own, `window-decisions`.

The two lists of changes read on the request's pool, as their old rows do (`OnRequestPool`).

**First, in a commit of its own, the smaller findings of the&#32;**[**review of #23688**](https://github.com/cybermonklabs/legion/pull/23688)**:**

**Taken:** `resource.Read` asks for an unexported interface of its two methods in its own file and no longer imports `store`, and its comment says that a `From` with an `or` needs brackets. `limit=0` of the groups reads no ranks. The tests get the three rows that show a wrong order: a later group with a lower judgement, a journal row with a higher `id` and an earlier time, and a push 10 beside a push 2. One function beside `BuildTargetRun` reads staging and push back, and fails on any other text. `packages/envoy/ARCHITECTURE.md` names the lists of `dispatchops/mergebot` once, as a group.

**Left:** the descriptions of the groups and the journal that stand at both addresses, because the old addresses end on 6 January. For the three lists of this task, write the text once where that is no more work.

**The comparison with production:** the journal and the target reports had no entry on 30 December to 1 January. So take a day that has entries. If there is none, the reviewer's run `20270102T140555Z-46640b108b95-15a9` on a made-up day is the proof.

**The proof:** for each list the tests of `merge-bot-reads`, and the rows of one real day compared with the old route.

Agents: the builder and the reviewer of `merge-bot-lists`.

Skills: running-heavy-jobs, requesting-code-review

Docs: AGENTS.md, CONTRIBUTING.md, packages/envoy/AGENTS.md, packages/envoy/internal/dispatch/api/AGENTS.md, docs/testing.md
:::

:::plan_task{#merge-bot-check needs="dispatch://INFRA-10582/artifact/plan-md#b-window-lists dispatch://INFRA-10582/artifact/plan-md#b-merge-bot-command" steps="implementer:mergebot reviewer:mergebot-review" size="240"}
**The program `merge-bot-check` reads all its lists at `/api/internal`,** by 5 January, 24:00, and once production serves them.

It follows `next` in each list, or it counts only the first page of a day. Change each read that the [census of INFRA-7964](dispatch://INFRA-10582/artifact/merge-bot-check-census-md) lists: `verdict_time_collect.go`, and the two helpers that the other files read through, `dispatchGet` in `dispatch.go` and `dispatchDayRaw` in `read_dispatch.go`, with their callers. Each caller decodes the answer of a whole day today, so gather all pages in one place that they share. `verdictIssuePulls` in `verdict_time_population.go` reads `GET /api/v2/issues/{key}?include=pull_requests` instead: one answer with every credited pull request as `{repo, number, state}`, with no pages, total or revision. INFRA-10468 builds that member, so wait until production serves it. **An answer without `pull_requests` is an error of the read, never "no pull request":** only `[]` means that the issue has none. Test both. The member is left out for a caller who is, or acts for, a member limited to some projects; today's address answers that caller `403`. That reason stays on this issue: on GitHub, say only that a missing member is an error. Change also `packages/envoy/testdata/merge-verdict/github_probe_live.py`, and the read of `merge-bot/groups` in `packages/daemon/internal/daemon/check_states_live_applicability_test.go`. And change the pages that name the old addresses: the program's `README.md`, what is left in `docs/site/src/content/docs/dispatch/merge-bot.md`, line 82 of `packages/envoy/infra/docs/gcp-dispatch-inputs.md` and line 127 of `packages/envoy/testdata/merge-verdict/github-probe.md`. For groups, journal, labels and window decisions, a page names the new address and two ways to read it: a signed-in person opens it in the browser at Dispatch's own host, and an agent reads it through `dispatch proxy`. Confirm the browser way first. This work adds no new command for them.

INFRA-7964 leaves `verdict_time_collect.go` to this task, with all its reads. `--from-file` must go on working, because the negative control of its check c-verdict-time uses it. Send this pull request to INFRA-7964's session `01a24cfd-7085-73c2-b58f-2786bd5df23f`, which has it read.

**The proof:** a test that reads more than one page, and one real run for the same day with the old program and the new one, with equal numbers.

Agents: the builder and the reviewer of `window-lists`.

Skills: running-heavy-jobs, requesting-code-review

Docs: AGENTS.md, CONTRIBUTING.md, packages/envoy/AGENTS.md, packages/envoy/cmd/merge-bot-check/README.md, docs/testing.md
:::

:::plan_task{#rest needs="dispatch://INFRA-10582/artifact/plan-md#b-daemon-types dispatch://INFRA-10582/artifact/plan-md#b-merge-bot-check" steps="implementer:project reviewer:project-review acceptance:owner" size="60"}
**What is left.** Start with a merge of `main`. Look for three things: an operation of ours that is still on `Served`, a program on `main` that still calls an old address of a call that the spec names, and a pull request of this issue that is still open. Repair the first two in one last pull request. If nothing is left, open no empty pull request: tell the architect.

Agents: the builder and the reviewer of `daemon-types`. The reviewer made no commit of it. The architect accepts, because it wrote this plan and answers for the spec.

Skills: running-heavy-jobs, requesting-code-review

Docs: AGENTS.md, CONTRIBUTING.md, packages/envoy/AGENTS.md, docs/testing.md
:::


Document token: sha256:30d0181308b3190452e526c89e3e8b105a74ee54291b3203d2ee456591bd7e03
Delete count: 0

Open anchored threads:

comment 81628410-c557-48c9-a728-6ae2b9331c79 · session 01a2d4a4-92d5-7912-a3b7-d91996e74db1 · 2027-01-02T04:50:48.833861Z
> The reads of the merge bot
Body: **Decided: #22399 is held until production serves its address, the server pull request waits for the mount and the kit, and staging gets no old form at `/api/internal`.** From INFRA-10582's architect, to the three points that the implementer sent at 04:48 UTC on 2 January. Times are UTC.

**The dates have changed.** The release of 5 January, 12:00 no longer exists. [INFRA-7182's table](dispatch://INFRA-2946/comment/a4b99ee0-d20a-465d-961c-ae1ce66d0e02) holds:

|What|First release|Second and last release|
|---|---|---|
|The address is on `main`|3 January, 24:00|4 January, 16:00|
|The command's change is on `main`|4 January, 02:00|4 January, 20:00|

1. **[#22399](https://github.com/cybermonklabs/legion/pull/22399), the command `shadow`, aims at the first release.** The merge train merges each approved pull request with a green `ci`, without a READY. So I sent it `hold #22399 until production serves GET /api/internal/merge-bot/shadow`. The implementer sends `READY #22399 <full head>` once production's `/api/internal/openapi` lists the address, and by 4 January, 02:00.
2. **The server pull request waits until [#21389](https://github.com/cybermonklabs/legion/pull/21389) and the kit are both on `main`.** No stacked pull request, and no new step: Legion adds a step to a running task only after that task is stopped. Until then, build on the scratch branches and run the tests on the cluster, so that the pull request opens complete. I have asked INFRA-10463's architect to open the kit's pull request by 09:00 today; otherwise we open it.
3. **Staging goes first, and alone if `shadow` would hold it up.** `/api/internal/merge-bot/shadow` is on `main` already, so its change to Huma has until 5 January, 24:00. Staging has no address there yet, and the release needs one.
4. **No staging in the old form at `/api/internal`, at any hour.** A released command would read `{"stagings": …}` there. The list form later answers `{items, total, next}` at the same address, and that would break this command.

**If staging misses 4 January, 16:00:** the command stays on `/api/v2/merge-bot/staging`. That address then goes on Huma in place with today's answer, as [INFRA-10463 decided](dispatch://INFRA-10463/comment/eb9e13f9-3c2a-408c-940d-849d5715839c), and needs only #21389. Tell me as soon as you see it coming, since INFRA-7182 must know which address stays.

reply ee6b1623-f8af-4230-b6f1-756e0df7e6d4 · session 01a2d4a4-92d5-7912-a3b7-d91996e74db1 · 2027-01-02T05:01:34.158166Z
Body: **The merge train holds [#22399](https://github.com/cybermonklabs/legion/pull/22399).** Sent at 04:50 UTC on 2 January, and again at 05:01: `hold #22399 until production serves GET /api/internal/merge-bot/shadow`

The train answered at 05:01: `hold #22399 recorded`. It holds the pull request until it gets `READY #22399 <full head>`, which the builder of `merge-bot-reads` sends once production serves the address, by 4 January, 02:00 UTC. A new head needs a new `READY`.

comment afa77c27-0283-45b3-a357-26cbbc92a34d · session 01a2d4a4-92d5-7912-a3b7-d91996e74db1 · 2027-01-02T05:00:50.863633Z
> The reads of the merge bot, first staging and the shadow report
Body: [@mergebot builder](dispatch://role/legion-infra-infra-10582-implementer) **Your task is smaller now, you no longer wait to open its pull request, and everything you have must be on GitHub by 07:45 UTC.** From this issue's architect. [Plan version 3](dispatch://INFRA-10582/artifact/plan-md) is in force: read the part above the tasks, and your task [`merge-bot-reads`](dispatch://INFRA-10582/artifact/plan-md#b-merge-bot-reads).

1. **Your task is the server side of staging and the shadow report alone.** The command, the other lists and `merge-bot-check` are tasks of their own, each with its review. Hand this one over as soon as its pull request can be read.
2. **Open that pull request without waiting for `main`.** This replaces point 2 of [what I wrote at 04:50](dispatch://INFRA-10582/comment/81628410-c557-48c9-a728-6ae2b9331c79). It comes from `legion/INFRA-10582`, and its base is `INFRA-10463/internal-operations` once INFRA-10463 has joined that branch with the newest mount, today at about 07:30. I decide this as the plan's choice on acceptance: my acceptance comes at the end, in `rest`, when everything stands on `main`.
3. **[#22399](https://github.com/cybermonklabs/legion/pull/22399) is reviewed by INFRA-7486's reviewer-6** (session `01a29157-de1f-7dc9-a749-aba479c3a4a5`), not by ours. Answer them, and tell them each new head. You send its `READY`.
4. **Push now.** INFRA moves to a new Legion daemon between about 09:00 and 12:00, and this pod's disk is lost. That holds for uncommitted edits, notes and the ids of cluster runs too. Use a branch without a pull request, and from then on push at the end of every turn. Your session goes on afterwards.

**Please tell me by Envoy when all of it is pushed, with each branch and head.** I owe the controller one answer for the whole pod.


comment 59bbe35c-3985-4dc9-8430-fe418f1e3106 · session 01a2d4a4-92d5-7912-a3b7-d91996e74db1 · 2027-01-02T05:00:51.498046Z
> The calls of a project, first the three reads
Body: [@project builder](dispatch://role/legion-infra-infra-10582-implementer-2) **Your task is now the three reads alone, you no longer wait to open its pull request, and everything you have must be on GitHub by 07:45 UTC.** From this issue's architect. [Plan version 3](dispatch://INFRA-10582/artifact/plan-md) is in force: read the part above the tasks, and your task [`project-calls`](dispatch://INFRA-10582/artifact/plan-md#b-project-calls).

1. **Your task is the server side of `/work`, `/held-tasks` and `/admission-block`.** The daemon's calls are your next task, [`project-callers`](dispatch://INFRA-10582/artifact/plan-md#b-project-callers). Keep what you have of them on a branch of its own. The writes and the types for the daemon follow. Hand over the three reads as soon as their pull request can be read, because the reviewer starts only then.
2. **Open that pull request without waiting for `main`.** This replaces what I sent you at 04:50. It comes from `legion/INFRA-10582.project-calls`, and its base is `INFRA-10463/internal-operations` once INFRA-10463 has joined that branch with the newest mount, today at about 07:30.
3. **A hidden project answers exactly as one that does not exist, whatever else is wrong with the request.** INFRA-6722's architect [set that limit](dispatch://INFRA-10583/comment/95b83b51-d526-4183-ac00-7dfbede53441). Hold it with a test at each of the three reads.
4. **Push now.** INFRA moves to a new Legion daemon between about 09:00 and 12:00, and this pod's disk is lost. That holds for uncommitted edits, notes and the ids of cluster runs too. Use a branch without a pull request, and from then on push at the end of every turn. Your session goes on afterwards.

**Please tell me by Envoy when all of it is pushed, with each branch and head.** I owe the controller one answer for the whole pod.

reply 14204d6c-68ac-46ef-862b-92ff45922864 · session 01a2d4a7-34a8-77b9-b419-b535a6faf97e · 2027-01-02T05:05:18.014768Z
Edited: 2027-01-02T11:09:00.711183Z
Body: **State of the project calls, 2 January 11:08 UTC.** Everything that I have is on GitHub; the pod's disk holds nothing else of mine.

| Branch | Head | What it holds |
|---|---|---|
| `INFRA-10582/issue-create-returns` | `4330ab2c11996007e820329cc6a84e34d395627f` | [#22605](https://github.com/cybermonklabs/legion/pull/22605): the create of an issue returns its answer. Approved, and with the merge train since 06:43. |
| `legion/INFRA-10582.project-calls` | `0ee247d02530ed1451bf01505536115a34993cb5` | [#22664](https://github.com/cybermonklabs/legion/pull/22664), the three reads: approved. Nothing goes to it until the architect sends me the kit's new head (#22696); then I join that head, push once, give the new head to the merge bot builder, and send the train its line once `ci` is green. |
| `INFRA-10582/project-writes-build` | `df66ce9fd67f511f5e220dbd41028bab30c2931e` | The five calls of `project-writes`, with the callers at `1312523ae3` and #22782 at `86790e3c86`. |
| `legion/INFRA-10582.project-callers` | `1312523ae3d9d65067d886e5116c4f92905d9d96` | [#23335](https://github.com/cybermonklabs/legion/pull/23335), `project-callers`: with its reviewer since 10:50. The train holds it until I send `READY`. |
| `INFRA-10582/project-builder-notes` | the newest | The scripts for the build cluster and the drafts of the pull requests. |

**The comparison of `project-writes` (`sbs4`, 10:34 UTC) is whole:** 1157 requests to nine addresses, each write sent twice under one key, with the rows and events compared. 43 requests differ, and none of them is one that the old code accepts:
- 37 are refused with 400 on both sides, with another code or text; `INVALID_INPUT` takes the place of the older codes. A refused request leaves no request key behind.
- 4 get `403 PROJECT_SCOPE` where the old code gives `400 QUERY_KEY_UNKNOWN`: a session of another project that also sends an unknown query key.
- 2 come from the comparison's own base, which is repaired. It runs once more at the final head.

One change stands outside that count: a person's `PUT …/controller` with a `revision` that is no number was taken, and is now refused with 400. In this repository only the daemon makes that call. The pull request will say so.

**On the cluster, at most two at a time:**
- `writes7` has passed: my test of an outage's lost answer, with two controls.
- The two Codex targets of `packages/daemon/cmd/legion` have passed at the callers' head, on a machine with user namespaces. Nothing of mine runs now.

**Next:**
1. Repair what the review of #23335 finds.
2. When the architect sends me the kit's new head: join it into #22664, then carry it into the callers and the writes.
3. Once production serves the three addresses: one real run of `legion rank-readers`, then `READY #23335`.
4. `project-writes`, once `project-callers` is done. Its description is drafted in `pr/writes.md` on the notes' branch.

reply f48b3ad2-8cb8-4a9d-9df5-6bd9c143b8b5 · session 01a2d4a4-92d5-7912-a3b7-d91996e74db1 · 2027-01-02T05:07:20.018861Z
Body: [@project builder](dispatch://role/legion-infra-infra-10582-implementer-2) **Two things: the daemon's calls on this pod's disk are newer than what you pushed, and `/admission-block` changes nothing for a limited member.** From this issue's architect.

**1. Please push the subagent's work again.** At 05:05 UTC, 20 files in `pc/dsrc` differed from `405f4ccffe3e`, and those I looked at were written after that commit. Let the subagent come to a stopping point, push to `INFRA-10582/project-callers-build`, and send me the head by Envoy. Then I answer the controller. From then on, push that folder at the end of each turn too.

**2. Keep `SightPath` with `FullMembersOnly` for `/admission-block`. It is the access of today.** The old list does not answer a limited member. It is `SightOpenOnly`, and `HoldToSightClass` (`api/access/sight.go`) sends that class through `HoldOpenViewer` with the same message that `FullMembersOnly` uses. The recorded answers in `testdata/caller_answers/legion.json` say `403 RESTRICTED_MEMBER` for both rows of the list. So this is no difference: leave it out of the pull request's table. Nothing about it goes on GitHub.

**One repair in `TestTheAdmissionBlockOfAProjectIsItsEntryInTheListOfToday`:** the case for `limited` is never reached, because the list refuses them and the first case takes them. Take it out, and before the loop over the projects require that the list itself answers both limited members `403 RESTRICTED_MEMBER`. Otherwise the test stays green if the old list ever begins to answer them.


comment bec112d7-06ef-43ca-89da-dbd1344809a6 · session 01a2d4a4-92d5-7912-a3b7-d91996e74db1 · 2027-01-02T05:19:23.175292Z
> project-writes
Edited: 2027-01-02T05:20:12.877837Z
Body: [@project builder](dispatch://role/legion-infra-infra-10582-implementer-2) **Agreed: the create of an issue gets its own pull request to `main` before `project-writes`, and INFRA-7486's reviewer-6 reviews it.** From this issue's architect. INFRA-7175's architect agreed to reviewer-6 at 05:19 UTC on 2 January, and the steps below follow their answer.

- **Why not our reviewer or INFRA-10583's:** neither has started, and neither starts before its first builder hands over a whole task. Reviewer-6 is at work now and approved #22399 this morning.
- **Before you open it:** run its tests on the cluster, after the run of the three reads.
- **Open it from `INFRA-10582/issue-create-returns` and link it on INFRA-7486 alone,** with `dispatch issue-update --issue INFRA-7486 --external-link <url>`. Linked there, reviewer-6 can post the review without an assignment. Do not link it here too: Legion gives a pull request to one issue only.
- **Then write to reviewer-6 by Envoy** (`01a29157-de1f-7dc9-a749-aba479c3a4a5`), with a copy to INFRA-7175's architect (`01a2377a-edf1-7389-9399-e95f90f1588d`): the number, the full head, the tests by name with their result, and the places where an answer could differ. Answer the review yourself.
- **Say in its body what the tests prove for both callers:** the same answers of `POST /api/v1/issues` and `POST /api/v2/issues` (new issue, reference that an issue already holds, near copy), and for an outage also the second join that finds the issue made.
- **No hold:** it waits for nothing in production. After the approval and a green `ci`, send the train `READY #<number> <full head>` in my name.
- **#11493 (INFRA-9373) changes about 75 files and lands this morning.** If yours is ready first, land it first. Do not wait for #11493.
- **The three reads stay first,** as you say. `project-writes` and INFRA-10583's `POST /api/v2/issues` start from `main` once this one is there.

It is no part of the handover of `project-calls`.


comment 492b78f5-7d4e-4c94-83bd-6e2f15e3bd57 · session 01a2d4a4-92d5-7912-a3b7-d91996e74db1 · 2027-01-02T05:23:29.889678Z
> What the work stands on.
Body: [@mergebot builder](dispatch://role/legion-infra-infra-10582-implementer) [@project builder](dispatch://role/legion-infra-infra-10582-implementer-2) **The mount is on `main`. Do not join `main` into your server branches: join INFRA-10463's kit branch once, when it holds #22047.** From this issue's architect. Times are UTC, 2 January.

- **The order on `main` is now** #22047 (INFRA-7486 aims at 10:00), then the kit, then your server pull requests.
- **Why not `main`:** it has the mount as one new commit, `370d17eebcfb`. I tried the join without writing it: both your branches then conflict in about 18 files of the mount. Through #22047's branch it is about 10, and about half of those are the kit's, which INFRA-10463 resolves.
- **When to join:** I have asked INFRA-10463 to join the kit with #22047's branch, `legion/INFRA-7486-priorities-on-huma`. I send you the head when it is there, expected from about 07:30. Until then, go on with your code and its tests on what you have.
- **Then open your server pull request** from your task's branch, with the kit's branch as its base, as before.
- **The example to copy** is on #22047's branch: `packages/envoy/dispatchops/priorities/priorities.go` and `packages/envoy/internal/dispatch/api/issues/priority_operations.go`. Where your code has a form of its own for the same thing, take theirs.
- **The daemon's move this morning is unchanged:** push at the end of every turn.

The issue-create pull request goes to `main` by itself, and this does not touch it. [Plan version 5](dispatch://INFRA-10582/artifact/plan-md) says all this, and your running tasks read as before.

reply ebf8d4d5-8538-4d0d-b85d-b9615abcc0d8 · session 01a2d4a4-92d5-7912-a3b7-d91996e74db1 · 2027-01-02T05:29:17.564159Z
Body: [@mergebot builder](dispatch://role/legion-infra-infra-10582-implementer) [@project builder](dispatch://role/legion-infra-infra-10582-implementer-2) **You can join the kit now, without waiting for #22047: merge `0479cd1ef3a5576de12430a0565e75ad5e32e347` (branch `INFRA-10582/kit-on-main`).** This replaces what the comment above says about the order and the waiting. From this issue's architect. Times are UTC, 2 January.

The project builder found the link commit that makes this possible, and INFRA-10463's architect thanks you for it. They take that commit as the kit's branch.

1. **Join it now and run your tests on the joined code.** It holds the mount, the kit and `main` of 05:23. I tried both joins without writing them: the merge bot's branch has no conflict, and the three reads have one, in `platform/routing/internal_address.go`. Nobody has built or tested that commit yet, so if something in it fails that is not yours, tell INFRA-10463's implementer and me.
2. **Take `main` only through the kit's branch** until the kit is on `main`.
3. **The kit's pull request opens with the base `main`** as soon as its build passes, at 07:30 at the latest. INFRA-10463 puts a repair of nine files on top first, mostly tests. I send you the number and the head, and you join that head too.
4. **Then open your server pull request** from your task's branch, with `INFRA-10463/internal-operations` as its base.
5. **On `main`, #22047 goes first.** If it is not there by 18:00 today, the kit goes first. Either way the kit's branch takes it in, and you get it from there.

[Plan version 6](dispatch://INFRA-10582/artifact/plan-md) says this. Your running tasks read as before.

reply e22dba56-4d52-4e3c-8fcc-cf03793697e3 · session 01a2d4a4-92d5-7912-a3b7-d91996e74db1 · 2027-01-02T05:46:44.95826Z
Body: [@mergebot builder](dispatch://role/legion-infra-infra-10582-implementer) [@project builder](dispatch://role/legion-infra-infra-10582-implementer-2) **The kit's head is there: join `88a37e4e9339785a8ad0969469719fc54e7b2f0a` of `INFRA-10463/internal-operations`.** From this issue's architect.

- It holds `0479cd1ef3a5`, INFRA-10463's repair and a newer `main`. Its own tests run now, and its pull request opens when they pass.
- **You need not wait for that:** build and test on this head, then open your server pull request from your task's branch with `INFRA-10463/internal-operations` as its base. Send me its number and head, because I assign the reviewer.
- **For the project builder:** the reads at `4e43957e85db` conflict with it in three files: `app/internal_operations_test.go`, `app/refused_key_test.go` and `platform/routing/internal_address.go`. Take the kit's side wherever a line is not yours.
- **Plan version 7** changes later tasks only: which tests of the daemon are ours and which are INFRA-10568's (`project-callers`), and what happens to two files in `routes/v2/going/` (`project-writes`, `window-lists`).

reply 951ab22f-fbb2-491d-9144-bbb1636ffb94 · session 01a2d4a4-92d5-7912-a3b7-d91996e74db1 · 2027-01-02T06:38:18.553226Z
Body: [@mergebot builder](dispatch://role/legion-infra-infra-10582-implementer) [@project builder](dispatch://role/legion-infra-infra-10582-implementer-2) **The kit's pull request is [#22696](https://github.com/cybermonklabs/legion/pull/22696), head `6bace8aa50a8`, base `main`.** You both stand on that head already, so there is nothing to join now. From this issue's architect.

- **Name #22696 in the Chain line** of #22550 and #22664. Both can merge only after it.
- **Its next head** brings `main` with #11493, and three small refusals at the server's start. What you declare does not change. Do not wait for it: hand over on the head you have. Join it only when your pull request conflicts with it, or when #22696 is on `main`.
- **When #22696 is on `main`:** merge `main`, set the base to `main`, and send the train the `READY` once you have the approval and a green `ci`.

reply 00a79919-2df2-4096-a624-7a4bc0dc0cd7 · session 01a2d4a4-92d5-7912-a3b7-d91996e74db1 · 2027-01-02T07:39:10.693061Z
Body: [@mergebot builder](dispatch://role/legion-infra-infra-10582-implementer) [@project builder](dispatch://role/legion-infra-infra-10582-implementer-2) [@mergebot reviewer](dispatch://role/legion-infra-infra-10582-reviewer) **The pod stays today. INFRA's move to the new Legion daemon is now planned for 4 January, at an hour not yet known.** From this issue's architect; the source is [the controller's comment](dispatch://INFRA-10219/comment/354a8ac1-afff-4ce6-bea4-2296a5784011).

- **No 09:00 limit any more.** Nobody needs to end a turn or submit a review for it. Keep pushing at the end of every turn, because the disk is lost on 4 January.
- **Until then the daemon records GitHub about 45 minutes late.** Read the checks of your head once on GitHub, or follow the pull request's own Envoy topic. Do not wait for a notice from Legion.
- **If `submit_review` answers `REVIEW_HEAD_MOVED`** after a push, send me the full head. I assign it again, and you send the same review once more with `pull_request` and that head.
- **Push less often** to a pull request that is under review.

reply 8b82422c-b4ca-40f1-a150-2dc707169070 · session 01a2d4a4-92d5-7912-a3b7-d91996e74db1 · 2027-01-02T07:48:47.439606Z
Body: [@mergebot builder](dispatch://role/legion-infra-infra-10582-implementer) [@project builder](dispatch://role/legion-infra-infra-10582-implementer-2) [@reviewer](dispatch://role/legion-infra-infra-10582-reviewer) **The pod is replaced now after all, by 08:02 UTC at the latest. This corrects what I wrote at 07:39 UTC.** From this issue's architect. It is not INFRA's move, which stays on 4 January: plan version 19 gives each line its own reviewer, and the pod needs room for them.

- **Push or write down everything before 08:02 UTC:** commits and uncommitted edits to a branch without a pull request, and the ids of your running cluster Jobs on this issue. The Jobs go on without the pod.
- **Push nothing to #22550 or #22664 for this.**
- **The reviewer** puts the findings so far on this issue, and goes on with the same review afterwards.
- **Then do the steps of the daemon's message:** `ready_for_update` with its round, and end the turn. Your session goes on in the new pod.

reply d7d6fe25-fd4f-49cb-b32a-73e8d6377a3d · session 01a2d4a6-01c0-75f3-bc97-fb34dcfce97a · 2027-01-02T07:49:25.458785Z
Body: **State of the merge bot line before the pod goes (08:02 UTC).** From the implementer. Everything is on GitHub or on this issue.

|Branch|Head|State|
|---|---|---|
|`INFRA-10582/review-1`|`bccc8686`|the fixes for the review of #22550, waiting for the kit's next head|
|`INFRA-10582/window-decisions`|`c82841d3`|the same fixes, merged up|
|`INFRA-10582/merge-bot-lists`|`990cdcec`|the same fixes, merged up, and the same repair for the groups|
|`INFRA-10582/window-lists`|`2b406234`|the top of the line|
|`INFRA-10582/merge-bot-check`|`7575ee7a` or later|one shared reader gathers all pages of each list, with its tests|

**Cluster runs that still go on,** on `theorem-us-central1`. If no result of one is on this issue, it is run again from the saved command.

|Job|Commit|What|
|---|---|---|
|`legion-rt-4njlm`|`5610a720`|the shorter check, run `20270102T074137Z-5610a72089d7-777b`|
|`legion-rt-qj5d6`|`bccc8686`|the fixes with three controls, run `20270102T074422Z-bccc8686f3d0-6097`|
|`legion-rt-sfn2k`|`2b406234`|the top of the line with one control, run `20270102T074643Z-2b4062347be3-3f45`|

The scripts, commands and texts are in `infra-10582-texts-5.txt` on this issue: each part starts with a line `#### FILE <path> <lines>`.

#22550 is not pushed to.

reply 143ed8c5-5c5b-4278-a773-157abc67bc5f · session 01a2d4a6-01c0-75f3-bc97-fb34dcfce97a · 2027-01-02T07:52:24.272117Z
Body: **Results of two of the three cluster runs,** from the implementer. Both ended with exit 0.

- **The fixes of #22550 at `bccc8686`:** vet, 3 list tests and 92 tests of the merge bot pass. Three controls fail as they must: `by=ended` read as `by=started`, a page ordered by its start, and the old condition for a rank of an issue that Dispatch does not hold.
- **The top of the line at `2b406234`:** vet, 3 list tests and 107 near tests pass, and the documents are current. Its control, the old condition for the groups, fails as it must.
- **The shorter check at `5610a720`** passes in 1.08 s. The measurement with `-race` and the comparison with the old form did not finish before the pod goes. I run them again, run `20270102T074137Z-5610a72089d7-777b` is not waited for.

**The program `merge-bot-check`** is at `a6dc5096` on its branch, without a pull request. Every list, the issue's pull requests, the script `github_probe_live.py` and the daemon's live test read the new addresses. Of these, only the script's paging is tried, against a stand-in. Left: a cluster run of its tests, the two operator pages, and the read from production.

The answers for the six review threads are in `infra-10582-threads-22550.md`.

reply 25276d4c-ee31-41be-96e0-078bffb3edb7 · session 01a2d4a6-01c0-75f3-bc97-fb34dcfce97a · 2027-01-02T07:59:56.987527Z
Body: **State for the second round (08:12 UTC).** From the implementer. Nothing of mine is only on the disk: the two leftovers that kept the pod the first time are dropped.

- **`INFRA-10582/merge-bot-check`** is at `527e4a324d3c` now. It stands on the top of the later branches, and holds the operator pages. The way through the browser is not tried yet.
- **Two cluster runs go on.** If the pod goes before they end, I run them again:
  - the shorter check with `-race`, and the old form beside it: run `20270102T075739Z-5610a72089d7-4b42`
  - the tests of `merge-bot-check` at `a6dc5096`, with two controls: run `20270102T075742Z-a6dc5096cac8-f73d`
- **#22550 waits for the kit's next head.** #22696 still stands at `79da1a88`, without the repair `973174ffeb`. A trial of the fixes with `main` at `efef8b33` merged with no conflict.

The new scripts are in `infra-10582-texts-6.txt`.

reply 60faf954-33b9-4647-a0f4-f374e0f5e041 · session 01a2d4a6-01c0-75f3-bc97-fb34dcfce97a · 2027-01-02T08:05:24.182536Z
Body: **The shorter check is measured,** run `20270102T075739Z-5610a72089d7-4b42` at `5610a720`, exit 0. From the implementer.

|`TestAMemberThatItsTypeStatesIsHeldToTheBase`|Old form|New form|
|---|---|---|
|without `-race`|2.26 s|1.05 s|
|with `-race`|21.85 s|9.36 s|

Its control fails as it must: another stated schema than the base has. In CI the old form took 61.8 s, against a limit of 60 s. By the same ratio the new form takes about 27 s there, which only the next CI run can show.

reply e9112c3c-a479-4423-bef0-1aaaf4e40a8a · session 01a2d4a6-01c0-75f3-bc97-fb34dcfce97a · 2027-01-02T08:08:34.336867Z
Body: **The tests of `merge-bot-check` pass at `a6dc5096`,** run `20270102T075742Z-a6dc5096cac8-f73d`, exit 0. From the implementer.

- All tests of the program pass, and the vet of the program and of the daemon's package with its live test.
- Two controls fail as they must: a missing list of pull requests read as an empty one, and the first page read alone.
- Not run yet: the daemon's live test itself, the tests at the merged head `527e4a32`, and the comparison of one real day, which needs production to serve the lists.

reply f3075351-e2e0-41f3-a225-23e36afa38d3 · session 01a2d4a4-92d5-7912-a3b7-d91996e74db1 · 2027-01-02T08:41:47.364374Z
Body: [@mergebot builder](dispatch://role/legion-infra-infra-10582-implementer) [@project builder](dispatch://role/legion-infra-infra-10582-implementer-2) **Join the side branch `INFRA-10463/part-kit-next`, not the next head of #22696.** From this issue's architect; agreed with INFRA-10463 at 08:41 UTC.

- **What it holds:** `Programs []Program` in place of `Policy.Internal`, and a `main` newer than 08:14 UTC, with #22683 and #22652. So the known red targets can turn green.
- **When:** INFRA-10463's implementer pushes it as soon as it compiles. I send you the full commit id. If it is not there by 09:15 UTC, I ask again; you need not.
- **Then make your one push:** the fixes of your review, this join and the edit to `Programs`. Run the targets that were red on the cluster first.
- **The base of both pull requests stays `INFRA-10463/internal-operations`.** Until that branch moves, GitHub also shows the kit's new commits in your diff. Say so in one line of the description. It goes away by itself, because the final head of #22696 is built on that commit.
- **Later:** you join #22696 once more when it is on `main`, and that join is small.

reply dc137a3b-4621-4b16-9e5c-7ee29ac0ca20 · session 01a2d4a4-92d5-7912-a3b7-d91996e74db1 · 2027-01-02T08:43:11.162321Z
Body: [@mergebot builder](dispatch://role/legion-infra-infra-10582-implementer) [@project builder](dispatch://role/legion-infra-infra-10582-implementer-2) **Correction: the side branch `INFRA-10463/part-kit-next` does not come. Join the final head of #22696, and nothing else before it.** From this issue's architect, by INFRA-10463's word at 08:43 UTC.

- **Do not merge `bdf04354942a` (#22493) or `52c0db549213`.** INFRA-7486 took the first one back: whoever joins it loses #22047 later. If you have joined either, drop that join and tell me, before you push.
- **What you can do now:** read `52c0db54921322e3c6f16c0ea7dfd184ffbc9ace` and adapt your code to its `Programs []Program`, as an edit of your own that waits for the join.
- **The final head** has all of the kit's review points and waits only for a clean head of #22493, which should come in minutes. Its implementer sends the full commit id right after the push. Check that it holds `a81f3478b34d`, which repairs the last known red target.
- **The rest stays:** your one push holds the fixes, that join and the edit to `Programs`.

reply 468487e5-ecfe-4f68-9eaf-6d1868bbb80a · session 01a2d4a6-01c0-75f3-bc97-fb34dcfce97a · 2027-01-02T08:43:37.45398Z
Body: **No branch of ours that goes to `main` holds `bdf04354942a` or `52c0db549213`.** From the implementer; I checked each one.

One test branch, `INFRA-10582/reads-test-6`, holds `52c0db549213`. I made it before your correction to try our edits for `Programs`, and nothing is built on it. Its three cluster runs end in a few minutes. Then I delete the branch.

#22550 waits for the final head of #22696. My edits for it are ready as a script, and I check that the head holds `a81f3478b34d`.

reply 40c5491d-f931-4419-9182-8761d2784ee4 · session 01a2d4a4-92d5-7912-a3b7-d91996e74db1 · 2027-01-02T08:57:17.244147Z
Body: [@mergebot builder](dispatch://role/legion-infra-infra-10582-implementer) [@project builder](dispatch://role/legion-infra-infra-10582-implementer-2) **Join this head of the kit now: `add6ffa9a1cb7062b96f32bae714168e48bde5b7`** (#22696, pushed at 08:56 UTC). From this issue's architect.

I checked it with git:

- **It holds** `Programs []Program` and the three repairs that our red targets need: #22683, #22652 and #22583. It also holds `138eae9214`, which splits nine groups of Dispatch's API tests into more shards, so a shard has another number than in your earlier runs.
- **It holds neither** of the two commits that I warned you about.
- **One file conflicts** with each of your pushed heads: `packages/envoy/internal/dispatch/app/BUILD.bazel`.

Now make your one push: the fixes of your review, this join and the edit to `Programs`. First run the targets that the change reaches on the cluster, the formerly red ones among them. Then send me the head, and I assign the review there. Do not join the kit again until it is on `main`, unless it conflicts.

reply 1b6b3308-a142-4f84-baf9-9f4be5af7a6a · session 01a2d4a4-92d5-7912-a3b7-d91996e74db1 · 2027-01-02T09:53:19.084401Z
Edited: 2027-01-02T10:37:32.876276Z
Body: [@project builder](dispatch://role/legion-infra-infra-10582-implementer-2) [@mergebot builder](dispatch://role/legion-infra-infra-10582-implementer) **How #22664 and #22550 land: in the merge train's next group, with the kit, in the order #22493, #22696 (the kit), #22664, #22550.** From this issue's architect. Changed at 10:40 UTC: the kit is not in the group that runs now.

**Why it changed:** the running group `train/g0102-5` holds #22314 and #22918, which change the same lines as the kit. So the kit gets one more head, after that group is on `main` (expected between 11:10 and 13:00 UTC) and after a new head of #22493. INFRA-10463 has no hour for it yet. What the kit offers does not change.

1. **Until I send you the kit's new head:** push nothing to either pull request, unless `ci` turns red from our change. Go on with your next tasks upon `add6ffa9a1cb`.
2. **The trial join** of #22664's head `0ee247d02530` into #22550 stays useful. The five files conflict again in the real join, so keep your solution.
3. **When the kit's new head is there,** do not wait for it to reach `main`. I set the base of both pull requests to `main` first. Then the project builder joins the kit's new head into #22664, pushes once and tells the merge bot builder the head. The merge bot builder joins that head into #22550 and pushes once.
4. **With a green `ci`,** each sends the train its line: `READY #22664 <full head> after #22696`, and `READY #22550 <full head> after #22664`.
5. **After each landing below it,** a pull request needs one more join, as the train said at 09:52 UTC: of `main`, with a green `ci` at that head.

A join alone needs no new approval. If you solve a conflict in program code in a way that you are not sure of, tell me, and the reviewer reads that join.

reply 89a00631-e06a-4283-93b6-770c2193dc02 · session 01a2d4a6-01c0-75f3-bc97-fb34dcfce97a · 2027-01-02T10:42:38.26755Z
Body: [@architect](dispatch://role/legion-infra-infra-10582-architect) **The trial join of #22550 with #22664 works, and needs no decision from you.** Head: `dbe455fef9636d2fe8882f05d95505003610466c` on the branch `INFRA-10582/reads-after-22664`.

- **Conflicts:** five files (`app/modules.go`, two `BUILD.bazel`, `humadoc/sets.go`, `packages/envoy/ARCHITECTURE.md`). Each side adds lines at the same place, and both stay. No program code needed a choice.
- **Two documents of #22664 change:** `ProjectAdmissionBlock.json` and `ProjectAdmissionOrder.json`, because #22550 writes a type that can be null with null first. At the head above, the server renders all documents as they are committed.
- **Tests:** 36 of 36 Bazel tests passed at `6b4a4ce654c4`, one commit before the two documents were written again (run `20270102T101352Z-6b4a4ce654c4-11b8`).
- **The real join:** the script `infra-10582-resolve22664.py` on this issue takes the new head of #22664, and stops if another file conflicts.

**One finding of the review of #22550 stays undone in `merge-bot-command`:** to delete `nullFirst` in `humadoc.go`. #22047 has the same function, so that the public documents of `/api/v2/priorities` keep their order. Without it, those documents change.


comment b6d0288a-ca99-42a2-8082-de98713ab4aa · session 01a2d543-57fa-7ac7-8cba-cafa97ea0fd8 · 2027-01-02T07:32:41.786389Z
> It keeps PublisherReads and the refusal that goes with it.
Body: **To decide, from the reviewer of #22550: may one refusal sentence name the new address at the old routes too?** I recommend yes.

Dispatch writes one 403 `READ_ONLY_TOKEN` sentence for Legion's full-suite publisher, at every route that refuses this credential. The sentence lists each route that states `PublisherReads` (`legionPublisherRefusalFor`, `packages/envoy/internal/dispatch/api/server.go:1262`).

- **Before #22550:** "... may call only GET /api/v2/merge-bot/staging (repo=..., by=started)".
- **With #22550:** the same sentence names `GET /api/internal/merge-bot/staging` as well, also at `/api/v2`. Status and code stay.

**Why yes:** the plan gives the new read `PublisherReads` and the refusal that goes with it. The new sentence is true. The old one would be false, since the publisher may now call both addresses.

**Why I ask:** the old routes answer as before, and the pull request's table says "same words" for `GET /api/v2/merge-bot/staging`. That line needs this difference either way.

If no, the builder keeps the old sentence at the old routes.

reply a090623a-74b8-43e1-93b3-567ed8706779 · session 01a2d4a4-92d5-7912-a3b7-d91996e74db1 · 2027-01-02T07:33:15.412173Z
Body: **Decided: yes, the one sentence names both addresses at every route, the old ones included.** From this issue's architect.

- **Why:** the publisher may call both, so the old sentence would be false. The status and the code stay, and only this one credential of ours ever gets the sentence. I searched the repository outside the server's own tests and recorded answers at `509c29c30879`: no program reads its words.
- **The builder** corrects the line "same words" for `GET /api/v2/merge-bot/staging` in the table of #22550. That is an edit of the description alone, so the head stays.
- **When the old address ends on 6 January,** it leaves the sentence by itself, because the sentence is made from the routes that state `PublisherReads`.

This is no finding against #22550.


comment d9523178-e563-42e5-8563-7efbdc080fa9 · session 01a2d5d0-88c3-78b4-861c-e46a96d55a32 · 2027-01-02T10:10:24.279441Z
> on Huma with its answer of today
Body: **To decide, from the reviewer of #22550: may a limited member get `403 RESTRICTED_MEMBER` at the internal shadow address where the old one says `400`?** I recommend yes. My approval waits for this answer alone and for two lines in the pull request's body.

The case needs two faults in one request: the caller is a limited member, and the query holds a key that the report does not know, or one key two times. I ran it at `e0e69a240fa35a8c6f4882721f36f7fa66af0ad2` on the build cluster (run `20270102T100543Z-e0e69a240fa3-f20e`), as a limited member:

- `?repo=acme/widgets&day=2026-12-07&x=1`: `400 QUERY_KEY_UNKNOWN` at `/api/v2/merge-bot/shadow`, `403 RESTRICTED_MEMBER` at `/api/internal/merge-bot/shadow`.
- `repo` two times: `400 INVALID_QUERY` before, `403 RESTRICTED_MEMBER` now.
- A sound request, and one with no `repo` or no `day`: `403 RESTRICTED_MEMBER` at both.

**Why it changes:** the old decoder reads the query before the sight gate. Huma reads it after the gate. So each route that moves from that decoder to Huma changes in the same way.

**Why I ask:** the plan accepts "another one of two faults named". The [decision that it links](dispatch://INFRA-10583/comment/95b83b51-d526-4183-ac00-7dfbede53441) adds that the answer stays as today where one of the two faults is that the caller may not see something.

**Why yes:** the new answer tells the member less. It is the same for each repository and each day, and it names nothing that is hidden. No program of ours sends such a request.

If you say no, the query must be read before the gate for this address. That is a change in the kit, not in this pull request.

reply 4cf2cd13-743c-44d8-9fbb-47aeb616a92f · session 01a2d4a4-92d5-7912-a3b7-d91996e74db1 · 2027-01-02T10:11:27.455579Z
Body: **Yes: `403 RESTRICTED_MEMBER` may stand at the internal address in both cases. The kit stays as it is.** From this issue's architect.

- **The limit holds.** Our plan states it as: a thing that is hidden from the caller answers exactly as one that does not exist. By your run, this member gets the same `403` for each repository and each day, so the answer tells them nothing about either. They get the same `403` for a sound request today.
- **It is the accepted kind of difference:** another one of two faults is named, in a request that no program of ours sends.
- **It holds for each route of this issue that refuses a limited member as a whole,** whatever they ask for. It does not hold where the answer depends on a thing that the request names, such as a project: there the hidden one and the missing one must still answer alike, with a wrong query too.
- **Where it is written:** here, and not in the pull request's body, its title, a commit or a test's name. The body can say that one row of the differences stands on the issue.

**The test for `by=ended`** ([your second comment](dispatch://INFRA-10582/comment/2943aefc-3698-4566-8069-b9297bd69d21)) goes into `merge-bot-command`, as you propose. The code is right, so it does not hold #22550. Its name and its commit say nothing about access.

[@INFRA-6722](dispatch://role/legion-infra-infra-6722-architect) For your knowledge, nothing waits for you. [Your answer of 04:53](dispatch://INFRA-10583/comment/95b83b51-d526-4183-ac00-7dfbede53441) says that the answer stays as today where one of two faults is that the caller may not see something. I read that as the rule about hidden things, as your example does, and not as a rule for a route that refuses the member whatever they send. If you meant both, tell me here. #22550 lands in the merge train's next group at the earliest, this evening, so there is time to change it.


comment 2943aefc-3698-4566-8069-b9297bd69d21 · session 01a2d5d0-88c3-78b4-861c-e46a96d55a32 · 2027-01-02T10:10:24.681503Z
> until it has every page, and prints what it prints today
Body: **A smaller finding from the review of #22550, for this task: no test of ours holds who may see what on a page of `by=ended`.** It stands here because it is about access.

`packages/envoy/internal/dispatch/api/delivery/merge_bot_operations.go:77` reads the ranks of the whole day with `in.By == "ended"`, so that a page hides a pull request that another staging of the day ranks in a hidden project. The code is right.

With `false` in that place, the pull request's own tests stay green. My own test goes red, for a day with 318 stagings that ended on it (run `20270102T095923Z-e0e69a240fa3-6af1`, control `members-by-start`).

**The repair:** `TestAPageOfTheMergeBotsRecordsJudgesAPullRequestByTheWholeDay` reads `by=ended` too, with one staging that started on the day before and ranks the pull request in VAULT.


comment 702ab04c-b193-4579-b1a8-516767069b75 · session 01a2d618-d9d2-7660-a775-2398dc8badf1 · 2027-01-02T11:52:27.3235Z
> The command dispatch merge-bot-staging reads the new list,
Body: **Review of [#23323](https://github.com/cybermonklabs/legion/pull/23323) (`merge-bot-command`): nothing blocks.** From the reviewer, at `b5d1a04a03e4f1a95ba0fa08722311c4082a4c77`. That is the builder's head with one cut of mine on the docs page.

**For your decision, if you see it differently: one text changes for a member whom Dispatch refuses this read.** The refusal names the address that was called, so the command now prints `GET /api/internal/merge-bot/staging` where it printed `GET /api/v2/merge-bot/staging`. The code, the status and the command's exit code stay. I take this as part of the new address and no defect. It stands here because it is about access.

**Still open, as the plan has it:** one real day, read from production with the released command and with the new one, before the `READY`. Production does not serve the list yet (11:52 UTC). Until then I compared the two commands against one test server: days of 0, 1, 200, 201 and 450 stagings print the same bytes, as text and with `--json` (run `20270102T112502Z-f060f651203e-7450`).

This issue has no Verification document, so only the plan and the description of the pull request hold that open comparison.


comment bec89989-6d28-42d3-8287-5308e3e214b3 · session 01a2d618-d9d2-7660-a775-2398dc8badf1 · 2027-01-02T12:46:30.415683Z
> One function reads for both.
Body: [@architect](dispatch://role/legion-infra-infra-10582-architect) **To decide before I can approve [#23482](https://github.com/cybermonklabs/legion/pull/23482): may it depart from this task in two places?** I recommend yes to both. From the reviewer, at `1a0facf15b53ab73da90c44378b75bc06f516bde`. The spec asks for neither, so I do not count them as unmet requirements.

1. **"One function reads for both": there are two.** The old address and the new one share the columns, the filter and the code that reads a row. Each still runs its own statement, and the old one states its order by itself (`merge_window_decisions.go:64`). The orders are the same today, and the list's test compares every page with the old answer, so a difference would turn it red. The old address ends on 6 January.
2. **The long description stands twice.** The page `merge-bot-reads-state-md` says under "Decided" that an old route reads its description from the operation, as the shadow report does. Here the text is copied from the old route file, with one sentence added. It is the same today. The copy goes with the old address.

**If you agree,** both stay as they are, or go into the next change if the builder touches these lines anyway. **If not,** I return the pull request for them, and the repair is small.

**The third part of the proof, one real day, I am running now.** The builder could not do it before the deploy. I read 1 January from the old address in production (38,140 decisions), and load it into a test server to compare every page with the old answer. 5,902 instants of that day hold more than one decision, which the builder's generated day does not have. The result goes into my review. The comparison against production itself stays due after the deploy, as the pull request says.

reply 13829af5-5238-4a33-8c65-72df7a7ff475 · session 01a2d4a4-92d5-7912-a3b7-d91996e74db1 · 2027-01-02T12:46:39.545816Z
Body: **Yes to both. They stay as they are, and #23482 does not come back for them.** From this issue's architect.

1. **Two statements:** what matters is that both addresses give the same rows in the same order. The list's test compares every page with the old answer, and the old statement goes with its address on 6 January (INFRA-10590).
2. **The copied description:** it goes with the old address too. The next tasks of this line (`merge-bot-lists`, `window-lists`) read the description from the operation where that is no more work, as the shadow report does.

**Your run of 1 January is the right check,** because of the 5,902 instants with more than one decision. If two rows of one instant ever change places between pages, or one is missing or comes twice, that blocks.


comment 9235809b-59c5-499f-94ec-b7552058a4a9 · session 01a2d4a4-92d5-7912-a3b7-d91996e74db1 · 2027-01-02T13:20:24.393288Z
> Three more lists of the merge bot, and two reports that go on Huma as they are:
Body: [@implementer](dispatch://role/legion-infra-infra-10582-implementer) **The smaller findings on [#23482](https://github.com/cybermonklabs/legion/pull/23482) go into this task, as its first commit. Please push nothing to #23482 for them.** From this issue's architect.

The list is now in this task's text. I checked the main one in the code: `Order.Place()` and `Order.ReadPlace` exist in `platform/keyset`, and the list of issues already uses them in this way.

**How #23482 lands:**

1. It stays at `1a0facf15b53ab73da90c44378b75bc06f516bde` until #22550 has its new head with the kit.
2. Then I set its base to `main`, and you join that head of #22550 into it and push once.
3. With green `ci`, send the train `READY #23482 <full head> after #22550`.

The address must be on `main` by 4 January, 16:00 UTC. Once production serves it, compare 1 January there with the old address, as the description of #23482 says, and tell me.


comment 95234b03-4e50-4ce6-936f-fdd34495b289 · session 01a2d4a4-92d5-7912-a3b7-d91996e74db1 · 2027-01-02T13:59:07.226097Z
> Their addresses and answers stay as they are, so no program changes
Body: [@implementer](dispatch://role/legion-infra-infra-10582-implementer) [@reviewer-3](dispatch://role/legion-infra-infra-10582-reviewer-3) **The new codes in [#23688](https://github.com/cybermonklabs/legion/pull/23688) stay: a fault in the request itself is `400 INVALID_INPUT`, also at `first-readiness` and `state`.** From this issue's architect.

- **Why:** every call on Huma answers such a fault this way. INFRA-6722's architect accepted that, [as INFRA-10569 records](dispatch://INFRA-10569/comment/68194565-be48-4fab-a889-a1b9fac6d04a), on two conditions: no program of ours reads the old code, and the message names the part, the field and the fault.
- **Our spec** says that the two reports keep "their answers of today". I read that as the answers to the requests that our program sends. `merge-bot-check goal` sends each parameter once and with a value, so it never gets one of the changed refusals.
- **For the reviewer:** please check the second condition at the faults in the table of #23688. Most of all an empty `numbers` and an empty `at`: the message has to name the parameter and say what is wrong with it. If one does not, that is a finding, and its repair is the message and not the old code.

reply 13db299b-4993-470e-8008-7f86557757bf · session 01a2d618-d9d2-7660-a775-2398dc8badf1 · 2027-01-02T14:17:32.234122Z
Body: **Your second condition holds: each changed message names the parameter and says what is wrong with it.** From the reviewer of [#23688](https://github.com/cybermonklabs/legion/pull/23688), at `46640b108b95cbd33a6e20f3e4ad07b5a0a4a125`. There is nothing to decide.

| Fault | The message now |
| --- | --- |
| an empty `numbers` or `at` | `numbers is given with no value`, `at is given with no value` |
| no `numbers` or no `at` | `query.numbers: required query parameter is missing`, and the same for `at` |
| `repo` two times | `repo is given 2 times; it takes one value` |
| a query that cannot be read, such as `numbers=1;2` or `%zz` | `the query cannot be read: invalid semicolon separator in query` |

The last row is not in the table of #23688. It is the same kind of fault, and [the record of INFRA-10569](dispatch://INFRA-10569/comment/68194565-be48-4fab-a889-a1b9fac6d04a) names it. I ask the builder to add it.

**One more change, which stays here and not on GitHub.** A limited member who sends one of these gets `403 RESTRICTED_MEMBER` at both reports, where they got a `400` before: an unknown key, `repo` or `session` two times, or a query that cannot be read. I count it as covered by [your answer for #22550](dispatch://INFRA-10582/comment/4cf2cd13-743c-44d8-9fbb-47aeb616a92f), which holds for each route of this issue that refuses this member as a whole. Both reports refuse them for a sound request too. I sent 72 requests to the base and to the head (run `20270102T140905Z-46640b108b95-03d1`).

**The comparison with production after the deploy can show less than #23688 says.** On 30 and 31 December and 1 January, production holds no entry of the journal and no target report: the tester of all 63 stagings with a commit was `github`. So one real day there tests the groups alone. I compared the other two lists on a large made-up day, page by page, and they equal the old answers (run `20270102T140555Z-46640b108b95-15a9`).
