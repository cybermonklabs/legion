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
  cd -- "$scratch"
  rm -rf -- "$scratch/work" "$public" "$other"
  rm -f "$updates" "$args"
}

exercise composed
exercise standalone
printf '%s\n' 'PASS: composed and standalone private-name pre-push hooks'
