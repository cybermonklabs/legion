#!/usr/bin/env bash
# Run by worker-image.sh as uid 1000 in the exact-H image. H is writable at /work/legion,
# proof drivers are read-only at /proof, receipts go to /out, and installs/caches/fixtures
# stay in /scratch. Every contributor-facing mise call runs with CI unset and no trust override.
#
#   in-image.sh                              the complete proof at both mise versions
#   in-image.sh calls <receipts>             the inventory and exclusion calls at one version
#   in-image.sh exclusion <caller> <form> <receipts> <owned work>
#   in-image.sh install-line <source>        offline source selector, never runs mise
#   in-image.sh overwrite-list <count>       offline negative-control transformation on stdin

# Keep the complete current command, not a literal spelling of the old assignment. No match
# or multiple matches is a preparation failure, never an empty successful bash command.
install_line() {
  awk '
    /^[[:space:]]*#/ { next }
    /MISE_IGNORED_CONFIG_PATHS=/ && /mise install "\$pin"/ {
      line = $0; sub(/^[[:space:]]*/, "", line); count++
    }
    END {
      if (count != 1) {
        printf "expected exactly one install line in %s, found %d\n", FILENAME, count > "/dev/stderr"
        exit 1
      }
      print line
    }
  ' "$1"
}

# Deliberately restore only the overwritten-list bug, leaving the actual H command/function
# otherwise intact. Require the expected number of substitutions before running that control.
overwrite_list() {
  local text=$1 expected=$2 rest=$1 count=0
  local suffix='${MISE_IGNORED_CONFIG_PATHS:+:$MISE_IGNORED_CONFIG_PATHS}'
  while [[ $rest == *"$suffix"* ]]; do
    rest=${rest#*"$suffix"}
    count=$((count + 1))
  done
  if [ "$count" -ne "$expected" ]; then
    printf 'expected %s inherited-list suffixes, found %s\n' "$expected" "$count" >&2
    return 1
  fi
  printf '%s\n' "${text//"$suffix"/}"
}

case ${1:-} in
  install-line) install_line "${2:?}"; exit $? ;;
  overwrite-list) text=$(cat); overwrite_list "$text" "${2:?}"; exit $? ;;
esac

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=/work/legion
OLD=2026.8.12
omp_pin=$(<"$root/.omp-pin")
jj_pin=$(sed -n 's/^ARG JJ_TOOL=//p' "$root/packages/daemon/docker/worker.Dockerfile")
install_scripts=(
  scripts/e2e/lib/install-plugin-profile.sh
  scripts/e2e/claude-backend-tmux.sh
  docs/site/media/walkthroughs/legion-operator/record-casts.sh
)

# fresh_mise <dir>: each directory must be new, including HOME, not merely an empty trust store.
fresh_mise() {
  local part
  for part in data state cache config home; do
    [ ! -e "$1/$part" ] || { echo "refusing reused mise directory: $1/$part" >&2; return 1; }
  done
  mkdir -p "$1/data" "$1/state" "$1/cache" "$1/config" "$1/home"
  export MISE_DATA_DIR=$1/data MISE_STATE_DIR=$1/state MISE_CACHE_DIR=$1/cache MISE_CONFIG_DIR=$1/config HOME=$1/home
}

# mise may itself record trust for a tools-only config. Those entries are evidence, not failure.
TRUST_REFUSAL='[Uu]ntrusted|(is|are) not trusted|mise trust\b|Trust (them|it)\?'
trust_env() {
  local name
  for name in CI MISE_YES MISE_TRUSTED_CONFIG_PATHS MISE_IGNORED_CONFIG_PATHS MISE_PARANOID; do
    if [ -n "${!name+set}" ]; then printf '%s=%q\n' "$name" "${!name}"; else printf '%s unset\n' "$name"; fi
  done
}
trusted_entries() {
  [ ! -d "$1/trusted-configs" ] || find "$1/trusted-configs" -mindepth 1 -printf '%P\t%y\t%l\n' | LC_ALL=C sort
}
INHERITED_ENV=$(trust_env)
unset CI

