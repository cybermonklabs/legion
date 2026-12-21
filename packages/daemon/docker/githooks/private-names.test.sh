#!/usr/bin/env bash
set -euo pipefail

here=$(cd -- "$(dirname -- "$0")" && pwd -P)
if [[ -n ${GITLEAKS_RUNFILE:-} ]]; then
  GITLEAKS=${TEST_SRCDIR:?}/$GITLEAKS_RUNFILE
fi
gitleaks=$(command -v "${GITLEAKS:-gitleaks}")
scratch=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/private-names-test.XXXXXX")
trap 'rm -rf -- "$scratch"' EXIT
mkdir -p "$scratch/bin" "$scratch/home" "$scratch/hooks" "$scratch/github.com/cybermonklabs"
ln -s "$gitleaks" "$scratch/bin/gitleaks"
export PATH="$scratch/bin:$PATH" HOME="$scratch/home" XDG_CONFIG_HOME="$scratch/home/.config"
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_COUNT=0 GIT_ALLOW_PROTOCOL=file
unset GIT_DIR GIT_WORK_TREE GIT_CONFIG_PARAMETERS GITLEAKS_CONFIG
export PRIVATE_NAMES_GITLEAKS_CONFIG="$scratch/rules.toml"
cat > "$PRIVATE_NAMES_GITLEAKS_CONFIG" <<'TOML'
title = "Synthetic pre-push rule"

[[rules]]
id = "fixture-term"
description = "Synthetic pre-push finding"
regex = '''zebracorn-fixture'''
TOML

public=$scratch/github.com/cybermonklabs/legion.git
other=$scratch/other.git
updates=$scratch/updates
args=$scratch/args
push_log=$scratch/push.log
export LEGION_TEST_HOOK_UPDATES=$updates LEGION_TEST_HOOK_ARGS=$args
cat > "$scratch/bin/legion" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$@" > "$LEGION_TEST_HOOK_ARGS" || exit
if [[ ${LEGION_TEST_SKIP_INPUT:-0} == 1 ]]; then exit "${LEGION_TEST_STATUS:-0}"; fi
cat > "$LEGION_TEST_HOOK_UPDATES" || exit
exit "${LEGION_TEST_STATUS:-0}"
SH
chmod +x "$scratch/bin/legion"

fail() {
  echo "FAIL: $*" >&2
  if [[ -f $push_log ]]; then cat "$push_log" >&2; fi
  exit 1
}

landed() {
  local got
  got=$(git --git-dir="$1" for-each-ref --format='%(objectname)' "$2")
  [[ $got == "$3" ]] || fail "$2 at $1: expected '${3:-absent}', found '${got:-absent}'"
}

refused() {
  local remote=$1 ref=$2 diagnostic=$3
  if git push "$remote" "HEAD:$ref" > "$push_log" 2>&1; then
    landed "$public" "$ref" ''
    fail "push to $ref returned success"
  fi
  landed "$public" "$ref" ''
  [[ $(<"$push_log") == *"$diagnostic"* ]] || fail "$ref did not report $diagnostic"
  [[ ! -e $updates ]] || fail 'Legion ran after the private-name scan refused the push'
}

install_hook() {
  case $1 in
    composed)
      # Repoint only the installed Legion executable, as the Go wrapper harness does.
      sed "s|exec '/opt/legion/bin/legion'|exec '$scratch/bin/legion'|" \
        "$here/pre-push" > "$scratch/hooks/pre-push"
      if [[ -f $here/private-names ]]; then
        install -m 755 "$here/private-names" "$scratch/hooks/private-names"
      fi
      chmod +x "$scratch/hooks/pre-push"
      ;;
    standalone) install -m 755 "$here/private-names" "$scratch/hooks/pre-push" ;;
  esac
}

