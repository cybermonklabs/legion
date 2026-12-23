#!/usr/bin/env bash
# main-bypass-check is the decision half of the bypass check
# (.github/workflows/main-bypass-check.yaml) and performs none of it: given the head of a push to
# main, the ci.yaml merge-group runs at that head and its ci-ok check runs, the tree the head names
# and the ci.yaml dispatch runs of that tree with their own ci-ok check runs, the pull requests
# GitHub associates with the head with the merge-bot check runs at their own heads, and the run the
# head's Train-Run trailer names with its head's history, it says whether the head reached main
# untested. The workflow's step starts ci.yaml on that line; this script makes no GitHub call and
# reads every fact from its environment. It runs git only to parse the head's message for its
# trailers, and ci-route.sh beside it only to route the accounts that started a dispatch's
# attempts and to name the test jobs, so a test drives it from fixtures with no network.
#
# What there is to catch: the merge queue tests every change on the tree it lands as, and the
# merge bot tests a staging ref of main and its whole batch before it lands any of it, so ci.yaml
# runs on no push to main. A commit that reached main another way — an admin merge, a direct push,
# a ruleset bypass — was tested by nothing at its push. This decision is what finds one, and the
# run the workflow then starts is what tests it.
#
# Why the push's head alone answers for the whole push: a passing run of the tree the head names
# tested main as the push leaves it, every commit under the head included. The queue lands a group
# by pushing that group's head onto main, so a push that came from the queue has a head the queue
# tested. The merge train lands a group outside the queue. It builds the group on a branch under
# force-march/, one merge per pull request, each on the first parent of the next, over the commit
# it passes as the run's migration-base: main's tip, or the head of the group before it. It tests
# that head with a workflow_dispatch of ci.yaml, and once the run passes it squash-merges the
# group's pull requests onto main one by one, a push each, so the landing's commits on main name
# the trees of the group's merges, in order. The merge bot lands outside the queue as well. It
# tests a staging ref holding main and every pull request of its batch, then lands them one at a
# time: it checks that main is the staging's base plus the batch's squash commits so far, posts
# the check run merge-bot as GitHub App 5341240 on the pull request's head, and squash-merges it
# with that head pinned, a push each. After the cutover, main's ruleset refuses a merge whose head
# carries no merge-bot from that App. A native stack lands by one merge-async call: GitHub
# squash-merges every layer, one commit each in stack order, or none, and refuses the call unless
# every layer's head carries the App's merge-bot, which the bot posts only once the staging of main
# and every layer passed. So a push of the bot's has the squash commit of a pull request whose head
# carries that check as its head, a stack's layers in one push included, where each commit under
# the top layer's is a layer that carried the check too. As in a train's landing, the commits
# before a batch's last name trees no run tested alone, and its last names the tree the staging
# passed. A train or a staging can also land its members by an admin squash-merge each, a push
# each, outside both of those routes. Each such squash commit's message then ends with two
# trailers: `Train-Run: <run id>`, the run of ci.yaml that tested the train or the staging, and
# `Train-Member: #<pull request> <member head sha>`, the member it lands, whose head that run
# merged and tested with every member under it. As in a train's landing, such a commit names a
# tree no run tested alone. A push carrying anything no run passed therefore arrives with a head
# that is the head of no passing merge-group run, ends no passing group's landing, is no landing
# of the merge bot and is no squash of a member a passing run merged, which is what this reads.
#
# When the head counts as tested, any of:
#   A. both of:
#      1. it is the head of a ci.yaml merge-group run, and
#      2. it carries a ci-ok check run that concluded success;
#   B. it ends the landing of a merge-train group whose run passed: a ci.yaml run whose head names
#      the push's head's tree, and which
#      3. was made by workflow_dispatch,
#      4. on a branch under force-march/, every attempt of it started by an account for which
#         ci-route.sh routes it as the train, and, when it has more than one attempt, every test
#         job of its latest attempt concluded success,
#      5. concluded success,
#      6. has a check run named ci-ok (dispatch) in its own check suite that concluded success,
#      7. was dispatched without a named job, with two-builds-previous empty and
#         formal-models-deep false or absent,
#      8. names a migration-base that its head's first-parent history holds K >= 1 commits
#         below the head, those K commits being the group's merges,
#      9. and main's last K commits, the push's head first, name the trees of those K merges in
#         order, and the commit under them names the migration-base's tree,
#      10. and this push moved main forward from the commit under them or from one of them below
#          the push's head.
#   C. it is the squash commit of a pull request the merge bot landed: a pull request GitHub
#      associates with the head, which
#      11. is merged, at the head,
#      12. whose head's latest check run named merge-bot from GitHub App 5341240 concluded
#          success,
#      13. and this push moved main forward to the head: the commit main pointed at before it is
#          in the head's first-parent history, below the head.
#   D. it is the squash commit of a member of a train or a staging whose run passed, as the head's
#      message names them, which
#      14. carries exactly one Train-Run trailer and exactly one Train-Member trailer, as
#          `git interpret-trailers --parse --no-divider` reads the message and with their keys in
#          any letter case, written `Train-Run: <run id>` and
#          `Train-Member: #<pull request> <member head sha>` (the sha whole, 40 lower-case hex
#          digits),
#      15. whose Train-Member names a pull request GitHub associates with the head, merged at
#          the head from that member head, or from a pin over it: a commit whose first parent is
#          that member head,
#      and whose Train-Run names a run that
#      16. exists,
#      17. is a run of .github/workflows/ci.yaml on its group route: a workflow_dispatch of a
#          branch under force-march/ whose attempts meet part 4 and whose inputs meet part 7, the
#          train, or a push of a branch under automation/merge-bot/, the merge bot's staging,
#      18. concluded success,
#      19. has a check run in its own check suite, named ci-ok (dispatch) for a dispatch and
#          ci-ok for a push, that concluded success,
#      20. and merged the member: the member head is a parent, other than the first, of a merge
#          commit reachable from the run head and not reachable from the first common
#          commit in the run head's and landing's first-parent histories,
#      21. and this push moved main forward to the head, as in part 13.
# Neither 1 nor 2 alone is enough: a merge-group run that failed or was cancelled leaves no
# passing ci-ok, and a passing ci-ok on a commit that is the head of no merge-group run came from
# somewhere else. Each part of B is there for a run that would otherwise count:
#   * 3 and 4: a train dispatch requests the group population. A pull_request run selects by graph
#     reach, and its branch can have any name. The bypass check's own run is on main, and a
#     release's two-build run is at its tag. Every attempt's account, because a re-run evaluates
#     the `if:` of each job it runs with the account that started it, and keeps the result of each
#     job it does not run: on a force-march/ dispatch each test job's `if:` and ci-ok's read that
#     account, so an attempt another account started skips the test jobs it re-runs, ci-ok's
#     judge passes a test job that its own `if:` skipped, and a later attempt the train started
#     runs ci-ok again over that skip. A cancelled attempt can leave a test job skipped too: a job
#     that had not started is skipped once the cancel makes its `!cancelled()` false, and a later
#     attempt that re-runs one leg runs ci-ok again over it. ci-ok judges the jobs of its own
#     attempt alone only in a run of one attempt, so a run of more than one is held to the test
#     jobs of its latest attempt, which lists each job a partial re-run did not run with the result
#     it kept, and each must have succeeded. ci-route.sh routes each account and names the test
#     jobs, the classes a dispatch may name, so its TRAIN_ACTORS and its WORK_JOBS are the one
#     lists; the workflow reads each attempt's account from GitHub's run attempts.
#   * 5: a run that failed, was cancelled or has not finished has no success conclusion.
#   * 6: a run's conclusion counts a skipped job as passed, and ci-ok is the job that judges every
#     other job against what the run selected. Read from the run's own check suite, a ci-ok
#     another run posted at the same commit answers nothing here; any attempt's passing ci-ok is
#     enough, as for rule 2, once 5 holds of the run's last attempt.
#   * 7: job and two-builds-previous can select less than the group population. Older runs could
#     also select formal-models-deep alone, so that input remains checked. The targets job keeps
#     the dispatch inputs in its event-fields artifact, which is where the workflow reads them.
#   * 8 to 10: the group run compared migrations, the move registry and the clone baseline with
#     its migration-base, not with this push's `before`. These parts make that base the content
#     main held before the landing began, and the landing all main gained since. A push that
#     puts an older tested tree back on main after later commits landed, by a force-push to an
#     earlier landing's commit or by a commit that restores its tree, is refused, and the run it
#     gets compares with what it removed.
# Each part of C is there for a pull request that would otherwise count:
#   * 11: GitHub associates a commit with pull requests it did not merge at that commit, such as
#     an open one whose head holds the commit.
#   * 12: merge-bot is the check main's ruleset requires from App 5341240 after the cutover, and
#     the App posts it on a head only once the staging of main and its batch passed and main is
#     still what that staging was built on. Any workflow job named merge-bot posts a check run of
#     that name too, from GitHub Actions, and answers nothing here. A later run from the App is its
#     later verdict on the head, so a success it answered with a failure, as a revoked check reads,
#     does not count.
#   * 13: a force-push of main back to an earlier landing of the bot's has a head the bot landed,
#     and takes off main what landed after it; the run it gets compares with the commit it moved
#     main from, and so with what it removed. A stack's layers in one push move main from under
#     the lowest layer, which the head's history holds.
# C trusts a merge-bot success from App 5341240 as main's ruleset does after the cutover. It reads
# neither who merged the pull request, nor whether main moved after the App posted the check, nor
# the pull request's base. So these read as tested, though no run tested what they put on main:
#   * a merge into main after the App posted, once main moved: a person's, a second pull
#     request's at the same head (a check run belongs to the commit), or the bot's own when main
#     moved between its post and its merge. GitHub merges on a success posted before main moved,
#     and nothing here refuses it;
#   * a fast-forward push to main, which needs a ruleset bypass, whose head is the squash commit of
#     a pull request merged into another branch and whose head carries the App's success. No base
#     is read because a native stack's top layer keeps the layer under it as its base after the
#     stack merged into main. A bypass pusher can already pass over this whole workflow with a
#     skip marker, so this gives them nothing new;
#   * a check run any holder of an App 5341240 installation token with checks: write posts. The
#     App's published permissions include checks: write, so the boundary is Cipher, the secrets
#     broker, handing that permission to the merge bot alone.
# Each part of D is there for a head that would otherwise count:
#   * 14: two Train-Run or two Train-Member trailers name two answers, and a trailer of another
#     shape names no run or no member, so the decision takes neither. A key in another letter
#     case counts toward the two, so a second claim cannot hide behind it. `--no-divider`, because
#     git otherwise reads a body line that starts with `---` as the start of a patch, and the
#     trailers under it as none.
#   * 15: a trailer can name a member the squash did not land: another member of the same run,
#     or the head the run tested when the pull request's head moved after the run and the squash
#     took the later one. GitHub's own merge record, the pull requests it associates with the
#     head and the head each one was merged from, which the decision reads for rule C already,
#     ties the squash to the member head the run merged. The merge bot's lander merges most
#     members from a pin it makes at landing time, a commit whose parents are the member head and
#     then main's tip, so GitHub's merge record names the pin; its first parent is still the
#     member head, and a pin with the member head as another parent is no member's. Part 20 then
#     holds the run to having merged the member head itself.
#   * 16: a run id GitHub answers 404 for names no run that passed.
#   * 17: a run of another workflow can be on a branch of either name, and a ci.yaml run there
#     off its group route selects less than every required test: ci-route.sh routes a dispatch of
#     a force-march/ branch by any other actor only when it names one job, and a dispatch of an
#     automation/merge-bot/ branch only with a job or two-builds-previous. ci.yaml runs on a push
#     of automation/merge-bot/ branches alone, so a push run on force-march/ is no ci.yaml run.
#     ci-route.sh routes the run's triggering actor and each attempt's account here, so its
#     TRAIN_ACTORS is the one list. GitHub reports a run's triggering actor as its last
#     attempt's, so a train actor's re-run of another account's dispatch that names one job reads
#     in the run's fields as the train's dispatch, and ci-ok, which did not run on the first
#     attempt, runs on the re-run and passes on that job alone; and an attempt another account
#     started, or a cancelled one, can leave a test job skipped, as for part 4. So a dispatch is
#     held to its attempts as part 4 holds them, and to its inputs as part 7 holds them: every
#     attempt keeps the inputs of the first, and a run whose inputs cannot be read does not
#     count.
#   * 18: as part 5. The conclusion is the run's last attempt's, whichever attempt that is.
#   * 19: as part 6. ci.yaml runs ci-ok on a dispatch only for main and, on a
#     refs/heads/force-march/ branch, in an attempt a train actor started, so it also refuses
#     what part 17 cannot tell from the run's fields: a dispatch at a tag whose name starts
#     force-march/, which GitHub reports with the bare tag name as its branch. It refuses no
#     re-run, since ci-ok runs again in any attempt a train actor starts; part 17 reads every
#     attempt for that.
#   * 20: a train can merge its members along a first-parent chain, in one octopus merge, or
#     on the other side of a bridge whose first parent names main.
#     In each case a merge above the common base must have the member as a non-first parent.
#     A train built on the preceding group holds that group's merges too, which its run tested.
#     Below main's commit, a merge's other parents are
#     work main already holds, which this run did not merge. A run head GitHub no longer serves,
#     or a run head history that holds no commit of the push's head's history, bounds nothing and
#     does not count. The workflow reads both histories as deep as it takes them to meet, from
#     100 commits and doubling, so the read can find both the base and the claimed member;
#     at TRAIN_HISTORY_LIMIT commits (3,200) it stops.
#   * 21: as part 13: a force-push of main back to an earlier member's squash has a head whose
#     trailers still name the run, and takes off main what landed after it.
# D trusts the trailers as far as GitHub's merge record and the run's own history bear them out:
# the squash is the pull request's merge from the member head, and the run merged that head. It
# does not read the squash commit's tree, so a squash that lands over commits the run never held
# reads as tested, as a landing's earlier commits do under B. Trailers reach main only past the
# queue, by a ruleset bypass, which can already pass over this whole workflow with a skip marker,
# so they give such a pusher nothing new.
# The bypass check's own dispatched run never counts: its commit is the head of no merge-group run
# and its branch is main. That is deliberate, and it starts no second dispatch, because this check
# runs on a push alone and the run it dispatches pushes nothing.
#
# A head whose own message carries a skip marker is passed over, whatever its checks. GitHub
# reads those markers on the push's head too, and starts no workflow at all for such a push, this
# one included, so a marked head rarely reaches this decision; the rule is kept here because the
# only thing it can do wrong is start the most expensive run in this repository for a commit that
# asked for no CI at all. The markers are GitHub's own set, from its "Skipping workflow runs"
# page: `[skip ci]`, `[ci skip]`,
# `[no ci]`, `[skip actions]` and `[actions skip]` anywhere in the message, and the trailer
# `skip-checks:true` or `skip-checks: true` at the end of it. The page's rule for that trailer,
# in its words: "The trailers section should be included at the end of your commit message and be
# preceded by two empty lines. If you already have other trailers in your commit message,
# `skip-checks` should be last." The rule this script implements, in its own: the words count
# when they are the message's last non-empty line and that line ends the message's last block of
# non-empty lines, where every line of the block is a trailer — `token: value`, the token made of
# letters, digits and hyphens, or a folded continuation, which begins with a space or a tab and
# is never the block's own first line, since the line such a first line would continue is above
# the empty line and no part of the block — and an empty line comes before the block, which is
# therefore never the subject's own line. So the
# trailers a commit already carries (`Co-authored-by:`, `Omp-Session:`, `Signed-off-by:`) may
# stand above `skip-checks`, as the page says they may, and that commit is still passed over: one
# empty line before the block is enough, because git's own cleanup, which the same page names,
# folds the two a person writes into one before the message reaches GitHub.
# The words anywhere else — quoted in a body, written into the subject, followed by another
# paragraph, or in a last block that also holds a line of prose — are no trailer here: GitHub
# started every workflow for such a commit, so it reached main past the queue like any other
# commit and is read here. The prose case is the one shape where this rule is narrower than
# git's own parsing, which reads a last block of prose and trailers as trailers when one of them
# is git-generated (measured with `git interpret-trailers --parse`, git 2.47.3: a block of prose
# and `skip-checks: true` parses as no trailer at all, and the same block with a
# `Signed-off-by:` line parses as two); that costs one dispatched run on a message shape
# nothing in this repository writes, and misses no untested commit.
# This repository's release, rebuild and changelog-fold pushes put a bracket marker in the commit
# subject, so the whole message is read, subject and body. The spelling is GitHub's, letter for
# letter: a marker in another letter case reads here as no marker, which costs one dispatched run
# and misses nothing.
#
# Its inputs, from the step's env:
#   HEAD_SHA      the sha of the push's head, from `github.event.after`.
#   HEAD_MESSAGE  that commit's whole message, from `github.event.head_commit.message`: read for
#                 the skip marker and for D's Train-Run and Train-Member trailers, and its subject
#                 quoted in the reasoning. A payload that carries no head_commit leaves it empty,
#                 which holds no marker and no trailer, so the head is read by its runs and checks
#                 like any other — the side that starts the run.
#   RUNS          a JSON array of the ci.yaml merge-group runs at HEAD_SHA, each {"conclusion":
#                 "success|failure|cancelled|null", "headSha": "…", "workflowName": "…"}; a head
#                 with no such run is []. From:
#                   gh run list --repo "$GITHUB_REPOSITORY" --workflow ci.yaml --event merge_group \
#                     --commit "$HEAD_SHA" --json conclusion,headSha,workflowName
#                 The `--workflow ci.yaml` is what holds that list to this repository's router;
#                 this script reads each run's headSha and puts its workflowName in the reasoning.
#   CI_OK         a JSON array of HEAD_SHA's ci-ok check runs, each {"name": "…", "conclusion":
#                 "success|failure|…|null"}; a head with no ci-ok is []. From:
#                   gh api "repos/$GITHUB_REPOSITORY/commits/$HEAD_SHA/check-runs?check_name=ci-ok&filter=all&per_page=100" \
#                     --jq '[.check_runs[] | {name, conclusion}]'
#                 `filter=all` is required: the default, `latest`, returns one check run per name,
#                 and a commit can carry two — a failing one from the run whose job failed, and a
#                 passing one from a later run of the same group. `per_page=100` is required too:
#                 the default page holds the 30 newest check runs of the commit, and a commit the
#                 queue tested more than once can carry more than that.
#   HEAD_TREE     the tree HEAD_SHA names, from `git rev-parse --verify "$HEAD_SHA^{tree}"` in the
#                 workflow's checkout, which fetched that very commit.
#   BASE_SHA      the commit main pointed at before this push, from `github.event.before`.
#   HEAD_HISTORY_FILE  path to a JSON array of HEAD_SHA and the commits under it, first parents only, the head
#                 first, each {"sha": "…", "tree": "…"}. From the commit objects alone, 100 deep:
#                   git fetch --filter=tree:0 --depth=100 origin "$HEAD_SHA"
#                   git log --first-parent -n 100 --format='%H %T' "$HEAD_SHA"
#                 or as deep as TRAIN_RUN_FILE's history was read, when that read went deeper.
#                 A group of more merges than were read cannot meet part 9, and starts a run.
#   TREE_RUNS_FILE path to a JSON array of the ci.yaml runs whose head names HEAD_TREE, each {"id": …,
#                 "event": "…", "headBranch": "…", "headSha": "…", "treeId": "…", "conclusion":
#                 "success|failure|…|null", "ciOk": [{"name": "…", "conclusion": "…"}, …],
#                 "inputs": {…} or null, "attempts": [{"actor": "…"}, …],
#                 "latestJobs": [{"name": "…", "conclusion": "…"}, …] or null, "history":
#                 [{"sha": "…", "tree": "…"}, …]}; a tree no such run names is []. The workflow lists the
#                 dispatch runs of ci.yaml that concluded success, created in the last three days
#                 (a re-run keeps its first attempt's date), and keeps those whose head commit's
#                 tree_id is HEAD_TREE:
#                   gh api --paginate "repos/$GITHUB_REPOSITORY/actions/workflows/ci.yaml/runs?event=workflow_dispatch&status=success&created=>=$since&per_page=100" \
#                     --jq '.workflow_runs[] | select(.head_commit.tree_id == "<HEAD_TREE>") | {…, runAttempt: .run_attempt, checkSuiteId: .check_suite_id}'
#                 then reads, for each one, the ci-ok check runs of its own check suite, at its head:
#                   gh api "repos/$GITHUB_REPOSITORY/commits/<headSha>/check-runs?check_name=ci-ok%20(dispatch)&filter=all&per_page=100" \
#                     --jq '[.check_runs[] | select(.check_suite.id == <checkSuiteId>) | {name, conclusion}]'
#                 (`ci-ok (dispatch)` is the name ci-ok takes in a dispatch of any branch but
#                 main). For a dispatch on a force-march/ branch, it also reads its dispatch
#                 inputs from the event-fields artifact, null when it cannot be read (ci.yaml
#                 keeps it 7 days), and its head's history, [] when GitHub no longer serves it.
#                 It reads too the account that started each of its attempts, the first first, for
#                 each n from 1 to its runAttempt:
#                   gh api "repos/$GITHUB_REPOSITORY/actions/runs/<id>/attempts/<n>" --jq '[{actor: .triggering_actor.login}]'
#                 and, for a run of more than one attempt, the jobs of its latest attempt:
#                   gh api --paginate "repos/$GITHUB_REPOSITORY/actions/runs/<id>/jobs?filter=latest&per_page=100" \
#                     --jq '.jobs[] | {name, conclusion}'
#                 For other runs inputs and latestJobs are null, and attempts and history are [].
#                 The decision holds every run to all of B, so a run the reads let through counts
#                 only where it meets B.
#   HEAD_PULLS_FILE path to a JSON array of the pull requests GitHub associates with HEAD_SHA, each
#                 {"number": …, "mergedAt": "…" or null, "mergeCommitSha": "…" or null,
#                 "headSha": "…", "mergeBot": [{"id": …, "name": "…", "conclusion": "…", "appId": …},
#                 …], "headParents": ["…", …]}; a head GitHub associates with none is []. From:
#                   gh api --paginate -H 'X-GitHub-Api-Version: 2022-11-28' "repos/$GITHUB_REPOSITORY/commits/$HEAD_SHA/pulls?per_page=100" \
#                     --jq '.[] | {number, mergedAt: .merged_at, mergeCommitSha: .merge_commit_sha, headSha: .head.sha}'
#                 then, for each one, every merge-bot check run at its head:
#                   gh api --paginate "repos/$GITHUB_REPOSITORY/commits/<headSha>/check-runs?check_name=merge-bot&filter=all&per_page=100" \
#                     --jq '.check_runs[] | {id, name, conclusion, appId: .app.id}'
#                 and its head's parents, [] when GitHub no longer serves the head:
#                   git fetch --filter=tree:0 --depth=2 origin <headSha>
#                   git log -1 --format=%P <headSha>
#                 The version is named because REST API version 2026-03-10 removed
#                 merge_commit_sha from pull requests (docs.github.com, "Breaking changes"), and
#                 2022-11-28 still serves it. `filter=all` and every page, because part 12 reads
#                 the App's latest run among all of that name, from any app.
#   TRAIN_HISTORY_LIMIT  the most commits the workflow reads of the run's head's history and of
#                 HEAD_SHA's (its step's env, 3,200): a run head history read to it that holds no
#                 commit of the push's head's history is refused as read to its limit.
#   TRAIN_RUN_FILE path to the JSON of the run HEAD_MESSAGE's Train-Run trailer names, {"id": …,
#                 "path": "…", "event": "…", "headBranch": "…", "headSha": "…", "conclusion":
#                 "success|failure|…|null", "triggeringActor": "…", "ciOk": [{"name": "…",
#                 "conclusion": "…"}, …], "inputs": {…} or null, "attempts": […], "latestJobs": […]
#                 or null, "history": [{"sha": "…", "parents": ["…", …]}, …],
#                 "bridgeMember": "<member head or empty>"}, or null for a message with no
#                 trailer `Train-Run: <digits>` or more than one, and for a run GitHub answers 404
#                 for. From:
#                   git interpret-trailers --parse --no-divider <<<"$HEAD_MESSAGE"
#                   gh api "repos/$GITHUB_REPOSITORY/actions/runs/<run id>" \
#                     --jq '{id, path, event, headBranch: .head_branch, headSha: .head_sha, conclusion, triggeringActor: .triggering_actor.login, runAttempt: .run_attempt, checkSuiteId: .check_suite_id}'
#                 then the run's head's history, its commits and their parents, the head first:
#                   git fetch --filter=tree:0 --depth=<n> origin <headSha>
#                   git log --first-parent -n <n> --format='%H %P' <headSha>
#                 n is 100, doubled, with HEAD_HISTORY_FILE read again as deep, until the two
#                 histories hold a commit in common and the member is found, or until
#                 TRAIN_HISTORY_LIMIT. bridgeMember names a proven non-first merge parent
#                 above the base when the run's first-parent history alone cannot prove it.
#                 It also reads the ci-ok check runs of its own check suite, at its head, by the name ci-ok
#                 takes on its event (`ci-ok` on a push, `ci-ok (dispatch)` on a dispatch):
#                   gh api "repos/$GITHUB_REPOSITORY/commits/<headSha>/check-runs?check_name=<name>&filter=all&per_page=100" \
#                     --jq '[.check_runs[] | select(.check_suite.id == <checkSuiteId>) | {name, conclusion}]'
#                 Both are [] when GitHub no longer serves the head, which has no check runs to
#                 read either. For a dispatch of a force-march/ branch it reads the dispatch inputs,
#                 the attempts and, for a run of more than one attempt, the latest jobs as for TREE_RUNS_FILE,
#                 the inputs null when the event-fields artifact cannot be read; for other runs
#                 inputs and latestJobs are null and attempts is [].
#                 The decision parses the message's trailers again and holds the run to all of D,
#                 so a run this read lets through counts only where it meets D.
#
# The runs and checks it reads are the push's head's alone, the merge-bot check runs of its pull
# requests' heads, and the ci-ok check runs of the run its Train-Run trailer names: none at another
# commit of the push, and no compare route for a payload GitHub cut at its documented 2048-commit
# cap. The head answers for all of them; the commits under it are read only as the trees part 9
# matches, the commit parts 13 and 21 find and the commit part 20 bounds the run's merges with. So
# the check costs the same few API calls per push however many commits the push carries: the two
# reads at the head, a page of dispatch runs for each hundred, and, for each run whose head names
# the head's tree, its ci-ok read; a dispatch of a force-march/ branch also needs an artifact
# download, a read of each attempt and, for a run of more than one, a read of its jobs; a page of the
# head's pull requests, with a merge-bot read at each one's head; and, for a head whose message
# names one run in a Train-Run trailer, that run's read, its ci-ok read and its head's history,
# and, for a dispatch of a force-march/ branch, the same reads as for a run of the tree.
#
# It prints one line on stdout, `dispatch <sha>`, naming the head when it reached main untested;
# a head the queue or a group run tested or the merge bot landed, a squash of a member a passing
# run merged, or one carrying a skip marker, prints nothing. The reasoning — what was read of the
# head and what that made of it, and which rule counted it as tested — goes to stderr, which the
# workflow puts in the job log and the job summary. It exits 0 whenever it could decide, and
# non-zero only on a bad input, which it names.
#
# Run from anywhere:
#   HEAD_SHA=... HEAD_MESSAGE=... RUNS=... CI_OK=... HEAD_TREE=... BASE_SHA=... \
#     HEAD_HISTORY_FILE=... TREE_RUNS_FILE=... HEAD_PULLS_FILE=... TRAIN_RUN_FILE=... TRAIN_HISTORY_LIMIT=... \
#     .github/scripts/main-bypass-check.sh
# Its tests are in main-bypass-check.test.sh, which a test leg of ci.yaml runs.
set -euo pipefail
shopt -s inherit_errexit