if [ "${1:-}" = exclusion ]; then
  # All mutations are to this invocation's owned config fixtures or its shell function.
  # The H checkout and H's source files are only read here.
  set -euo pipefail
  caller=${2:?} form=${3:?} out=${4:?} work=${5:?}
  case $form in fixed|overwritten) ;; *) echo "unknown form: $form" >&2; exit 1 ;; esac
  [ ! -e "$work" ]
  mkdir -p "$out" "$work/parent/checkout/packages/daemon/sub"
  fixture=$work/parent/checkout
  parent=$work/parent/mise.toml
  cp "$root/mise.toml" "$fixture/mise.toml"
  cp "$root/mise.lock" "$fixture/mise.lock"
  if [ "$caller" = resolver ]; then
    # A valid pin, absent from this fresh store, makes the broken resolver refuse its fallback.
    printf '[tools]\nnode = "22.14.0"\n' >"$parent"
    mkdir -p "$fixture/scripts/e2e"
    ln -s "$root/scripts/e2e/lib" "$fixture/scripts/e2e/lib"
    {
      printf '%s\n' '#!/usr/bin/env bash' 'set -euo pipefail'
      declare -f trust_env overwrite_list
      cat <<'RESOLVER'
fail() { echo "FAIL: $*" >&2; exit 1; }
note() { echo "$*"; }
. "$source_root/scripts/e2e/lib/rig.sh"
declare -f real_bin_path >"$receipt/function.at-H.bash"
if [ "$form" = overwritten ]; then
  definition=$(overwrite_list "$(declare -f real_bin_path)" 2)
  eval "$definition"
fi
declare -f real_bin_path >"$receipt/function.executed.bash"
trust_env >"$receipt/env.command"
first_native bun >"$receipt/native.target"
: >"$receipt/ready"
real_bin_path "$work/realbin" bun
printf 'bun -> %s\n' "$(readlink "$work/realbin/bun")"
RESOLVER
    } >"$out/command.bash"
  else
    script=
    for candidate in "${install_scripts[@]}"; do
      if [ "$(basename "$candidate" .sh)" = "$caller" ]; then script=$candidate; fi
    done
    [ -n "$script" ]
    # Re-enabling this excluded config must fail before a named install can ignore other tools.
    printf '[tools\n' >"$parent"
    line=$(install_line "$root/$script")
    printf '%s\n' "$line" >"$out/install.at-H.line"
    if [ "$form" = overwritten ]; then line=$(overwrite_list "$line" 1); fi
    printf '%s\n' "$line" >"$out/install.executed.line"
    {
      printf '%s\n' '#!/usr/bin/env bash' 'set -euo pipefail'
      declare -f trust_env
      printf '%s\n' 'trust_env >"$receipt/env.command"' ': >"$receipt/ready"'
      printf '%s\n' "$line"
    } >"$out/command.bash"
  fi
  printf '%s\n' "$parent" >"$out/parent.path"
  cp "$parent" "$out/parent.before.toml"
  cp "$fixture/mise.toml" "$out/root.before.toml"
  cp "$fixture/mise.lock" "$out/lock.before"
  fresh_mise "$work/mise"
  find "$work/mise" -mindepth 2 -printf '%P\n' >"$out/store.before"
  trusted_entries "$MISE_STATE_DIR" >"$out/trusted.before"
  printf '%s\n' "$INHERITED_ENV" >"$out/env.inherited"
  trust_env >"$out/env.calls"
  mise --version >"$out/mise-version.out"
  command=(env -u CI "MISE_IGNORED_CONFIG_PATHS=$parent" "root=$fixture" "source_root=$root"
    "pin=$omp_pin" "work=$work" "receipt=$out" "form=$form" bash "$out/command.bash")
  printf '%s\0' "${command[@]}" >"$out/command.argv"
  printf 'cwd: %s\ncommand: ' "$fixture/packages/daemon/sub" >"$out/command.txt"
  printf '%q ' "${command[@]}" >>"$out/command.txt"
  printf '\n' >>"$out/command.txt"
  status=0
  (cd "$fixture/packages/daemon/sub" && "${command[@]}") </dev/null || status=$?
  printf '%s\n' "$status" >"$out/command.status"
  cp "$fixture/mise.toml" "$out/root.after.toml"
  cp "$fixture/mise.lock" "$out/lock.after"
  cp "$parent" "$out/parent.after.toml"
  if [ -L "$work/realbin/bun" ]; then readlink "$work/realbin/bun" >"$out/link.target"; else : >"$out/link.target"; fi
  if [ "$caller" = resolver ]; then cp "$work/real-bin-path.err" "$out/resolver.mise.raw.err"; fi
  # These read-only receipts run outside the malformed/valid parent, without any ignore override.
  query_status=0
  (cd / && mise ls --installed) >"$out/installed.raw.out" 2>"$out/installed.raw.err" </dev/null || query_status=$?
  printf '%s\n' "$query_status" >"$out/installed.status"
  python3 "$here/ansi.py" <"$out/installed.raw.out" >"$out/installed.out"
  if [ "$caller" != resolver ] && [ "$status" = 0 ]; then
    query_status=0
    (cd / && mise where "$omp_pin") >"$out/where.raw.out" 2>"$out/where.raw.err" </dev/null || query_status=$?
    printf '%s\n' "$query_status" >"$out/where.status"
    if [ "$query_status" = 0 ]; then
      omp_dir=$(<"$out/where.raw.out")
      query_status=0
      "$omp_dir/bin/omp" --version >"$out/omp.raw.out" 2>"$out/omp.raw.err" </dev/null || query_status=$?
      printf '%s\n' "$query_status" >"$out/omp.status"
    fi
  fi
  trusted_entries "$MISE_STATE_DIR" >"$out/trusted.after"
  exit "$status"
