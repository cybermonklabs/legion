# Fixtures of `.github/scripts/wait-in-place.test.sh`

GitHub's own answers, read from cybermonklabs/legion with the read-only commands below on 2026-12-04 and 2026-12-05.
`.github/scripts/wait-in-place-stand-in.py` serves them, and `.github/scripts/wait-in-place.test.sh` builds its rows from them.
Every JSON file is one line, as `gh api` prints it, with a newline at its end.
A list read with `--paginate` is kept as one object: its pages' `jobs` (or `artifacts`) in their order, under the first page's `total_count`.

The test's fake clock counts from second 0 at 2026-12-05T10:00:00Z (epoch 1796464800), the wait's entry in every row.
A fixture whose times "move onto the fake clock" has each of its times, the job's, its steps' and its log lines', moved by one offset.

No fixture names a key of the deployment's Dispatch projects.
A key a capture held is replaced by the neutral key `ACME` with the same number, with
`sed -E 's/(^|[^[:alnum:]])(INFRA|LINUX|OSSV|BET|SAMI)-([0-9]+)/\1ACME-\3/g'`;
the unredacted capture stays on Dispatch.
Each redaction and each hand edit is a line of its own below.

## The captures

- `jobs-47131170834-browser.json`: a merge-group run listing `dispatch-browser / binaries` (144345983672), `dispatch-browser / dashboard` (144345983966), the 13 browser legs, `dispatch-browser / merge` and the skipped `ci-images` (144345983237).
  Command: `gh api --paginate 'repos/cybermonklabs/legion/actions/runs/47131170834/jobs?filter=latest&per_page=30'`.
  - Trim: 20 of the run's 112 jobs kept, `changes`, `ci-images`, `dispatch-browser-pr`, `browser-image` and every `dispatch-browser / ` job, each whole; `total_count` is 20, the jobs kept.

- `artifacts-47131170834-browser.json`: that run's `dispatch-browser-binaries` (15739200974) and `dispatch-browser-dashboard` (15738791194), each with its `digest`.
  Command: `gh api --paginate 'repos/cybermonklabs/legion/actions/runs/47131170834/artifacts?per_page=100'`.
  - Trim: 4 of the run's 96 artifacts kept, those two, `dispatch-browser-visual-1` and `legion-envoy-binaries-pr`; `total_count` is 4.

- `jobs-47226227529-skipped-ci-images.json`: a run where `ci-images` (144691449969) was skipped with `steps: []` while `tool-fallback / tool-fallback` and `tool-fallback-arm / tool-fallback-arm` succeeded.
  Command: `gh api --paginate 'repos/cybermonklabs/legion/actions/runs/47226227529/jobs?filter=latest&per_page=30'`.
  - Trim: 4 of the run's 72 jobs kept, `changes`, `ci-images` and the two fallbacks; `total_count` is 4.
  - Redaction: every job's `head_branch`, `legion/` and the key of number 7260, becomes `legion/ACME-7260`.

- `job-144511170803-ci-images.json`: a completed `ci-images / ci-images` of run 47174138196, whose steps hold "Copy every image the package does not hold", "Check the package holds every row of .github/ci-images.yaml" and "Fill the copy of every tool asset the package does not hold".
  Command: `gh api repos/cybermonklabs/legion/actions/jobs/144511170803`.

- `job-145075883447-in-progress.json` holds the job `lint / lint` of run 47340034196 while it ran, taken 2026-12-04T13:39:59Z: `status: in_progress`, steps 1 to 25 `completed`/`success`, step 26 `in_progress`, steps 27 onward `pending`.
  Command: `gh api repos/cybermonklabs/legion/actions/jobs/145075883447`, taken while the job ran; the unredacted capture is the issue's file `job-145075883447-in-progress-json` on Dispatch.
  - Redaction: `head_branch`, `legion/` and the key of number 7851, becomes `legion/ACME-7851`; nothing else of the capture changed.

