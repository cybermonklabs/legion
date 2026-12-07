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
- GitHub's merge queue App, Legion's own Apps (`legion-implementer[bot]`, `legion-reviewer[bot]`), the public repositories `cybermonklabs/legion` and `cybermonklabs/oh-my-pi`, and their commits, workflow paths, run/job IDs and pull request numbers keep their names.
  The generic dismissed-review shape below also keeps its actual public source, `openssl/openssl`.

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

The idle release's line carries `issue`, `tree`, `generation` and `bundle`, the bytes of the workspace bundle it saved.
The other two carry `issue`, `tree`, `generation`, `sandbox`, the Sandbox the teardown deleted, and `claims`, each claim's role and state as the text `store.ClaimStates` marshals to (`role=state`, space separated).
Each is a one-entry array of `{jsonPayload}` with no timestamp, as the lines above that no log store took in are.

The following nine samples were also written from the tags' own log calls, not read from a log store.
They retain each call's message and attribute names and types, with neutral UIDs and a moment of the fixtures' day.
The supervisor calls are in `packages/daemon/internal/daemon/podupdate.go`; the runtime call is in `packages/daemon/internal/runtime/sandbox/drift.go`.

| File | Function | Log call at each tag |
|---|---|---|
| `log/runtime-pod-replaced.json` | `ReplacePod` | `legion-v19.57.3`:368, `legion-v20.42.5`:461, `legion-v22.14.1`:452 |
| `log/supervise-pod-absent.json` | `endRoundOverAGonePod` | `legion-v19.57.3`:994, `legion-v20.42.5`:1017, `legion-v22.14.1`:1233 |
| `log/supervise-round-pod-replaced-earlier.json` | `replacePodForRound` | `legion-v19.57.3`:521 |
| `log/supervise-round-pod-replaced.json` | `replacePodForRound` | `legion-v20.42.5`:639, `legion-v22.14.1`:822 |
| `log/supervise-round-pod-gone-earlier.json` | `reconcileIssuePodUpdate` | `legion-v19.57.3`:191 |
| `log/supervise-round-pod-gone.json` | `reconcileIssuePodUpdate` | `legion-v20.42.5`:192, `legion-v22.14.1`:291 |
| `log/supervise-round-sandbox-pod-gone.json` | `podlessRound` | `legion-v20.42.5`:916, `legion-v22.14.1`:1121; no such call in `legion-v19.57.3` |
| `log/supervise-round-pod-lost-work.json` | `podWentWithoutItsRound` | `legion-v19.57.3`:963, `legion-v20.42.5`:986, `legion-v22.14.1`:1197 |
| `log/supervise-round-pod-all-answered.json` | `endRoundOverAGonePod` | `legion-v19.57.3`:1003, `legion-v20.42.5`:1026, `legion-v22.14.1`:1242 |

The round's `pod:<UID>` names the pod that ended.
The `pod` or `sandboxPod` attribute can instead name its replacement, as the two `round-pod-gone` samples and the lost-work sample do.
The runtime call names the ended UID in `pod` and the issue through `claim`.
The absence call with no round names the ended UID in `pod`.
Each sample is a one-entry array of `{jsonPayload}` with no export timestamp.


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
| `github/runs-all-events.json` | `repos/cybermonklabs/legion/actions/runs?created=2026-12-06T09:58:00Z..2026-12-06T10:36:00Z&per_page=100`, all eight pages, 736 runs and 17 distinct (workflow path, event) classes | 2026-12-06T19:03:14Z |
| `github/jobs-legion-47635913693.json` | `repos/cybermonklabs/legion/actions/runs/47635913693/jobs?filter=all&per_page=100`, both pages, 111 jobs | 2026-12-06T19:04:38Z |
| `github/jobs-oh-my-pi-47613889484.json` | `repos/cybermonklabs/oh-my-pi/actions/runs/47613889484/jobs?filter=all&per_page=100`, one page, 71 jobs | 2026-12-06T19:04:38Z |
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

### Capacity inventory capture

```sh
gh api --paginate 'repos/cybermonklabs/legion/actions/runs?created=2026-12-06T09:58:00Z..2026-12-06T10:36:00Z&per_page=100' --slurp
```

The command finished at the time in the row above.
It returned eight page objects, each with `total_count: 736`, holding 100, 100, 100, 100, 100, 100, 100 and 36 runs.
The file stores those real page objects in order, one compact JSON object per line, without the `--slurp` outer array.
No run was filtered, synthesized or deduplicated, and no page's keys, types or array lengths were changed.
The capacity inventory and the captured-route inventory read every page with `raw.ParseRuns`, including its workflow path and provenance fields.
The all-events route and all eight pages have a parser reading in `captured_test.go` and `capacitycaptured_test.go`.

