# Provenance fixtures

Real GitHub answers the provenance tests read (`provenance_test.go`), each with the command that read it and when.
Paths are relative to this directory.
No file here was synthesized; the rows below say which were neutralized and how.

## Neutralizing

The run reads of 2026-12-07 were neutralized with the rules of `packages/daemon/internal/sim/raw/testdata/captured/CAPTURED.md`, changing values only:
the agent App named after a person became `person-agent[bot]` with id 1 and every other string of its actor object `neutralized`, a person's name and email in a commit became `person` and `person@example.invalid`, the head commit's message became `neutralized`, and the display title of every run but the `delete` run (whose title is the deleted queue branch, a public ref the counterpart tests read) became `neutralized`.
Commit, run, job, workflow path, ref and time values are the captured ones, so each run's provenance is read from what GitHub answered.
The `sha256` of a neutralized file differs from the capture's; the capture's own digest (before neutralizing) is given.

## Read on 2026-12-07

Each time is the capture record's `captured_at`, one per run read; the jobs read of that run was made in the same capture.

| File | Command | Captured UTC | Capture sha256 |
|---|---|---|---|
| `run-47579106172.json` | `gh api repos/cybermonklabs/legion/actions/runs/47579106172` (`schedule`, `ci.yaml`), neutralized | 2026-12-07T00:14:46Z | `0b7968e081e801065d5039dcbe1c0c732a278bb5098f6d685466cad849918061` |
| `run-47646447509.json` | `gh api repos/cybermonklabs/legion/actions/runs/47646447509` (`delete`, `merge-group-removed.yaml`), neutralized | 2026-12-07T00:14:56Z | `6b4a2c532a19f35ea98d476dc7bfa02814b807310b619e544932d13235ffd309` |
| `run-47645731186.json` | `gh api repos/cybermonklabs/legion/actions/runs/47645731186` (`workflow_run`, `image-candidate.yaml`), neutralized | 2026-12-07T00:14:57Z | `3da3187919ceff754ec65b6f59ca34094cec17dfa03d9624e4d2b0562eb32081` |
| `run-45724786186.json` | `gh api repos/cybermonklabs/legion/actions/runs/45724786186` (`pull_request`, `e2e.yaml`), neutralized | 2026-12-07T00:14:58Z | `484e5708abe6a7b4bf5fce349657b5476f96e38af17b76fa39233a8d45ab9d83` |
| `jobs-45724786186.json` | `gh api --paginate --slurp repos/cybermonklabs/legion/actions/runs/45724786186/attempts/1/jobs?per_page=100`, unchanged | 2026-12-07T00:14:58Z | `3e6207df1c142cd9438868ff5612e29f45e294c543d5f7b570d62c5b04625b5d` |
| `run-45724793949.json` | `gh api repos/cybermonklabs/legion/actions/runs/45724793949` (`pull_request`, `tests-closed.yaml`), neutralized | 2026-12-07T00:15:00Z | `e395db4f452d279dcd371fcaef53c0a9bc5595825df0de8b024d57c9d0d76ef6` |
| `jobs-45724793949.json` | `gh api --paginate --slurp repos/cybermonklabs/legion/actions/runs/45724793949/attempts/1/jobs?per_page=100`, unchanged: no job | 2026-12-07T00:15:00Z | `ac4ca6f88083fb59b201f0c3898727c11fb68ff2c33a8851e33c54949912a5d1` |
| `run-45766172009.json` | `gh api repos/cybermonklabs/legion/actions/runs/45766172009` (`pull_request`, `e2e.yaml`), neutralized | 2026-12-07T00:15:01Z | `799909ef9100a3e41c24092288812306795e178654bfffb56d19f078ce0045a5` |
| `jobs-45766172009.json` | `gh api --paginate --slurp repos/cybermonklabs/legion/actions/runs/45766172009/attempts/1/jobs?per_page=100`, unchanged | 2026-12-07T00:15:01Z | `fa93d24293f5ea4a09dbbac73dca16cf0c6b715f6d25e113194564dc0c5a6beb` |
| `run-45722774484.json` | `gh api repos/cybermonklabs/legion/actions/runs/45722774484` (`push`, `release.yaml`), neutralized | 2026-12-07T00:15:02Z | `99537449882b7d470164b4ca33a5873005c4dc6ceeef4ef031804b43a77644a0` |
| `large-pr-lanes-at-0fd24ce0.http` | `gh api --include repos/cybermonklabs/legion/contents/.github/workflows/large-pr-lanes.yaml?ref=0fd24ce05888c56880b4d8dcf5f25f0d73135e49`, which exited 1 with GitHub's 404 and its headers, unchanged | 2026-12-07T00:22:23Z | `a2fa0406a18f51d27d61e5eabcbcd47addc8c3e34ab9141e07f907b1e4d4f693` |
| `commit-2c439512.json` | `gh api repos/cybermonklabs/legion/commits/2c439512d765dd64a910bdf2e45408e6a3942a1b`, unchanged: its message is `Merge 0fd24ce0… into 0df3d306…` and its parents 0df3d306… and 0fd24ce0… | 2026-12-07T00:22:23Z | `9f14fb835f297976d12b7ed30f3c5ed0ebdad6716c28d12ab6c08314ed4f4437` |
| `codeql-521986c7.yaml` | `gh api -H 'Accept: application/vnd.github.raw' 'repos/cybermonklabs/legion/contents/.github/workflows/codeql.yaml?ref=521986c74361c6db9055e103aeb47d3740ff67fc'`, unchanged, 9183 bytes, git blob `b1f275b089356a923af8963300050f87b5199fd3` (the `sha` the contents API returns) | 2026-12-07T01:41:34Z | `7c80f973a4f4ed354f8e87add6e7a6ea8061141b6ed28e2d3228327e366cfd69` |

