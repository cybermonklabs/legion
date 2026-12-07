# Captured runner and cancellation policy fixtures

These are shape fixtures of 2026-12-06 and 2026-12-07, outside the scored week of 2026-11-22 to 2026-11-29.
They hold `legion-sim capacity policies` to real actors, targets, refusals and stops of `cybermonklabs/legion` and to real runner labels of both repositories.
They are no fit of the scored week: they give no delay, count or mix of that week's cancels, and every policy written from them names its record, 2026-12-06 to 2026-12-08, as `record_from` and `record_end`.

## Files

The eight files here are the target side of the captured cancellation pairs, copied whole from that capture with its neutralization: the issue key in the pull request's branch became `ACME-1`, and user-entered free text (pull request titles, commit messages, repository descriptions) became `neutralized`.
The public repository, its Apps, commits, workflow paths, run, attempt and job ids, event names, times, conclusions, runner names and labels, and job and step names were kept.
No human user object appeared in these responses, and no key, type or array length was changed.
Each value is compact JSON on its own line; a listing keeps every page in its order, skipped jobs and jobs with no runner or steps included.
Each time is `date -u +%FT%TZ` after its command finished, and each original SHA-256 is that of the command's whole stdout before compaction or neutralization.

| File | Command | Captured UTC | Original SHA-256 |
|---|---|---|---|
| `run-47707008048.json` | `gh api 'repos/cybermonklabs/legion/actions/runs/47707008048'` | 2026-12-07T02:38:36Z | `7a8b4fea9d7aa28b11a53030009f136a344eb182c76bc1926f59f04da4a0887d` |
| `jobs-47707008048.json` | `gh api --paginate 'repos/cybermonklabs/legion/actions/runs/47707008048/jobs?filter=all&per_page=100'` | 2026-12-07T02:38:40Z | `ce444f410626bb93d781a4cd59b324389f40a0d1e4afe2a70e2ddaa914789e0e` |
| `run-47725733999.json` | `gh api 'repos/cybermonklabs/legion/actions/runs/47725733999'` | 2026-12-07T02:38:43Z | `d6fb6738acbc4ecf63472799ce35ee5eacc0f496f0a7791bd10bd2d079c5b769` |
| `jobs-47725733999.json` | `gh api --paginate 'repos/cybermonklabs/legion/actions/runs/47725733999/jobs?filter=all&per_page=100'` | 2026-12-07T02:38:46Z | `3d75ade161a34ea2c0a6795fc51c6edd4695665b4e0eaff4483fb44393f471ce` |
| `run-47727699719.json` | `gh api 'repos/cybermonklabs/legion/actions/runs/47727699719'` | 2026-12-07T02:38:47Z | `77bf237f939ec9ca170afc8534c13e88f4cc118d4412dbac4cba0a9ed0103743` |
| `jobs-47727699719.json` | `gh api --paginate 'repos/cybermonklabs/legion/actions/runs/47727699719/jobs?filter=all&per_page=100'` | 2026-12-07T02:38:51Z | `773512d6529fff20c7deee4bd4b6d710c3cd0b990bf918931ef0b01fb5e03705` |
| `run-47726702534.json` | `gh api 'repos/cybermonklabs/legion/actions/runs/47726702534'` | 2026-12-07T02:38:52Z | `0af43ae731b68b1a60908aadd71da4d1fa6d55049114c3ed261acbd9058fd5e6` |
| `jobs-47726702534.json` | `gh api --paginate 'repos/cybermonklabs/legion/actions/runs/47726702534/jobs?filter=all&per_page=100'` | 2026-12-07T02:38:54Z | `3c5f04f37bf369eeda12cac3a5626c1c6a9d75e73da43a789059876ee456c40f` |

The actor side of the same capture is already under `internal/sim/raw/testdata/captured/github/`, byte for byte as captured, and is read from there rather than copied again: the actor runs and every page of their jobs (`run-<id>.json`, `jobs-actor-<id>.json` for 47708988246, 47708986669, 47726720661 and 47710288684), the extracts of the four actor job logs (`cancel-log-146269995458.json`, `cancel-log-146269988295.json`, `cancel-log-146326592723.json`, `cancel-log-146274141799.json`, each from `gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/<job>/logs`), and the annotations of three cancelled jobs' check runs (`annotations-146265029866.json`, `annotations-146324367019.json`, `annotations-146327568936.json`).
That directory's `CAPTURED.md`, section "Cancellation evidence", names each one's command, capture time and original SHA-256.
The runner policy's labels come from the same pages and from oh-my-pi's captured run and jobs there (`run-oh-my-pi-47613889484.json`, `jobs-oh-my-pi-47613889484.json`).

The capture also read `ci.yaml` at the two heads of pair C; those extracts are not copied: a pull request head's file does not prove the revision a `pull_request` run executed, and the policy evaluates a run's concurrency group only at the revision the capacity input's selection facts prove.

## The pairs and what the policy reads of them

