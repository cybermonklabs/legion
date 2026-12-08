# Notes for the merge-window-image targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from merge-window-image.
A value's own arithmetic stays beside the value.

## The merge window worker's image is built on every change to what it builds from

The merge-window-image job builds packages/envoy/docker/merge-window.Dockerfile, the image of the
merge window's conflict worker, into the runner's Docker and pushes nothing; the release builds
and publishes the same file (release-envoy-listener.yaml). The build runs the image's git probe,
so a git without `merge-tree --merge-base` or `--strategy-option`, which the worker's conflict
method runs, fails the pull request rather than the release. The job runs on a pull request and
on a merge group, with no lane label, whenever a file the build reads changes: its Bazel target
declares those files, and `.github/scripts/check-image-trigger-paths.sh` proves it covers every
COPY of the Dockerfile. That check reads every COPY of a Dockerfile whatever stage a build stops
at, which is why the worker has a Dockerfile of its own: as a stage of packages/envoy/docker/Dockerfile, its build would owe
the Envoy image's whole input set, the web stage's among them. It runs on a standard runner,
which a public repository is not billed for.
