#!/usr/bin/env bash
# usage: names.sh; who names a dropped table or index: main, and the lines that each open pull request adds
set -uo pipefail; unset GIT_DIR GIT_INDEX_FILE
D=/legion/scratch/tmp/fd/mb; R=/legion/repos/github.com/cybermonklabs/legion/.git; G="git --git-dir=$R -c gc.auto=0 -c core.deltaBaseCacheLimit=8m"
P='repo_projects|project_role_holder_marks|ci_loss_interior_scan|merge_bot_runner_event(s|_failures|_positions|s_parked)|events_repo_project'
: > $D/prs; after=null
while :; do
  p=$(timeout 60 gh api graphql -f query="query{repository(owner:\"cybermonklabs\",name:\"legion\"){pullRequests(states:OPEN,first:100,after:$after){pageInfo{hasNextPage endCursor}nodes{number headRefOid isDraft title}}}}") || exit 1
  jq -r '.data.repository.pullRequests.nodes[]|[.number,.headRefOid,.isDraft,.title]|@tsv' <<<"$p" >> $D/prs
  [ "$(jq -r .data.repository.pullRequests.pageInfo.hasNextPage <<<"$p")" = true ] || break
  after="\"$(jq -r .data.repository.pullRequests.pageInfo.endCursor <<<"$p")\""
done
echo "open: $(wc -l < $D/prs)"
timeout 200 $G fetch --no-tags --no-write-fetch-head origin +refs/heads/main:refs/impl7/main5 2>&1 | tail -1
cut -f1 $D/prs | sed 's#.*#+refs/pull/&/head:refs/impl7/open/&#' > $D/specs
timeout 900 $G fetch --no-tags --no-write-fetch-head --stdin origin < $D/specs 2>&1 | tail -1
echo "== main, outside old migrations"; $G grep -n -E "$P" refs/impl7/main5 -- . ':!*/migrations/2026*' ':!*.har' | cut -d: -f2- | cut -c1-170 > $D/names.main; wc -l < $D/names.main
: > $D/names.open
while IFS=$'\t' read -r n h dr ti; do
  b=$($G merge-base refs/impl7/main5 $h) || { echo "no base: $n"; continue; }
  timeout 60 $G diff -U0 -G"$P" $b $h 2>/dev/null | awk -v n="$n" '/^\+\+\+ /{f=$2} /^\+[^+]/{print n "\t" f "\t" $0}' | grep -a -E "$P" | cut -c1-260 >> $D/names.open
done < $D/prs
cut -f1 $D/names.open | sort | uniq -c | sort -rn | while read c n; do echo "$c #$n $(awk -F'\t' -v n=$n '$1==n{print $3" "$4}' $D/prs | cut -c1-90)"; done
date -u +%H:%M:%S
