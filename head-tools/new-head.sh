#!/usr/bin/env bash
# Usage: new-head.sh <old head> <new head> <old suffix> <new suffix> <frozen main>
#
# Everything a new head of LINUX-3826 needs before its runs, from the refs of the head before it:
#   1. the frozen base: <frozen main> with the new head's packages/dispatch/e2e and the posted
#      files (posted-files.txt), pushed as frozen-base-<new suffix>, then check-frozen-base.sh;
#   2. each control of CONTROLS rebuilt as the new head plus only its own change, from
#      <name>-<old suffix>, with its changed lines compared, pushed as <name>-<new suffix>;
#   3. the controls set: the new head plus the .controls/ of controls-<old suffix>, with the
#      patches that do not apply compared with noapply-expected.txt, pushed as controls-<new suffix>;
#   4. W47's run commit: the new head plus the .w47/ of w47-run-<old suffix>, every revert patch
#      applying, pushed as w47-run-<new suffix>;
#   5. the base Go case: the frozen base plus the new head's two scale-plan test files, pushed as
#      base-go-scale-<new suffix>;
#   6. fixture v61's eligibility.patch: applies to the new head with no offset or fuzz and holds the
#      changed lines of git diff <new head> control-eligibility-<new suffix>;
# and prints the terms amendment's ref list. A step that fails says so and the rest go on; the
# exit status is 1 when any check fails. Refs are on origin under refs/heads/legion/LINUX-3826.
set -u
OLD=${1:?old head}; NEW=${2:?new head}; OS=${3:?old suffix}; NS=${4:?new suffix}; MAIN=${5:?frozen main}
for c in "$OLD" "$NEW" "$MAIN"; do [[ "$c" =~ ^[0-9a-f]{40}$ ]] || { echo "full commits required: $c" >&2; exit 2; }; done
HERE=$(cd "$(dirname "$0")" && pwd)
R=${LEGION_REPO:-/legion/workspaces/cybermonklabs/legion/linux-3826}
P=refs/heads/legion/LINUX-3826
FIXTURE='gs://theorem-build-io/in/linux/LINUX-3826/native-v61-app.tar.gz#1797679071035126'
CONTROLS=(control-eligibility control-owner-wide ctl-w30 ctl-w41 ctl-credit ctl-r61 ctl-r62 ctl-mermaid
  ctl-mermaid2 anchored-control mutation-split-holder mutation-naming-hold
  ctl-W5-answer-shown-before-scoped-read lab197-revert)
SCRATCH=$(mktemp -d -p "${TMPDIR:-/tmp}") || exit 2
trap 'rm -rf "$SCRATCH"' EXIT
fail=0
refs=()
ref() { git -C "$R" ls-remote origin "$P.$1" | cut -c1-40; }
have() { git -C "$R" cat-file -e "$1" 2>/dev/null || timeout 300 git -C "$R" fetch -q origin "$1"; }
note() { echo "new-head: $*"; }
bad() { echo "new-head: FAIL: $*"; fail=1; }

# A commit of the new head plus the directory <dir> as commit <src> holds it.
with_dir() { # <src> <dir> <message>
  local idx tree
  idx=$(mktemp -p "$SCRATCH") || return 1
  GIT_INDEX_FILE=$idx git -C "$R" read-tree "$NEW" &&
    GIT_INDEX_FILE=$idx git -C "$R" read-tree --prefix="$2/" "$1:$2" &&
    tree=$(GIT_INDEX_FILE=$idx git -C "$R" write-tree) &&
    git -C "$R" commit-tree "$tree" -p "$NEW" -m "$3"
}

# The patches under <dir> of commit <c> that do not apply to it, one path a line.
not_applying() { # <c> <dir>
  local wt=$SCRATCH/wt-$RANDOM
  git -C "$R" worktree add -q --detach "$wt" "$1" || return 1
  (cd "$wt" && find "$2" -name '*.patch' | sort | while read -r p; do git apply --check -p1 "$p" 2>/dev/null || echo "$p"; done)
  git -C "$R" worktree remove --force "$wt"
}