fi

if [ "${1:-}" = calls ]; then
  # Preserve stdout/stderr/status, exact argv, config bytes and lock bytes for every call.
  # Raw historical `mise install` may rewrite H's lock; only this owned container copy is restored.
  set -uo pipefail
  out=${2:?}
  stores=${PROOF_WORK_ROOT:?}/$(basename "$out")
  mkdir -p "$out" "$stores"
  printf '%s\n' "$INHERITED_ENV" >"$out/env.inherited"
  trust_env >"$out/env.calls"
  sub=$root/packages/daemon/sub
  mkdir -p "$sub"
  call() {
    local name=$1 status
    shift
    printf '%s\0' "$@" >"$out/$name.argv"
    printf 'cwd: %s\ncommand: ' "$sub" >"$out/$name.command.txt"
    printf '%q ' "$@" >>"$out/$name.command.txt"
    printf '\n' >>"$out/$name.command.txt"
    cp "$root/mise.toml" "$out/$name.root.before.toml" || exit 1
    cp "$root/mise.lock" "$out/$name.lock.before" || exit 1
    (cd "$sub" && "$@") >"$out/$name.raw.out" 2>"$out/$name.raw.err" </dev/null
    status=$?
    printf '%s\n' "$status" >"$out/$name.status"
    python3 "$here/ansi.py" <"$out/$name.raw.out" >"$out/$name.out" || exit 1
    python3 "$here/ansi.py" <"$out/$name.raw.err" >"$out/$name.err" || exit 1
    cp "$root/mise.toml" "$out/$name.root.after.toml" || exit 1
    cp "$root/mise.lock" "$out/$name.lock.after" || exit 1
    git -C "$root" status --porcelain -- mise.lock >"$out/$name.lock" || exit 1
    if [ -s "$out/$name.lock" ]; then
      git -C "$root" diff -- mise.lock >"$out/$name.lock.diff" || exit 1
      cp "$out/$name.lock.before" "$root/mise.lock" || exit 1
    fi
  }
  fresh_mise "$stores/mise-x-omp-first" || exit 1
  trusted_entries "$MISE_STATE_DIR" >"$out/mise-x-omp-first.trusted-before"
  call x-omp-first mise x "$omp_pin" -- omp --version
  call x-omp-first-ls mise ls --installed
  trusted_entries "$MISE_STATE_DIR" >"$out/mise-x-omp-first.trusted-after"
  fresh_mise "$stores/mise" || exit 1
  printf '%s\n' "$MISE_DATA_DIR" >"$out/mise-data-dir"
  trusted_entries "$MISE_STATE_DIR" >"$out/mise.trusted-before"
  call mise-version mise --version
  call which-bun mise which bun
  call where-omp-before mise where "$omp_pin"
  call install-omp mise install "$omp_pin"
  call x-omp mise x "$omp_pin" -- omp --version
  omp_dir=$(cd "$sub" && mise where "$omp_pin") || exit 1
  call x-omp-path mise x "$omp_pin" -- "$omp_dir/bin/omp" --version
  call install-jj mise install "$jj_pin"
  call x-jj mise x "$jj_pin" -- sh -c 'command -v jj'
  call ls-installed mise ls --installed
  trusted_entries "$MISE_STATE_DIR" >"$out/mise.trusted-after"
  # All three complete H lines, each in new data/state/cache/config/HOME directories.
  for script in "${install_scripts[@]}"; do
    name=line-$(basename "$script" .sh)
    line=$(install_line "$root/$script") || exit 1
    printf '%s\n' "$line" >"$out/$name.line"
    fresh_mise "$stores/mise-$name" || exit 1
    trusted_entries "$MISE_STATE_DIR" >"$out/mise-$name.trusted-before"
    call "$name" env "pin=$omp_pin" "root=$root" bash -c "$line"
    call "$name-ls" mise ls --installed
    call "$name-where" mise where "$omp_pin"
    trusted_entries "$MISE_STATE_DIR" >"$out/mise-$name.trusted-after"
  done
  fresh_mise "$stores/mise-x-first" || exit 1
  trusted_entries "$MISE_STATE_DIR" >"$out/mise-x-first.trusted-before"
  call x-jj-first mise x "$jj_pin" -- sh -c 'command -v jj'
  call x-jj-first-ls mise ls --installed
  trusted_entries "$MISE_STATE_DIR" >"$out/mise-x-first.trusted-after"
  for caller in resolver install-plugin-profile claude-backend-tmux record-casts; do
    for form in fixed overwritten; do
      name=exclude-$caller-$form
      call "$name" bash "$here/in-image.sh" exclusion "$caller" "$form" "$out/exclusions/$caller-$form" "$stores/exclusions/$caller-$form"
    done
  done
  exit 0
