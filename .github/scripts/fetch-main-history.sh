#!/usr/bin/env bash
# fetch-main-history.sh: fetches main's history and the release tags (legion-envoy-v*) into the
# checkout it runs in, without their files, so packages/envoy/scripts/build-dispatch-build.sh can
# resolve the previous release (`--previous-release`) and build it from git. Run from the
# repository root: .github/scripts/fetch-main-history.sh
#
# The step "Fetch main's history and the release tags, without their files" of ci.yaml's
# test-x86_64 legs runs it within its two-minute budget, before the two-build tests resolve and
# prepare their builds (.github/ci-notes/ci-job-test-x86_64.md#earlier-dispatch-builds). The
# repository is public, so the fetch needs no token and the checkout keeps none.
# A shallow checkout (actions/checkout's one commit) is unshallowed; `--filter=blob:none` leaves
# every file out, which the builds fetch later, commit by commit, as they read them.
#
# Each of three attempts gets 30 s and a 5 s kill grace. An attempt that does not finish leaves
# its git and its remote helper running, and a lock file behind it in .git, so before the next one
# the script kills every git and git-remote-http process of the runner, waits until none is left
# and deletes each lock file under .git. It exits 0 on the first attempt that completes, printing
# the counts of commits in HEAD's history and of release tags, and 1 with an error annotation when
# all three fail. Its tests are in fetch-main-history.test.sh, which a test leg of ci.yaml runs.
set -euo pipefail

for attempt in 1 2 3; do
  args=(--no-tags --filter=blob:none)
  [[ -f .git/shallow ]] && args+=(--unshallow)
  if timeout -k 5 30 git fetch "${args[@]}" origin "$(git rev-parse HEAD)" \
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
echo "::error::Three fetches of main's history and the release tags did not complete within 30 s each."
exit 1
