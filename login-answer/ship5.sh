#!/usr/bin/env bash
# ship5.sh NEWREF BASEREF BRANCH MSGFILE: what changed in w-login since stamp5 (and what is gone from the directories below) as one commit on BASEREF, pushed to legion/INFRA-9351.BRANCH. It leaves w-login's index alone: git is slow there.
set -uo pipefail; cd /legion/scratch/tmp/impl
new=$1 base=$2 branch=$3 msg=$4 l=login-answer/files-$1.txt; next=$(mktemp login-answer/stamp.XXXX)
{ (cd w-login && find packages docs bazel .github -newer ../login-answer/stamp5 -type f -not -path '*/node_modules/*' 2>/dev/null)
  git -C w-lossj ls-tree -r --name-only "$base" -- packages/envoy/cmd/cipherd packages/envoy/internal/cipher/natslogin packages/envoy/internal/cipher/identity | while read -r f; do [ -e "w-login/$f" ] || echo "$f"; done; } | sort -u >"$l"
bash login-answer/commit2.sh "$new" "$base" "$msg" "$l" || { rm "$next"; exit 1; }
c=$(git -C w-lossj rev-parse "refs/keep/$new"); git -C w-login update-ref --no-deref HEAD "$c"; mv "$next" login-answer/stamp5
git -C w-lossj -c pack.threads=1 push -q origin "$c:refs/heads/legion/INFRA-9351.$branch" 2>&1 | grep -v '^remote' ; echo "pushed ${PIPESTATUS[0]} $c"
