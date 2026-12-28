#!/usr/bin/env bash
# late.sh: #11323's pushed head merged with the main of this minute, on scratch-late
set -u; B=$(cd "$(dirname "$0")" && pwd); cd $B/trial; G=881f18103e66428aa7ebf6679cb02beccd22a2b2
for i in 1 2 3 4; do timeout 120 git fetch -q origin +refs/heads/main:refs/remotes/origin/main && break; done
export GIT_OPTIONAL_LOCKS=0 GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL
M=$(git rev-parse origin/main); o=$(git -c merge.renameLimit=20000 merge-tree --write-tree --name-only $G $M 2>/dev/null); c=$(echo "$o" | grep CONFLICT); [ -n "$c" ] && { echo "CONFLICT with main $M"; echo "$c"; exit 1; }
C=$(git commit-tree $(echo "$o" | head -n1) -p $G -p $M -m "Trial: #11323 at 881f1810 with main ${M:0:10} (INFRA-9372)

Omp-Session: 01a294c6-c6e0-7c6f-85e0-1c218c268fd4
Legion-Role: implementer"); echo $C > $B/late.sha; echo "main $(git log -1 --format='%H %cI %s' $M | cut -c1-130)"; echo "LATE $C"
timeout 120 git push -q -f origin $C:refs/heads/legion/INFRA-9372-scratch-late 2>&1 | grep -v '^remote' | tail -n 1; git ls-remote origin refs/heads/legion/INFRA-9372-scratch-late | cut -c1-90
echo "== new tests, lists and census files on main since dbf57f39"; git diff --diff-filter=A --name-only dbf57f39690 $M -- packages/envoy packages/dispatch packages/contracts scripts bazel docs | grep -E '_test\.(go|py)|\.test\.(ts|tsx|sh)|census|inventory|\.tsv|golden|testdata' | head -n 60
echo "== main's changes to files that we change"; comm -12 <(git diff --name-only dbf57f39690 $M | sort) <(git diff --name-only dbf57f39690 $G | sort)