note "1. frozen base at main ${MAIN:0:8}"
FW=$SCRATCH/frozen
mapfile -t POSTED < <(grep -v '^$' "$HERE/posted-files.txt")
QUOTED=(); for f in "${POSTED[@]}"; do QUOTED+=("root-file:\"$f\""); done
if jj -R "$R" workspace add --name "frozen-$NS" -r "$MAIN" "$FW" >/dev/null 2>&1 &&
  jj -R "$FW" restore --from "$NEW" 'root:"packages/dispatch/e2e"' "${QUOTED[@]}" >/dev/null 2>&1 &&
  jj -R "$FW" commit -m "test(dispatch): frozen base at main ${MAIN:0:8} with the e2e harness and posted files of ${NEW:0:12}" >/dev/null 2>&1; then
  FROZEN=$(jj -R "$FW" log -r @- --no-graph -T commit_id)
  refs+=("$FROZEN:$P.frozen-base-$NS")
  if bash "$HERE/check-frozen-base.sh" "$R" "$FROZEN" "$MAIN" "$NEW" "$HERE/posted-files.txt" >"$SCRATCH/frozen.out" 2>&1; then
    note "frozen base $FROZEN: check-frozen-base PASS"
  else
    bad "check-frozen-base against $FROZEN"; tail -6 "$SCRATCH/frozen.out"
  fi
else
  FROZEN=""; bad "the frozen base could not be made"
fi
jj -R "$R" workspace forget "frozen-$NS" >/dev/null 2>&1

note "2. controls from -$OS onto ${NEW:0:12}"
CW=$SCRATCH/ctl
jj -R "$R" workspace add --name "ctl-$NS" -r "$NEW" "$CW" >/dev/null 2>&1 || bad "control workspace"
declare -A NEWREF
for name in "${CONTROLS[@]}"; do
  src=$(ref "$name-$OS")
  [ -n "$src" ] || { bad "$name-$OS is not on origin"; continue; }
  have "$src"
  [ "$(git -C "$R" rev-parse "$src^")" = "$OLD" ] || { bad "$name-$OS's parent is not ${OLD:0:12}"; continue; }
  jj -R "$CW" new "$NEW" >/dev/null 2>&1
  if ! git -C "$R" diff "$OLD" "$src" | git -C "$CW" apply -p1 - 2>/dev/null; then
    bad "$name does not apply to ${NEW:0:12}: rebuild it by hand (git apply --3way) with the same changed lines"
    continue
  fi
  jj -R "$CW" commit -m "$(git -C "$R" log -1 --format=%s "$src" | sed 's/ over [0-9a-f]*.*$//') over ${NEW:0:12} (scratch, not for merge)" >/dev/null 2>&1
  c=$(jj -R "$CW" log -r @- --no-graph -T commit_id)
  if [ "$(git -C "$R" diff "$OLD" "$src" | grep '^[-+][^-+]')" = "$(git -C "$R" diff "$NEW" "$c" | grep '^[-+][^-+]')" ]; then
    note "$name ${src:0:8} -> $c, same changed lines"
    NEWREF[$name]=$c; refs+=("$c:$P.$name-$NS")
  else
    bad "$name: changed lines differ after the rebuild ($c)"
  fi
done
jj -R "$R" workspace forget "ctl-$NS" >/dev/null 2>&1

note "3. controls set"
CS=$(ref "controls-$OS")
if [ -n "$CS" ] && have "$CS" && CSN=$(with_dir "$CS" .controls "test(dispatch): the controls set at ${NEW:0:12}: ${NEW:0:12} plus .controls/ of ${CS:0:8} (scratch, not for merge)"); then
  not_applying "$CSN" .controls >"$SCRATCH/noapply.txt"
  if diff -q "$HERE/noapply-expected.txt" "$SCRATCH/noapply.txt" >/dev/null; then
    note "controls set $CSN: the $(wc -l <"$SCRATCH/noapply.txt") patches that do not apply are the expected ones"
    refs+=("$CSN:$P.controls-$NS")
  else
    bad "controls set $CSN: the patches that do not apply differ from noapply-expected.txt:"
    diff "$HERE/noapply-expected.txt" "$SCRATCH/noapply.txt"
  fi