fi

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$here/lib.sh"
proof_init worker-image-calls
[ "$(git -C "$root" rev-parse HEAD)" = "${PROOF_H:?}" ] || { echo '::error::the checkout in the container is not H'; exit 1; }
mkdir -p "${PROOF_WORK_ROOT:?}"
cp "$root/mise.toml" "$PROOF_OUT/mise.toml.at-H"
cp "$root/mise.lock" "$PROOF_OUT/mise.lock.at-H"
# This checkout is the wrapper's owned copy, never a mounted delivery workspace.
trap 'cp "$PROOF_OUT/mise.toml.at-H" "$root/mise.toml"; cp "$PROOF_OUT/mise.lock.at-H" "$root/mise.lock"' EXIT
record "omp pin" "$omp_pin"
record "jj pin" "$jj_pin"
record "uid" "$(id -u)"
record "image mise" "$(command -v mise) $(mise --version)"
record "CI and trust settings the in-image driver inherited" "$(printf '%s\n' "$INHERITED_ENV" | tr '\n' ';')"
record "CI and trust settings of the driver's own mise calls" "$(trust_env | tr '\n' ';')"
image_runs=$PROOF_OUT/calls-image
old_runs=$PROOF_OUT/calls-$OLD

case_begin image-mise-version c-mise 'the worker image built at H carries mise 2026.12.4'
observe -- mise --version
expect_exit 0
expect_regex '^2026\.12\.4 linux-x64'
case_end

case_begin calls-at-image-mise c-mise-calls "the inventory of mise calls at the image's mise"
observe -- bash "$here/in-image.sh" calls "$image_runs"
expect_exit 0
expect_true 'the calls ran at 2026.12.4' grep -q '^2026\.12\.4 ' "$image_runs/mise-version.out"
case_end
outer=$PROOF_WORK_ROOT/outer-$OLD
mkdir -p "$outer"
case_begin calls-at-old-mise c-mise-calls "the same calls at mise $OLD"
observe --cwd / -- env MISE_DATA_DIR="$outer/data" MISE_STATE_DIR="$outer/state" MISE_CACHE_DIR="$outer/cache" \
  MISE_CONFIG_DIR="$outer/config" HOME="$outer/home" mise x "aqua:jdx/mise@$OLD" -- bash "$here/in-image.sh" calls "$old_runs"
expect_exit 0
expect_true "the calls ran at $OLD" grep -q "^$OLD " "$old_runs/mise-version.out"
case_end

# Preserve initial/final trust-store evidence and absence of contributor-facing trust failures.
# Exclusions are scoped inputs in their own cases, never a global trust/config bypass.
for run in image old; do
  dir=$image_runs
  [ "$run" = image ] || dir=$old_runs
  case_begin "trust-$run" c-mise-calls "with CI and every trust setting unset, each store starts with no trust entry and no call meets a trust prompt, refusal or untrusted-config error, at the $run mise"
  observe -- bash -c 'cd "$1" && for f in *.status; do echo "== ${f%.status}: status $(cat "$f")"; cat "${f%.status}.out" "${f%.status}.err"; done' sh "$dir"
  expect_true "the calls' shell held CI and every trust setting unset" bash -c '[ -s "$1" ] && ! grep -v " unset\$" "$1"' sh "$dir/env.calls"
  for store in mise-x-omp-first mise mise-x-first mise-line-install-plugin-profile mise-line-claude-backend-tmux mise-line-record-casts; do
    expect_true "the $store store's trusted-configs held no entry before its first call" bash -c '[ -f "$1" ] && [ ! -s "$1" ]' sh "$dir/$store.trusted-before"
    expect_true "the $store store's trusted-configs was listed after its last call" test -f "$dir/$store.trusted-after"
  done
  expect_absent "$TRUST_REFUSAL"
  record "CI and trust settings the calls' shell inherited at the $run mise" "$(tr '\n' ';' 2>/dev/null <"$dir/env.inherited" || echo missing)"
  for store in mise-x-omp-first mise mise-x-first mise-line-install-plugin-profile mise-line-claude-backend-tmux mise-line-record-casts; do
    record "trusted-configs of the $store store after its calls at the $run mise" "$(tr '\n' ';' 2>/dev/null <"$dir/$store.trusted-after" || echo missing)"
  done
  case_end
done