check_destinations() {
  local url scanner=$scratch/hooks/private-names
  for url in https://github.com/cybermonklabs/legion https://github.com/sjawhar/legion \
    ssh://git@github.com/cybermonklabs/legion.git git@github.com:sjawhar/legion.git; do
    if PRIVATE_NAMES_GITLEAKS_CONFIG="$scratch/no-rules.toml" \
      "$scanner" origin "$url" < /dev/null > "$push_log" 2>&1; then
      fail "$url did not require the rules file"
    fi
    [[ $(<"$push_log") == *"$scratch/no-rules.toml"* ]] || fail "$url did not name the missing rules"
  done
  for url in https://notgithub.com/cybermonklabs/legion https://example.invalid/github.com/cybermonklabs/legion; do
    PRIVATE_NAMES_GITLEAKS_CONFIG="$scratch/no-rules.toml" \
      "$scanner" origin "$url" < /dev/null > "$push_log" 2>&1 || fail "$url was scanned"
  done

  url=https://github.com/cybermonklabs/legion
  if PRIVATE_NAMES_GITLEAKS_CONFIG="$scratch/no-rules.toml" "$scanner" origin \
    "https://fixture-user:fixture-password@${url#https://}" < /dev/null > "$push_log" 2>&1; then
    fail 'the authenticated push did not require the rules file'
  fi
  local refusal
  refusal=$(<"$push_log")
  [[ $refusal == *"$url"* ]] || fail 'the refusal did not name the destination without user information'
  [[ $refusal != *fixture-user* && $refusal != *fixture-password* ]] || fail 'the refusal printed URL user information'
}

check_malformed_rules() {
  local rules=$scratch/malformed.toml
  printf '%s\n' '[[rules' > "$rules"
  git commit -qm 'Clean write with malformed rules' --allow-empty
  PRIVATE_NAMES_GITLEAKS_CONFIG="$rules" \
    refused origin refs/heads/malformed-rules 'unable to load gitleaks config, err: While parsing config: toml:'
}

check_many_known_refs() {
  local public=$scratch/many-$1/github.com/cybermonklabs/legion.git
  local url=file://$public ref=refs/heads/many-known-refs known i count
  git init -q --bare "$public"
  known=$(git rev-parse HEAD)
  git --git-dir="$public" fetch -q --no-tags "$PWD" HEAD
  # The hook's batch returns one entry per ref even when all tags point to the same commit.
  {
    printf '# pack-refs with: sorted\n'
    for ((i = 1; i <= 25000; i++)); do
      printf '%s refs/tags/fixture-%05d\n' "$known" "$i"
    done
  } > "$public/packed-refs"
  count=$(git ls-remote --refs --tags "$url" | wc -l) || fail 'could not read the guarded tag advertisement'
  [[ $count -eq 25000 ]] || fail "expected 25000 advertised tags, found $count"

  git commit -qm 'Clean write with many known refs' --allow-empty
  git push "$url" "HEAD:$ref" > "$push_log" 2>&1 || fail "push to $ref failed"
  landed "$public" "$ref" "$(git rev-parse HEAD)"

  rm -f "$updates" "$args"
  printf '%s\n' zebracorn-fixture > many-ref.txt
  git add many-ref.txt
  git commit -qm 'Add a file with many known refs'
  refused "$url" refs/heads/many-known-refs-content fixture-term
}

