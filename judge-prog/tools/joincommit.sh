#!/usr/bin/env bash
# joincommit.sh: the merge commit of c7 and part 5 on main, pushed to a branch of its own, and its runs
set -uo pipefail; cd /legion/scratch/tmp/impl; G="git -C w-lossj"; M=733065c31449dcdb76e97900e82459fad557b3e7; A=$($G rev-parse refs/keep/judge-prog-c7); T=$(sed -n 1p judge-prog/merge.out)
export GIT_INDEX_FILE=$PWD/.idx.judge-join; rm -f $GIT_INDEX_FILE; $G read-tree $T || exit 1
for f in $(cd judge-prog/mg && find . -type f | sed 's#^\./##'); do h=$($G hash-object -w --no-filters $PWD/judge-prog/mg/$f); m=$($G ls-files -s -- ":/$f" | grep -v '[123]	' | cut -d' ' -f1); $G update-index --force-remove $f; $G update-index --add --cacheinfo ${m:-100644},$h,$f || exit 1; done
T=$($G write-tree --missing-ok) || exit 1; rm -f $GIT_INDEX_FILE; unset GIT_INDEX_FILE
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
C=$({ cat judge-prog/msg/join.txt; printf '\nLegion-Role: implementer\nOmp-Session: 01a2b865-3517-7e94-9c3c-86325a5224dd\n'; } | $G commit-tree $T -p $A -p $M) || exit 1; $G update-ref refs/keep/judge-prog-join $C; echo "join $C"; $G diff --stat=140 $M $C | cat
$G push -q origin $C:refs/heads/legion/INFRA-9351.wip-judge-prog-join; echo "pushed $? $C"
