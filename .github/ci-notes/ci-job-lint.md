# Notes for the lint job

The derivations of `.github/workflows/ci-job-lint.yaml` that its `# why:` lines point to here.
The census and the ShellCheck error gate as a whole are in
.github/ci-notes/ci.md#the-census-of-file-classes-and-the-shellcheck-error-gate.

## Why the ShellCheck gate pulls its image first

Between the list step and the check, "Pull the actionlint image the ShellCheck gate runs" pulls
that image through .github/actions/pull-test-images only where the list step's `count` is neither
empty nor 0. A change with no `shell` file pulls nothing, and the check's xargs starts no
container; a list that failed wrote no count, so nothing is pulled, the check does not run, and
the list step fails the job. The check's `IMAGE` is a YAML alias of the pull step's `images:`
value, so the job writes the reference once. The action pulls again after a fault of the network
for up to 120 s and stops at once on a permanent answer; its 2-minute limit is that bound alone
(.github/ci-notes/step-limits.md#the-reading). Each `docker run` here passes `--pull=never`, so a
fault of ghcr.io fails the pull step, and a container then refuses to start (status 125) rather
than pull the image a second time with no retry.
