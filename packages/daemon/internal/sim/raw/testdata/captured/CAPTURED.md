# Captured samples for `legion-sim`

Real output of each system a recorded window is read from, read once and neutralized for a public repository.
Every path below is relative to `packages/daemon/internal/sim/raw/testdata/captured/`.
`TestTheParsersReadEveryCapturedShape` (`captured_test.go`) reads every file here with the parser of its route and holds it to the reading written out by hand from the file, so a file added here needs its row there.
`TestEveryCapturedShapeHasItsReading` fails for a file with no row, a row with no file, and each entry of `Routes` (`routes.go`) that no file here holds.

## Placeholders

- `<daemon filter>`: the Cloud Logging filter of the daemon's own container (resource type, namespace, container and pod app label of the deployment).
- `<launcher filter>`: the Cloud Logging filter of the launcher's container of the project's issue pods.
- `<project>`: the cloud project that holds the logs.
- `<KEY>` and `<seq>`: the source issue and the place in its log of the event kept; the file names the neutral key it became.
- `$DISPATCH_URL`, and the Dispatch token sent on stdin as the `Authorization: Bearer` header (`-H @-`).

## Copied from the replay

These files are the replay's (`packages/daemon/internal/replay/testdata/` at commit `f845b19325b5`, which `main` does not hold), copied with their neutral keys; that tree's `captured/CAPTURED.md` and `signals/README.md` give each one's command and capture time (2026-11-21 to 2026-11-25).

- `log/*.json` but the files of the sections "New: the daemon's lines" and "Written from the releases' source": 53 daemon lines, each a one-entry array of `{timestamp, jsonPayload}`.
- `events/*.json` but the three of the next section: 11 events of issues' logs, each a one-event array.
- `github/commits.json`: a page of the commit listing of `main`.
- `launcher/memory-guard.json`, `provider/minutes.jsonl`, `dispatch/settings-events.json` and `dispatch/attribution-events.json`.

The replay's `github/timeline-{5150,4922,4910}.json` cut every event of a kind the replay did not read to its `event` member, commits and reviews among them, which no answer of GitHub's holds.
This reader reads commits and reviews, so those three were read again on 2026-12-01 (21:10:23Z, 21:10:25Z, 21:10:27Z) with the command of the GitHub section and neutralized as the new files are.

The copies keep the replay's maps, and the new files are under a map of their own: `ACME-1` of a copy and `ACME-1` of a new file can name two different issues.

## Neutralizing the new files

Each new file was neutralized by a script kept off the repository, with its map, changing values only: every key, type and array length is the captured one.

- Each issue key became `ACME-<n>` under one map, in keys, branch names, claim tokens (`legion-acme-acme-<n>-<role>`), pod names, session titles and paths; the project became `ACME`.
- Each person's email became `person-<n>@example.invalid`, the person's GitHub login `person-<n>` with its user id, node id and avatar, a person's name in a commit `person`, and the agent App named after a person `person-agent[bot]`.
- Private repositories became `acme/repo-<n>`, the cloud project `acme-project`, a machine `machine-<n>`, and each uuid `00000000-0000-4000-8000-<n>`.
- Free text became `text <n>`: titles, questions, options, bodies, summaries, a pause's reason and a session title outside Legion; a commit message became its conventional prefix, `captured commit message` and its squash suffix; a commit's signature and signed payload became `neutralized`.
- In a timeline, every string of an event of a kind the reader does not keep became `neutralized`, but its `event` and its times.
- GitHub's merge queue App, Legion's own Apps (`legion-implementer[bot]`, `legion-reviewer[bot]`), the public repository `cybermonklabs/legion` and its commits and pull request numbers keep their names.

## New: the daemon's lines

```sh
gcloud logging read '<daemon filter> AND jsonPayload.msg="<msg>"' --limit=1 --format=json --freshness=30d --project=<project> \
  | jq '[.[] | {timestamp, jsonPayload}]'
```

The leak check's line was read with `jsonPayload.msg:"daemon: the deployment leak check is"`.

