#!/usr/bin/env bash
# open-small.sh merge | open: after #11323 is on main.
# merge: the small change with the main of this minute, on scratch-small-now. open: push the branch and open the pull request.
set -euo pipefail; B=$(cd "$(dirname "$0")" && pwd); cd $B/trial; K=$(cat $B/small-main2.sha); BR=legion/INFRA-9372.small-change
if [ "$1" = merge ]; then
  for i in 1 2 3; do timeout 120 git fetch -q origin +refs/heads/main:refs/remotes/origin/main && break; done
  export GIT_OPTIONAL_LOCKS=0 GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL
  M=$(git rev-parse origin/main); git log --format='%s' 881f18103e66^2..$M | grep -q '(#11323)$' || { echo "STOP: #11323 is not on main $M"; exit 3; }
  o=$(git -c merge.renameLimit=20000 merge-tree --write-tree --name-only $K $M 2>/dev/null || true); c=$(echo "$o" | grep CONFLICT || true); [ -z "$c" ] || { echo "CONFLICT"; echo "$c"; exit 1; }
  C=$(git commit-tree $(echo "$o" | head -n1) -p $K -p $M -m "Merge main into the small change, with #11323 on it (INFRA-9372)

Omp-Session: 01a294c6-c6e0-7c6f-85e0-1c218c268fd4
Legion-Role: implementer"); echo $C > $B/small-open.sha; echo "SMALL $C on main $(git log -1 --format='%h %cI' $M)"
  echo "files that differ from main but not in the small change's own diff:"; comm -23 <(git diff --name-only $M $C | sort) <(git diff --name-only 881f18103e66 $K | sort)
  echo "own lines the same as tested: $([ "$(git diff $M $C -- packages docs | grep '^[-+]' | grep -vE '^(\+\+\+|---)' | md5sum)" = "$(git diff 881f18103e66 $K -- packages docs | grep '^[-+]' | grep -vE '^(\+\+\+|---)' | md5sum)" ] && echo yes || echo NO)"
  timeout 120 git push -q -f origin $C:refs/heads/legion/INFRA-9372-scratch-small-now 2>&1 | grep -v '^remote' | tail -n 1 || true
else
  C=$(cat $B/small-open.sha); sed "s/@@HEAD@@/$C/g" $B/small-body.md > $B/small-body.final; ! grep -n '@@' $B/small-body.final || { echo "STOP: text not complete"; exit 4; }
  timeout 120 git push -q origin $C:refs/heads/$BR; gh pr create --repo cybermonklabs/legion --base main --head $BR --title "$(cat $B/small-title.txt)" --body-file $B/small-body.final ${2:-}
fi
