#!/usr/bin/env bash
# fetch-main-history.sh: fetches HEAD's and main's whole history and the release tags
# (legion-envoy-v*) into the checkout it runs in, without their files. Run from the repository
# root: .github/scripts/fetch-main-history.sh
#
# It is the one fetch of history a CI job makes. actions/checkout leaves the run's tree one commit
# deep, with its files; every job of .github/workflows/ci.yaml that reads history (targets,
# pr-title, and each leg of test-arm64, test-x86_64 and test-browser) runs this script as its step
# "Fetch HEAD's and main's history, without their files" right after the checkout. Three jobs
# outside ci.yaml run it before they read the release tags: dispatch-browser.yaml's multiprocess
# job, before packages/envoy/scripts/build-dispatch-build.sh, ci-caches.yaml's dispatch-builds job
# and dispatch-grant-backfill.yaml's render job
# (.github/ci-notes/dispatch-browser.md#why-the-two-process-job-fetches-mains-history-and-the-release-tags).
# Its readers then fetch nothing: edited-migrations-base.sh and ci-leg.sh's validate refuse a
# shallow checkout rather than fetch, and the two-build wrappers resolve the previous release
# (`--previous-release`) from main's history and the tags. The shallow checkout is unshallowed, and
# `--filter=blob:none` leaves every file of an older commit out: the fetch makes the checkout a
# partial clone of origin, and git fetches such a file from origin as a reader reads it.
# Measured from a development machine on 2026-12-16, this fetch took 4.4 s and 33 MB, and the
# fetch of every branch and tag that actions/checkout's fetch-depth: 0 makes took 52.8 s and 403 MB.
#
# The fetch itself is fetch-history.sh beside this file, which says what it fetches, how it
# retries and what it refuses; the release jobs reach that script through
# `release-push.sh history`, since a job that holds a credential runs no script but release-push.sh.
# This file keeps the name the CI jobs, the Bazel targets that run it in their fixtures and the
# error messages of its readers give it, and fixes its arguments. Its tests are in
# fetch-main-history.test.sh, which a test leg of ci.yaml runs; release-push.test.sh tests the
# fetch itself.
set -euo pipefail

exec "$(dirname -- "${BASH_SOURCE[0]}")/fetch-history.sh" --main-tip legion-envoy-v