- `job-ci-images-in-progress-fill-success.json`: derived from `job-145075883447-in-progress.json`, the shape of a fill step that succeeded inside a running `ci-images / ci-images`.
  - Hand edit: `name` and `steps` taken from `job-144511170803-ci-images.json` (its 11 steps' names and numbers); its first 7 steps, through "Fill the copy of every tool asset the package does not hold", `completed`/`success` with the times of steps 1 to 7 of the in-progress capture; step 8 `in_progress` with the start of the capture's running step 26; steps 15 to 17 `pending` with no times; every other field as in the redacted capture.

- `jobs-42468236584-attempt6-carried.json`: attempt 6 of run 42468236584, where `dispatch-browser / shard (1)` is carried: a new id (128737742824), `run_attempt: 6`, `created_at: 2026-11-08T12:57:36Z`, and attempt 1's `started_at` and `completed_at` (09:41:30Z, 09:51:18Z).
  Command: `gh api --paginate 'repos/cybermonklabs/legion/actions/runs/42468236584/attempts/6/jobs?per_page=30'`.
  - Trim: 11 of the attempt's 46 jobs kept, `changes`, `ci-images` and every `dispatch-browser / ` job; `total_count` is 11.
  - Redaction: every job's `head_branch`, `legion/` and the key of number 1077, becomes `legion/ACME-1077`.

- `artifacts-45306887784-lower-id-newer.json`: three attempts' `dispatch-browser-pr-binaries` out of id order: 14883160012 created 02:03:33Z (attempt 2) above 14882677836 created 02:14:39Z (attempt 3), and 14880784069 created 01:47:58Z (attempt 1); the dashboard's three likewise.
  Command: `gh api --paginate 'repos/cybermonklabs/legion/actions/runs/45306887784/artifacts?per_page=30'`.
  - Trim: 6 of the run's 32 artifacts kept, the `dispatch-browser-pr-binaries` and `dispatch-browser-pr-dashboard` ones; `total_count` is 6.
  - Redaction: every artifact's `workflow_run.head_branch`, `legion/` and the key of number 1109, becomes `legion/ACME-1109`.

- A lost runner, in three files: the job in `job-143030674554-lost-runner.json`, its annotations in `annotations-143030674554.json` and its log in `log-143030674554.txt`. The job has `conclusion: failure`, step "Initialize containers" `cancelled` and no step `failure`, one failure annotation "The operation was canceled.", and a log that ends with the runner's shutdown line and "The operation was canceled.".
  Commands: `gh api repos/cybermonklabs/legion/actions/jobs/143030674554`, `gh api repos/cybermonklabs/legion/check-runs/143030674554/annotations` and `gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/143030674554/logs`.

- A runner that lost communication, in two files: the job in `job-140956701409-lost-comm.json` and its annotations in `annotations-140956701409.json`. The job has `conclusion: failure` and one failure annotation "The hosted runner lost communication with the server. ...".
  Commands: `gh api repos/cybermonklabs/legion/actions/jobs/140956701409` and `gh api repos/cybermonklabs/legion/check-runs/140956701409/annotations`.
  Its log read, `gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/140956701409/logs`, exits 1 with `gh: HTTP 404`, so no log file is kept; GitHub now answers the job with `steps: []`.

- `headers-144345983672-200-and-304.txt`: the headers of a 200 with a weak `Etag: W/"..."`, then of the 304 Not Modified that the same read with `If-None-Match` gets, a strong `Etag: "..."` of the same hash and no body, and gh's `gh: HTTP 304` and exit status 1.
  Commands: `gh api -i repos/cybermonklabs/legion/actions/jobs/144345983672`, then `gh api -i -H 'If-None-Match: <its etag>' repos/cybermonklabs/legion/actions/jobs/144345983672`.
  - Hand edit: carriage returns and blank lines taken out, each command written above its answer with its exit status, the 200's body left out (job 144345983672's record, which `jobs-47131170834-browser.json` holds).

- `job-145228695667-queued.json` holds the job `changes` of run 47386665504 while it waited for its runner, taken 2026-12-04T17:25:51Z: `status: queued`, `started_at` equal to `created_at` (17:24:29Z), `runner_name: ""`, `labels: ["ubuntu-24.04-arm"]`, `steps: []`.
  Command: `gh api repos/cybermonklabs/legion/actions/jobs/145228695667`, taken while the job was queued (found with `gh api 'repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?status=queued&per_page=10'` and `gh api 'repos/cybermonklabs/legion/actions/runs/47386665504/jobs?filter=latest&per_page=100'`); the unredacted capture is the issue's file `job-145228695667-queued-json` on Dispatch.
  - Redaction: `head_branch`, `legion/` and the key of number 7446, becomes `legion/ACME-7446`; nothing else of the capture changed.