| File | msg | Captured |
|---|---|---|
| `log/pause-began.json` | `pause: the project is paused` | 2026-12-01T20:45:56Z |
| `log/pause-ended.json` | `pause: the project is resumed` | 2026-12-01T20:46:03Z |
| `log/daemon-opening-store.json` | `daemon: opening the store; …` | 2026-12-01T20:46:08Z |
| `log/daemon-leak-check.json` | `daemon: the deployment leak check is configured: …` | 2026-12-01T20:46:13Z |
| `log/workflow-parent-waits-on-children.json` | `workflow: a parent waits on its open children` | 2026-12-01T20:46:19Z |
| `log/workflow-parent-children-finished.json` | `workflow: a parent's open children are finished, …` | 2026-12-01T20:46:39Z |
| `log/supervise-launch-failed.json` | `supervise: launch failed` | 2026-12-01T20:46:44Z |
| `log/workflow-guard-kill-told.json` | `workflow: the role whose process the memory guard ended is told why` | 2026-12-01T20:46:49Z |
| `log/workflow-production-check-closed.json` | `workflow: production check closed` | 2026-12-01T20:46:54Z |
| `log/supervise-pod-started.json` | `supervise: started a role's process in its issue pod`, an issue pod's start | 2026-12-01T20:46:59Z |
| `log/outbox-idle-pod-released.json` | `outbox: released the idle pod of an issue, …`, its idle release | 2026-12-01T20:47:04Z |

No deployed daemon writes the lines of the spec's R9 yet, so each was captured from the test of the release branch that writes it, in a copy of that branch (`git archive <head> | tar -x`) with `LEGION_TEST_PG_DSN` set and one `t.Logf` of the test's log buffer added in the copy, which was deleted after.
The merge-state read was captured at that branch's head `d05166a6d477`; the two pass lines were captured again at this branch's head, where a parent moved into `awaiting_children` gives its slot back with the reason `children_wait`.
The two pass lines of the reasons `root_readmitted` and `p0_bound` were captured the same way at the head that added them.
Their tests key their issues `LEGION-<n>`, which this repository allows, so the two files hold the keys the tests wrote, as `log/workflow-merge-state-read.json` does.

```sh
GOMAXPROCS=2 GOGC=20 go test -p=1 -count=1 -v -run '^(TestAPassThatMovesASlotWritesOneRecordLine|TestAPassThatStopsAStartedParentTakesItsSlotBackForTheChildrenWait)$' ./internal/admit/
GOMAXPROCS=2 GOGC=20 go test -p=1 -count=1 -v -run '^(TestAReadmissionDuringAPauseRecordsTheSlotsItTakesBack|TestAP0IssueHeldAtTheBoundIsPassedOverForTheBound)$' ./internal/admit/
GOMAXPROCS=2 GOGC=20 go test -p=1 -count=1 -v -run '^TestEachReadOfAMergeStateIsLoggedWithItsHeadAndBase$' ./internal/workflow/
```

| File | msg | Captured |
|---|---|---|
| `log/admission-pass-moved-slots.json` | `admission: a pass moved slots`, the line of the pass that passes over candidates | 2026-12-02T05:12:25Z |
| `log/admission-pass-children-wait.json` | the same msg, the line of the pass that takes a started parent's slot back for its open children | 2026-12-02T05:12:26Z |
| `log/admission-pass-root-readmitted.json` | the same msg, the line of the release of every slot of a tree whose own root is admitted again while its project is paused | 2026-12-02T09:58:46Z |
| `log/admission-pass-p0-bound.json` | the same msg, the line of the pass that passes a P0 candidate over because the P0 holders have reached the bound | 2026-12-02T09:58:46Z |
| `log/workflow-merge-state-read.json` | `workflow: GitHub's merge state of a pull request was read`, the line of a read of a head the record has left | 2026-12-01T20:23:35Z |

No log store took these five in, so each is a one-entry array of `{jsonPayload}` with no timestamp.

## Written from the releases' source

The recorded releases word the teardown of an issue's pod in two lines that later releases replaced, and no file above holds either; nor does any hold the later wording of the release of a pod no role can use, which `main` writes since 2026-12-01.
Each of these three files was written from the release's own log call, in `releaseIssue` of `packages/daemon/internal/daemon/outbox.go`, and was read from no log store: its msg and its attributes are the call's, in the order the daemon's JSON handler writes them, with neutral keys and a moment of the fixtures' day.

