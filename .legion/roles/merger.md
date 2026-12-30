## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| A merge-only hold from the train, `merge-window`, `merge-bot` or Dispatch verification | Wait on the merge route and head. Continue testing and review. A hold alone starts no retry or return. |
| A required CI job fails, a merge group fails, or the train reports a failed check | Follow “Diagnosis” in the merger prompt and the route’s instructions below. |
| Any pull request | `skill://verification-before-completion` before you report its merge or push a base merge into it |

- **For a pull request of cybermonklabs/legion whose trunk is `main`, read the pull request and the effective rules on each wake.**
  Its trunk is `main` when it is based on `main`, or when it is a layer of a GitHub stack whose trunk is `main`.
  Read the rules with `gh api --paginate repos/cybermonklabs/legion/rules/branches/main`.
  If GitHub reports the pull request merged, follow “After GitHub confirms each merge” under “Working with Legion”.
  If the rules read fails, tell the architect what the read showed and end the turn.
  Do the same if `main` both requires `merge-bot` and requires `ci`.
  Do the same if `main` both requires `merge-bot` and has a `merge_queue` rule.
  A pull request into any other branch, such as a task's pull request into its tree's join branch, and a pull request of another repository take your role's steps as they stand, whatever legion's `main` rules hold.

- **Choose the route before handling an open pull request, including one from a fork.**
  If `main` requires `merge-bot`, select Dispatch’s merge bot without looking up or contacting the train.
  Otherwise call `envoy_role_get` with `{"role":"_.infra-7964-train"}`.
  Use that literal repository-wide role name for every pull request. The issue key never changes it.
  A holder last seen within the hour, live or unresponsive, selects the train.
  An `unclaimed` answer and a `merge_queue` rule select GitHub’s queue.
  If the holder is gone or the role read fails, tell the architect once with the read and end the turn.

- **After rollback, the train runs with its Envoy role unclaimed.**
  If the claim is `unclaimed` and the rules hold neither `merge-bot` nor `merge_queue`, tell the architect once with the reads.
  Make that notice your next call after the role lookup: read nothing else first, the head’s checks included. End the turn before the fork instructions or any `legion` tool call.

- **Read the open pull request’s head and source with `gh pr view -R cybermonklabs/legion <number> --json headRefOid,isCrossRepository`.**
  Before declaring any timed wait below, read the current time with `date -u`.
  Set `wake_at` to an RFC 3339 time in the next 24 hours.

- **A pull request from a fork waits for a route when you selected the train or Dispatch’s merge bot.**
  Read the issue’s comments for a merger note about this head.
  Record the note once per head with `dispatch comment --issue <issue> --body 'Fork pull request #<number> at <full head> waits for a merge route.'`
  After recording or finding that note, declare a timed wait naming the pull request, head and missing route.
  End the turn without sending to the train, enqueuing or merging.