- A job cancelled from outside after its tests passed, in three files: the job in `job-144773559520-cancelled-outside.json`, its annotations in `annotations-144773559520.json` and its log in `log-144773559520.txt`. It is the job `test / test` of run 47251097814: `conclusion: cancelled` 36 s after its start, 100 steps, step 74 `cancelled` with "The operation was canceled." in its log, no annotation "The job has exceeded the maximum execution time".
  Commands: `gh api repos/cybermonklabs/legion/actions/jobs/144773559520`, `gh api repos/cybermonklabs/legion/check-runs/144773559520/annotations` and `gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/144773559520/logs`, read 2026-12-04; the unedited captures are the issue's files `job-144773559520-json`, `annotations-144773559520-json` and `log-144773559520-txt` on Dispatch.
  - Hand edit: `name` becomes `binaries`, which a row serves as `dispatch-browser / binaries`.
  - Hand edit: every time of the job, of its steps and of its log lines moves onto the fake clock by one offset, +111859 s, so the job ends at fake second +20 (2026-12-05T10:00:20Z) and still runs 36 s.
  - Hand edit: the URL of the Bun release asset in the setup-bun line "Downloading a new version of Bun" is replaced by a description, since `.github/scripts/check-ci-tools.sh` reads every file under .github/ and refuses a release-asset URL that no row of .github/ci-tools.yaml names; no row reads that line.
  - Hand edit: the colon at the end of each line that heads a Bun test file's group (`##[group]<file>.test.ts:`) is taken out, for the same reason as the log below.
  - Its `head_branch` holds no key, so it is not redacted; the annotations are as captured.

- A job its own limit cancelled, in three files: the job in `job-144727509829-own-limit.json`, its annotations in `annotations-144727509829.json` and its log in `log-144727509829.txt`. It is the job `claude-envoy / claude-envoy` of run 47238480634: `conclusion: cancelled` after 11m34s of a 10-minute limit, every step `success`, one failure annotation "The job has exceeded the maximum execution time of 10m0s".
  Commands: `gh api repos/cybermonklabs/legion/actions/jobs/144727509829`, `gh api repos/cybermonklabs/legion/check-runs/144727509829/annotations` and `gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/144727509829/logs`, read 2026-12-04; the unedited captures are the issue's files `job-144727509829-json`, `annotations-144727509829-json` and `log-144727509829-txt` on Dispatch.
  - Hand edit: `name` becomes `binaries`, which a row serves as `dispatch-browser / binaries`.
  - Hand edit: every time of the job, of its steps and of its log lines moves onto the fake clock by one offset, +117796 s, so the job ends at fake second +20 (2026-12-05T10:00:20Z), its 11m34s run past the 10-minute limit, the limit `binaries` has too, kept.
  - Hand edit: the URL of the Bun release asset in the setup-bun line "Downloading a new version of Bun" is replaced by a description, for the same reason as the log above.
  - Hand edit: the colon at the end of each line that heads a Bun test file's group (`##[group]<file>.test.ts:`) is taken out, since `.github/scripts/ci_citations.py` reads a path, a colon and the next line's time as a citation by a line number; no row reads those lines.
  - Its `head_branch` holds no key, so it is not redacted; the annotation text is as captured.

## Read from another directory

- `.github/scripts/testdata/go-cpu/jobs-46040397906-p1.json` and `-p2.json`: the 111 jobs of run 46040397906, where `ci-images / ci-images` was created at 17:17:40Z and completed at 17:21:31Z, and both fallbacks were created at 17:21:31Z.
  Row S33 builds its run of 111 jobs from both pages, and rows S20 and S36 put 20 jobs of the first page ahead of their run's own, so that its producers are on the second page of the list.

## The fault script

- `classify-fault.sh` stands in for `.github/scripts/ci-ok-replace.sh classify` with a fault, chosen by `CLASSIFY_FAULT`, for the row that tests the wait's own reading of a classification it cannot read; its header names each fault.