else
  bad "controls-$OS"
fi

note "4. W47 run commit"
WR=$(ref "w47-run-$OS")
if [ -n "$WR" ] && have "$WR" && WRN=$(with_dir "$WR" .w47 "test(dispatch): W47 at ${NEW:0:12}: ${NEW:0:12} plus .w47/ of ${WR:0:8} (scratch, not for merge)"); then
  not_applying "$WRN" .w47 >"$SCRATCH/w47-noapply.txt"
  if [ -s "$SCRATCH/w47-noapply.txt" ]; then
    bad "W47 $WRN: revert patches that do not apply (re-cut each to the same removed lines):"; cat "$SCRATCH/w47-noapply.txt"
  else
    note "W47 $WRN: every revert patch applies"; refs+=("$WRN:$P.w47-run-$NS")
  fi
else
  bad "w47-run-$OS"
fi

note "5. base Go case"
API=packages/envoy/internal/dispatch/api
if [ -n "$FROZEN" ]; then
  idx=$(mktemp -p "$SCRATCH")
  GIT_INDEX_FILE=$idx git -C "$R" read-tree "$FROZEN"
  for f in agent_conversation_scale_plan_test.go comment_thread_scale_plan_test.go; do
    GIT_INDEX_FILE=$idx git -C "$R" update-index --add --cacheinfo "100644,$(git -C "$R" rev-parse "$NEW:$API/$f"),$API/$f"
  done
  BG=$(git -C "$R" commit-tree "$(GIT_INDEX_FILE=$idx git -C "$R" write-tree)" -p "$FROZEN" \
    -m "test(dispatch): the base Go case at ${FROZEN:0:8}: the scale-plan test files as ${NEW:0:12} holds them, on the frozen base")
  note "base Go case $BG"; refs+=("$BG:$P.base-go-scale-$NS")
else
  bad "no frozen base, so no base Go case"
fi

note "6. fixture v61"
E=${NEWREF[control-eligibility]:-}
if timeout 300 gcloud storage cp -q "$FIXTURE" "$SCRATCH/v61.tgz" >/dev/null 2>&1 && tar -xzf "$SCRATCH/v61.tgz" -C "$SCRATCH" 2>/dev/null; then
  patch=$(find "$SCRATCH" -name eligibility.patch | head -1)
  wt=$SCRATCH/wt-v61; git -C "$R" worktree add -q --detach "$wt" "$NEW"
  noise=$(cd "$wt" && git apply --check -v -p1 "$patch" 2>&1 | grep -ciE 'fuzz|offset|error')
  git -C "$R" worktree remove --force "$wt"
  [ "$noise" = 0 ] && note "v61's eligibility.patch applies with no offset or fuzz" || bad "v61's eligibility.patch: $noise offset, fuzz or error lines"
  if [ -n "$E" ] && [ "$(grep '^[-+][^-+]' "$patch")" = "$(git -C "$R" diff "$NEW" "$E" | grep '^[-+][^-+]')" ]; then
    note "v61's eligibility.patch = git diff ${NEW:0:12} ${E:0:8}"
  else
    bad "v61's eligibility.patch does not hold the changed lines of the eligibility control"
  fi
else
  bad "the v61 fixture could not be read"
fi

note "pushing ${#refs[@]} refs"
[ ${#refs[@]} -gt 0 ] && { timeout 1200 git -C "$R" push -q origin "${refs[@]}" 2>&1 | grep -v '^remote:' || true; }
echo
echo "## The amendment's ref list for ${NEW}"
for r in "${refs[@]}"; do
  c=${r%%:*}; name=${r##*/LINUX-3826.}
  live=$(ref "$name")
  [ "$live" = "$c" ] && echo "- \`$name\` \`$c\`" || { echo "- \`$name\` \`$c\` (NOT on origin)"; fail=1; }
done
exit $fail