fail() {
  echo "::error::$1" >&2
  exit 1
}

for input in HEAD_SHA RUNS CI_OK HEAD_TREE BASE_SHA HEAD_HISTORY_FILE TREE_RUNS_FILE HEAD_PULLS_FILE TRAIN_RUN_FILE TRAIN_HISTORY_LIMIT; do
  if [ -z "${!input:-}" ]; then
    fail "main-bypass-check.sh needs $input in its environment"
  fi
done
[[ $TRAIN_HISTORY_LIMIT =~ ^[1-9][0-9]*$ ]] || fail "TRAIN_HISTORY_LIMIT is no positive number of commits: $TRAIN_HISTORY_LIMIT"
# HEAD_MESSAGE is the one input that may be empty: a payload with no head_commit carries no
# message, and no message carries no marker.
HEAD_MESSAGE=${HEAD_MESSAGE:-}

[[ $HEAD_SHA =~ ^[0-9a-f]{7,40}$ ]] || fail "HEAD_SHA is no commit sha: $HEAD_SHA"
[[ $HEAD_TREE =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] || fail "HEAD_TREE is no whole tree id: $HEAD_TREE"
[[ $BASE_SHA =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] || fail "BASE_SHA is no whole commit sha: $BASE_SHA"

for input in RUNS CI_OK; do
  jq -e 'type == "array" and all(.[]; type == "object")' <<<"${!input}" >/dev/null 2>&1 ||
    fail "$input is not a JSON array of what was read at the push's head: ${!input}"
done
jq -se 'length == 1 and (.[0] | type == "array" and all(.[]; type == "object"))' "$TREE_RUNS_FILE" >/dev/null 2>&1 ||
  fail "TREE_RUNS_FILE does not contain one JSON array of runs"
jq -se 'length == 1 and (.[0] | type == "array" and all(.[]; type == "object"
  and ((.mergeBot // []) | type == "array" and all(.[]; type == "object"))
  and ((.headParents // []) | type == "array" and all(.[]; type == "string"))))' "$HEAD_PULLS_FILE" >/dev/null 2>&1 ||
  fail "HEAD_PULLS_FILE does not contain one JSON array of pull requests"
# The push's head and its tree open the history, as the workflow's git log gives it.
jq -se --arg sha "$HEAD_SHA" --arg tree "$HEAD_TREE" '
  length == 1 and (.[0] | type == "array" and length > 0
  and all(.[]; type == "object" and (.sha | type) == "string" and (.tree | type) == "string")
  and .[0].sha == $sha and .[0].tree == $tree)' "$HEAD_HISTORY_FILE" >/dev/null 2>&1 ||
  fail "HEAD_HISTORY_FILE does not contain one JSON array of HEAD_SHA, with HEAD_TREE, and the commits under it"
# A run's fields are strings or null, as GitHub gives them, and its id a number or a string.
jq -se 'length == 1 and (.[0] == null or (.[0] | type == "object"
  and ((.id | type) == "number" or (.id | type) == "string")
  and all(.path, .event, .headBranch, .headSha, .conclusion, .triggeringActor; type == "string" or type == "null")
  and ((.ciOk // []) | type == "array" and all(.[]; type == "object"
    and (.name | type) == "string" and (.conclusion | type == "string" or type == "null")))
  and ((.history // []) | type == "array" and all(.[]; type == "object"
    and (.sha | type) == "string" and (.parents | type) == "array" and all(.parents[]; type == "string")))))' \
  "$TRAIN_RUN_FILE" >/dev/null 2>&1 ||
  fail "TRAIN_RUN_FILE does not contain null or one run with its ci-ok check runs and its head's history of commits and their parents"

# The message's trailers, one `key: value` a line, as git parses them: the last paragraph, when it
# is made of trailers, with folded lines unfolded. git runs from / with no system or global
# configuration, so no setting of the host's or of a checkout's (trailer.separators, say) can
# change which lines are trailers, and with --no-divider, so a body line that starts with `---`
# does not end the message.
trailers=$(GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null git -C / interpret-trailers --parse --no-divider <<<"$HEAD_MESSAGE")

# What ci-route.sh routes each force-march/ dispatch read here as, for each account that started
# one of its attempts and for its triggering actor, keyed "<branch> <account>": the decision takes
# ci-route.sh's TRAIN_ACTORS rather than a list of its own.
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
routes='{}'
while IFS=$'\t' read -r branch account; do
  [ -n "$branch" ] || continue
  # ci-route.sh's refusal is an ::error:: line, which would annotate the job: drop it.
  route=$(GITHUB_EVENT_NAME=workflow_dispatch GITHUB_REF="refs/heads/$branch" GITHUB_TRIGGERING_ACTOR="$account" \
    CI_JOB='' TWO_BUILDS_PREVIOUS='' "$script_dir/ci-route.sh" 2>/dev/null) || route=''
  routes=$(jq -c --arg key "$branch $account" --arg route "$route" '. + {($key): $route}' <<<"$routes")
done < <(jq -rn --slurpfile tree "$TREE_RUNS_FILE" --slurpfile train "$TRAIN_RUN_FILE" '
  [$tree[0][], ($train[0] // empty)][]
  | select(.event == "workflow_dispatch" and ((.headBranch // "") | startswith("force-march/")))
  | .headBranch as $branch
  | [((.attempts // [])[] | .actor), .triggeringActor] | unique[]
  | [$branch, (. // "")] | @tsv')

# Whether ci-route.sh lets a dispatch name each job class of the latest jobs read here, its
# WORK_JOBS, the test jobs: a class is a job's name without the matrix values in its brackets.
# The decision takes that list from ci-route.sh rather than keep one of its own.
work_jobs='{}'
while IFS= read -r class; do
  [ -n "$class" ] || continue
  route=$(GITHUB_EVENT_NAME=workflow_dispatch GITHUB_REF=refs/heads/main-bypass-check GITHUB_TRIGGERING_ACTOR='' \
    CI_JOB="$class" TWO_BUILDS_PREVIOUS='' "$script_dir/ci-route.sh" 2>/dev/null) || route=''
  work_jobs=$(jq -c --arg class "$class" --arg route "$route" '. + {($class): ($route == "named")}' <<<"$work_jobs")
done < <(jq -rn --slurpfile tree "$TREE_RUNS_FILE" --slurpfile train "$TRAIN_RUN_FILE" '
  [$tree[0][], ($train[0] // empty)][] | (.latestJobs // [])[] | .name // "" | sub(" \\(.*\\)$"; "")' | sort -u)

read -r -d '' program <<'JQ' || true
def markers: ["[skip ci]", "[ci skip]", "[no ci]", "[skip actions]", "[actions skip]"];

# The skip marker this message carries, or null: one of GitHub's five bracket markers anywhere in
# it, or the skip-checks trailer. The trailer is that line and only that line when it is the
# message's last non-empty one and it ends the message's last block of non-empty lines, every
# line of which is a trailer, with an empty line before the block (the header says why, and
# quotes GitHub's rule). A block that starts at the first line is the subject's own and is no
# trailer section, and neither is one whose own first line is a folded continuation: the line
# such a first line would continue is above the empty line and no part of the block, which is
# how git reads it too. Trailing blanks and a carriage return, which a message from a Windows
# client can carry, are not part of a line.
def trailer_line: test("^[A-Za-z0-9-]+:") or test("^[ \t]");
def skip_trailer:
  (split("\n") | map(sub("[[:space:]]+$"; ""))) as $lines
  | ([$lines | to_entries[] | select(.value != "") | .key] | last) as $last
  # The block's first line: the one after the last empty line above the last non-empty one.
  | ((([$lines[0:($last // 0)] | to_entries[] | select(.value == "") | .key] | last) // -1) + 1) as $start
  | if $last == null or $last == 0 or $start == 0 then null
    elif ($lines[$start:($last + 1)] | all(trailer_line) | not) then null
    elif ($lines[$start] | test("^[ \t]")) then null
    elif $lines[$last] == "skip-checks:true" or $lines[$last] == "skip-checks: true" then $lines[$last]
    else null
    end;
def skip_marker:
  . as $message
  | [markers[] | . as $marker | select($message | contains($marker))]
    + [$message | skip_trailer | select(. != null)]
  | first;

# A payload that carried no message leaves nothing to quote, and the reasoning says so rather
# than printing an empty pair of brackets.
def subject:
  (split("\n") | first // "")
  | if . == "" then "no commit message in the push payload" else . end;

def runs_said($heads):
  if ($heads | length) == 0 then
    "it is the head of no ci.yaml merge-group run"
  else
    "it is the head of \($heads | length) ci.yaml merge-group run(s) (\($heads
      | map("\(.workflowName // "no workflow name") \(.conclusion // "not finished")")
      | join(", ")))"
  end;

def checks_said($checks):
  if ($checks | length) == 0 then
    "it carries no ci-ok check run"
  else
    "its \($checks | length) ci-ok check run(s) concluded \($checks
      | map(.conclusion // "not finished") | join(", "))"
  end;

# Whether ci-route.sh routes a dispatch of the branch, started by the account, as the train.
def train_route($branch; $account): $routes["\($branch) \($account // "")"] == "group";

# Whether a job of a run's latest attempt is a test job: ci-route.sh lets a dispatch name its class.
def work_job($name): $work_jobs[($name // "") | sub(" \\(.*\\)$"; "")] == true;

# Part 4 of B, and part 17 of D for a dispatch: why the run's attempts, the first first, and the
# test jobs of its latest attempt do not show a train run whose ci-ok judged every test job — the
# first attempt ci-route.sh does not route as the train for its account, or, for a run of more
# than one attempt, a test job of the latest attempt that did not succeed — or null when they show
# one. The test jobs are the jobs whose class ci-route.sh lets a dispatch name (its WORK_JOBS);
# $jobs, the latest attempt's jobs, is null when the workflow read none.
def attempts_miss($branch; $attempts; $jobs):
  ([range(0; $attempts | length) | select(train_route($branch; $attempts[.].actor) | not)] | first) as $other
  | [($jobs // [])[] | select(work_job(.name))] as $tests
  | [$tests[] | select(.conclusion != "success")] as $unpassed
  | if ($attempts | length) == 0 then "has no attempts read, and so no account that started them"
    elif $other != null then
      "has attempt \($other + 1) of \($attempts | length) started by \($attempts[$other].actor // "no one"), for whom ci-route.sh does not route it as the train"
    elif ($attempts | length) == 1 then null
    elif $tests == [] then
      "has \($attempts | length) attempts, and no test job of its latest attempt was read"
    elif ($unpassed | length) > 0 then
      "has \($attempts | length) attempts, and of its latest attempt's test jobs \($unpassed | map("\(.name) concluded \(.conclusion // "nothing yet")") | join(", "))"
    else null
    end;

# Part 7 of B, and part 17 of D for a dispatch: why the run's inputs select less than the group
# population, or null when they select it all. $in is null when the run's event-fields artifact
# could not be read.
def inputs_miss($in):
  if $in == null then "has no inputs to read, since its event-fields artifact could not be read"
  elif ($in["job"] // "") != "" then
    "was dispatched with job \($in["job"]), which runs one job alone"
  elif ($in["two-builds-previous"] // "") != "" then
    "was dispatched with two-builds-previous \($in["two-builds-previous"]), which runs the release comparison alone"
  elif (($in["formal-models-deep"] // false) | tostring) != "false" then
    "was dispatched with formal-models-deep \($in["formal-models-deep"]), which runs formal-models alone"
  else null
  end;

# Rule B of the header, for one run of TREE_RUNS: why the run does not count — the first part it
# misses, in the header's order — or null when it meets them all. The decision and the reasoning
# both read this one definition. $main is HEAD_HISTORY, $before BASE_SHA; K, the number of the
# group's merges, is the place of the run's migration-base in its head's first-parent history.
def group_run_miss($tree; $before; $main):
  (.inputs // null) as $in
  | attempts_miss(.headBranch; .attempts // []; .latestJobs) as $attempts_miss
  | (.history // []) as $group
  | (($in // {})["migration-base"] // "") as $base
  | ([range(0; $group | length) | select($group[.].sha == $base)] | first) as $k
  | [(.ciOk // [])[] | select(.name == "ci-ok (dispatch)")] as $ci_ok
  | if .treeId != $tree then "names tree \(.treeId // "none"), not this one"
    elif .event != "workflow_dispatch" then "is a \(.event // "no") run, not a dispatch"
    elif ((.headBranch // "") | startswith("force-march/") | not) then "is on no merge-train group branch"
    elif $attempts_miss != null then $attempts_miss
    elif .conclusion != "success" then "concluded \(.conclusion // "nothing yet")"
    elif ($ci_ok | length) == 0 then "carries no ci-ok (dispatch) of its own"
    elif ($ci_ok | any(.conclusion == "success") | not) then
      "has ci-ok (dispatch) concluded \($ci_ok | map(.conclusion // "not finished") | join(", "))"
    elif inputs_miss($in) != null then inputs_miss($in)
    elif $base == "" then "was dispatched with no migration-base, the commit its group was built on"
    elif ($k // 0) < 1 then
      "names migration-base \($base), which its head's first-parent history does not hold below the head"
    elif ($main | length) <= $k
      or ($main[0:$k] | map(.tree)) != ($group[0:$k] | map(.tree))
      or $main[$k].tree != $group[$k].tree then
      "is a group of \($k) merge(s) over \($base), and main's last \($k) commit(s) and the one under them do not name the trees of those merges and of \($base) in order"
    elif (any($main[1:($k + 1)][]; .sha == $before) | not) then
      "is a group of \($k) merge(s) over \($base) whose landing this push did not continue: it moved main from \($before)"
    else null
    end;

def run_said($tree; $before; $main):
  "run \(.id) on \(.headBranch // "no branch") \(group_run_miss($tree; $before; $main)
    // "passed with its ci-ok, and this push continues its landing of the merges over \(.inputs["migration-base"])")";

def tree_said($tree; $before; $main; $tree_runs):
  if ($tree_runs | length) == 0 then
    "no ci.yaml run was read for its tree \($tree)"
  else
    "for its tree \($tree), \($tree_runs | length) ci.yaml run(s) were read: \($tree_runs
      | map(run_said($tree; $before; $main)) | join("; "))"
  end;

# The GitHub App main's ruleset requires the merge-bot check from: the merge bot's.
def merge_bot_app: 5341240;

def bot_runs_said($runs):
  $runs | sort_by(.id) | map("\(.conclusion // "not finished") from app \(.appId // "none")") | join(", ");

# Rule C of the header, for one pull request of HEAD_PULLS: why it is not the merge bot's landing
# of this head — the first part it misses, in the header's order — or null when it meets them all.
# The decision and the reasoning both read this one definition. $main is HEAD_HISTORY, $before
# BASE_SHA.
def pull_miss($sha; $before; $main):
  [(.mergeBot // [])[] | select(.name == "merge-bot")] as $bot
  | ([$bot[] | select(.appId == merge_bot_app)] | sort_by(.id) | last) as $latest
  | if .mergedAt == null then "is not merged"
    elif .mergeCommitSha != $sha then "was merged at \(.mergeCommitSha // "no commit GitHub names"), not at it"
    elif ($bot | length) == 0 then "carries no merge-bot check run at its head \(.headSha)"
    elif $latest == null then
      "has \($bot | length) merge-bot check run(s) at its head \(.headSha), \(bot_runs_said($bot)): none from app \(merge_bot_app)"
    elif $latest.conclusion != "success" then
      "has \($bot | length) merge-bot check run(s) at its head \(.headSha), \(bot_runs_said($bot)): the latest from app \(merge_bot_app) concluded \($latest.conclusion // "not finished")"
    elif (any($main[1:][]; .sha == $before) | not) then
      "was merged at it, but this push did not move main forward to it: it moved main from \($before), which the head's first-parent history does not hold below it"
    else null
    end;

def pull_said($sha; $before; $main):
  "pull request #\(.number) \(pull_miss($sha; $before; $main)
    // "was merged at it, the latest merge-bot check run from app \(merge_bot_app) at its head \(.headSha) concluded success, and this push moved main to it from \($before)")";

# Nothing for a head GitHub associates with no pull request: a direct push's reasoning names its
# runs and its tree alone.
def pulls_said($sha; $before; $main; $pulls):
  if ($pulls | length) == 0 then ""
  else
    "; \($pulls | length) pull request(s) were read for it: \($pulls
      | map(pull_said($sha; $before; $main)) | join("; "))"
  end;

# Rule D of the header. The message's train trailers, from the lines git parsed: each {key,
# value} whose key is Train-Run or Train-Member in any letter case.
def train_claim:
  [split("\n")[] | capture("^(?<key>[^:]*):[ ]?(?<value>.*)$")]
  | {runs: map(select(.key | ascii_downcase == "train-run")),
     members: map(select(.key | ascii_downcase == "train-member"))};

# The run id the claim's one Train-Run trailer names, or null when there is not one written
# `Train-Run: <digits>`.
def train_run_id($claim):
  if ($claim.runs | length) == 1 and $claim.runs[0].key == "Train-Run"
    and ($claim.runs[0].value | test("^[0-9]+$")) then $claim.runs[0].value
  else null
  end;

# The member the claim's one Train-Member trailer names, {number, sha}, or null when there is not
# one written `Train-Member: #<digits> <40 lower-case hex digits>`.
def train_member($claim):
  if ($claim.members | length) == 1 and $claim.members[0].key == "Train-Member" then
    (($claim.members[0].value | capture("^#(?<number>[0-9]+) (?<sha>[0-9a-f]{40})$")) // null)
  else null
  end;

# Whether a run took ci.yaml's group route: the train's dispatch, or the merge bot's staging push.
def group_route($run):
  ($run.event == "workflow_dispatch" and (($run.headBranch // "") | startswith("force-march/"))
    and train_route($run.headBranch; $run.triggeringActor))
  or ($run.event == "push" and (($run.headBranch // "") | startswith("automation/merge-bot/")));

# The place, in a run's head's first-parent history, of the first commit main's history holds, or
# null when it holds none of them.
def train_base($history; $main):
  ($main | map({key: .sha, value: true}) | from_entries) as $on_main
  | [range(0; $history | length) | select($on_main[$history[.].sha] // false)] | first;

# Whether a pull request of HEAD_PULLS is the member's, for part 15: GitHub merged it at the head,
# from the member head, or from a pin over it: a commit whose parents are the member head and then
# a commit of main's first-parent history read from the push's head ($main), main's tip as the
# lander made it. A later head of the pull request, whose only parent is the member head, and a
# pin over a commit main never held, are no member's.
def member_merged($member; $sha; $main):
  (.number | tostring) == $member.number and .mergedAt != null and .mergeCommitSha == $sha
  and (.headSha == $member.sha
    or ((.headParents // []) as $parents | ($parents | length) == 2 and $parents[0] == $member.sha
      and any($main[]; .sha == $parents[1])));

# How GitHub merged the member's pull request, for the reasoning: from its head, or from a pin.
def merged_from($member; $sha; $main; $pulls):
  first($pulls[] | select(member_merged($member; $sha; $main))) as $pull
  | if $pull.headSha == $member.sha then "from head \($member.sha)"
    else "from pin \($pull.headSha) over head \($member.sha)"
    end;

# Rule D of the header: why the head is no squash of a member a passing run merged — the first
# part it misses, in the header's order — or null when it meets them all. A run head GitHub no
# longer serves is named before part 19, since the workflow then reads neither its ci-ok nor its
# history. The decision and the reasoning both read this one definition. $claim is the message's
# train_claim, $run TRAIN_RUN, $sha HEAD_SHA, $before BASE_SHA, $main HEAD_HISTORY and $pulls
# HEAD_PULLS.
def train_miss($claim; $run; $sha; $before; $main; $pulls):
  train_run_id($claim) as $id
  | train_member($claim) as $member
  | ($run.history // []) as $history
  | train_base($history; $main) as $k
  | "run \($id) on \($run.headBranch // "no branch")" as $named
  | (if $run.event == "push" then "ci-ok" else "ci-ok (dispatch)" end) as $ci_ok_name
  | [($run.ciOk // [])[] | select(.name == $ci_ok_name)] as $ci_ok
  | if ($claim.runs | length) != 1 then "carries \($claim.runs | length) Train-Run trailer(s), not one"
    elif ($claim.members | length) != 1 then
      "carries \($claim.members | length) Train-Member trailer(s), not one"
    elif $id == null then
      "carries the trailer \"\($claim.runs[0].key): \($claim.runs[0].value)\", which is not written Train-Run: <run id>"
    elif $member == null then
      "carries the trailer \"\($claim.members[0].key): \($claim.members[0].value)\", which is not written Train-Member: #<pull request> <member head sha>"
    elif ($pulls | any(member_merged($member; $sha; $main)) | not) then
      "names member #\($member.number) \($member.sha), which is no pull request GitHub merged at it from that head or from a pin over it (merged at it: \([$pulls[] | select(.mergedAt != null and .mergeCommitSha == $sha) | "#\(.number) from \(.headSha)"] | if length == 0 then "none" else join(", ") end))"
    elif $run == null then "names run \($id), which GitHub does not serve"
    elif ($run.id | tostring) != $id then "names run \($id), and the run read is \($run.id)"
    elif $run.path != ".github/workflows/ci.yaml" then
      "names run \($id), a run of \($run.path // "no workflow"), not of .github/workflows/ci.yaml"
    elif (group_route($run) | not) then
      "names run \($id), a \($run.event // "no") run on \($run.headBranch // "no branch") started by \($run.triggeringActor // "no one"), which is neither a dispatch of a force-march/ branch that ci-route.sh routes as the train for that account nor a push of an automation/merge-bot/ branch"
    elif $run.event == "workflow_dispatch" and attempts_miss($run.headBranch; $run.attempts // []; $run.latestJobs) != null then
      "names \($named), which \(attempts_miss($run.headBranch; $run.attempts // []; $run.latestJobs))"
    elif $run.event == "workflow_dispatch" and inputs_miss($run.inputs) != null then
      "names \($named), which \(inputs_miss($run.inputs))"
    elif $run.conclusion != "success" then "names \($named), which concluded \($run.conclusion // "nothing yet")"
    elif ($history | length) == 0 then
      "names \($named), whose head \($run.headSha // "none") has no history GitHub still serves"
    elif ($ci_ok | length) == 0 then "names \($named), which carries no \($ci_ok_name) of its own"
    elif ($ci_ok | any(.conclusion == "success") | not) then
      "names \($named), whose \($ci_ok_name) concluded \($ci_ok | map(.conclusion // "not finished") | join(", "))"
    elif $k == null and ($history | length) >= $limit then
      "names \($named), whose head's first-parent history, read to its limit of \($limit) commits, holds none of the \($main | length) read from this push's head"
    elif $k == null then
      "names \($named), whose head's first-parent history, \($history | length) commit(s) read, holds none of the \($main | length) read from this push's head"
    elif $run.bridgeMember != $member.sha and (any($history[0:$k][]; any(.parents[1:][]; . == $member.sha)) | not) then
      "names \($named) and member #\($member.number) \($member.sha), which no merge in that run's history above \($history[$k].sha), its first commit on main, has as a parent other than its first"
    elif (any($main[1:][]; .sha == $before) | not) then
      "names \($named) and member #\($member.number) \($member.sha), which that run merged, but this push did not move main forward to it: it moved main from \($before), which the head's first-parent history does not hold below it"
    else null
    end;

# What the run and member a train squash's trailers name came to, for a message that carries any
# Train-Run or Train-Member trailer; nothing for a message with none.
def train_said($claim; $run; $sha; $before; $main; $pulls):
  if ($claim.runs | length) + ($claim.members | length) == 0 then ""
  else
    "; its message \(train_miss($claim; $run; $sha; $before; $main; $pulls)
      // "names pull request #\(train_member($claim).number), which GitHub merged at it \(merged_from(train_member($claim); $sha; $main; $pulls)), and run \($run.id) on \($run.headBranch), which concluded success and merged that head above \($run.history[train_base($run.history; $main)].sha), its first commit on main, and this push moved main to it from \($before)")"
  end;

($main_file[0]) as $main
| ($tree_runs_file[0]) as $tree_runs
| ($pulls_file[0]) as $pulls
| ($train_file[0]) as $train_run
| ($trailers | train_claim) as $claim
| ($message | skip_marker) as $marker
| [$runs[] | select(.headSha == $sha)] as $heads
| (($heads | length) > 0 and ($ci_ok | any(.conclusion == "success"))) as $queue_tested
| ($tree_runs | any(group_run_miss($tree; $before; $main) == null)) as $group_tested
| ($pulls | any(pull_miss($sha; $before; $main) == null)) as $bot_landed
| (train_miss($claim; $train_run; $sha; $before; $main; $pulls) == null) as $train_landed
| "commit \($sha) (\($message | subject)): \(runs_said($heads)) and \(checks_said($ci_ok)); \(tree_said($tree; $before; $main; $tree_runs))\(pulls_said($sha; $before; $main; $pulls))\(train_said($claim; $train_run; $sha; $before; $main; $pulls))" as $read
| if $marker != null then
    ["log", "commit \($sha) (\($message | subject)) carries the skip marker \($marker), so no run was ever expected for it: passed over"],
    ["log", "this push's head carries a skip marker, so no run is started"]
  elif $queue_tested then
    ["log", "\($read): tested"],
    ["log", "this push's head was tested on the merge queue: no run is started"]
  elif $group_tested then
    ["log", "\($read): tested"],
    ["log", "this push's head ends the landing of a merge-train group whose run passed: no run is started"]
  elif $bot_landed then
    ["log", "\($read): tested"],
    ["log", "this push's head is the squash commit of a pull request the merge bot landed: no run is started"]
  elif $train_landed then
    ["log", "\($read): tested"],
    ["log", "this push's head is the squash commit of pull request #\(train_member($claim).number) from its head \(train_member($claim).sha), which run \($train_run.id) on \($train_run.headBranch) merged and passed, as the head's Train-Run and Train-Member trailers name them: no run is started"]
  else
    ["log", "\($read): not tested"],
    ["log", "commit \($sha) reached this branch untested, so ci.yaml is started on this branch by workflow_dispatch: that run tests the branch's tip, which contains it."],
    ["out", "dispatch \($sha)"]
  end
| @tsv
JQ
rows=$(jq -rn --arg sha "$HEAD_SHA" --arg message "$HEAD_MESSAGE" --arg tree "$HEAD_TREE" \
  --arg before "$BASE_SHA" --slurpfile main_file "$HEAD_HISTORY_FILE" \
  --argjson runs "$RUNS" --argjson ci_ok "$CI_OK" --slurpfile tree_runs_file "$TREE_RUNS_FILE" \
  --slurpfile pulls_file "$HEAD_PULLS_FILE" --arg trailers "$trailers" \
  --slurpfile train_file "$TRAIN_RUN_FILE" --argjson limit "$TRAIN_HISTORY_LIMIT" --argjson routes "$routes" \
  --argjson work_jobs "$work_jobs" "$program")

while IFS=$'\t' read -r kind text; do
  case $kind in
    out) echo "$text" ;;
    log) echo "$text" >&2 ;;
  esac
done <<<"$rows"
