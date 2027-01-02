#!/usr/bin/env bash
# usage: commit-push.sh <message> : commits er-wt's own paths and pushes them on the wip branch
set -eu
cd /legion/scratch/tmp/er-wt
git add -A packages/proof-editor packages/envoy/internal/dispatch packages/contracts
git diff --cached --quiet || git commit -q -m "$1"
old=$(git ls-remote origin refs/heads/infra-8402/edits-rules-wip | cut -f1)
git merge-base --is-ancestor "$old" HEAD
/legion/scratch/tmp/er-tools/push.sh "$(git rev-parse HEAD)" infra-8402/edits-rules-wip "$old"