The schedule run's `referenced_workflows` name `refs/heads/main` at its own `head_sha`, 08971c64…; the delete and workflow_run runs name `head_branch` `main` and `head_sha` 213d0c33…, main's tip.
No job page of those three runs is kept here: their tests read the runs alone.

## Copied from the raw captures

These are copies, byte for byte, of files of `packages/daemon/internal/sim/raw/testdata/captured/github/`, already neutralized there; that directory's `CAPTURED.md` gives each one's route and time, repeated here.

| File | Copied from | Command | Captured UTC |
|---|---|---|---|
| `run-46195915320.json` | `run-46195915320.json` | `gh api repos/cybermonklabs/legion/actions/runs/46195915320` (`pull_request_review`, `large-pr-lanes.yaml`) | 2026-12-06T19:54:47Z |
| `jobs-46195915320.json` | `jobs-provenance-46195915320.json` | `gh api --paginate 'repos/cybermonklabs/legion/actions/runs/46195915320/jobs?filter=all&per_page=100'` | 2026-12-06T19:57:12Z |
| `large-pr-lanes-2c439512.yaml` | `large-pr-lanes.yaml` | `gh api -H 'Accept: application/vnd.github.raw' 'repos/cybermonklabs/legion/contents/.github/workflows/large-pr-lanes.yaml?ref=2c439512d765dd64a910bdf2e45408e6a3942a1b'`, git blob `04b3427cad8a9e0a3a98addc52e9d2d84dcf39f3` | 2026-12-06T19:55:32Z |
| `run-45595123202.json` | `run-45595123202.json` | `gh api repos/cybermonklabs/legion/actions/runs/45595123202` (`pull_request`, `codeql.yaml`) | 2026-12-06T19:54:48Z |
| `jobs-45595123202.json` | `jobs-checkout-45595123202.json` | `gh api --paginate 'repos/cybermonklabs/legion/actions/runs/45595123202/jobs?filter=all&per_page=100'` | 2026-12-06T19:57:13Z |
| `checkout-139139044228.json` | `checkout-139139044228.json` | `gh api --method GET repos/cybermonklabs/legion/actions/jobs/139139044228/logs`, kept as its three checkout lines and the log's sha256 `f0c44ff808ee61f863fbb6d13ced2931499946706d5d315b9b123fe9e7507a61` | 2026-12-06T19:54:50Z |
| `activity-45722774484.json` | the one entry of `activity-main.json` whose `after` is run 45722774484's `head_sha` (id 51896870321, `before` b38d7da9…, `after` 5d3e9b84…, `merge_queue_merge` at 2026-11-25T23:37:15Z), as `jq -c -s '[.[][] \| select(.id == 51896870321)]' activity-main.json` | `gh api --paginate 'repos/cybermonklabs/legion/activity?ref=refs/heads/main&per_page=100'` | 2026-12-06T19:55:04Z |

Run 45595123202's checkout lines fetch `+521986c74361c6db9055e103aeb47d3740ff67fc:refs/remotes/pull/5496/merge`, then print `HEAD is now at 521986c7 Merge 401e2f65… into ac1c9a33…` and that whole commit.

## Read in a clone

Read from a local clone that held both commits, with no transport, at 2026-12-07T02:10:52Z:

| File | Command |
|---|---|
| `release-5d3e9b84.yaml` | `git show 5d3e9b84219b208592b54698029b0c8360aceed1:.github/workflows/release.yaml` (blob `6cc1990ed0173d173f7a47db5c89f395b74a630e`) |
| `push-45722774484-paths.txt` | `git diff --no-renames --name-only b38d7da9582b244958c3445efe2934c221e6c0d2 5d3e9b84219b208592b54698029b0c8360aceed1`: the push's changed paths from its activity entry's `before` and `after`; the check suite's all-zeros `before` is not read |

## Source-(4) rows: `bound-<run>.json`

`TestASelectionIsProvenAcrossEveryPossibleBase` reads one file per real row, written from a clone that holds each run's head:
`bound-45724786186.json` (`e2e.yaml`, `labeled`, head d54aec73… of pull request 5554), `bound-45724793949.json` (`tests-closed.yaml`, same head) and `bound-45766172009.json` (`e2e.yaml`, head 5ce5a3dc…).
Each is one JSON object:

- `run`, `workflow`, `event` (`pull_request`), `action`, `label` (the label the event added, or null), `number`, `head`, `head_branch`, `branch` (the base branch at the event) and `created_at`, from the run read and its pull request's timeline;
- `activity`: every activity entry, as GitHub returned it, of `refs/heads/<branch>` from the last one at or before the head push through the run's `created_at` second, and the head branch's entry whose `after` is the head (`gh api --paginate 'repos/cybermonklabs/legion/activity?ref=refs/heads/<branch>&direction=asc&per_page=100'` and the same for the head branch); where the record lacks the head push, `fork_point` instead: `{"merge_base": git merge-base <head> <branch>, "first_parents": git rev-list --first-parent --reverse --before=<created_at> <branch> ^<merge base>, with the merge base first}`, and null otherwise;
- `candidates`: for each base tip of the bound, `{"tip", "merged_tree": the first line of git merge-tree --write-tree <tip> <head>, "clean": its exit status was 0}`;
- `files`: for each merged tree, each workflow file the selection reads there (the workflow and each local workflow it calls, through their calls) to its blob, `git rev-parse <tree>:<path>`;
- `blobs`: each such blob's bytes, `git cat-file blob <blob>`;
- `controlled`: false.

The test proves each row with no clone, from these answers alone, and holds it to the hand-worked values: `content_proven` with `e2e.yaml` blob 61cc673f… for 45724786186, `content_proven` with `tests-closed.yaml` blob e7080b7b… for 45724793949, and `content_proven` with `e2e.yaml` blob 61cc673f… for 45766172009, whose bound holds one tip, 930a5348….
`selection_determined` (two distinct input sets, one selection) is covered by the test's scratch rows, which are built in a scratch repository and are no observed run.

### The controlled negative: `bound-controlled.json`

A **controlled** input, not an observed run: the captured run and activity of 45766172009, with one competing repository input whose blob changes the selected job set (`controlled`: true).
Its row in this file names the changed input, its old and new blobs, the resulting selection difference, and that the bound and input mutation is controlled.
`TestASelectionIsProvenAcrossEveryPossibleBase` asserts only that its candidates' selections differ (`workflow_revision_ambiguous`, `controlled`); no observed ambiguous run is claimed.

The unrecoverable case stays a scratch run built in the test: a head in no ref of a scratch clone whose push the scratch activity record lacks.

## How the `bound-*.json` files were made

Each file was written from a scratch bare clone `git clone --bare --filter=blob:none --no-tags https://github.com/cybermonklabs/legion.git`, fetched by SHA for each head, with these reads:

- `pulls-of-d54aec73.json`: `gh api repos/cybermonklabs/legion/commits/d54aec73446d862ef7af390521c2bdc092417788/pulls`, at 2026-12-07T02:16:28Z (sha256 `0fb7bb80e307c184cc9b966c6e1ee12e98178e00cb2fd9d591f945b56167024f`).
- `pulls-of-5ce5a3dc.json`: `gh api repos/cybermonklabs/legion/commits/5ce5a3dc7bf6ca77afda449061f8c66dbdf4057d/pulls`, at 2026-12-07T02:16:29Z (sha256 `4f53cda18c2baa0c0354bb5f9a3ecbe5ed12ab4d8e11ba873c2f11161202b945`).
- `pulls-sandbox-await.json`: `gh api 'repos/cybermonklabs/legion/pulls?head=cybermonklabs:fix/sandbox-await-pod-gone-wait&state=all&per_page=100'`, at 2026-12-07T02:16:36Z (sha256 `b0a79a6d867cded4a1bf91c3b98b0742221c6c8a85b0c19bc0fd215bba134acf`).
- `timeline-5554.json`: `gh api --paginate --slurp 'repos/cybermonklabs/legion/issues/5554/timeline?per_page=100'`, at 2026-12-07T02:16:42Z (sha256 `993dcf254d4c30a4330ae8900afe768aa4340b0b14f313fc472999fd53615ce5`).
- `timeline-5641.json`: `gh api --paginate --slurp 'repos/cybermonklabs/legion/issues/5641/timeline?per_page=100'`, at 2026-12-07T02:16:43Z (sha256 `ff632b50ae96036e54059098eb4a426e25647b1aa3513dd3694725ff4cfc1247`).
- `runs-d54aec73.json`: `gh api --paginate --slurp 'repos/cybermonklabs/legion/actions/runs?head_sha=d54aec73446d862ef7af390521c2bdc092417788&per_page=100'`, at 2026-12-07T02:17:32Z (sha256 `42f423c9c3cdcf9b08375d39bb05347189389a81334e8d4a99df28dd2145444d`).
- `activity-fix_freed-port-sites-after-rule.json`: `gh api --paginate --slurp 'repos/cybermonklabs/legion/activity?ref=refs/heads/fix/freed-port-sites-after-rule&direction=asc&per_page=100'`, at 2026-12-07T02:17:54Z (sha256 `d5914cbc2501a6afa94df5f844e1f7bec4c0072d7a18af7952d86e5b3fb8f8e7`).
- `activity-fix_sandbox-await-pod-gone-wait.json`: `gh api --paginate --slurp 'repos/cybermonklabs/legion/activity?ref=refs/heads/fix/sandbox-await-pod-gone-wait&direction=asc&per_page=100'`, at 2026-12-07T02:17:55Z (sha256 `850e0a43575c24cd14549e5a32db9641f0fcddb1779cd5af704d5b05703e66ec`).

`main`'s activity is `raw/testdata/captured/github/activity-main.json` (all 51 pages). Each `activity` entry keeps `id`, `before`, `after`, `ref`, `timestamp` and `activity_type` as GitHub returned them, and the actor is left out.
For each bound tip, `git merge-tree --write-tree <tip> <head>` gives `merged_tree` (its first line) and `clean` (its exit status 0). `git rev-parse <merged tree>:<path>` gives `files`, for the workflow and each local workflow that it calls, and `git cat-file blob <blob>` gives `blobs`.

- `bound-45724786186.json`: PR 5554, head d54aec73, pushed 2026-11-25T23:51:23Z, run created 23:53:54Z. The bound holds one tip, 5d3e9b84. The action is `labeled`. Three `labeled` events, `lane:envoy_go`, `lane:daemon_go_tests` and `lane:envoy_go_checks`, came in the second 23:53:51Z, and three `e2e.yaml` runs (45724786186, 45724786868, 45724787040) were created at 23:53:54Z. The label `lane:envoy_go` is paired with the lowest run id by timeline order. This pairing is inferred: no record names it. None of the three labels is `e2e`, which is the only label that `e2e.yaml`'s `select` job runs for.
- `bound-45724793949.json`: same head, `tests-closed.yaml`, action `closed`. The PR was closed at 23:53:55Z and the run created at 23:53:58Z.
- `bound-45766172009.json`: PR 5641, head 5ce5a3dc, pushed at the branch's creation, 2026-11-26T06:03:30Z, run created 06:08:47Z, action `labeled` with label `lane:daemon_go_tests` (labeled at 06:08:44Z). The bound holds one tip, 930a5348 (05:34:07Z). No `main` entry falls between that tip and 06:11:04Z, so the proof is `content_proven`. The task text expected `selection_determined` with tip fd42f9658, but fd42f9658 is a `main` tip at 08:02:05Z, after the run.
- `bound-controlled.json` (**controlled**): `bound-45766172009.json` plus one controlled `main` entry at 06:05:00Z to tip `c0b808da189036d84698abef93b154600a47b0fc`, whose controlled merged tree `c14002e5c47c5fb37dc5840e9db664a1e58e5ab8` holds `e2e.yaml` as blob `4476f4672c34cf26f2c2793d97e299f3ff0cb172`. That blob is the real blob 61cc673f with line 49 changed from `types: [labeled]` to `types: [opened]`, so the controlled candidate starts no run where the real one starts a run whose jobs skip. The tip, the tree and the changed input are controlled. No observed run is claimed.
