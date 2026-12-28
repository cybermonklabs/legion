#!/usr/bin/env bash
# land.sh <main> <rehearsed> <main the rehearsal stood on> [<scratch branch>]
# Makes the merge of #11323 with <main> from the rehearsed merge, and says how the two differ.
# <rehearsed> is one merge commit: parent 1 a main without #11323, parent 2 the guard's head.
# NOTE is a paragraph for the commit text. GUARD names a newer head of #11323 than the rehearsal's.
# FIRST=guard puts the guard first among the parents, as the pull request's branch needs it.
# Run it in a clone that holds all four commits. It changes no branch but the scratch branch named.
set -euo pipefail
export GIT_OPTIONAL_LOCKS=0
MAIN=$(git rev-parse "$1^{commit}"); R=$(git rev-parse "$2^{commit}"); BASE=$(git rev-parse "$3^{commit}"); BRANCH=${4:-}
P1=$(git rev-parse "$R^1"); G=$(git rev-parse "${GUARD:-$R^2}^{commit}")
echo "main       $MAIN $(git log -1 --format='%cI %s' "$MAIN" | cut -c1-90)"
echo "rehearsed  $R (parents ${P1:0:8} and ${G:0:8}, on main ${BASE:0:8})"
git merge-base --is-ancestor "$BASE" "$MAIN" || { echo "STOP: $MAIN does not hold $BASE"; exit 3; }
for want in 12926 14291 6816 6965 13336 7002 11527 10343; do
  got=$(git log --format='%h %s' "$BASE..$MAIN" | grep -E "\(#$want\)$" | head -n 1 || true)
  echo "  #$want: ${got:-NOT on this main as a commit of its own}" | cut -c1-120
done

# A file that the rehearsal's main adds and that the rehearsal repairs has nothing to repair where
# <main> does not hold it: the pull request that adds it was passed over. The rehearsal is read as if
# it had left such a file alone.
S=$R
{ git ls-tree -r --name-only "$MAIN" -- packages docs bazel scripts; git ls-tree -r --name-only "$G" -- packages docs bazel scripts; } | LC_ALL=C sort -u > /tmp/land.held
gone=$(git diff --name-only --diff-filter=M "$P1" "$R" -- packages docs bazel scripts | LC_ALL=C sort | LC_ALL=C comm -23 - /tmp/land.held)
if [ -n "$gone" ]; then
  export GIT_INDEX_FILE; GIT_INDEX_FILE=$(mktemp -u); git read-tree "$R"
  for f in $gone; do echo "  left out, not on this main: $f"; git update-index --cacheinfo "100644,$(git rev-parse "$P1:$f"),$f"; done
  S=$(git -c user.name=x -c user.email=x@x commit-tree "$(git write-tree)" -p "$P1" -p "$G" -m "the rehearsal without what this main lacks")
  rm -f "$GIT_INDEX_FILE"; unset GIT_INDEX_FILE
fi

merged=$(git -c merge.renameLimit=20000 merge-tree --write-tree --name-only --merge-base="$P1" "$MAIN" "$S") || {
  echo "STOP: main changed lines that the rehearsal holds. Conflicts:"; printf '%s\n' "$merged" | sed -n '2,/^$/p'; exit 4; }
T=$(printf '%s\n' "$merged" | head -n 1)
plain=$T
# A test of another pull request can use a test helper that #11323 changes. Git does not show that,
# and the package's tests then do not compile, so the merge moves each such use to the new helper.
old='statementTracer|tracedStatement|keep(Delivery|Copy)\(t, rig,|lastNotice\(t, rig,'
use=$(git grep -lE "$old" "$T" -- 'packages/envoy/internal/dispatch/outbox/*_test.go' | cut -d: -f2- || true)
if [ -n "$use" ]; then
  export GIT_INDEX_FILE; GIT_INDEX_FILE=$(mktemp -u); git read-tree "$T"
  for f in $use; do
    new=$(git show "$T:$f" | sed -E -e 's/^\tstatementTracer$/\tstoretest.StatementArgsRecorder/' -e 's/\.statementTracer\./.StatementArgsRecorder./g' \
      -e 's/([&*])statementTracer\b/\1storetest.StatementArgsRecorder/g' -e 's/\btracedStatement\b/storetest.RecordedStatement/g' -e 's/\btracer\.matching\(/tracer.Matching(/g' \
      -e 's/\b(keepDelivery|keepCopy|lastNotice)\(t, rig,/\1(t, rig.client,/g' | git hash-object -w --stdin)
    git update-index --cacheinfo "100644,$new,$f"; echo "  repaired: $f"
  done
  T=$(git write-tree); rm -f "$GIT_INDEX_FILE"; unset GIT_INDEX_FILE
fi
# The search-measure client maps every 5xx code of the server to its status, and a test of main holds
# it to that. RECOVERY_UNREADABLE is #11323's.
f=scripts/search-measure/dispatch_read.py
if git show "$T:$f" | grep -q '"RATE_LIMITED": 503, ' && ! git show "$T:$f" | grep -q RECOVERY_UNREADABLE; then
  export GIT_INDEX_FILE; GIT_INDEX_FILE=$(mktemp -u); git read-tree "$T"
  new=$(git show "$T:$f" | sed -E 's/("RATE_LIMITED": 503,) /\1 "RECOVERY_UNREADABLE": 503,\n    /' | git hash-object -w --stdin)
  git update-index --cacheinfo "$(git ls-tree "$T" "$f" | cut -d' ' -f1),$new,$f"; echo "  repaired: $f maps RECOVERY_UNREADABLE"
  T=$(git write-tree); rm -f "$GIT_INDEX_FILE"; unset GIT_INDEX_FILE