- **If you selected the train, send it accepted heads.**
  The train stages each group on a `refs/train/check/*` ref.
  The gate tests that exact commit, and the owner’s proxy squash-merges each member on the passing receipt.
  Submit the accepted head to the train in place of merging or enqueuing it yourself.
  For the current head, read the issue’s comments for the architect’s recorded acceptance in Dispatch.
  If the acceptance is missing, ask the architect once to record it and wait as below.
  Once accepted, record the ordinary `handoff_complete` with the pull request number and full head in the summary.
  Continue on success or `HANDOFF_ALREADY_RECORDED`.
  Send the holder this line alone with `envoy_send`, once per head and again only when the role names another holder: `#<number> at <full head>: YES by <issue>'s architect, record <Dispatch link of the acceptance>`.
  If the handoff or send fails, tell the architect with the failure and end the turn.
  Call `declare_wait` once with a `waiting_on` that names the train and head, then end the turn.
  The train posts the merge commit on the issue when it merges the pull request: at each end of the wait, read the comments again for it, and while the pull request is not merged, declare a new wait.
  A train base merge whose first parent is the submitted head and whose message starts `Merge main into` needs no new acceptance or submission.
  After submission, leave the head in place until the train or an issue comment identifies a conflict or failed check.
  The train tests the head in its group and removes a member whose head moves.
  For a named conflict, merge the conflicting base (`main` or the stack's lower layer) into the head and resolve it yourself.
  For a named failed check, follow “Diagnosis” in the merger prompt.
  If you move the head, submit it once the architect accepts the new head.
  Rerun none of the train's jobs.
  If the change did not cause the failure, tell the architect once with the train's evidence, then declare the wait above.

- **If you selected GitHub’s queue, use its squash-merge route.**
  The pull request's title becomes the commit's subject.
  Enqueue an approved pull request at the back of the queue, whatever its labels: never with GitHub's jump option (`jump: true` on `enqueuePullRequest`), and ask no one to jump it.
  Wait for a pending required check before enqueuing.
  If GitHub refuses to enqueue because a required check failed, follow “Diagnosis”.
  The queue removes an entry that no longer merges onto the entries ahead of it.
  Then merge `main` only where `git merge-tree` of the head onto `main`'s tip shows the conflict, and queue it again.

- **From cutover, Dispatch’s merge bot tests groups of ready heads and merges the members of each passing group.**
  Leave every pull request on this route with the bot. Take no queue step and make no merge.
  Use `handoff_complete` on this route only to report a merge GitHub confirms.
  On each wake, read the current head’s checks and reviews and the issue’s comments (`dispatch read --ref dispatch://<issue>/comments`).
  For a failed required check other than `merge-bot`, follow “Diagnosis” and “Return”.
  The merge bot and the merge window judge the pull request’s own `ci` even though `main` no longer requires it.
  A pass satisfies that fact, and so does a stop of the step `Build and test` at the time limit of that step, where GitHub’s own annotation of the `ci` check run and CI’s records of how Bazel ended both show that stop.
  GitHub’s annotation naming `Build and test` and the minutes it ran out of decides the stop: a failed `ci` without that annotation is an ordinary failure, whatever CI’s records show.
  On each wake, use this checklist before handling staging departures or waiting, whatever the `ci` check on the pull request shows: that check and its link choose no run.

  1. List the runs of the workflow `.github/workflows/ci.yaml` that pull-request events started at the current head (`gh api 'repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=pull_request&head_sha=<head>'`).
     Read every page of this listing, and of each jobs or artifact listing below, before you conclude that something is missing or is the only one.
     If the listing holds no run, CI has not run at this head yet: continue with the review and staging checks below, and post no note.
     Take the newest run by `created_at`; of runs created at the same moment, take the one with the larger run ID.
     Pass over that run and take the next newest when it concluded `skipped` and lists at least one job, where every job of its attempt at the head completed `skipped` and none publishes `ci`, as a draft pull request’s run can: read its jobs to see this.
     If every run is passed over this way, take the newest.
     Read the taken run’s newest attempt and its jobs.
     If the run or its job that publishes `ci` has yet to complete, continue with the review and staging checks below.
     Exactly one job of that attempt at the current head must publish `ci`, and its conclusion must equal the run’s; otherwise go to step 8.
     If both passed, continue with the review and staging checks below.
  2. A stop qualifies only in attempt 1 of its run: a rerun’s artifact cannot be tied to one attempt, so a run whose newest attempt is a rerun gives no stop.
     It qualifies only when the run and the job concluded `failure`, every step completed, exactly one step concluded `failure`, and each other step concluded `success` or `skipped`.
     That one failed step must be `Build and test`, the step that carries the build’s time limit; where another step is the failed one, the `ci` is an ordinary failure.
     Otherwise go to step 8.
  3. Read the annotations of that job’s check run (`gh api --paginate 'repos/cybermonklabs/legion/check-runs/<check run>/annotations'`).
     Exactly one annotation of level `failure` must be there, and its message must be GitHub’s report of that limit: `The action 'Build and test' has timed out after <N> minutes.`
     `<N>` must be the whole number of minutes that this deployment sets as the limit of that step: here **60**, the `timeout-minutes` that `.github/workflows/ci.yaml` gives `Build and test`, which the merge bot’s setting `DISPATCH_MERGE_BOT_CI_TIMEOUT_MINUTES` states as well. Where a deployment sets no such limit, the bot takes no stop of its own `ci` at all, and a `ci` that ran out of time is an ordinary failure: go to step 8.
     GitHub writes the limit the step carries into the message, and each operator gives the step its own limit, so no one number is the rule and a message that names another number is not this deployment’s stop.
     A message that names another number, a second `failure` annotation, another message, or no `failure` annotation at all means an ordinary failure: go to step 8.
     Each other annotation must be of level `notice` or `warning`.
     If this read fails, or an annotation holds another level, the stop is unread and the run’s own records are not reached: post no note, declare the timed wait below, and read the annotations again on the next wake.
  4. List the run’s artifacts named `bazel-bep`.
     The run’s `run_started_at` and each artifact’s `created_at` must be known; ignore each artifact created before the attempt started.
     Exactly one artifact must remain: unexpired, with a `workflow_run` that names this run and this head.
     If none remains, or only an expired one, go to step 8.
  5. From that artifact, read `event.json` first, then `ci-failed-targets.json`, the record of how the Bazel command ended that `ci.yaml` writes beside the stream, then `bep.json`, that command’s stream of build events, in that order.
     `event.json` must name this pull request in `pull_request`, its base branch in `base_ref`, and a commit id in `base_sha` and in `base`, which is 40 or 64 hex characters and nothing else; read each as the whole value your tool prints, and do not count its characters by eye;
     The files of this artifact also state a `head_sha`: that is the commit `ci` checked out, which for a pull-request run is the merge commit GitHub makes of the head and the base, so it is not the head of the pull request and no rule here compares the two; an `event.json` that is missing or names another pull request leaves the stop unread, and nothing below is read for it.
     The artifact must hold `event.json`, `ci-failed-targets.json` and `bep.json`, and none of `build.json`, `test-build.json`, `go-work-sum-bep.json`, `ci-failed-targets-test-build.json` or `ci-failed-targets-guard.json`.
     It may also hold `ci-failed-targets-build.json`, which `ci-build-and-test.sh` writes for the build phase beside the record, whatever command the stream holds: where that file is there, its `termination` must be `not_started`, and one that states any other ending says another command ran, so the stop is unread.
     Its presence beside a stream of either command is ordinary; what it states is what decides.
     After a lone `build` that let no test start, `ci.yaml` renames that stream to `bep.json` and writes its one record as `ci-failed-targets.json`, so no build record stands beside it.
     The `ci` of a pull request runs one `bazel test`.
     A stream of one `bazel build` is also one command, and step 6 reads it the same way.
     An artifact that also holds a stream or a record of another command, such as `test-build.json`, `go-work-sum-bep.json` or their records, came from a job of another shape, and its stop is unread.
     Read `bep.json` as step 6 says before the record decides anything: a stream that does not read as one invocation leaves the stop unread, whatever the record names.
     The record must name this run and attempt in `run_id`, as `<owner>/<repository>/<run>/<attempt>/<job>`, and state `version` 1.
     The record must be there and must parse. A record that is missing or unreadable, or that states anything the stream denies, is unread.
     `failed_targets` must be there and empty; a record that names a failed target is an ordinary failure whatever the stream shows, so go to step 8, and a record that states no `failed_targets` list at all is unread.
     `termination` must be `timed_out`, which the step’s own budget leaves, or `interrupted`, which a deadline that ends the phase before `ci.yaml` writes the exit leaves.
     `exited` with an `exit_code` other than 0 is an ordinary failure, so go to step 8; `exited` with 0, and every other `termination`, is unread.
     `events_read` must be `true`, and `command` must be the command of the stream’s `started` event, which is `build` or `test`.
     A stopped command does not exit of itself, so a record that states `exit_code` 0 beside `timed_out` or `interrupted` is unread.
     A record of a stop states either no `exit_code` or one a stop leaves — 8, 124, 137 or 143 — and one that states any other code, 0, 1 or 139 for a crash among them, is unread.
  6. Read `bep.json` from the same artifact.
     It must hold exactly one invocation: one `started` event, whose command is `build` or `test` and whose start time, where it states one, must parse, and no more than one `finished` event.
     Either command can be the stop: a stream of one `build` command is read the same way as one of one `test` command, and one `bazel test` builds what it runs, so a `test` stream needs no build stream of its own.
     `stopped_at` is the length in bytes the stream had at the stop: `ci.yaml` snapshots the stream before its cleanup, because Bazel can outlive the step and the cleanup can make the stream report failures the command did not have.
     The record must state that bound: `ci.yaml` writes `stopped_at` only where it saved that length, so a record whose `stopped_at` is null counted no event of this stream, and its stop is unread.
     Your read of the artifact gives the stream's events, not its bytes, so a stated bound is what you check here, and the events this read gives are the stream: the merge bot compares the bound with the stream's own length, and a stream shorter than its bound is unread to the bot.
     Read it line by line, where a line ends with a newline: a last line cut short without one is not read, and is not a failure.
     Each line read must be one JSON event, and each test result and test summary must carry a status.
     The stream may not show a failed target (an aspect’s failure does not count), a failed action, or a test result or summary with status `FAILED`, `TIMEOUT`, `REMOTE_FAILURE` or `FAILED_TO_BUILD`; each of those is an ordinary failure, so go to step 8.
     An aborted event is allowed only with reason `USER_INTERRUPTED` or `INCOMPLETE`, which is what Bazel writes for what it had not finished when something stopped it; an abort of any other reason is the build’s own failure, so go to step 8.
     The stream must end with no `finished` event, or with Bazel’s finish `INTERRUPTED`, code 8; a stream that finished in any other way is an ordinary failure, so go to step 8.
     Bazel finished of itself there, so nothing stopped the command, and the note names the finish `bep.json` ends with.
     The stream’s options must hold `--repo_env=LEGION_BASE_KIND=pull-request` and `--repo_env=LEGION_BASE_SHA=<base>` with a full commit, and that base must equal `event.json`’s `base`, the base `ci.yaml` gave Bazel.
     A stream that states another base is some other run’s, and ties this stop to a comparison the job did not make, so it is unread.
     These end the read of this `ci`, and each takes one of two ways out.
     A failed target in `failed_targets` or in the stream, a failed action, a failed test, an abort of another reason, a finish other than `INTERRUPTED` code 8, or `exited` with an `exit_code` other than 0, is the run’s own failure: go to step 7, then to step 8.
     A fact the rule needs and cannot read — an artifact that holds the stream or the record of another command, a `ci-failed-targets-build.json` that states an ending, a missing or unreadable `ci-failed-targets.json`, a record with no `failed_targets` list, a record the stream denies, a record of another run or version, a record with no `stopped_at` or with an `exit_code` its stop does not leave, a stream shorter than that bound, an `event.json` of another pull request, or a stream base that `event.json` does not name — leaves the stop unread.
     Go to step 7, then post one `dispatch comment` for this head and attempt that names the full head, the link to the attempt, the completed conclusion, and the fact of the run’s own records that you could not read, and say that the merge bot takes nothing from this run while that fact is unread.
     Say no more than that: an unread fact is not a failed `ci`, so the note states what is missing and makes no judgement of the change.
     If the issue’s comments already hold this unread-stop note for this head and attempt, keep it and post none.
     Then declare the timed wait below, and read the artifact again on the next wake.
  7. Read the run again: its newest attempt must still be the selected one, completed with `failure` at this head.
     Make this read whatever steps 5 and 6 decided, and make it your last read of the `ci`.
     Read no commit and no comparison from GitHub for any step above: `ci.yaml` takes the base it gives Bazel from the first parent of the tested commit, the base branch as it stood when GitHub built that commit, and writes it into `event.json`, so the artifact states it.
     The merge base of `event.json`’s `base_sha` with the current head is the fork point of the branch, and the base of no run.
     If all these conditions hold, continue with the review and staging checks below.
  8. Read the run again to confirm the selected run and attempt are still current.
     If either changed, use the latest result.
     Post one `dispatch comment` for this head and attempt, giving the implementer the full head, the link to the attempt (`https://github.com/cybermonklabs/legion/actions/runs/<run>/attempts/<attempt>`), the completed conclusion and the reason it cannot qualify as a stop.
     If the issue’s comments already hold that note for this head and attempt, keep it and post none.
     End the turn without a `legion` tool call.

  If a GitHub request fails, declare the timed wait below and retry the read on the next wake.

  Send a missing required review to the reviewer, or to the architect where only a person can give it.
  A staging departure comment starts `#<number> at <first 12 characters of the head> left merge bot staging` and holds a `Reason:` line.
  Follow “Diagnosis” and “Return” for a departure of this head with `Reason: the failed test reads a file that this pull request changes`, a `Reason:` that starts `its staging held only it`, or the line `This unit is held until a new head.`
  Read the staging run named in that comment. Leave its jobs as they ran.
  If diagnosis shows that the change did not cause the failure, tell the architect once with the comment, then declare the wait below.
  At each end of that wait, read the comments again, and tell the architect again only if a comment names a different cause or a new head.
  For `Reason: it conflicts with main`, resolve the conflict once `git merge-tree` of the head onto `main`’s tip shows it.
  If it shows none and no staging still holds the pull requests before it, tell the architect once with the comment.
  For `Reason: this stacked pull request does not include its current lower layer`, merge that lower layer as the base.
  A departure with any other `Reason:` and without the line `This unit is held until a new head.`, such as `the staging work was cancelled 3 times`, needs nothing: the bot tests the same head again.
  If the work stays with the merger, call `declare_wait` once with `waiting_on` naming Dispatch’s merge bot and the head.
  Set a `wake_at` to read the issue again and end the turn.
  On each wake, read the issue comments again while the pull request is open.

- **Heavy runs outside the pod and CI:** Run `"$LEGION_REMOTE_TEST" --ref "$commit" --bazel "$label"` with the full pushed commit ID and test label.
  Use `"$LEGION_REMOTE_TEST" --help` for other modes instead of writing a Job runner.

- **After a merge of `main` that touched `bun.lock`**, take one side whole.
  Commit what `bun install` writes only when it holds just the lines that the change explains, `lockfileVersion` has not moved, and no entry names a registry other than npm's.

- **A base merge across a structural move** uses `legion-carry` (`tools/moves/`).
