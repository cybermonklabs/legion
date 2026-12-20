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
# Each of three attempts gets 30 s and a 5 s kill grace. An attempt that does not finish leaves
# its git and its remote helper running, and a lock file behind it in .git, so before the next one
# the script kills every git and git-remote-http process of the runner, waits until none is left
# and deletes each lock file under .git. It exits 0 on the first attempt that completes, printing
# the counts of commits in HEAD's history and of release tags (git's own line for each of the
# more than a thousand tags it fetches is left out with --quiet, since every such job runs it), and
# 1 with an error annotation when all three fail. Its tests are in fetch-main-history.test.sh,
# which a test leg of ci.yaml runs.
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-command.sh" || exit "$?"
set -euo pipefail
# shellcheck source=.github/scripts/ci-log-guard.sh
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-guard.sh"

for attempt in 1 2 3; do
  args=(--quiet --no-tags --filter=blob:none)
  [[ -f .git/shallow ]] && args+=(--unshallow)
  if ci_log_guard timeout -k 5 30 git fetch "${args[@]}" origin "$(git rev-parse HEAD)" \
    '+refs/heads/main:refs/remotes/origin/main' \
    '+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*'; then
    echo "attempt $attempt: $(git rev-list --count HEAD) commits in the history of HEAD, $(git tag --list 'legion-envoy-v*' | wc -l) release tags"
    exit 0
  fi
  echo "attempt $attempt did not complete within 30 s"
  pkill -KILL -x git || true
  pkill -KILL -f git-remote-http || true
  while pgrep -x git > /dev/null || pgrep -f git-remote-http > /dev/null; do sleep 1; done
  find .git -name '*.lock' -delete
done
{ printf '%s' "Three fetches of main's history and the release tags did not complete within 30 s each." | ci_log_command error || exit "$?"; }
exit 1
