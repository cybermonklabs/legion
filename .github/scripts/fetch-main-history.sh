#!/usr/bin/env bash
# fetch-main-history.sh: fetches HEAD's and main's whole history and the release tags
# (legion-envoy-v*) into the checkout it runs in, without their files. Run from the repository
# root: .github/scripts/fetch-main-history.sh
#
# It is the one fetch of history a CI job makes. actions/checkout leaves the run's tree one commit
# deep, with its files; every job of .github/workflows/ci.yaml that reads history (targets,
# pr-title, and each leg of test-arm64, test-x86_64 and test-browser) runs this script as its step
# "Fetch HEAD's and main's history, without their files" right after the checkout, and
# dispatch-browser.yaml's multiprocess job runs it before packages/envoy/scripts/build-dispatch-build.sh
# (.github/ci-notes/dispatch-browser.md#why-the-two-process-job-fetches-mains-history-and-the-release-tags).
# Its readers then fetch nothing: edited-migrations-base.sh and ci-leg.sh's validate refuse a
# shallow checkout rather than fetch, and the two-build wrappers resolve the previous release
# (`--previous-release`) from main's history and the tags. The shallow checkout is unshallowed, and
# `--filter=blob:none` leaves every file of an older commit out: the fetch makes the checkout a
# partial clone of origin, and git fetches such a file from origin as a reader reads it.
# Measured from a development machine on 2026-12-16, this fetch took 4.4 s and 33 MB, and the
# fetch of every branch and tag that actions/checkout's fetch-depth: 0 makes took 52.8 s and 403 MB.
#
# The fetch itself is release-push.sh's `history --main-tip legion-envoy-v`, beside this file: the
# release jobs of release.yaml, release-envoy-infra.yaml and release-envoy-listener.yaml run the
# same command, and a job that holds a credential may run no script but release-push.sh, so the one
# retry loop lives there (release-push.sh's header, `history`, says how it unshallows, leaves files
# out, retries and cleans up). This file keeps the name the CI jobs, the Bazel targets that run it
# in their fixtures and the error messages of its readers give it. Its tests are in
# fetch-main-history.test.sh, which a test leg of ci.yaml runs; release-push.test.sh tests the
# command.
set -euo pipefail

exec "$(dirname -- "${BASH_SOURCE[0]}")/release-push.sh" history --main-tip legion-envoy-v
