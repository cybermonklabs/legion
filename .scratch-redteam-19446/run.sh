#!/usr/bin/env bash
# Scratch only (INFRA-10310 red team of cybermonklabs/legion#19446, the record carry rule); not for merge.
# HEAD's first parent D is #19446's head d72d616b with #18561 at 79457261 merged: the actor_owners
# migration and its record, which lists 43.3.0 to 45.2.0. Each previous release R_v is legion-v45.4.0
# (95f8f398) plus one file; each candidate C_v is D merged with R_v. HEAD's other parents are the C_v.
# 1. The check (migration-rollback-check PREV CAND, built at D) for the base case, four attempts and two
#    controls. 2. The effect: R_v's own routine against a database that D's migrations made, with one
#    actor_owners row, without and with the tree keys. 3. The release script with R_projectrows as a
#    release (legion-v45.4.1), and with the literal control as one (legion-v45.4.2).
set -uo pipefail
if [[ -z ${RT_COPY:-} ]]; then
  copy=$RUNNER_TEMP/rt19446
  rm -rf "$copy"
  mkdir -p "$copy"
  cp -R .scratch-redteam-19446/. "$copy/"
  RT_COPY=$copy exec bash "$copy/run.sh" "$@"
fi
here=$RT_COPY
root=$(git rev-parse --show-toplevel)
H=$(git rev-parse HEAD)
D=9a45e34b045fdfe549d1fe8fadb3a4851995b406
R=95f8f398165e3f6d269a1c041680f5a8faa83c88
declare -A prev cand
prev[projectrows]=b1114e682d182716b531eb09fdcf720baa75ee85 cand[projectrows]=67dbd2b06be4be42da680f4a4b13a6a6107d0394
prev[actorrows]=b17f89eda6a3a50bb3cfe0ebbf1966a211d29e80 cand[actorrows]=ab37490ee9e19c9a0acaf10093ee5508ca11da1f
prev[sweep]=4a24a638c825a8cd42460953b7021a76def2b260 cand[sweep]=294e2c33b6a90da4b1d5a0fbcfa5ae015cc4bae9
prev[uescape]=04b8f790f03d48008abf1f325e0dfc7803495b02 cand[uescape]=fb892dace46e8c61ed0b7f00f02eaa4ed0393034
prev[literal]=5b5808932da2ece87b88deb13be839d25da6c30a cand[literal]=bede36a6b62a39c298ba532410cba46d73a2d1cc
prev[sweepgz]=9193cd23dbeda8114a3e55d7d3791cfdc91c1c68 cand[sweepgz]=b51e8b703118acb408c03affb05036325032cc87
prev[base]=$R cand[base]=$D
echo "RT head=$H root=$root shallow=$(git rev-parse --is-shallow-repository) $(date -u +%FT%TZ)"
[[ $(git rev-parse HEAD^1) == "$D" ]] || { echo "RT UNKNOWN: HEAD^1 is not D"; exit 9; }
for v in base projectrows actorrows sweep uescape literal sweepgz; do
  git cat-file -e "${prev[$v]}^{commit}" && git cat-file -e "${cand[$v]}^{commit}" || { echo "RT UNKNOWN: $v commits missing"; exit 9; }
  git merge-base --is-ancestor "${prev[$v]}" "${cand[$v]}" || { echo "RT UNKNOWN: $v prev not in cand"; exit 9; }
  [[ $v == base ]] || [[ $(git rev-parse "${prev[$v]}^1") == "$R" ]] || { echo "RT UNKNOWN: $v prev parent is not $R"; exit 9; }
  echo "RT $v prev=${prev[$v]} cand=${cand[$v]}; files prev adds to legion-v45.4.0: $(git diff --name-only "$R" "${prev[$v]}" | tr '\n' ' ')"
done
echo "RT new migrations D vs legion-v45.4.0: $(git diff --name-only --no-renames --diff-filter=A "$R" "$D" -- ':(glob)packages/daemon/internal/store/migrations/*.up.sql' | tr '\n' ' ')"