| File | msg | Log call |
|---|---|---|
| `log/outbox-idle-pod-released-recorded-releases.json` | `outbox: released the idle pod of an issue; its roles resume in the same sessions at the next wake` | `legion-v19.57.3` line 1899, `legion-v20.42.5` line 2682, `legion-v22.14.1` line 3244 |
| `log/outbox-pod-no-role-can-use-released.json` | `outbox: released the pod of an issue no role can use; the release suspended no role, so no session is waiting for a wake` | `legion-v19.57.3` line 1886, `legion-v20.42.5` line 2669, `legion-v22.14.1` line 3231 |
| `log/outbox-pod-no-role-can-use-released-later.json` | `outbox: released the pod of an issue no role can use; the release suspended no role, and a role that a pause or an earlier release stopped comes back at its own next wake, in a new pod` | `main` at `c8826048`, line 4962 |
| `log/admission-handover.json` | `admission hand-over` | `legion-v22.14.1`, `packages/daemon/internal/admit/admit.go:1171` (`Admission.applyObservation`) |
| `log/admission-orphan.json` | `admission orphan` | `legion-v22.14.1`, `packages/daemon/internal/admit/admit.go:1187` (`Admission.applyObservation`) |

The idle release's line carries `issue`, `tree`, `generation` and `bundle`, the bytes of the workspace bundle it saved.
The other two carry `issue`, `tree`, `generation`, `sandbox`, the Sandbox the teardown deleted, and `claims`, each claim's role and state as the text `store.ClaimStates` marshals to (`role=state`, space separated).
Each is a one-entry array of `{jsonPayload}` with no timestamp, as the lines above that no log store took in are.

The two handover samples were also written from the native calls, not captured from a log store.
The table's line numbers match `legion-v22.14.1` (`bafd3618eb58722419c77f34174c1b77525c891b`).
They retain the messages, attribute names and types, with neutral issue keys and a fixture timestamp.
The handover sets `Issue.HandedOverFrom` in `readmit`; promotion clears it without necessarily logging a fresh slot grant.
A later own-tree phase move establishes only that promotion has already occurred, not its exact time.

The queued-decision samples (`log/workflow-queued-person-decision.json` and `log/workflow-queued-session-decision.json`) were written from the `legion-v19.57.3` (`9542c6fbbecd184ccee73523ab3defa39d6cf23a`) calls in `workflow/parked_decision.go:40` and `:47`, with the observed times and attributes retained in the classification evidence packet.
They are not fresh log-store captures.
The messages and attribute types follow those emitters, with neutral decision identities; both emit only when `record.WaitsForSlot` holds.

The following eleven samples were also written from the tags' own log calls, not read from a log store.
They retain each call's message and attribute names and types, with neutral UIDs and a moment of the fixtures' day.
The supervisor calls are in `packages/daemon/internal/daemon/podupdate.go`; the runtime calls are in `packages/daemon/internal/runtime/sandbox/drift.go`.

| File | Function | Log call at each tag |
|---|---|---|
| `log/runtime-pod-replaced.json` | `ReplacePod` | `legion-v19.57.3`:368, `legion-v20.42.5`:461, `legion-v22.14.1`:452 |
| `log/runtime-issue-pod-replaced.json` | `ReplaceIssuePod`, through `replaceRoundPod` | first written by `legion-v22.21.1`:522, the issue passed at :484; `main` at `b187459f`:881, the issue passed at :744; no such call in `legion-v22.16.2` or earlier |
| `log/supervise-pod-absent.json` | `endRoundOverAGonePod` | `legion-v19.57.3`:994, `legion-v20.42.5`:1017, `legion-v22.14.1`:1233 |
| `log/supervise-round-pod-replaced-earlier.json` | `replacePodForRound` | `legion-v19.57.3`:521 |
| `log/supervise-round-pod-replaced.json` | `replacePodForRound` | `legion-v20.42.5`:639, `legion-v22.14.1`:822 |
| `log/supervise-round-pod-gone-earlier.json` | `reconcileIssuePodUpdate` | `legion-v19.57.3`:191 |
| `log/supervise-round-pod-gone.json` | `reconcileIssuePodUpdate` | `legion-v20.42.5`:192, `legion-v22.14.1`:291 |
| `log/supervise-round-sandbox-pod-gone.json` | `podlessRound` | `legion-v20.42.5`:916, `legion-v22.14.1`:1121; no such call in `legion-v19.57.3` |
| `log/supervise-round-pod-lost-work.json` | `podWentWithoutItsRound` | `legion-v19.57.3`:963, `legion-v20.42.5`:986, `legion-v22.14.1`:1197 |
| `log/supervise-round-pod-kept-volume.json` | `podWentWithoutItsRound`, where the issue's next launch keeps its volume | `legion-v22.16.2`:1293, `main` at `b187459f`:3646; no such call in `legion-v22.14.1` or earlier |
| `log/supervise-round-pod-all-answered.json` | `endRoundOverAGonePod` | `legion-v19.57.3`:1003, `legion-v20.42.5`:1026, `legion-v22.14.1`:1242 |

