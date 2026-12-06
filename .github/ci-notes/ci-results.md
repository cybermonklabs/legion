# Notes for the ci-results.yaml workflow

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of `.github/workflows/ci-results.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## Why the CI results workflows are a pair, and why their jobs hold no private input

.github/workflows/ci-results.yaml runs the program checks of .dispatch/spec that name one of its
jobs, and each job uploads its report as one artifact of the run, named
spec-report--<job id>--${{ github.run_attempt }} and kept 7 days. GitHub lists a run's artifacts
for the run, not for an attempt, so naming the artifact for the attempt keeps a rerun that uploads
nothing from leaving an earlier attempt's report to be read for it. Dispatch reads the run and the
attempt's artifact by that name with its own GitHub App and writes each result itself: when the
run completes, and, for a run the event missed, in its reconcile pass within those 7 days. It
takes a run only of main's copy of the workflow: a push run of
.github/workflows/ci-results-push.yaml whose referenced workflows name ci-results.yaml at
refs/heads/main, or a scheduled run of ci-results.yaml on refs/heads/main. A branch's own copy is
a file anyone who can push the branch can edit, so a run of it gives no result. That is why a push
has a caller of its own: its one job calls
cybermonklabs/legion/.github/workflows/ci-results.yaml@main, so the steps that run the tests and
upload the report are main's, run on the pushed commit. A local path would run the branch's own
copy, and a call pinned to a commit SHA would name that SHA and not main. A pusher can still edit
the caller on the branch, so Dispatch reads the caller at the run's commit and takes the run only
where its one job has the permission contents: read, the call and at most `with: {depth: ci |
deep}`, with no secrets:, name:, if: or other key. Rule 27 (p) of
.github/scripts/check-ci-filters.sh holds main's own caller to that shape with no with:, so main's
caller runs at the depth ci, and a branch's caller can ask for the depth deep. ci-results.yaml
has no push trigger of its own, since a push run of it would run the branch's copy, and its
schedule runs main's newest commit once a day.

No job of the pair holds a private input. The first form of the workflow wrote each result from
the job, through the secrets broker: it read the private values that path needs (the tailnet
identities, the broker's and Dispatch's addresses, the project) from one repository secret, masked
each part of each value in the log before any step read one, joined the tailnet, and traded the
job's GitHub ID token at the broker for a grant to write results. Its reasons held for that form:
a push run runs the pushed branch's workflow files and code, and the log of a run of this public
repository is public, so every value had to be masked, and rule 27 held each place a value could
reach. .github/scripts/check-workflow-secrets.py refuses a repository secret for the same reason,
that a push of any branch runs that branch's files: each stored secret lives in an Environment
that admits main alone, which a push run of a branch cannot read, so the push could not carry the
secret at all. With Dispatch reading the run, the private input stays on Dispatch's side, where no
branch's code reaches, and the jobs need no secret, no ID token, no tailnet and no broker, so those
reasons no longer apply. The mask, the script that checked and masked the secret, and the steps
that joined the tailnet and wrote the results are gone. Rule 27 (q) refuses in either file a read
of the secrets context, a grant of id-token: write, and a step of the Tailscale action or of the
results action, and check-workflow-secrets.py passes over both files with no exemption.

What stays the same: a branch's test code still runs in the job that writes the report, and can
still print a false verdict, as it could when the job wrote its results through the broker. The
commit, the job and the check of each result are read from GitHub's record of the run and from
the files at its commit, never from the job.