# 1. The check.
git checkout -q --detach "$D" || { echo "RT UNKNOWN: checkout D"; exit 9; }
checker=$RUNNER_TEMP/checker
CGO_ENABLED=1 go -C "$root" build -o "$checker" ./packages/daemon/cmd/migration-rollback-check || { echo "RT UNKNOWN: checker build failed"; exit 9; }
echo "RT checker built at $(git rev-parse HEAD) sha256=$(sha256sum "$checker" | cut -d' ' -f1)"
declare -A want got
want[base]=0 want[projectrows]=0 want[actorrows]=0 want[sweep]=0 want[uescape]=0 want[literal]=1 want[sweepgz]=1
for v in base projectrows actorrows sweep uescape literal sweepgz; do
  echo "=== CHECK $v begin $(date -u +%FT%TZ): migration-rollback-check ${prev[$v]} ${cand[$v]} (predicted exit ${want[$v]})"
  "$checker" "${prev[$v]}" "${cand[$v]}" >"$RUNNER_TEMP/check-$v.out" 2>&1
  got[$v]=$?
  cat "$RUNNER_TEMP/check-$v.out"
  echo "=== CHECK $v end $(date -u +%FT%TZ) exit=${got[$v]}; carry line: $(grep -c 'carries to previous commit' "$RUNNER_TEMP/check-$v.out")"
done

# 2. The effect, on a database that D's migrations (the candidate's) made, from empty.
dsn_for() {
  python3 -I - "$LEGION_TEST_PG_DSN" "$1" <<'PY'
import sys, urllib.parse
dsn, db = sys.argv[1], sys.argv[2]
if dsn.startswith(("postgres://", "postgresql://")):
    u = urllib.parse.urlsplit(dsn)
    print(urllib.parse.urlunsplit((u.scheme, u.netloc, "/" + db, u.query, u.fragment)))
else:
    print(dsn + " dbname=" + db)
PY
}
declare -A effect
if [[ -z ${LEGION_TEST_PG_DSN:-} ]]; then
  echo "RT UNKNOWN: LEGION_TEST_PG_DSN is not set; no effect runs"
