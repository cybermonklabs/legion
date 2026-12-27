#!/usr/bin/env bash
# fetch-notice.sh <ci-retry.sh> <name> <url> <destination>
#
# Fetches one worker notice source for worker_notice_sources.bzl. ctx.download reports only
# success or failure and takes no deadline, so it can neither stop at an answer no retry changes
# nor bound an attempt. curl under retry_fetch does both; the rule then passes the file to
# ctx.download, which checks the pinned digest and keeps the bytes in the repository cache.
set -u

# shellcheck source=.github/scripts/ci-retry.sh
. "$1" || exit 2
retry_fetch "the worker notice source $2" 40 -- \
  curl -fsSL --connect-timeout 15 --max-time 30 -o "$4" "$3"