The round's `pod:<UID>` names the pod that ended.
The `pod` or `sandboxPod` attribute can instead name its replacement, as the two `round-pod-gone` samples, the lost-work sample and the kept-volume sample do.
The runtime calls name the ended UID in `pod`, and the issue through `claim` (`ReplacePod`) or as `issue` (`ReplaceIssuePod`, of a pod no claim records a process in).
The absence call with no round names the ended UID in `pod`.
Each sample is a one-entry array of `{jsonPayload}` with no export timestamp.

The five samples of the daemon's conflict and delivery-rank decision lines were written from the source of cybermonklabs/legion#9028 at its head `4557a809` (`4557a809cfb5cf421b8e3c9c58cc96b7fa62d8d6`), which no release holds yet, and were read from no log store.
Each holds its call's msg and attributes in the order the daemon's JSON handler writes them, with neutral keys, heads and base commits written as one digit forty times, and a moment of the fixtures' day; an absent value is a missing key, as the daemon writes it.
The conflict rule's sample is the line of a merge-state read; the line of a phase entry carries its keys less `read`, `rules`, `green` and `reviewer`, which that evaluation never has.
The rank state's sample at a start names an unread state, beside the decision the record keeps with it.
Each is a one-entry array of `{jsonPayload}` with no export timestamp.

| File | msg | Log call at `4557a809`, and the function that builds its attributes |
|---|---|---|
| `log/workflow-conflict-rule-evaluated.json` | `workflow: the conflict rule was evaluated` | `packages/daemon/internal/workflow/decision_lines.go:296` (`Engine.logConflictRule`), called by `review.go:378` (`Engine.mergeability`); `conflictRuleAttrs`, `decision_lines.go:126` |
| `log/workflow-phase-entry-conflict-state.json` | `workflow: the conflict state at a phase entry` | `packages/daemon/internal/workflow/decision_lines.go:343` (`Engine.logPhaseEntry`); `phaseEntryConflictAttrs`, `decision_lines.go:192` |
| `log/admission-rank-decision-taken.json` | `admission: a delivery rank decision was taken` | `packages/daemon/internal/admit/rank.go:373` (`Admission.applyRankRead`); `rankTakenAttrs`, `rank_lines.go:77` |
| `log/admission-rank-unread.json` | `admission: the delivery rank is unread` | `packages/daemon/internal/admit/rank.go:147` (`Admission.putRankUnread`), and `:137` for an answer set aside that writes nothing; `rankUnreadAttrs`, `rank_lines.go:88` |
| `log/admission-rank-state-at-start.json` | `admission: the delivery rank state at the daemon's start` | `packages/daemon/internal/admit/rank.go:300` (`Admission.observeRank`); `rankStartAttrs`, `rank_lines.go:102` |


## New: Dispatch

```sh
printf 'Authorization: Bearer %s\n' "$(cat <dispatch token file>)" | curl -sS -H @- "$DISPATCH_URL<route>"
```

| File | Route | Captured |
|---|---|---|
| `dispatch/events-log-page.json` | `/api/v1/events/log?after=767166&limit=2`, a settings event and an approval | 2026-12-01T20:42:17Z |
| `dispatch/issues-page.json` | `/api/v1/issues?project=<project>&limit=2&offset=0` | 2026-12-01T20:42:23Z |
| `dispatch/issue.json` | `/api/v1/issues/<KEY>`, the first issue of the page | 2026-12-01T20:42:38Z |
| `events/ask-opened-asked-of.json` | `/api/v1/issues/<KEY>/events?limit=200&after=<seq − 1>`, an `ask.opened` that carries `asked_of` | 2026-12-01T21:01:09Z |
| `events/ask-asked-of.json` | the same, the `ask.asked_of` event that hands that ask to a person | 2026-12-01T21:01:09Z |
| `events/issue-updated-resolved-priority.json` | the same, an `issue.updated` whose `resolved_priority` comes from its new parent | 2026-12-01T21:01:21Z |

Each event file is `jq '[.[] | select(.seq==<seq>)]'` of the page.
Of 757 `ask.opened` events of the project's latest 1,600 issues, every one carries `asked_of` as null; a person is named by the `ask.asked_of` event, of which the same issues hold one.

## New: GitHub