check_unavailable_promisor() (
  local public=$scratch/promisor-$1/github.com/cybermonklabs/legion.git
  local seed=$scratch/merge-source-$1 clone=$scratch/partial-$1
  local ref=refs/heads/partial-merge left right merge blob patch
  local fetch_error='^[^ ]+ ERR \[git\] .*could not fetch .* from promisor remote'
  git init -q --bare "$public"
  git init -q -b main "$seed"
  cd -- "$seed"
  git config user.name 'Hook Fixture'
  git config user.email fixture@example.invalid
  git config core.hooksPath "$scratch/hooks"
  git config uploadpack.allowFilter true
  printf '%s\n' base > shared.txt
  git add shared.txt
  git commit -qm 'Merge base'
  git switch -qc side
  printf '%s\n' right > shared.txt
  git commit -qam 'Right parent'
  right=$(git rev-parse HEAD)
  git switch -q main
  printf '%s\n' left > shared.txt
  git commit -qam 'Left parent'
  left=$(git rev-parse HEAD)

  # Only the merge itself is new to the destination, so a failed patch read cannot come from a parent commit.
  git push "$public" main:refs/heads/left side:refs/heads/right > "$push_log" 2>&1 || fail 'could not seed both parent refs'
  landed "$public" refs/heads/left "$left"
  landed "$public" refs/heads/right "$right"
  if git merge --no-commit side > "$push_log" 2>&1; then
    fail 'the fixture parents merged without a conflict'
  fi
  [[ $(git diff --name-only --diff-filter=U) == shared.txt ]] || fail 'the fixture must conflict on shared.txt'
  printf '%s\n' 'resolved fixture' > shared.txt
  git add shared.txt
  git commit -qm 'Resolve the merge'
  merge=$(git rev-parse HEAD)
  patch=$(git show --format= --remerge-diff "$merge" -- shared.txt) || fail 'could not read the complete remerge diff'
  grep -Fxq '+resolved fixture' <<< "$patch" || fail 'the remerge diff did not read the fixture resolution'
  blob=$(git rev-parse "$left:shared.txt")
  git cat-file -e "$blob" || fail 'the merge source lacks its left parent blob'

  git clone -q --filter=blob:none --no-checkout "file://$seed" "$clone" > "$push_log" 2>&1 || fail 'blobless clone failed'
  cd -- "$clone"
  git config core.hooksPath "$scratch/hooks"
  git remote set-url origin "file://$scratch/absent-promisor.git"
  [[ $(GIT_NO_LAZY_FETCH=1 git rev-list --parents -1 HEAD) == "$merge $left $right" ]] ||
    fail 'the blobless clone does not have the expected merge'
  [[ $(GIT_NO_LAZY_FETCH=1 git rev-list HEAD --not "$left" "$right") == "$merge" ]] ||
    fail 'the merge is not the only commit new to the guarded destination'
  if GIT_NO_LAZY_FETCH=1 git cat-file -e "$blob" > "$push_log" 2>&1; then
    fail 'the blobless clone already has the left parent blob'
  fi

  # The scanner can log the Git read failure without a nonzero exit status.
  LC_ALL=C GIT_NO_LAZY_FETCH=0 gitleaks git --no-banner --no-color --redact --verbose --log-level=warn \
    --config="$PRIVATE_NAMES_GITLEAKS_CONFIG" --ignore-gitleaks-allow \
    --log-opts="--no-ext-diff --no-textconv --no-color --text --remerge-diff --no-walk $merge" . \
    < /dev/null > "$push_log" 2>&1 || fail 'Gitleaks did not return zero after the failed Git read'
  grep -qE "$fetch_error" "$push_log" || fail 'Gitleaks did not log the failed promisor fetch'
  rm -f "$updates" "$args"

  LC_ALL=C GIT_NO_LAZY_FETCH=0 refused "$public" "$ref" 'private-names:'
  grep -qE "$fetch_error" "$push_log" || fail 'the push did not reach the failed remerge read in Gitleaks'
  git -C "$seed" push "$public" HEAD:refs/heads/full-merge > "$push_log" 2>&1 || fail 'the same merge with its blobs did not push'
  landed "$public" refs/heads/full-merge "$merge"
)

check_early_hook_exit() {
  local oid i log
  oid=$(git rev-parse HEAD)
  for ((i = 1; i <= 1500; i++)); do
    printf 'refs/heads/main %s refs/heads/fixture-%04d %040d\n' "$oid" "$i" 0
  done > "$scratch/large-update"

  # Git ignores SIGPIPE when it runs a hook.
  if ! log=$(trap '' PIPE; LEGION_TEST_SKIP_INPUT=1 "$scratch/hooks/pre-push" unrelated "$other" \
    < "$scratch/large-update" 2>&1); then
    fail "early exit changed the hook's success: $log"
  fi
  [[ -z $log ]] || fail "early exit printed a pipe error: $log"
}