for run in image old; do
  dir=$image_runs
  [ "$run" = image ] || dir=$old_runs
  case_begin "x-omp-first-$run" c-mise-calls "in an empty store, mise x of the .omp-pin runs omp, and installs that pin alone, at the $run mise"
  observe -- bash -c 'echo "status $(cat "$1/x-omp-first.status")"; cat "$1/x-omp-first.out" "$1/x-omp-first.err"; echo "--- mise ls --installed:"; cat "$1/x-omp-first-ls.out"' sh "$dir"
  expect_true 'omp answered through mise x (exit 0)' test "$(cat "$dir/x-omp-first.status")" = 0
  expect_true 'omp printed a version' grep -q -E '[0-9]+\.[0-9]+\.[0-9]+' "$dir/x-omp-first.out"
  expect_true 'mise ls --installed lists the Oh My Pi pin alone' bash -c 'tools=$(awk "NF && \$1 != \"Tool\" {print \$1}" "$1" | sort -u); [ "$(printf "%s\n" "$tools" | wc -l)" -eq 1 ] && printf "%s\n" "$tools" | grep -q "oh-my-pi\$"' sh "$dir/x-omp-first-ls.out"
  expect_true 'no tool of the root mise.toml is installed' bash -c '! grep -q -E "golangci-lint|shellcheck|actionlint|conftest" "$1"' sh "$dir/x-omp-first-ls.out"
  expect_absent '[Uu]ntrusted|are not trusted|mise trust'
  record "mise.lock after the fresh-store mise x at the $run mise" "$(if [ -s "$dir/x-omp-first.lock" ]; then echo "rewritten: $(cat "$dir/x-omp-first.lock")"; else echo unchanged; fi)"
  case_end
done

normalized() {
  sed "s#$(cat "$1/mise-data-dir")#\$MISE_DATA_DIR#g" "$1/$2.out"
}
for call in which-bun where-omp-before install-omp x-omp x-omp-path install-jj x-jj; do
  case_begin "same-$call" c-mise-calls "$call exits and prints at the image's mise as at $OLD"
  observe -- bash -c 'echo "image status $(cat "$1/$3.status"), '"$OLD"' status $(cat "$2/$3.status")"; echo "--- image stdout:"; cat "$1/$3.out"; echo "--- image stderr:"; cat "$1/$3.err"; echo "--- '"$OLD"' stdout:"; cat "$2/$3.out"; echo "--- '"$OLD"' stderr:"; cat "$2/$3.err"' \
    sh "$image_runs" "$old_runs" "$call"
  expect_true 'the two statuses are equal' test "$(cat "$image_runs/$call.status")" = "$(cat "$old_runs/$call.status")"
  expect_true 'the two standard outputs are equal, each data directory written as $MISE_DATA_DIR' \
    test "$(normalized "$image_runs" "$call")" = "$(normalized "$old_runs" "$call")"
  expect_true "mise.lock is unchanged after the call at the image's mise" test ! -s "$image_runs/$call.lock"
  expect_absent '[Uu]ntrusted|are not trusted|mise trust'
  case_end
done

case_begin image-calls-state c-mise-calls "at the image's mise: omp answers, and mise ls --installed lists the two pins alone"
observe -- bash -c 'cat "$1/x-omp.out" "$1/x-jj.out"; echo "--- mise ls --installed:"; cat "$1/ls-installed.out"' sh "$image_runs"
expect_true 'omp answered through mise x' test "$(cat "$image_runs/x-omp.status")" = 0
expect_true 'jj answered through mise x' test "$(cat "$image_runs/x-jj.status")" = 0
expect_true 'mise ls --installed lists exactly two tools, the Oh My Pi pin and the jj pin' bash -c '
  tools=$(awk "NF && \$1 != \"Tool\" {print \$1}" "$1" | sort -u)
  [ "$(printf "%s\n" "$tools" | wc -l)" -eq 2 ] && printf "%s\n" "$tools" | grep -q "oh-my-pi\$" && printf "%s\n" "$tools" | grep -q "jj\$"' \
  sh "$image_runs/ls-installed.out"
expect_absent 'golangci-lint|shellcheck|actionlint|conftest'
case_end

