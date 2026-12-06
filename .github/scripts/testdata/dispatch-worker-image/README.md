# GitHub's answers to a dispatch of worker-image.yaml, for dispatch-worker-image.test.sh

These files hold what GitHub answered to the dispatch of `.github/workflows/worker-image.yaml` and to the reads of its runs, which the stand-in gh of the harness `.github/scripts/dispatch-worker-image.test.sh` answers with.
The implementer of INFRA-7989 captured them on 2026-12-05 from cybermonklabs/legion, through `gh api`, at 17:59Z, and the dispatched run's later reads at 18:07Z (in progress) and 18:18Z (completed).
The dispatch is the one hand dispatch of worker-image.yaml that INFRA-7989's plan makes, on the branch legion/INFRA-7989 at a commit that main does not hold.

Each file keeps a few fields of GitHub's answer, with the values GitHub gave, compacted with `jq -c`: the `workflow_run_id`, `run_url` and `html_url` of a dispatch's answer; the `id`, `head_sha`, `status`, `conclusion` and `html_url` of a run; the `total_count` of a list of runs and those five fields of each run in it; and the message and exit status of a refused dispatch.
Of those, `.github/scripts/dispatch-worker-image.sh` reads a dispatch's `workflow_run_id` and `html_url`, a run's `head_sha`, `status`, `conclusion` and `html_url`, and the `id`, `status`, `conclusion` and `html_url` of each run in a list; a dispatch's `run_url`, a run's `id`, and a list's `total_count` and the `head_sha` of each run in it stay so that each answer still names its run, its commit and its count.
A whole run object holds the head commit's message, its author and the actor, which this public repository does not carry, so every other field was dropped.
No file holds a credential.

## The dispatch

dispatch.json is GitHub's answer to the dispatch, every field of it (the `workflow-dispatch-response` of GitHub's REST description).
gh exited 0 and printed nothing on stderr.

```sh
gh api -X POST repos/cybermonklabs/legion/actions/workflows/worker-image.yaml/dispatches -f ref=legion/INFRA-7989 -F return_run_details=true
```

The three dispatch-refused files are the same dispatch on a branch that does not exist.
GitHub refused it with HTTP 422 and started no run.
dispatch-refused.json is the `message` of the error body gh printed on stdout (its `documentation_url` and `status` were dropped), dispatch-refused.stderr is what gh printed on stderr, and dispatch-refused.exit is gh's exit status.

```sh
gh api -X POST repos/cybermonklabs/legion/actions/workflows/worker-image.yaml/dispatches -f ref=legion/INFRA-7989-no-such-branch -F return_run_details=true
```

dispatch-no-run-id.hand-made.json was made by hand: dispatch.json with `workflow_run_id` taken out, the answer of a dispatch that names no run.
Without `return_run_details`, GitHub answers a dispatch with 204 and no body at all; the harness stages that answer without a file.

## The runs

run-queued.json is the read of the dispatched run, 47550988866, right after the dispatch, when it was queued.

```sh
gh api repos/cybermonklabs/legion/actions/runs/47550988866
```

run-in-progress.json is the same read at 18:07:26Z, when the run was in progress, and run-success.json is the same read at 18:18:17Z, when the run had completed with conclusion success.

```sh
gh api repos/cybermonklabs/legion/actions/runs/47550988866
```

The other completed runs come from the newest run of worker-image.yaml with each conclusion when the captures were made, each of another commit than the dispatched run's:

```sh
gh api 'repos/cybermonklabs/legion/actions/workflows/worker-image.yaml/runs?status=success&per_page=1'
gh api 'repos/cybermonklabs/legion/actions/workflows/worker-image.yaml/runs?status=failure&per_page=1'
gh api 'repos/cybermonklabs/legion/actions/workflows/worker-image.yaml/runs?status=cancelled&per_page=1'
```

Each of those runs is the first of its list's `workflow_runs`.
A file made from one takes its `status` and `conclusion` from that run, and its `id`, `head_sha` and `html_url` from the read of the dispatched run (run-queued.json), so that the stand-in answers it as the run the dispatch named.
The one exception is run-success-other-sha.json, whose head_sha is the success list's run's: a run that succeeded at another commit than the one the dispatch asked for, as when the branch moved between the dispatch and the run's checkout.

| File | Its status and conclusion from | Its id and html_url from | Its head_sha from |
| --- | --- | --- | --- |
| run-failure.json | the failure list's run, 46778929729 | run 47550988866 | run 47550988866, a0cbcf0fde5ac203a00f6d768b640f6591987774 |
| run-cancelled.json | the cancelled list's run, 47165983072 | run 47550988866 | run 47550988866 |
| run-success-other-sha.json | the success list's run, 47197479485 | run 47550988866 | the success list's run, 3bd4f67cdafc5f2aff8bb1653f43216b72524756 |

## The lists of runs

runs-list-none.json and runs-list-success.json are each the list of worker-image.yaml's dispatched runs of one commit, every page, read at 23:00:33Z on 2026-12-05 by the implementer of INFRA-7989.
runs-list-none.json is the list of 1f347ddb2dab99faa0cae6678d7db0a8c36d7f63, a commit no dispatch had built, in which GitHub listed no run:

```sh
gh api --paginate 'repos/cybermonklabs/legion/actions/workflows/worker-image.yaml/runs?event=workflow_dispatch&head_sha=1f347ddb2dab99faa0cae6678d7db0a8c36d7f63&per_page=100'
```

runs-list-success.json is the list of a0cbcf0fde5ac203a00f6d768b640f6591987774, the dispatched run's commit, which holds that one run, 47550988866, completed with conclusion success:

```sh
gh api --paginate 'repos/cybermonklabs/legion/actions/workflows/worker-image.yaml/runs?event=workflow_dispatch&head_sha=a0cbcf0fde5ac203a00f6d768b640f6591987774&per_page=100'
```

The other two lists are runs-list-success.json with its run's `status` and `conclusion` taken from a read of a run above, so that the stand-in lists the run in that state; every other field is the captured list's:

| File | Its run's status and conclusion from |
| --- | --- |
| runs-list-in-progress.json | run-in-progress.json, in_progress and null |
| runs-list-failure.json | run-failure.json, completed and failure |
