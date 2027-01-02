#!/usr/bin/env bash
# commit-role.sh "<subject>": commits everything in role-half/packages and pushes it to scratch/INFRA-9025-role-half
set -euo pipefail; case "$1" in -*) echo 'usage: give a subject' >&2; exit 2;; esac; cd /legion/scratch/tmp/role-half
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
git add -A packages docs scripts .dispatch bazel; git diff --cached --quiet || git commit -q -m "$1

Omp-Session: 01a267a6-17fb-7979-a5bc-036fb89fb69a
Legion-Role: implementer"
K=$(git rev-parse HEAD); [ ${#K} = 40 ]; git -C ../no push -q origin "$K:refs/heads/scratch/INFRA-9025-role-half"; echo "$K" > ../role-half.commit; echo "$K"