for run in image old; do
  dir=$image_runs
  [ "$run" = image ] || dir=$old_runs
  for script in install-plugin-profile claude-backend-tmux record-casts; do
    case_begin "line-$script-$run" c-mise-calls "the install line of $script.sh leaves mise.lock unchanged at the $run mise"
    observe -- bash -c 'cat "$1/$2.line"; echo "status $(cat "$1/$2.status")"; cat "$1/$2.err"; echo "--- mise ls --installed:"; cat "$1/$2-ls.out"' sh "$dir" "line-$script"
    expect_true 'the line exited 0' test "$(cat "$dir/line-$script.status")" = 0
    expect_true 'mise.lock is unchanged' test ! -s "$dir/line-$script.lock"
    expect_true 'mise ls --installed lists the Oh My Pi pin alone' bash -c 'tools=$(awk "NF && \$1 != \"Tool\" {print \$1}" "$1" | sort -u); [ "$(printf "%s\n" "$tools" | wc -l)" -eq 1 ] && printf "%s\n" "$tools" | grep -q "oh-my-pi\$"' sh "$dir/line-$script-ls.out"
    expect_true 'the exact .omp-pin is installed' test "$(cat "$dir/line-$script-where.status")" = 0
    expect_true 'the root file bytes are unchanged' cmp -s "$dir/line-$script.root.before.toml" "$dir/line-$script.root.after.toml"
    expect_true 'the lock bytes are unchanged' cmp -s "$dir/line-$script.lock.before" "$dir/line-$script.lock.after"
    case_end
  done
done

case_begin x-first-image c-mise-calls "a mise x of the jj pin before any install installs it and leaves mise.lock unchanged at the image's mise"
observe -- bash -c 'cat "$1/x-jj-first.out"; cat "$1/x-jj-first.err"; cat "$1/x-jj-first-ls.out"' sh "$image_runs"
expect_true 'the call exited 0' test "$(cat "$image_runs/x-jj-first.status")" = 0
expect_true 'mise.lock is unchanged' test ! -s "$image_runs/x-jj-first.lock"
case_end
case_begin raw-installs-old c-mise-calls "at $OLD the inventory's raw mise install rewrites mise.lock, a path no repository call takes, as recorded"
observe -- bash -c 'for f in "$1"/*.lock.diff; do echo "== $f"; head -n 20 "$f"; done' sh "$old_runs"
expect_true "the raw mise install of the Oh My Pi pin rewrote mise.lock at $OLD" test -s "$old_runs/install-omp.lock"
expect_true 'the install lines of the three scripts did not' bash -c '[ ! -s "$1/line-claude-backend-tmux.lock" ] && [ ! -s "$1/line-record-casts.lock" ] && [ ! -s "$1/line-install-plugin-profile.lock" ]' sh "$old_runs"
record "calls that rewrote mise.lock at $OLD" "$(cd "$old_runs" && for f in *.lock; do [ -s "$f" ] && printf '%s ' "${f%.lock}"; done)"
case_end

