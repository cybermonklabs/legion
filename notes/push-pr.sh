#!/usr/bin/env bash
# push-pr.sh <commit> <last known main> <branch> <pull request>: a fresh look at main, the push if nothing conflicts, then one look for ci
set -uo pipefail
K=$1 B=$2 BR=$3 PR=$4; cd /legion/scratch/tmp/et/ws/excerpts || exit 1
git fetch --no-tags --no-write-fetch-head --negotiation-tip="$B" origin +refs/heads/main:refs/keep/main-now >/dev/null 2>&1 || { echo "NOT PUSHED: no fetch"; exit 1; }
M=$(git rev-parse refs/keep/main-now); out=$(git merge-tree --write-tree --messages "$K" "$M"); rc=$?
((rc == 0)) || { echo "NOT PUSHED: conflicts with main $M"; grep -a '^CONFLICT' <<<"$out"; exit 1; }
echo "$(date -u +%TZ) merges with main $M"
bash /legion/scratch/tmp/et/bin/push-scratch.sh "$K:$BR" || exit 1; echo "$(date -u +%TZ) pushed"
cd /legion/scratch/tmp; r=; for _ in 1 2 3 4 5 6 7 8; do sleep 15; r=$(gh api "repos/cybermonklabs/legion/actions/runs?head_sha=$K&event=pull_request&per_page=20" -q '.workflow_runs[]|[.id,.name,.status]|@tsv'); [[ -n $r ]] && break; done
echo "ci: ${r:-NOT STARTED}"; gh api "repos/cybermonklabs/legion/pulls/$PR" -q '[.mergeable,.mergeable_state,.head.sha]|@tsv'
