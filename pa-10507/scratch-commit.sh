#!/bin/bash
# scratch-commit.sh <base commit> <message> <program yes|no> <path...>: prints a commit of base with the given paths of the workspace.
set -euo pipefail
G=/legion/repos/github.com/cybermonklabs/legion/.git; W=/legion/workspaces/cybermonklabs/legion/infra-10507.private-answer
base=$1 message=$2 program=$3; shift 3
export GIT_INDEX_FILE=$(mktemp /legion/scratch/tmp/pa-10507/index.XXXX); rm "$GIT_INDEX_FILE"
git --git-dir=$G read-tree "$base"
put() { git --git-dir=$G update-index --add --cacheinfo "100644,$(git --git-dir=$G hash-object -w "$1"),$2"; }
for p in "$@"; do put "$W/$p" "$p"; done
if [ "$program" = yes ]; then put /legion/scratch/tmp/pa-10507/github_snippet_every_order_test.go packages/envoy/internal/dispatch/api/tests/github/zz_every_order_test.go; fi
tree=$(git --git-dir=$G write-tree); rm -f "$GIT_INDEX_FILE"
git --git-dir=$G -c user.name='Legion implementer' -c user.email=legion@example.invalid commit-tree "$tree" -p "$base" -m "$message"
