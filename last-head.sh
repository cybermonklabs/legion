#!/usr/bin/env bash
set -euo pipefail
if [ $# -lt 4 ] || [ $# -gt 6 ]; then
  cat >&2 <<'USAGE'
usage: last-head.sh <own head> <last head of the pull request below> <its number> <main> [<file> <commit>]

Merges main into a pull request whose predecessor main holds as one squashed commit.
Run it in a clone that has the commits. It makes one commit, whose parents are <own head> and <main>,
prints its hash, and moves no branch and no working copy.
<file> <commit>: where <file> alone conflicts, take its text from <commit>.

exit 0: merged, and both checks pass
exit 1: a conflict is left, nothing is made
exit 3: merged, and a check found a difference: read it before you push
USAGE
  exit 2
fi
own=$(git rev-parse --verify "$1^{commit}")
below=$(git rev-parse --verify "$2^{commit}")
number=$3
main=$(git rev-parse --verify "$4^{commit}")
file=${5:-}
from=${6:-}
work=$(mktemp -d)
trap 'rm -r "$work"' EXIT
status=0

lines() { git diff -U0 "$1" "$2" | { grep -E '^(\+|-|diff)' || true; } | { grep -vE '^(\+\+\+|---) ' || true; }; }
conflicts() { { grep '^CONFLICT' "$1" || true; } | sed 's/.*Merge conflict in //'; }

landed=$(git log --format='%H %s' "$(git merge-base "$main" "$below")..$main" | { grep -E "\(#$number\)\$" || true; } | head -n 1 | cut -d' ' -f1)
if [ -z "$landed" ]; then
  echo "main holds no commit named (#$number)"
  exit 1
fi
lines "$(git merge-base "$landed^" "$below")" "$below" > "$work/below"
lines "$landed^" "$landed" > "$work/landed"
if diff "$work/below" "$work/landed" > "$work/diff"; then
  echo "check 1 passes: #$number landed as $landed with the lines of $below"
else
  echo "check 1 FAILS: #$number landed as $landed with other lines than $below:"
  cat "$work/diff"
  status=3
fi

if ! git merge-tree --write-tree --name-only --messages "$below" "$own" > "$work/joined"; then
  echo "the own head conflicts with $below in:"
  conflicts "$work/joined"
  exit 1
fi
joined=$(git commit-tree "$(head -n 1 "$work/joined")" -p "$own" -p "$below" -m 'the own head with the pull request below')

git merge-tree --write-tree --name-only --messages "$main" "$own" > "$work/plain" || true
echo "a plain merge of main conflicts in: $(conflicts "$work/plain" | tr '\n' ' ')"

if git merge-tree --write-tree --name-only --messages --merge-base="$below" "$main" "$joined" > "$work/merged"; then
  tree=$(head -n 1 "$work/merged")
  echo "with $below as the base, git merges every file by itself"
elif [ -n "$file" ] && [ "$(conflicts "$work/merged")" = "$file" ]; then
  export GIT_INDEX_FILE=$work/index
  git read-tree "$(head -n 1 "$work/merged")"
  git update-index --cacheinfo "$(git ls-tree "$from" -- "$file" | awk '{print $1","$3}'),$file"
  tree=$(git write-tree)
  unset GIT_INDEX_FILE
  echo "$file conflicts and has the text of $from: read it against both sides"
  status=3
else
  echo "with $below as the base, these still conflict:"
  conflicts "$work/merged"
  exit 1
fi

printf 'Merge main, which holds #%s as one squashed commit\n\nThis branch has the commits of #%s already, and git cannot see that they are the squashed one. The merge uses the last head of #%s, %s, as its base.\n' "$number" "$number" "$number" "$below" > "$work/message"
for trailer in ${LAST_HEAD_TRAILERS:-}; do printf '%s' "${trailer/=/: }"; echo; done > "$work/trailers"
if [ -s "$work/trailers" ]; then { echo; cat "$work/trailers"; } >> "$work/message"; fi
result=$(git commit-tree "$tree" -p "$own" -p "$main" -F "$work/message")

lines "$below" "$joined" > "$work/before"
lines "$main" "$result" > "$work/after"
if diff "$work/before" "$work/after" > "$work/diff"; then
  echo "check 2 passes: the own added and removed lines are those of $own ($(wc -l < "$work/after") lines)"
else
  echo "check 2 FAILS: the own added and removed lines differ from those of $own:"
  cat "$work/diff"
  status=3
fi
echo "result $result"
exit $status
