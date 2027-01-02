#!/usr/bin/env bash
# commit14.sh NEWREF BASE PARENT MSGFILE DIR: BASE's tree with the files of DIR that differ from it, as a commit on PARENT
set -uo pipefail; g() { git -C /legion/scratch/tmp/impl/w-lossj "$@"; }; n=$1 b=$2 p=$3 m=$4 t=$5; d=$(mktemp -d)
(cd "$t" && find . -type f ! -name '*.orig' ! -name '*.rej' | sed 's|^\./||' | sort) > $d/f; sed "s|^|$(realpath "$t")/|" $d/f | g hash-object -w --stdin-paths > $d/h; paste $d/h $d/f | sed 's/^/100644 /' | sed 's/^100644 \([0-9a-f]*\)\t/100644 \1\t/' > $d/ii
g ls-tree -r $b -- packages/envoy/internal/cipher/natscallout packages/envoy/internal/testnats packages/envoy/ARCHITECTURE.md docs/site/src/content/docs/broker/operate.md | awk '{print $1" "$3"\t"$4}' | sort > $d/have; sort $d/ii | comm -23 - $d/have > $d/new; cut -f2 $d/new
GIT_INDEX_FILE=$d/ix g read-tree $b; GIT_INDEX_FILE=$d/ix g update-index --add --index-info < $d/new
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
c=$({ cat "$m"; printf '\nLegion-Role: implementer\nOmp-Session: 01a2b865-3517-7e94-9c3c-86325a5224dd\n'; } | g commit-tree "$(GIT_INDEX_FILE=$d/ix g write-tree --missing-ok)" -p "$p"); g update-ref refs/keep/$n $c; echo "$n $c"; g diff --shortstat $b $c; rm -rf "$d"