```sh
gh api '<route>'                                    # a page or an object
gh api '<route>?per_page=100' --paginate            # a timeline
gh api -i '<route>'                                 # a refused read, with its headers
```

| File | Route | Captured |
|---|---|---|
| `github/repository-renamed.json` | `repos/<the name the repository was renamed from>`, read as `gh api repos/<old name> --jq '{full_name}'`: one field, the one the parser reads, and GitHub's redirect followed. The two names are neutralized against the rule above, the old one to `acme-old/repo-1`, which the file does not hold, and the one the answer gives to `acme/repo-1` | 2026-12-02T06:14:58Z |
| `github/runs-merge-group.json` | `repos/cybermonklabs/legion/actions/runs?event=merge_group&created=2026-11-23T15:09:00Z..2026-11-23T15:10:45Z&per_page=100`, a failed group and a passed one | 2026-12-01T20:45:07Z |
| `github/runs-pull-request.json` | `repos/cybermonklabs/legion/actions/runs?event=pull_request&created=2026-11-30T07:00:00Z..2026-11-30T09:00:00Z&head_sha=6f42a9a65dba5050eb19d746daaff2e3052dcaed&per_page=100`, the runs of one head | 2026-12-01T20:45:13Z |
| `github/rules-branch-main.json` | `repos/cybermonklabs/legion/rules/branches/main` | 2026-12-01T20:45:22Z |
| `github/ruleset.json` | `repos/cybermonklabs/legion/rulesets/12331919` | 2026-12-01T20:45:23Z |
| `github/ruleset-history-refused.http` | `repos/cybermonklabs/legion/rulesets/12331919/history`, refused (403) | 2026-12-01T20:45:24Z |
| `github/ruleset-version-refused.http` | `repos/cybermonklabs/legion/rulesets/12331919/history/1`, refused (403) | 2026-12-01T20:45:45Z |
| `github/commit-pulls.json` | `repos/cybermonklabs/legion/commits/29147baa110ec2af7cc33300446281efa97c303d/pulls`, the merge of #6366 | 2026-12-01T20:45:24Z |
| `github/pull.json` | `repos/cybermonklabs/legion/pulls/6366` | 2026-12-01T20:45:25Z |
| `github/timeline-6366.json` | `repos/cybermonklabs/legion/issues/6366/timeline`: removed after a head push, removed after its group's check failed, merged, and reviews on its heads | 2026-12-01T20:45:26Z |
| `github/timeline-6469.json` | `repos/cybermonklabs/legion/issues/6469/timeline`: removed by a person, then merged | 2026-12-01T20:45:27Z |
| `github/timeline-3769.json` | `repos/cybermonklabs/legion/issues/3769/timeline`: an approval a `review_dismissed` event dismissed 23 seconds after it, the approval of the same head that followed, then merged | 2026-12-06T16:11:30Z |

`timeline-6366.json` and `timeline-6469.json` were found with GitHub's GraphQL search of the pull requests updated from 2026-11-20 for their merge queue events and `RemovedFromMergeQueueEvent.reason`.
`timeline-3769.json` was found by its `review_dismissed` event among the timelines a collection of a recorded window had read, and was read again with the command above.
The reader keeps a `review_dismissed` event as the time of its review's dismissal, so its strings were kept as the rest of a kept event's are, its dismissal message becoming `text <n>`.

The ruleset's history and its versions could not be read.
GitHub refuses both to the pod's token and to the broker's `GITHUB_ADMIN_READ` (`agent-secrets GITHUB_ADMIN_READ --target cybermonklabs/legion -- sh -c '…curl…'`, the same 403 at 2026-12-01T20:14:38Z), and names `X-Accepted-GitHub-Permissions: administration=write`, which no credential of the collection holds.
So the two refusals are the captures of those routes, and `ParseRulesetHistory` and `ParseRulesetVersion` read the envelope GitHub's documentation gives around the ruleset `github/ruleset.json` holds.

## Kinds with no line in 30 days

Read with `--freshness=30d` on 2026-12-01 over the daemon's own lines, each returned an empty array, so the reader keeps none of them and no file holds them:

- `workflow: a closed tree's member joined a live tree`
- `workflow: a phase is held`
- `supervise: the session store could not answer this start; …`
- `supervise: the role's system prompt is too large to launch; …`
- `workflow: a memory guard kill names an issue the daemon does not record, so no role is told`

The reader's trace alone reads the first of them where a raw log holds it (`traceLogKinds` in `log.go`); no collection keeps it.