# Real inherited-exclusion behavior: fixed H succeeds; removing only its inherited-list suffix
# fails, with the same root/lock bytes, arguments, fresh stores and no trust bypass.
for run in image old; do
  dir=$image_runs
  expected_version=2026.12.4
  if [ "$run" = old ]; then dir=$old_runs; expected_version=$OLD; fi
  for caller in resolver install-plugin-profile claude-backend-tmux record-casts; do
    for form in fixed overwritten; do
      name=exclude-$caller-$form
      receipt=$dir/exclusions/$caller-$form
      case_begin "$name-$run" c-mise-calls "$caller preserves the caller's excluded parent at mise $expected_version ($form form)"
      observe -- bash -c 'echo "status $(cat "$1/$2.status")"; cat "$1/$2.out" "$1/$2.err"; echo "--- installed:"; cat "$3/installed.out"' sh "$dir" "$name" "$receipt"
      expect_true 'the actual caller was reached after preparation' test -f "$receipt/ready"
      expect_true 'the caller status is the captured command status' test "$(cat "$dir/$name.status")" = "$(cat "$receipt/command.status")"
      expect_true "the call ran at mise $expected_version" grep -q "^$expected_version " "$receipt/mise-version.out"
      expect_true 'CI and trust overrides were unset before the explicit per-call input' bash -c '[ -s "$1" ] && ! grep -v " unset\$" "$1"' sh "$receipt/env.calls"
      expect_true 'only the explicit per-call ignored-config input was set' bash -c '[ "$(grep -c "^MISE_IGNORED_CONFIG_PATHS=" "$1")" -eq 1 ] && ! grep -v -E "^MISE_IGNORED_CONFIG_PATHS=| unset\$" "$1"' sh "$receipt/env.command"
      expect_true 'the data/state/cache/config/HOME stores started empty' bash -c '[ -f "$1" ] && [ ! -s "$1" ]' sh "$receipt/store.before"
      expect_true 'the trust store started empty' bash -c '[ -f "$1" ] && [ ! -s "$1" ]' sh "$receipt/trusted.before"
      expect_true 'the final trust entries were recorded' test -f "$receipt/trusted.after"
      expect_true 'the root fixture started with H bytes' cmp -s "$PROOF_OUT/mise.toml.at-H" "$receipt/root.before.toml"
      expect_true 'the lock fixture started with H bytes' cmp -s "$PROOF_OUT/mise.lock.at-H" "$receipt/lock.before"
      expect_true 'the root fixture bytes are unchanged' cmp -s "$receipt/root.before.toml" "$receipt/root.after.toml"
      expect_true 'the lock fixture bytes are unchanged' cmp -s "$receipt/lock.before" "$receipt/lock.after"
      expect_true 'the owned parent config is unchanged' cmp -s "$receipt/parent.before.toml" "$receipt/parent.after.toml"
      expect_true 'the installed-tools query succeeded' test "$(cat "$receipt/installed.status")" = 0
      expect_absent "$TRUST_REFUSAL"
      if [ "$form" = fixed ]; then
        expect_true 'H preserved the inherited exclusion and exited 0' test "$(cat "$dir/$name.status")" = 0
        if [ "$caller" = resolver ]; then
          expect_true 'the resolver linked the native bun on PATH' cmp -s "$receipt/native.target" "$receipt/link.target"
          expect_regex '^bun -> /'
          expect_true 'resolving installed no tool' bash -c '[ ! -s "$1" ]' sh "$receipt/installed.out"
        else
          expect_true 'only the Oh My Pi pin was installed' bash -c 'tools=$(awk "NF && \$1 != \"Tool\" {print \$1}" "$1" | sort -u); [ "$(printf "%s\n" "$tools" | wc -l)" -eq 1 ] && printf "%s\n" "$tools" | grep -q "oh-my-pi\$"' sh "$receipt/installed.out"
          expect_true 'the exact .omp-pin has an installed directory' test "$(cat "$receipt/where.status")" = 0
          expect_true 'the installed real omp answered' test "$(cat "$receipt/omp.status")" = 0
          expect_true 'the installed real omp printed a version' grep -q -E '[0-9]+\.[0-9]+\.[0-9]+' "$receipt/omp.raw.out"
        fi
      else
        expect_true 'overwriting the inherited list failed' test "$(cat "$dir/$name.status")" != 0
        expect_true 'the failed control installed no tool' bash -c '[ ! -s "$1" ]' sh "$receipt/installed.out"
        if [ "$caller" = resolver ]; then
          expect_line_all 'FAIL: real_bin_path' 'mise pins tools it has not installed' 'node'
          expect_true 'the refused resolver made no fallback link' test ! -s "$receipt/link.target"
        else
          expect_true 'the refusal names the excluded malformed parent config' grep -F -q -f "$receipt/parent.path" "$dir/$name.err"
          expect_regex '[Pp]ars|[Tt][Oo][Mm][Ll]|[Ii]nvalid|[Ee]xpected'
        fi
      fi
      record "trusted-configs after $name at $run mise" "$(tr '\n' ';' <"$receipt/trusted.after")"
      case_end
    done
  done
done

# real_bin_path as its callers run it, with no root tool installed.
rig_call() {
  local rig=$1 scratch
  scratch=$(mktemp -d)
  fresh_mise "$scratch/mise"
  cd "$root/packages/daemon" && bash -c '
    fail() { echo "FAIL: $*" >&2; exit 1; }
    note() { echo "$*"; }
    root=$1 work=$2
    . "$3"
    real_bin_path "$work/realbin" gh jj tmux bun
    for name in gh jj tmux bun; do printf "%s -> %s\n" "$name" "$(readlink "$work/realbin/$name")"; done' \
    sh "$root" "$scratch" "$rig"
}
git -C "$root" show "${PROOF_M:?}:scripts/e2e/lib/rig.sh" >"$PROOF_OUT/rig-at-M.sh"
for version in image "$OLD"; do
  case_begin "real-bin-path-$version" c-mise-calls "real_bin_path of H's rig.sh links gh, jj, tmux and bun at the $version mise"
  if [ "$version" = image ]; then
    observe -- rig_call "$root/scripts/e2e/lib/rig.sh"
  else
    observe -- env MISE_DATA_DIR="$outer/data" MISE_STATE_DIR="$outer/state" MISE_CACHE_DIR="$outer/cache" MISE_CONFIG_DIR="$outer/config" \
      HOME="$outer/home" mise x "aqua:jdx/mise@$OLD" -- bash -c "$(declare -f fresh_mise rig_call); root=$root; rig_call $root/scripts/e2e/lib/rig.sh"
  fi
  expect_exit 0
  for name in gh jj tmux bun; do expect_regex "^$name -> /"; done
  expect_true 'mise.lock is unchanged' bash -c '[ -z "$(git -C "$1" status --porcelain -- mise.lock)" ]' sh "$root"
  case_end
