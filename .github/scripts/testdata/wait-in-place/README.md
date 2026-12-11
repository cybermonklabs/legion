# Fixtures of `.github/scripts/wait-in-place.test.sh`

GitHub's own answers, read from cybermonklabs/legion with the read-only commands below on 2026-12-04 and 2026-12-05.
`.github/scripts/wait-in-place-stand-in.py` serves them, and `.github/scripts/wait-in-place.test.sh` builds its rows from them.
Each JSON file holds what `gh api` printed, laid out by the repository's Biome formatter (`biome format`), which changes no value.
A list read with `--paginate` is kept as one object: its pages' `jobs` (or `artifacts`) in their order, under the first page's `total_count`.

The test's fake clock counts from second 0 at 2026-12-05T10:00:00Z (epoch 1796464800), the wait's entry in every row.
A fixture whose times move onto the fake clock has the job's and its steps' times moved by one offset.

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

- `jobs-42468236584-attempt6-carried.json`: attempt 6 of run 42468236584, where `dispatch-browser / shard (1)` is carried: a new id (128737742824), `run_attempt: 6`, `created_at: 2026-11-08T12:57:36Z`, and attempt 1's `started_at` and `completed_at` (09:41:30Z, 09:51:18Z).
  Command: `gh api --paginate 'repos/cybermonklabs/legion/actions/runs/42468236584/attempts/6/jobs?per_page=30'`.
  - Trim: 11 of the attempt's 46 jobs kept, `changes`, `ci-images` and every `dispatch-browser / ` job; `total_count` is 11.
  - Redaction: every job's `head_branch`, `legion/` and the key of number 1077, becomes `legion/ACME-1077`.

- `artifacts-45306887784-lower-id-newer.json`: three attempts' `dispatch-browser-pr-binaries` out of id order: 14883160012 created 02:03:33Z (attempt 2) above 14882677836 created 02:14:39Z (attempt 3), and 14880784069 created 01:47:58Z (attempt 1); the dashboard's three likewise.
  Command: `gh api --paginate 'repos/cybermonklabs/legion/actions/runs/45306887784/artifacts?per_page=30'`.
  - Trim: 6 of the run's 32 artifacts kept, the `dispatch-browser-pr-binaries` and `dispatch-browser-pr-dashboard` ones; `total_count` is 6.
  - Redaction: every artifact's `workflow_run.head_branch`, `legion/` and the key of number 1109, becomes `legion/ACME-1109`.

- `job-143030674554-lost-runner.json`: a lost runner with `conclusion: failure`, "Initialize containers" cancelled and no failed step.
  Command: `gh api repos/cybermonklabs/legion/actions/jobs/143030674554`.
- `job-140956701409-lost-comm.json`: a runner that lost communication, with `conclusion: failure` and `steps: []`.
  Command: `gh api repos/cybermonklabs/legion/actions/jobs/140956701409`.

- `headers-144345983672-200-and-304.txt`: the headers of a 200 with a weak `Etag: W/"..."`, then of the 304 Not Modified that the same read with `If-None-Match` gets, a strong `Etag: "..."` of the same hash and no body, and gh's `gh: HTTP 304` and exit status 1.
  Commands: `gh api -i repos/cybermonklabs/legion/actions/jobs/144345983672`, then `gh api -i -H 'If-None-Match: <its etag>' repos/cybermonklabs/legion/actions/jobs/144345983672`.
  - Hand edit: carriage returns and blank lines taken out, each command written above its answer with its exit status, the 200's body left out (job 144345983672's record, which `jobs-47131170834-browser.json` holds).


- `job-144773559520-cancelled-outside.json`: the test job of run 47251097814 (check run `test / test`), cancelled 36 seconds after its start, with "Test the Dispatch census script" cancelled and the harness-pool wait skipped.
  Command: `gh api repos/cybermonklabs/legion/actions/jobs/144773559520`, read 2026-12-04.
  - Hand edit: `name` becomes `binaries`; the scenario serves it as `dispatch-browser / binaries`.
  - Hand edit: the job's and steps' times move by +111859 seconds, so it ends at fake second +20 and retains its 36-second duration.
- `job-144727509829-own-limit.json`: the Claude Code plugin job of run 47238480634 (check run `claude-envoy / claude-envoy`), cancelled after 11m34s against a 10-minute limit, with every step successful.
  Command: `gh api repos/cybermonklabs/legion/actions/jobs/144727509829`, read 2026-12-04.
  - Hand edit: `name` becomes `binaries`; the scenario serves it as `dispatch-browser / binaries`.
  - Hand edit: the job's and steps' times move by +117796 seconds, so it ends at fake second +20 and retains its duration.

The browser wait reads the producer's conclusion, not annotations or logs.
All four captured terminal failures must fail the consumer; none can create a replacement marker.