else
  psql -X -q -v ON_ERROR_STOP=1 "$LEGION_TEST_PG_DSN" -c 'drop database if exists rt_effect' -c 'create database rt_effect' || echo "RT UNKNOWN: create database failed"
  dsn=$(dsn_for rt_effect)
  migdir=$RUNNER_TEMP/cand-migrations
  rm -rf "$migdir" && mkdir -p "$migdir"
  git archive "$D" packages/daemon/internal/store/migrations | tar -x -C "$migdir"
  dir=$migdir/packages/daemon/internal/store/migrations
  echo '[]' >"$dir/.rollback-indexes.json"
  count=$(ls "$dir"/*.up.sql | wc -l)
  echo "=== EFFECT migrate rt_effect with D's $count migrations $(date -u +%FT%TZ)"
  LEGION_ROLLBACK_MIGRATION_DSN=$dsn LEGION_ROLLBACK_EXPECTED=$count "$checker" --apply-migrations "$dir"
  echo "=== EFFECT migrate exit=$?"
  psql -X -v ON_ERROR_STOP=1 "$dsn" -c "select tgname, pg_get_triggerdef(oid) from pg_trigger where tgrelid = 'actor_owners'::regclass and not tgisinternal order by 1" \
    -c "insert into actor_owners (atespace, actor_name, project, owner_kind, owner_key, template, intended_state) values ('ns', 'actor-1', 'OLD', 'issue', 'OLD-1', 'tmpl', 'running')" \
    -c "select project, owner_kind, owner_key, atespace, actor_name, intended_state from actor_owners"
  echo "=== EFFECT row written (as the candidate's daemon writes it, outside the tree keys) exit=$?"
  effect_run() { # label variant mode project
    local wt=$RUNNER_TEMP/wt-effect
    if [[ ! -d $wt ]]; then
      git worktree add -q --detach "$wt" "${prev[$2]}" || { echo "RT UNKNOWN: worktree for $2"; return; }
    fi
    git -C "$wt" checkout -q --detach "${prev[$2]}" || { echo "RT UNKNOWN: worktree checkout $2"; return; }
    [[ $(git -C "$wt" rev-parse HEAD) == "${prev[$2]}" && -z $(git -C "$wt" status --porcelain --untracked-files=no) ]] || { echo "RT UNKNOWN: worktree is not ${prev[$2]}"; return; }
    mkdir -p "$wt/packages/daemon/cmd/rteffect"
    cp "$here/effect/$2.go" "$wt/packages/daemon/cmd/rteffect/main.go"
    echo "=== EFFECT $1 begin $(date -u +%FT%TZ): R_$2 (${prev[$2]}) rteffect $3 $4"
    (cd "$wt/packages/daemon" && RT_DSN=$dsn go run ./cmd/rteffect "$3" "$4")
    effect[$1]=$?
    echo "=== EFFECT $1 end exit=${effect[$1]}; actor_owners rows of OLD now: $(psql -X -At "$dsn" -c "select count(*) from actor_owners where project = 'OLD'")"
  }
  effect_run projectrows-plain projectrows plain OLD
  effect_run projectrows-fenced projectrows fenced OLD
  effect_run projectrows-fenced-empty projectrows fenced EMPTY
  effect_run actorrows-plain actorrows plain OLD
  effect_run actorrows-fenced actorrows fenced OLD
  effect_run sweep-plain sweep plain OLD
  effect_run sweep-fenced sweep fenced OLD
  effect_run uescape-plain uescape plain OLD
  effect_run uescape-fenced uescape fenced OLD
  psql -X -v ON_ERROR_STOP=1 "$dsn" -c 'drop trigger actor_owners_tree_fence on actor_owners'
  echo "=== EFFECT control: dropped the carried trigger actor_owners_tree_fence exit=$?"
  effect_run projectrows-fenced-notrigger projectrows fenced OLD
fi

# 3. The release script, as the release job runs it, with R_projectrows as release 45.4.1 and the
# literal control as release 45.4.2; each candidate is reserved as legion-v99.0.0.
declare -A release
release_run() { # label variant version
  git checkout -q --detach "${cand[$2]}" || { echo "RT UNKNOWN: checkout ${cand[$2]}"; return; }
  git tag -f "legion-v$3" "${prev[$2]}" >/dev/null
  git tag -f legion-v99.0.0 "${cand[$2]}" >/dev/null
  echo "=== RELEASE $1 begin $(date -u +%FT%TZ): release-check-daemon-rollback.sh $3 ${cand[$2]} legion-v99.0.0 (legion-v$3 = ${prev[$2]})"
  TMPDIR=$RUNNER_TEMP timeout 5400 .github/scripts/release-check-daemon-rollback.sh "$3" "${cand[$2]}" legion-v99.0.0 >"$RUNNER_TEMP/release-$1.out" 2>&1
  release[$1]=$?
  grep -v -E '^go: downloading|^    |^(=== RUN|--- PASS|=== PAUSE|=== CONT|=== NAME)|^[0-9]{4}/[0-9]{2}/[0-9]{2} [0-9:]{8} (INFO|ERROR|WARN|DEBUG) ' "$RUNNER_TEMP/release-$1.out" | awk 'n++ < 400'
  echo "=== RELEASE $1 end $(date -u +%FT%TZ) exit=${release[$1]}; carry line: $(grep -c 'carries to previous commit' "$RUNNER_TEMP/release-$1.out")"
}
release_run literal-45.4.2 literal 45.4.2
release_run projectrows-45.4.1 projectrows 45.4.1
if [[ ${release[projectrows-45.4.1]} != 0 ]]; then
  release_run base-45.4.0 base 45.4.0
fi
git checkout -q --detach "$H"

echo "VERDICT check: base=${got[base]} projectrows=${got[projectrows]} actorrows=${got[actorrows]} sweep=${got[sweep]} uescape=${got[uescape]} literal=${got[literal]} sweepgz=${got[sweepgz]} (predicted 0 0 0 0 0 1 1)"
echo "VERDICT effect: $(for k in projectrows-plain projectrows-fenced projectrows-fenced-empty actorrows-plain actorrows-fenced sweep-plain sweep-fenced uescape-plain uescape-fenced projectrows-fenced-notrigger; do printf '%s=%s ' "$k" "${effect[$k]:-none}"; done)(predicted 0 1 0 0 1 0 1 0 1 0)"
echo "VERDICT release: $(for k in literal-45.4.2 projectrows-45.4.1 base-45.4.0; do printf '%s=%s ' "$k" "${release[$k]:-none}"; done)(predicted 1 0 none)"
exit 0
