#!/usr/bin/env bash
# finish5.sh: rows 4 to 7 once more as commits with their messages, each with the edits of fixbuild.py on cmd/cipherd/BUILD.bazel; refs/keep/login-start-f4 to -f7, pushed as wip-start-final
set -uo pipefail; cd /legion/scratch/tmp/impl; L=$PWD/login-answer; g() { git -C w-lossj "$@"; }; p=packages/envoy/cmd/cipherd/BUILD.bazel; par=$(g rev-parse refs/keep/login-start-3p); d=$(mktemp -d)
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
for r in 4 5 6 7; do s=refs/keep/login-start-r$r; g show $s:$p > $d/b; python3 -I $L/fixbuild.py $r $d/b || exit 1
  GIT_INDEX_FILE=$d/ix g read-tree $s; printf '100644 %s\t%s\n' "$(g hash-object -w --path=$p $d/b)" $p | GIT_INDEX_FILE=$d/ix g update-index --index-info; t=$(GIT_INDEX_FILE=$d/ix g write-tree --missing-ok)
  par=$({ cat $L/m5-$r.txt; printf '\nLegion-Role: implementer\nOmp-Session: 01a2b865-3517-7e94-9c3c-86325a5224dd\n'; } | g commit-tree "$t" -p "$par"); g update-ref refs/keep/login-start-f$r "$par"; echo "f$r $par"; done
rm -f $d/b $d/ix; rmdir $d; g log --oneline --no-decorate -8 $par; g push -q -f origin "$par:refs/heads/legion/INFRA-9351.wip-start-final"; echo "push $?"; g diff --stat refs/keep/login-start-0 $par | cat
