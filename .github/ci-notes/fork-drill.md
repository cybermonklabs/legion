# Notes for the fork drill's workflow

The derivations of `.github/workflows/fork-drill.yaml`, which points into this file.
Each `# why:` line of that workflow names the section below that holds what its trigger, its scopes or its job rests on.
scripts/e2e/fork-drill/README.md says how the drills use the workflow, the probe and the heads.

## What the drill workflow is for, and when it runs

The fork drills prove on GitHub's own runs that a fork's pull request run reaches no Actions cache entry (.github/ci-notes/ci.md#the-fork-entry-ci-forkyaml).
A probe that finds no entry proves that only where an entry was there to find, in a scope the fork's run could read.
This workflow is that entry and its proof: `seed` saves it, and `control` reads it back in the same run.

A pull request's run reads the cache scope of its base branch and of the default branch.
So the seed runs on the base the drill's pull requests target: a push to a `drill/**` branch (drill/infra-8112-base, and the scratch bases drill/infra-8112-nodenial, drill/infra-8112-writecaller and drill/infra-8112-credentials) runs it there.
`workflow_dispatch` runs it on any ref; on main it is the production check, after the change merges.

It runs on no pull request event, so no fork's run reaches it.
Rule 20 of `.github/scripts/check-workflow-files.sh`, implemented in `.github/scripts/fork_cache_rules.py` for plan refusal 5, reads the pull request events alone, so its jobs carry no `cache-mode: none`, and rule 22 (plan refusal 7), which holds a restore to the same-repository pair, reads only the workflows those events reach.

Each run saves one entry of a few dozen bytes under `fork-drill-synthetic-<run id>-<attempt>`.
Once a drill's results are recorded, each entry is deleted by its exact key, as the drill's branches are (`gh cache delete <key> --repo cybermonklabs/legion`); GitHub evicts an entry no run read for 7 days in any case.

## Why its jobs hold no scope and no cache-mode

No scope: actions/cache saves and restores through the runner's runtime token, which the scopes of the job's GITHUB_TOKEN do not govern.
`actions: write` is the REST API's scope to delete an entry, and no job here deletes one.
No job reads a secret or checks out the tree.

No `cache-mode`: a push or a dispatch run may save and restore, and `none` would deny the very access the control proves.

## The seed job

The value is the run's id, its attempt and 16 random bytes in hex, written to `$RUNNER_TEMP/fork-drill/synthetic-value`.
actions/cache hashes the path as the step gives it, the compression method and a salt into the entry's version, and a restore takes only an entry of its own version (.github/ci-notes/ci-caches.md#why-the-caches-are-at-tmplegion-bazel).
The probe computes the same version for `/home/runner/work/_temp/fork-drill/synthetic-value`, the runner's temporary directory on a GitHub-hosted runner, with zstd, which those runners carry.

Neither job prints the value, and no job output carries it: a step's log shows that step's evaluated `env:`, so an output that handed `control` the value put it in that job's log, as run 47889524344 did.
The outputs of `seed` are the key and the file's sha256 alone.
The logs show the key, the path and, in the `env:` of `control`'s check step, that sha256; the value is in the file and the cache entry alone.
So a probe whose download has that sha256 read the value from the cache.

The key holds the run's id and attempt, so each run's entry is its own, and a restore of the exact key reads this run's value and no older run's.

## The control job

It restores the exact key with `fail-on-cache-miss`, in the same run and so in the same ref's scope, and compares the sha256 of the file it restored with the `value-sha256` output of `seed`.
It writes the key, the path and that sha256 to its step summary.
The tester gives the key and the hash to the drill's head (make-fork-head.sh takes them as --key and --value-sha256), so the probe can say whether what it read is this value.

A failed control means the seed's entry is not there to read: no fork drill against that base proves a denial until a control on it passes.

Both jobs run on ubuntu-24.04-arm, since they need nothing of an x86_64 machine, and within 5 minutes: each is a few seconds of work after its action's download.

## The trusted log reader and D5 controls

`scripts/e2e/fork-drill/probe-verdict.py` reads `FORK-DRILL-PROBE ` JSON lines from a trusted checkout and prints `access-obtained`, `denial-proven` or `unknown`.
Its historical fixtures and their GET sources are documented in `scripts/e2e/fork-drill/probe-logs/README.md`.
At least one token must be accepted by the service, and every accepted token must have read 403 `permission_denied` and a refused save.
A token whose read and save both return 401 is recorded as unauthenticated and supplies no denial evidence.
Omitted tokens, missing operations, a timeout, an unreadable body or an unclassified accepted-token response leave the verdict unknown.

A save HTTP 200 with explicit boolean `ok=false` counts as a refusal only beside a matching same-probe save control (create with explicit `ok=true` and a signed-upload URL, upload with 2xx, and finalize with explicit `ok=true`, matching probe bytes, version, inputs digest and upload digest).
A missing or malformed `ok` is always unknown, including in the legacy capture whose detail printed a default false.

D5's OIDC assertions concern issuance: false on the fork, true on the trusted push.
The request variables' presence is recorded on both and asserted on neither; their presence on the fork is a separate finding.
Its remote-cache step makes a decision with synthetic inputs and attempts no access.