done
case_begin real-bin-path-main-rig c-mise-calls "main's rig.sh with H's root mise.toml fails real_bin_path naming the root tools mise has not installed"
observe -- rig_call "$PROOF_OUT/rig-at-M.sh"
expect_exit 1
expect_line 'mise pins tools it has not installed'
for tool in golangci-lint shellcheck actionlint conftest; do expect_line_all 'FAIL: real_bin_path' "$tool"; done
case_end

# Preserve the actual plugin installer, its own stderr, the skill rig and their installed-tools proof.
scratch=$(mktemp -d)
fresh_mise "$scratch/mise"
(cd "$root" && bun install --frozen-lockfile) >"$PROOF_OUT/bun-install.log" 2>&1
(
  cd "$root/packages/daemon/sub"
  # shellcheck source=scripts/e2e/lib/omp-home.sh
  . "$root/scripts/e2e/lib/omp-home.sh"
  make_omp_home "$scratch/omp-home"
  printf '%s\n' "MISE_DATA_DIR=$MISE_DATA_DIR" "XDG_CONFIG_HOME=$XDG_CONFIG_HOME" "JJ_CONFIG=$JJ_CONFIG" >"$scratch/omp-home.env"
) >"$PROOF_OUT/make-omp-home.raw.log" 2>&1
print_file "$PROOF_OUT/make-omp-home.raw.log"
omp_home_env=()
while IFS= read -r line; do omp_home_env+=("$line"); done <"$scratch/omp-home.env"
[ "${#omp_home_env[@]}" -eq 3 ]
case_begin install-plugin-profile c-mise-calls 'install-plugin-profile.sh installs pi-envoy into a profile through the Oh My Pi pin'
observe --cwd "$root/packages/daemon/sub" -- env "${omp_home_env[@]}" bash -c '
  "$1/scripts/e2e/lib/install-plugin-profile.sh" --package pi-envoy --profile pr7766 --home "$2/omp-home" --dest "$2/plugin-dest" 2>"$2/install-plugin-profile.err"' \
  sh "$root" "$scratch"
expect_exit 0
cp "$scratch/install-plugin-profile.err" "$CASE_DIR/stderr.raw.log"
strip_ansi <"$CASE_DIR/stderr.raw.log" >"$CASE_DIR/stderr.log"
cat "$CASE_DIR/stderr.log"
expect_true "its standard output is one absolute path, the installed manifest's" bash -c '[ "$(grep -c . "$1")" -eq 1 ] && grep -q "^/" "$1"' sh "$CASE_LOG"
expect_absent '[Uu]ntrusted|are not trusted|mise trust'
expect_true 'its standard error holds no trust prompt or refusal' bash -c '! grep -q -E "[Uu]ntrusted|are not trusted|mise trust" "$1"' sh "$CASE_DIR/stderr.log"
expect_true 'mise.lock is unchanged' bash -c '[ -z "$(git -C "$1" status --porcelain -- mise.lock)" ]' sh "$root"
case_end
case_begin skill-scenario-rig-calls c-mise-calls "the skill-scenario rig's mise where and mise x of the pin"
observe --cwd "$root/packages/daemon/sub" -- bash -c 'omp=$(mise where "$1")/bin/omp && mise x "$1" -- "$omp" --version' sh "$omp_pin"
expect_exit 0
expect_absent '[Uu]ntrusted|are not trusted|mise trust'
expect_true 'mise.lock is unchanged' bash -c '[ -z "$(git -C "$1" status --porcelain -- mise.lock)" ]' sh "$root"
case_end
case_begin installed-after-calls c-mise-calls 'mise ls --installed lists the Oh My Pi pin and no tool of the root mise.toml'
observe --cwd "$root/packages/daemon/sub" -- mise ls --installed
expect_exit 0
expect_line 'oh-my-pi'
expect_absent 'golangci-lint|shellcheck|actionlint|conftest'
case_end

# The [env] control changes only the wrapper's owned checkout and restores its exact bytes.
printf "\n[env]\nPLANTED = 'yes'\n" >>"$root/mise.toml"
case_begin env-planted c-mise-calls "with [env] PLANTED = 'yes' in the root file, mise x of the pin prints yes or stops for trust"
observe --cwd "$root/packages/daemon/sub" -- mise x "$omp_pin" -- sh -c 'echo "$PLANTED"'
expect_true 'the call printed yes, or stopped for trust' bash -c 'grep -q -x yes "$1" || grep -q -E "not trusted|mise trust" "$1"' sh "$CASE_LOG"
case_end
cp "$PROOF_OUT/mise.toml.at-H" "$root/mise.toml"
[ -z "$(git -C "$root" status --porcelain -- mise.toml mise.lock)" ]
record "trusted-configs of the driver's store after its calls" "$(trusted_entries "$MISE_STATE_DIR" | tr '\n' ';')"
proof_finish