The nine observed event counts are: `delete` 6, `merge_group` 5, `pull_request` 386, `pull_request_review` 141, `pull_request_target` 133, `push` 57, `schedule` 1, `workflow_dispatch` 6 and `workflow_run` 1.
The 17 distinct (workflow, event) classes are inventoried from the captured paths, not from today's workflow files.

The runner-label inventory also reads these real job listings:

```sh
gh api --paginate 'repos/cybermonklabs/legion/actions/runs/47635913693/jobs?filter=all&per_page=100' --slurp
gh api --paginate 'repos/cybermonklabs/oh-my-pi/actions/runs/47613889484/jobs?filter=all&per_page=100' --slurp
```

The timestamp records the completion of these two commands in sequence, not a per-request response time.
`github/jobs-legion-47635913693.json` holds 100 + 11 jobs, with labels `ubuntu-24.04` and `ubuntu-24.04-arm`.
`github/jobs-oh-my-pi-47613889484.json` holds 71 jobs, with labels `macos-15`, `ubuntu-22.04`, `ubuntu-24.04` and `windows-2025`.
Like the runs capture, these files retain every page in order, one compact object per line, without the `--slurp` outer array.
No job was filtered or synthesized; every page's keys, types and array lengths are unchanged.
Job and step names, timing, conclusions and runner labels are retained.
The job route and both complete listings have parser readings through `raw.ParseJobs`.
`TestEveryRunnerLabelHasAPoolDecision` reads every captured job's labels, including jobs that never acquired a runner; actual occupancy selection belongs to the later job model.


These three captures use one neutralization map.
Issue keys in branch names and refs became `ACME-<n>`.
People and person-named Apps became `person-<n>`, with neutral numeric IDs, node IDs and `example.invalid` URLs; commit author names/emails became `person` and `person@example.invalid`.
Private repositories became `acme/repo-<n>`.
Free-text titles, descriptions, bodies, commit messages and signatures became `neutralized`; empty and null values retained their shape.
Public repository, workflow, commit, run, attempt and job identities, event names, timestamps, statuses, conclusions, runner labels and pagination counts were retained.
Only the requested JSON response bodies were captured; no token, request header, job log or session transcript was read.

### Capacity collection shapes

These are further real response shapes, not a recorded workload assembled from these unrelated requests.
Each list command used `gh api --method GET --paginate --slurp '<route>'`; each object command used `gh api --method GET '<route>'`.
The two owner-supplied historical responses below used `--paginate` without `--slurp`.
Files retain the chosen complete page objects or arrays in their original order, one compact JSON value per line.
Values were neutralized with the rules above; page keys, types and array lengths were retained.
Private placeholder identities are local to each capture batch, so `person-1` from different batches is not an identity join.
These captures are parser examples, not approval or workload evidence across those batches.