- **S, the started act.** Run 47708988246's `cancel-started` job 146269995458 decided at log line 280 to cancel run 47707008048, the older group of pull request #7500; its call is silent and no line refuses it, and its step `Run .github/scripts/cancel-started-act.sh` ran from 22:16:14 to 22:16:19 and succeeded. The 13 jobs of 47707008048 that ran and were cancelled stopped at 22:16:19: 13 delays of 5 s from the step's start.
- **N, a refused removal.** Run 47708986669's job 146269988295 decided (line 262) and called (line 263) to cancel the same run 47707008048, and GitHub answered 409 (lines 264 and 265). It is a call and no stop, and gives no observation.
- **R, the removal act.** Run 47726720661's job 146326592723 logged `cancelled 47725733999` (line 264) in its step `Cancel the removed group's ci.yaml run`, 01:07:05 to 01:07:19. The 25 jobs of 47725733999 that ran and were cancelled stopped at 01:07:19: 25 delays of 14 s.
- **X, the removal of S's own run.** Run 47710288684's job 146274141799 logged `cancelled 47708988246` (line 264), its step 22:28:48 to 22:29:01. Of the 21 jobs of 47708988246 that ran and were cancelled, 146271490530 stopped at 22:29:01 and the other 20 at 22:29:02: one delay of 13 s and 20 of 14 s.
- **C, GitHub's concurrency cancel.** Job 146327568936 of run 47726702534 (pull request #5781) carries `Canceling since a higher priority waiting request for ci-5781 exists`, and run 47727699719 of pull request #5781's `ci.yaml` was created at 01:14:26, before the first stop at 01:14:32. The policy joins them only where run 47727699719's own `concurrency:` group, evaluated at its proven workflow revision, is `ci-5781`; the fixture input holds no selection facts, so no group of the runs created in that window is proven, and the expected policy names C's target unjoined. `provenConcurrencyInput` (`../../cancelpolicy_test.go`) is a controlled row, not a capture: it proves every run at one made-up revision whose `ci.yaml` and `merge-group-removed.yaml` are the head's, where run 47727699719's group evaluates to `ci-5781`, and there the 24 jobs that ran and were cancelled stopped from 01:14:32 to 01:14:56: 24 delays of 6 to 30 s from that creation. Job 146329854245 (`dispatch-browser-pr / merge`) was cancelled while queued, with no runner and no steps: it gives none.

## The fixture capacity input and the expected policies

`capacity-input.json.gz` is assembled from the captured files above by `policyFixtureInput` (`../../cancelpolicy_test.go`) through `capacity.BuildInputs`, over 2026-12-06T00:00:00Z to 2026-12-08T00:00:00Z: `cybermonklabs/legion`'s eight runs with every page of their jobs, each actor log extract kept as the collector keeps a log (its lines at their own numbers, under the whole log's original SHA-256), the three check runs' annotations, and `cybermonklabs/oh-my-pi`'s run and jobs as occupancy.
It was not collected: its source and window digests (64 `a` and 64 `b`) and its producer revision (40 `c`) are placeholders, and it names the gaps a collection would leave, such as the logs of the targets' own `cancel-started` jobs, which were not read.
`runner-policy.json` and `cancellation-policy.json` are what `capacity policies` writes from it:

```sh
"$TMPDIR/legion-sim" capacity policies --capacity-input testdata/policies/capacity-input.json.gz --workload historical \
  --commit fixture --runner-out runner-policy.json --cancellation-out cancellation-policy.json
```

`--commit fixture` is the producer revision the expected files name.
`go test -run '^(TestTheCancellationPolicyIsWrittenFromTheRecord|TestTheRunnerPolicyNamesThePoolAndItsCoverage)$' ./internal/sim/capacity/ -args -update-policies` writes all three again from the captured files; without the flag those tests hold the files to what the captured files make, byte for byte.

The webhook canceller's per-event bound in `../../cancelpolicy.go` was read with `gh api repos/cybermonklabs/legion/pulls/7310` on 2026-12-07, at its head `4796bf3ccf720c8cc9752508be091a05473c513b`: its R6 table's "Shared table, most attempts" (16 calls of a `checks_requested` event, 13 on the core budget and 3 App-JWT; 12 of a `destroyed` event, 9 core). It states no count of content-creating calls.

## The workflow listings

`workflow-listings.json` is `.github/workflows/` of `cybermonklabs/legion` at two commits, as `git ls-tree` listed them in a local clone at 2026-12-07T05:39:27Z, each whole (63 files), rewritten by hand into the JSON of `selection.WorkflowListing` (each file's blob and path, in git's path order):

```sh
git ls-tree 61a03d6be0bc0311414dc208e4d1c4858596ad94 -- .github/workflows/
git ls-tree 2f88cf67c0466d970d7cc575c569e21220f56450 -- .github/workflows/
```

The first commit is the parent of `2f88cf67` (#6266, 2026-11-29), whose tree holds `dequeued.yaml` (blob `775b6a3f9dc90896ecfde5b1e5a83044181cd109`); the second is `2f88cf67`, which deleted it and added `merge-group-removed.yaml` (blob `edc78192a7432c47b14ea9d2acb234a54ff35519`).
`capacity inputs` writes such a listing into the selection facts for each proven workflow revision with its clone; the test rows place two controlled push runs at these commits to read them.

## The controlled pool fixture

`TestTheRunnerPolicyNamesThePoolAndItsCoverage` builds a controlled fixture in memory (`controlledPoolInput`, `../../runnerpolicy_test.go`), not a capture: two neutral repository names, `acme/infra` with one job and `acme/builds` read for occupancy, and a hand-written pool of 40 slots the input declares for both.
It stands for a second repository's pool declared from that repository's own evidence; its pool's `evidence` says `controlled fixture`, so every policy written from it says so.
