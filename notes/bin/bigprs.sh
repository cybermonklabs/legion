#!/usr/bin/env bash
# usage: bigprs.sh <main sha>
set -uo pipefail
cd /legion/scratch/tmp/fd
main=$1
python3 - > big.txt <<'P'
import json,re
raw=open('/legion/scratch/tmp/fd/prs2.json').read(); ps={}
for part in re.split(r'(?=\{"data":)',raw):
    if part.strip():
        for p in json.JSONDecoder().raw_decode(part)[0]['data']['repository']['pullRequests']['nodes']: ps[p['number']]=p
for p in ps.values():
    if p['files']['pageInfo']['hasNextPage']: print(p['number'])
P
url=$(git --git-dir="$(cat prs.git/objects/info/alternates | sed 's,/objects$,,')" remote get-url origin)
specs=(); while read -r n; do specs+=("+refs/pull/$n/head:refs/prs/$n"); done < big.txt
echo "big: ${#specs[@]}"
for ((i=0;i<${#specs[@]};i+=20)); do git --git-dir=prs.git fetch -q --no-tags "$url" "${specs[@]:i:20}" || echo "fetch failed at $i"; done
while read -r n; do
  base=$(git --git-dir=prs.git merge-base "$main" "refs/prs/$n" 2>/dev/null) || { echo "$n no merge base"; continue; }
  git --git-dir=prs.git diff --diff-filter=d --name-only "$base" "refs/prs/$n" -- packages/envoy packages/dispatch docs scripts > files.txt
  [ -s files.txt ] || continue
  xargs -a files.txt -d '\n' git --git-dir=prs.git grep -cE 'merge_bot_runner_|project_role_holder_marks|doc_conditional_edit_queue|repo_projects|ci_loss_interior_scan|repositoryOf\b|artifacts_row_security_propagate' "refs/prs/$n" -- | sed "s,refs/prs/,,"
done < big.txt > bighits.txt
wc -l bighits.txt; cut -d: -f1 bighits.txt | sort | uniq -c