| File under `github/` | Actual route | Captured UTC |
|---|---|---|
| `pulls-census.json` | `repos/cybermonklabs/legion/pulls?state=all&base=main&sort=updated&direction=desc&per_page=100` | 2026-12-06T19:54:30Z |
| `pulls-inventory.json` | `repos/cybermonklabs/legion/pulls?state=all&sort=created&direction=asc&per_page=100` | 2026-12-06T20:13:26Z |
| `jobs-legion-47635160871.json` | `repos/cybermonklabs/legion/actions/runs/47635160871/jobs?filter=all&per_page=100` | 2026-12-06T19:54:46Z |
| `run-46195915320.json` | `repos/cybermonklabs/legion/actions/runs/46195915320` | 2026-12-06T19:54:47Z |
| `run-45595123202.json` | `repos/cybermonklabs/legion/actions/runs/45595123202` | 2026-12-06T19:54:48Z |
| `checkout-139139044228.json` | `repos/cybermonklabs/legion/actions/jobs/139139044228/logs`, filtered as described below | 2026-12-06T19:54:50Z |
| `check-runs-codeql.json` | `repos/cybermonklabs/legion/commits/e41b52a21a62ce07a409003b0b4d8b02d7ff5fdd/check-runs?per_page=100` | 2026-12-06T19:54:51Z |
| `workflows.json` | `repos/cybermonklabs/legion/actions/workflows?per_page=100` | 2026-12-06T19:54:52Z |
| `activity-main.json` | `repos/cybermonklabs/legion/activity?ref=refs/heads/main&per_page=100` | 2026-12-06T19:55:04Z |
| `activity-pr-merge.json` | `repos/cybermonklabs/legion/activity?ref=refs/heads/main&direction=asc&activity_type=pr_merge&per_page=100` | 2026-12-06T19:55:11Z |
| `runs-oh-my-pi.json` | `repos/cybermonklabs/oh-my-pi/actions/runs?created=2026-12-06T00:00:00Z..2026-12-06T00:10:00Z&per_page=100` | 2026-12-06T19:55:12Z |
| `jobs-large-pr-47635886215.json` | `repos/cybermonklabs/legion/actions/runs/47635886215/jobs?filter=all&per_page=100` | 2026-12-06T19:55:31Z |
| `large-pr-lanes.yaml` | `repos/cybermonklabs/legion/contents/.github/workflows/large-pr-lanes.yaml?ref=2c439512d765dd64a910bdf2e45408e6a3942a1b`, with `-H 'Accept: application/vnd.github.raw'` | 2026-12-06T19:55:32Z |
| `run-oh-my-pi-47613889484.json` | `repos/cybermonklabs/oh-my-pi/actions/runs/47613889484` | 2026-12-06T19:56:59Z |
| `runs-pending.json` | `repos/cybermonklabs/legion/actions/runs?status=pending&per_page=100` | 2026-12-06T19:57:01Z |
| `jobs-rerun-47637618811.json` | `repos/cybermonklabs/legion/actions/runs/47637618811/jobs?filter=all&per_page=100` | 2026-12-06T19:57:11Z |
| `jobs-provenance-46195915320.json` | `repos/cybermonklabs/legion/actions/runs/46195915320/jobs?filter=all&per_page=100` | 2026-12-06T19:57:12Z |
| `jobs-checkout-45595123202.json` | `repos/cybermonklabs/legion/actions/runs/45595123202/jobs?filter=all&per_page=100` | 2026-12-06T19:57:13Z |
| `commits-6097.json` | `repos/cybermonklabs/legion/pulls/6097/commits?per_page=100` | 2026-12-06T19:57:14Z |
| `timeline-4910-capacity.json` | `repos/cybermonklabs/legion/issues/4910/timeline?per_page=100` | 2026-12-06T19:57:16Z |
| `timeline-6097.json` | `repos/cybermonklabs/legion/issues/6097/timeline?per_page=100` | 2026-12-06T19:57:17Z |
| `runs-oh-my-pi-active.json` | `repos/cybermonklabs/oh-my-pi/actions/runs?created=2026-12-06T05:36:00Z..2026-12-06T05:37:00Z&per_page=100` | 2026-12-06T19:58:30Z |
| `permission.json` | `repos/cybermonklabs/legion/collaborators/<login>/permission` | 2026-12-06T20:00:14Z |
| `jobs-large-hold-47679617585.json` | `repos/cybermonklabs/legion/actions/runs/47679617585/jobs?filter=all&per_page=100` | 2026-12-06T20:00:34Z |
| `timeline-7443-capacity.json` | `repos/cybermonklabs/legion/issues/7443/timeline?per_page=100` | 2026-12-06T20:03:00Z |
| `check-runs-early.json` | `repos/cybermonklabs/legion/commits/15c113a7552e1cf4e4a1d46a8fd49b345aed8e1c/check-runs?filter=all&per_page=100`, an ordinary aggregate check after its hold, not an early-post example | 2026-12-06T20:03:12Z |
| `commits-1230-unlinked.json` | `repos/cybermonklabs/legion/pulls/1230/commits?per_page=100` | 2026-12-06T20:11:08Z |
| `timeline-openssl-8479-dismissed.json` | `repos/openssl/openssl/issues/8479/timeline?per_page=100` | 2026-12-06T20:15:38Z |
| `check-runs-reported-44994579769.json` | `repos/cybermonklabs/legion/commits/58f30a673a598aa1a7f8be5d1e7c351cbb149335/check-runs?filter=all&per_page=100` | 2026-12-06T20:30:34Z |
| `jobs-reported-44994579769.json` | `repos/cybermonklabs/legion/actions/runs/44994579769/attempts/1/jobs?per_page=100` | 2026-12-06T20:30:38Z |