exercise() {
  local mode=$1 base updated clean_merge
  install_hook "$mode"
  echo "Checking $mode hook"
  git init -q --bare "$public"
  git init -q --bare "$other"
  git init -q -b main "$scratch/work"
  cd -- "$scratch/work"
  git config user.name 'Hook Fixture'
  git config user.email fixture@example.invalid
  git config core.hooksPath "$scratch/hooks"
  git remote add origin "$public"
  git remote add unrelated "$other"
  git commit -qm 'Clean base' --allow-empty
  base=$(git rev-parse HEAD)

  printf '%s\n' zebracorn-fixture > contents.txt
  git add contents.txt
  git commit -qm 'Add a file'
  refused origin refs/heads/content fixture-term
  git config color.ui always
  refused origin refs/heads/color-diff fixture-term
  git config --unset color.ui
  git push unrelated HEAD:refs/heads/content > "$push_log" 2>&1
  landed "$other" refs/heads/content "$(git rev-parse HEAD)"
  git fetch -q unrelated
  rm -f "$updates" "$args"
  refused "$public" refs/heads/direct-url fixture-term
  git remote set-url --push unrelated "$public"
  refused unrelated refs/heads/push-url fixture-term
  if [[ $mode == composed ]]; then check_destinations; fi

  git reset -q --hard "$base"
  git commit -qm 'Mention zebracorn-fixture' --allow-empty
  refused origin refs/heads/message fixture-term

  git reset -q --hard "$base"
  printf '%s\n' 'zebracorn-fixture gitleaks:allow' > contents.txt
  git add contents.txt
  git commit -qm 'Add a file with an inline allow marker'
  refused origin refs/heads/inline-allow fixture-term

  git reset -q --hard "$base"
  printf '%s\n' clean > zebracorn-fixture.txt
  git add zebracorn-fixture.txt
  git commit -qm 'Add a document'
  refused origin refs/heads/path fixture-term

  git reset -q --hard "$base"
  printf '%s\n' '* -diff' > .gitattributes
  printf '%s\n' zebracorn-fixture > contents.txt
  git add .gitattributes contents.txt
  git commit -qm 'Add a file marked binary'
  refused origin refs/heads/no-diff-attribute fixture-term

  git reset -q --hard "$base"
  refused origin refs/heads/zebracorn-fixture fixture-term
  PRIVATE_NAMES_GITLEAKS_CONFIG="$scratch/no-rules.toml" \
    refused origin refs/heads/missing "$scratch/no-rules.toml"

  git switch -qc topic
  git commit -qm 'Clean topic' --allow-empty
  git switch -q main
  git commit -qm 'Clean main' --allow-empty
  git switch -q topic
  git merge -q --no-ff -m 'Merge main' main
  clean_merge=$(git rev-parse HEAD)
  printf '%s\n' zebracorn-fixture > resolution.txt
  git add resolution.txt
  git commit -q --amend --no-edit
  refused origin refs/heads/merge fixture-term
  git reset -q --hard "$clean_merge"
  git push origin HEAD:refs/heads/merge > "$push_log" 2>&1
  landed "$public" refs/heads/merge "$clean_merge"

  git push origin refs/heads/main:refs/heads/clean > "$push_log" 2>&1
  landed "$public" refs/heads/clean "$(git rev-parse main)"
  git commit -qm 'Clean update' --allow-empty
  updated=$(git rev-parse HEAD)
  git push origin refs/heads/topic:refs/heads/merge > "$push_log" 2>&1
  landed "$public" refs/heads/merge "$updated"
  if [[ $mode == composed ]]; then
    printf 'refs/heads/topic %s refs/heads/merge %s\n' "$updated" "$clean_merge" > "$scratch/expected"
    cmp "$scratch/expected" "$updates" || fail 'Legion received different update bytes'
    printf 'leak-check\npre-push\norigin\n%s\n' "$public" > "$scratch/expected"
    cmp "$scratch/expected" "$args" || fail 'Legion received different hook arguments'
    git commit -qm 'Clean change Legion refuses' --allow-empty
    if LEGION_TEST_STATUS=3 git push origin HEAD:refs/heads/merge > "$push_log" 2>&1; then
      fail 'the hook allowed a push Legion refused'
    fi
    landed "$public" refs/heads/merge "$updated"
  fi
  git push origin :refs/heads/merge > "$push_log" 2>&1
  landed "$public" refs/heads/merge ''
  if [[ $mode == composed ]]; then
    check_early_hook_exit
  fi
  rm -f "$updates" "$args"
  check_malformed_rules
  check_many_known_refs "$mode"
  check_unavailable_promisor "$mode"
  cd -- "$scratch"
  rm -rf -- "$scratch/work" "$public" "$other"
  rm -f "$updates" "$args"
}

exercise composed
exercise standalone
printf '%s\n' 'PASS: composed and standalone private-name pre-push hooks'