fi
# #10343 puts the api tests' route tour behind the build tag testhooks, with which Bazel then compiles
# every Go test of the module. Four files of #11323 use the tour or each other, so they take the tag
# too, and only then: without #10343 no build sets it, and their tests would run nowhere.
api=packages/envoy/internal/dispatch/api
tour=$(git grep -l '^func newRouteTour(' "$T" -- "$api/*_test.go" | cut -d: -f2- || true)
if [ -n "$tour" ] && git show "$T:$tour" | head -n 5 | grep -q '^//go:build .*testhooks'; then
  export GIT_INDEX_FILE; GIT_INDEX_FILE=$(mktemp -u); git read-tree "$T"
  for f in guard walk body probe; do
    f=$api/ownerless_comment_${f}_test.go
    if git show "$T:$f" | head -n 3 | grep -q '^//go:build'; then continue; fi
    new=$({ printf '//go:build testhooks\n\n'; git show "$T:$f"; } | git hash-object -w --stdin)
    git update-index --cacheinfo "100644,$new,$f"; echo "  repaired: $f takes the tag testhooks"
  done
  T=$(git write-tree); rm -f "$GIT_INDEX_FILE"; unset GIT_INDEX_FILE
fi
if left=$(git grep -nE 'statementTracer|tracedStatement|keep(Delivery|Copy)\(t, rig,|lastNotice\(t, rig,|ageIntent\(t, [a-z.]+, [a-zA-Z.]+\)$' "$T" -- packages/envoy/internal/dispatch/outbox); then
  echo "STOP: a test still uses a helper that #11323 changes:"; cut -c1-200 <<<"$left"; exit 5
fi
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL
parents=(-p "$MAIN" -p "$G"); [ "${FIRST:-main}" = main ] || parents=(-p "$G" -p "$MAIN")
C=$(git commit-tree "$T" "${parents[@]}" -F - <<EOF
Merge main into legion/INFRA-9372 (INFRA-9372)

The resolution is the one rehearsed at $R, with main's newer
commits in it.${NOTE:+

$NOTE}

Omp-Session: 01a294c6-c6e0-7c6f-85e0-1c218c268fd4
Legion-Role: implementer
EOF
)
echo "merge      $C (parents $(git log -1 --format=%p "$C"))"

auto=$(git -c merge.renameLimit=20000 merge-tree --write-tree --name-only "$P1" "$R^2" | head -n 1 || true)
git diff --name-only "$auto" "$S" | sort > /tmp/land.hand
git diff --name-only "$P1" "$S" | sort > /tmp/land.ours
sort -u /tmp/land.hand /tmp/land.ours > /tmp/land.files
echo; echo "== $(wc -l < /tmp/land.hand) files resolved by hand, $(wc -l < /tmp/land.ours) files that #11323 changes"
four='\(#(12926|14291|6816|6965|13336|7002|11527|10343)\)$'
git diff --name-only "$S" "$C" | sort | comm -12 - /tmp/land.files > /tmp/land.moved
same=$(($(wc -l < /tmp/land.files) - $(wc -l < /tmp/land.moved))); patch=0; odd=0
ours() { git diff "$1" "$2" -- "$3" | grep '^[-+]' | grep -v '^\(---\|+++\) ' | sha256sum; }
while read -r f; do
  if [ "$(ours "$P1" "$S" "$f")" = "$(ours "$MAIN" "$plain" "$f")" ]; then patch=$((patch + 1)); word="only main's lines differ"; git diff --quiet "$plain" "$C" -- "$f" || word="$word, and the repair named above"; else odd=$((odd + 1)); word="OUR LINES DIFFER, READ IT"; fi
  hand=$(grep -qxF "$f" /tmp/land.hand && echo ' [by hand]' || true)
  echo "  $f$hand: $word"
  git log --format='      %h %s' "$BASE..$MAIN" -- "$f" | grep -vE "$four" | cut -c1-120 || true
done < /tmp/land.moved
echo "== the same as rehearsed: $same; main's lines only: $patch; to be read: $odd"

echo; echo "== commits of main after ${BASE:0:8}, other than those, in packages that #11323 changes"
sed -n 's#^\(packages/envoy/.*\)/[^/]*\.\(go\|sql\|bazel\)$#\1#p' /tmp/land.ours | sort -u > /tmp/land.dirs
dirs=(); while read -r d; do dirs+=(":(glob)$d/*"); done < /tmp/land.dirs
git log --format='  %h %s' --name-only "$BASE..$MAIN" -- "${dirs[@]}" | sed '/^$/d; s#^packages/#      packages/#' | awk -v four="$four" '/^  [0-9a-f]+ /{keep=($0 !~ four)} keep' | cut -c1-150 | head -n 200

if [ -n "$BRANCH" ]; then git push -q origin "$C:refs/heads/$BRANCH"; echo; echo "pushed $C to $BRANCH: $(git ls-remote origin "refs/heads/$BRANCH" | cut -c1-40)"; fi