The base-filtered census command read 57 pages and 5,640 pull requests; its fixture retains the first complete page, containing open, closed-unmerged and merged pull requests.
The unfiltered inventory command read all 72 pages and 7,182 pull requests; its fixture retains complete pages 1 and 72, containing 100 and 82 pull requests.
That fixture is a two-page shape sample, not a claim that those two non-successive pages form an exhaustive inventory.
The collector retains every page, with each actual request path, Link header, next path and read time, in its atomic `capacity/<repository>/inventory.jsonl`.
GitHub's Link header can name a later page under `/repositories/<id>/pulls` instead of the owner and name (`githubrest.PathUnder` documents that shape); the collector requests that URL as GitHub gives it and keeps it as the page's actual path.
The original unfiltered response digest before neutralization was `7d6e452bcd143c77710bede4829ab7059e7fbc2657429f587306b3b832263f23`.

`activity-main.json` retains all 51 pages and 5,031 transitions, including the all-zero-before branch creation, both force pushes and tips no longer in today's ancestry.
`activity-pr-merge.json` retains all 20 pages and 1,980 entries, including the 2026-02-01T15:17:46Z transition from `18d58c5b` to `b622be5b`.
The base activity was read without `time_period`.
`jobs-legion-47635160871.json` retains both pages and all 107 rows, including queued-cancelled job `146040129003`, whose `started_at` is present but whose runner is empty and steps are absent.
`jobs-rerun-47637618811.json` retains both pages and all 176 rows of attempts 1 and 2.
The pre-existing 111-job capture holds job `146055700627` and its timed merge-group hold from 11:05:02Z to 11:10:06Z.
`jobs-large-hold-47679617585.json` holds job `146177368442` and its approval-time wait from 17:50:58Z to 19:19:18Z.

The two historical run `44994579769` responses were captured by the integration owner and copied whole before neutralization.
The check response's original digest is `09bac627ff375a0e64c3257d359d994c5105e5bfa7e724841b016fd977f31757`; the attempt-jobs response's is `68eb41226f5b64cf4bb96645884c69aec56062011fa41d11fafda248f4141de5`.
Each has one complete page and 80 rows.
The attempt-scoped jobs response is an additional example of the same jobs-list schema, not a claim that the collector sends that attempt route; collection uses one `filter=all` listing per run.
Both listings contain the custom `ci-ok` posts as well as the actual aggregate job.
Check `137122973497`, with `external_id` `ci-ok-post:44994579769`, completed failure at 2026-11-22T06:38:51Z.
The distinct aggregate job `137127486246` ran from 07:00:39Z to 07:00:51Z.
Custom posts have null runner identity and no steps, so they are retained as returned rows but do not count as runner work.
No early aggregate end is inferred from a posted check.

`check-runs-codeql.json` was read with GitHub's default `filter=latest`, as its command shows.
The collector sends `filter=all`, which also returns a head's earlier check runs that have the same name as a later one.
`check-runs-early.json` and `check-runs-reported-44994579769.json` were read with `filter=all`.
All three files are pages of one response schema, and `raw.ParseCheckRuns` reads each of them.

`commits-6097.json` holds linked authors; `commits-1230-unlinked.json` holds real commit `0691b2534ac14b7e969b613d83b1788c93589cb8` with `author: null` and verification reason `no_user`.
The OpenSSL timeline is the actual complete 17-event page of public pull request `openssl/openssl#8479`, not a Legion event or a composite page.
Its dismissed-review event `2203006110` names review `214425837`, state `approved`, at 2019-03-14T10:59:40Z.
It proves the generic GitHub response shape only.
The Legion timelines separately retain draft, label and base-change events, including `convert_to_draft` on #7443 and `base_ref_changed` on #6097.

The one job-log command was `gh api --method GET repos/cybermonklabs/legion/actions/jobs/139139044228/logs`.
Only its three checkout provenance lines, job ID, read time and original SHA-256 were written.
The original log digest is `f0c44ff808ee61f863fbb6d13ced2931499946706d5d315b9b123fe9e7507a61`.
No other log line or full log file was retained.
The raw workflow contents have Git blob SHA `04b3427cad8a9e0a3a98addc52e9d2d84dcf39f3`; their response SHA-256 is `24f9e6d8cc6e66b7c70f61dac7925d4f9d5d35a3212ce66c2f1d3d3d23052e4a`.


## Kinds with no line in 30 days

Read with `--freshness=30d` on 2026-12-01 over the daemon's own lines, each returned an empty array, so the reader keeps none of them and no file holds them:

- `workflow: a closed tree's member joined a live tree`
- `workflow: a phase is held`
- `supervise: the session store could not answer this start; …`
- `supervise: the role's system prompt is too large to launch; …`
- `workflow: a memory guard kill names an issue the daemon does not record, so no role is told`
