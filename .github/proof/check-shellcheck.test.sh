#!/usr/bin/env bash
# Small per-case repositories test committed selection and exact checker statuses.
# Each case runs lint-inputs check --spec, the entry of the native shellcheck_check, with a
# recording executable as the declared tool, never whole-repository ShellCheck.
# Usage: LEGION_CHECKOUT=<final checkout> LINT_INPUTS_BIN=<built lint-inputs> bash check-shellcheck.test.sh
# Disposable proof: the retired .github/scripts/check-shellcheck.test.sh with one change, the
# source of its helpers (test-lib.sh and the mode helper), which is the supplied checkout's
# .github/scripts rather than this file's own directory.
set -euo pipefail
while read -r name; do unset "$name"; done < <(compgen -e GIT_)
unset BUILD_WORKSPACE_DIRECTORY
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_ALLOW_PROTOCOL=file
: "${LEGION_CHECKOUT:?supply the final checkout as LEGION_CHECKOUT}"
script_dir=$(cd "$LEGION_CHECKOUT/.github/scripts" && pwd)
source "$script_dir/test-lib.sh"
: "${LINT_INPUTS_BIN:?build //tools/bazelci/cmd/lint-inputs and supply LINT_INPUTS_BIN}"
case $LINT_INPUTS_BIN in /*) ;; *) LINT_INPUTS_BIN="$PWD/$LINT_INPUTS_BIN" ;; esac
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export GIT_CEILING_DIRECTORIES=$work
mkdir "$work/bin"
cat > "$work/bin/shellcheck" << STANDIN
#!/bin/sh
for file; do :; done
printf '%s\\n' "\$*" >> "$work/calls"
case \$file in
  *finding*) echo "\$file:1:6: error: array expansion [SC1087]"; exit 1 ;;
  *unreadable*) exit 2 ;;
  *status4*) exit 4 ;;
  *missing-status*) kill -KILL \$\$ ;;
esac
exit 0
STANDIN
chmod +x "$work/bin/shellcheck"
printf '{}\n' > "$work/bin/shellcheck.resolution.v1.json"
# A jq that writes the launcher's one jq -j output, its list of the selection, and is then killed:
# the listing's status, not the output it left, decides whether the selection is read.
real_jq=$(command -v jq)
cat > "$work/bin/jq" << STANDIN
#!/bin/sh
if [ "\$1" = -j ]; then "$real_jq" "\$@"; kill -KILL \$\$; fi
exec "$real_jq" "\$@"
STANDIN
chmod +x "$work/bin/jq"
git_fixture() { git -c user.name='CI test' -c user.email=ci-test@example.com "$@"; }
fixture() {
  local root="$work/$1"
  mkdir -p "$root/.github/workflows" "$root/.github/scripts" "$root/lib" "$root/bazel/quality"
  git_fixture init -q -b main "$root"
  printf '* quality-class=config\n*.sh quality-class=shell\n*.txt quality-class=text\n' > "$root/.gitattributes"
  printf 'pins:\n  - name: shellcheck\n    version: 0.11.0\n    url: https://example.com/shellcheck-0.11.0.tar.xz\n    digest: %064d\n  - name: unrelated\n    version: 1\n' 0 > "$root/.github/ci-tools.yaml"
  printf 'name: ci\n' > "$root/.github/workflows/ci.yaml"
  printf '# native rule\n' > "$root/bazel/quality/defs.bzl"
  printf 'echo a\n' > "$root/a.sh"
  printf 'echo b\n' > "$root/lib/b.sh"
  git_fixture -C "$root" add -A
  git_fixture -C "$root" commit -q -m base
  echo "$root"
}
commit() { git_fixture -C "$1" add -A; git_fixture -C "$1" commit -q -m "$2"; }
runs=0
prepare() {
  local root=$1
  shift
  runs=$((runs + 1))
  facts="$work/facts-$runs"
  set +e
  out=$(cd "$root" && "$LINT_INPUTS_BIN" collect --head HEAD --mode-helper "$script_dir/dispatch-modules-mode.sh" --out "$facts" "$@" 2>&1)
  status=$?
  set -e
}
# execute_check: the native check's own entry, check --spec --result, over the spec that
# bazel/quality/defs.bzl writes for check = "shellcheck". The recording stand-in is the declared
# tool, and files maps each path of the shellcheck purpose in the collected inputs.json to its
# collected file. The launcher reads neither resolution nor platform; they name the stand-in's own.
execute_check() {
  : > "$work/calls"
  spec="$work/spec-$runs.json"
  jq -n --arg tool "$work/bin/shellcheck" --arg facts "$facts" --slurpfile inputs "$facts/inputs.json" '{
    schema: 1,
    check: "shellcheck",
    projection: "shellcheck.json",
    tool: $tool,
    resolution: ($tool + ".resolution.v1.json"),
    platform: "recording",
    files: ([$inputs[0].files[] | select(any(.purposes[]; . == "shellcheck")) | {(.path): ($facts + "/" + .path)}] | add),
    policy: [],
    fixtures: ""
  }' > "$spec"
  set +e
  out=$(SHELLCHECK_OPTS='--severity=style -x' "$LINT_INPUTS_BIN" check --spec "$spec" --result "$work/result-$runs.json" 2>&1)
  status=$?
  set -e
  given=$(cut -d ' ' -f 5- "$work/calls" | sort)
}
run_check() {
  local root=$1
  shift
  prepare "$root" "$@"
  : > "$work/calls"
  given=''
  if [ "$status" -eq 0 ]; then execute_check; fi
}
echo 'case: explicit local no-base is incomplete, not a whole-class pass'
root=$(fixture no-base)
run_check "$root" --event local --no-base
check 'returns missing-base non-pass' "$(is "$status" 2)"
check 'names missing-base incomplete' "$(contains "$out" 'missing-base incomplete')"
check 'runs no checker' "$(is "$given" '')"
echo 'case: full schedule reads the complete class with fixed flags'
run_check "$root" --event schedule --no-base
check 'full schedule passes' "$(is "$status" 0)"
check 'reads every shell file' "$(is "$given" "$(printf 'a.sh\nlib/b.sh')")"
check 'keeps error severity, no rc or external sources' "$(is "$(grep -c -x -- '--norc --severity=error --format=gcc -- [^ ]*' "$work/calls")" 2)"
echo 'case: changed surviving shell files only, not deletions or text'
root=$(fixture diff)
base=$(git -C "$root" rev-parse HEAD)
printf 'echo b2\n' >> "$root/lib/b.sh"
printf 'echo c\n' > "$root/c.sh"
git -C "$root" rm -q a.sh
printf 'echo $planted[1]\n' > "$root/finding.txt"
commit "$root" 'edit add delete and text'
run_check "$root" --event local --base "$base"
check 'changed scope passes' "$(is "$status" 0)"
check 'reads edited and added shell only' "$(is "$given" "$(printf 'c.sh\nlib/b.sh')")"
printf 'dirty checkout\n' > "$root/c.sh"
check 'selected bytes are committed' "$(is "$(cat "$facts/$(jq -r '.selected[] | select(.path == "c.sh") | .file' "$facts/shellcheck.json")")" 'echo c')"
echo 'case: empty selection preserves nonempty full membership'
root=$(fixture no-shell-change)
base=$(git -C "$root" rev-parse HEAD)
printf 'note\n' > "$root/notes.txt"
commit "$root" text
run_check "$root" --event local --base "$base"
check 'no shell change passes' "$(is "$status" 0)"
check 'invokes no checker' "$(is "$given" '')"
check 'retains complete class membership' "$(jq -e '.membership == ["a.sh","lib/b.sh"] and .selected == []' "$facts/shellcheck.json" > /dev/null && echo true || echo false)"
for trigger in .gitattributes bazel/quality/defs.bzl .github/workflows/ci.yaml; do
  echo "case: $trigger sweeps the class"
  root=$(fixture "sweep-$(basename "$trigger")")
  base=$(git -C "$root" rev-parse HEAD)
  printf '# edited\n' >> "$root/$trigger"
  printf 'echo c\n' > "$root/c.sh"
  commit "$root" trigger
  run_check "$root" --event local --base "$base"
  check 'sweep passes' "$(is "$status" 0)"
  check 'reads complete class' "$(is "$given" "$(printf 'a.sh\nc.sh\nlib/b.sh')")"
done
echo 'case: unrelated manifest rows do not sweep, effective ShellCheck rows do'
root=$(fixture pins)
base=$(git -C "$root" rev-parse HEAD)
printf '    extra: unrelated\n' >> "$root/.github/ci-tools.yaml"
commit "$root" unrelated
run_check "$root" --event local --base "$base"
check 'unrelated pin change passes without a checker' "$(is "$status:$given" '0:')"
printf '  - name: shellcheck-new\n    version: 0.11.0\n    url: https://example.com/shellcheck-0.11.0.tar.xz\n    digest: %064d\n' 1 >> "$root/.github/ci-tools.yaml"
commit "$root" shellcheck-pin
run_check "$root" --event local --base "$base"
check 'effective pin change sweeps' "$(is "$given" "$(printf 'a.sh\nlib/b.sh')")"
echo 'case: unavailable base is preparation failure'
run_check "$root" --event local --base 0123456789abcdef0123456789abcdef01234567
check 'unknown base exits 2' "$(is "$status" 2)"
check 'names missing object' "$(contains "$out" '0123456789abcdef0123456789abcdef01234567')"
check 'no checker ran' "$(is "$given" '')"
echo 'case: empty class refuses full scan'
root=$(fixture empty-class)
printf '* quality-class=text\n' >> "$root/.gitattributes"
commit "$root" empty
run_check "$root" --event schedule --no-base
check 'empty class exits 2' "$(is "$status" 2)"
check 'names empty shell class' "$(contains "$out" 'shell class lists no tracked file')"
check 'no checker ran' "$(is "$given" '')"
echo 'case: statuses 0, 1, 2 and 4 and highest aggregate are retained'
for value in finding unreadable status4; do
  root=$(fixture "$value")
  printf 'echo\n' > "$root/$value.sh"
  commit "$root" status
  run_check "$root" --event schedule --no-base
  case $value in finding) expected=1 ;; unreadable) expected=2 ;; status4) expected=4 ;; esac
  check "$value status is retained" "$(is "$status" "$expected")"
  if [ "$value" = finding ]; then
    check 'keeps checker finding' "$(contains "$out" 'SC1087')"
    check 'does not call findings a tool error' "$(is "$(contains "$out" 'ShellCheck exited 1')" false)"
  else
    check 'names the failing file' "$(contains "$out" "$value.sh")"
  fi
done
printf 'echo\n' > "$root/finding.sh"
printf 'echo\n' > "$root/unreadable.sh"
commit "$root" aggregate
run_check "$root" --event schedule --no-base
check 'highest aggregate is 4' "$(is "$status" 4)"
check 'reads every file exactly once' "$(is "$(wc -l < "$work/calls" | tr -d ' ')" 5)"
echo 'case: signalled process has no status and cannot pass'
root=$(fixture missing-status)
printf 'echo\n' > "$root/missing-status.sh"
commit "$root" signal
run_check "$root" --event schedule --no-base
check 'missing status counts as 2' "$(is "$status" 2)"
check 'names missing process status' "$(contains "$out" 'no process status')"
echo 'case: absent blob and malformed projection are preparation failures'
prepare "$root" --event schedule --no-base
blob=$(jq -r '.selected[0].file' "$facts/shellcheck.json")
rm "$facts/$blob"
execute_check
check 'unreadable blob exits 2' "$(is "$status" 2)"
check 'unreadable blob starts no checker' "$(is "$given" '')"
printf '{}\n' > "$facts/shellcheck.json"
execute_check
check 'malformed projection exits 2' "$(is "$status" 2)"
check 'malformed is not missing-base incomplete' "$(is "$(contains "$out" 'missing-base incomplete')" false)"
echo 'case: a failed listing of the selection is a preparation failure, not a clean pass'
root=$(fixture listing)
prepare "$root" --event schedule --no-base
JQ_BIN="$work/bin/jq" execute_check
check 'failed listing exits 2' "$(is "$status" 2)"
check 'failed listing starts no checker' "$(is "$given" '')"
check 'names the failed listing' "$(contains "$out" 'listing the selected shell files')"
echo 'case: failed file preparation starts no checker'
root=$(fixture link-failure)
prepare "$root" --event schedule --no-base
mkdir "$work/fail-ln"
printf '#!/bin/sh\nexit 1\n' > "$work/fail-ln/ln"
chmod +x "$work/fail-ln/ln"
PATH="$work/fail-ln:$PATH" execute_check
check 'failed symlink exits 2' "$(is "$status" 2)"
check 'failed symlink starts no checker' "$(is "$given" '')"
check 'names failed file preparation' "$(contains "$out" 'cannot prepare selected shell file')"
summary 'committed ShellCheck projections and process statuses'
