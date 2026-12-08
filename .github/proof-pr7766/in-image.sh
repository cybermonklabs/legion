#!/usr/bin/env bash
# c-mise-calls inside a container of the worker image built at H, run by worker-image.sh as the
# image's own user (uid 1000) with a writable checkout of H at /work/legion, this directory at
# /proof and the raw output at /out. Every run of mise gets empty MISE_DATA_DIR, MISE_STATE_DIR,
# MISE_CACHE_DIR, MISE_CONFIG_DIR and HOME of its own, standard input is empty, and the one
# credential is MISE_GITHUB_TOKEN, the job's read token, which install-jj gives mise the same way.
# Each shell of this script, the driver's and the calls' at either mise version, records the CI
# and trust settings it inherited and then runs with CI unset, as a contributor's shell does; the
# proof sets no trust setting.
#
#   in-image.sh             the cases, at the image's mise and at mise 2026.8.12
#   in-image.sh calls <dir> the inventory of mise calls, run by the cases at one mise version
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=/work/legion
OLD=2026.8.12

omp_pin=$(<"$root/.omp-pin")
jj_pin=$(sed -n 's/^ARG JJ_TOOL=//p' "$root/packages/daemon/docker/worker.Dockerfile")

# fresh_mise <dir>: empty mise directories and HOME under <dir>, exported.
fresh_mise() {
  mkdir -p "$1/data" "$1/state" "$1/cache" "$1/config" "$1/home"
  export MISE_DATA_DIR=$1/data MISE_STATE_DIR=$1/state MISE_CACHE_DIR=$1/cache MISE_CONFIG_DIR=$1/config HOME=$1/home
}

# What mise prints for a trust prompt, a trust refusal or an untrusted-config error. mise 2026.12.4
# refuses with "Config files in <path> are not trusted." and "Trust them with `mise trust`."; the
# trust it records itself for the checkout of a `mise x` or `mise install` prints nothing.
TRUST_REFUSAL='[Uu]ntrusted|(is|are) not trusted|mise trust\b|Trust (them|it)\?'

# trust_env: CI and mise's settings that decide whether it asks to trust a config file, or reads
# one, as this shell holds them, one line each: `<name>=<value>` (shell-quoted) or `<name> unset`.
trust_env() {
  local name
  for name in CI MISE_YES MISE_TRUSTED_CONFIG_PATHS MISE_IGNORED_CONFIG_PATHS MISE_PARANOID; do
    if [ -n "${!name+set}" ]; then printf '%s=%q\n' "$name" "${!name}"; else printf '%s unset\n' "$name"; fi
  done
}

# trusted_entries <state dir>: each entry of the store's trusted-configs in name order, one line of
# its name, its type (find's %y) and the path a link names; nothing for an empty or absent store.
# mise 2026.12.4 records a trusted directory as a link to it named <parent>-<name>-<sha256>.
trusted_entries() {
  [ ! -d "$1/trusted-configs" ] || find "$1/trusted-configs" -mindepth 1 -printf '%P\t%y\t%l\n' | LC_ALL=C sort
}

# What this shell inherited, then CI unset. Under CI, mise 2026.12.4 trusts a config file that has
# no trust record, and records none (is_trusted_without_config_paths in
# src/config/config_file/mod.rs), so a trust prompt a contributor would meet stays hidden.
INHERITED_ENV=$(trust_env)
unset CI

if [ "${1:-}" = calls ]; then
  # The inventory of R6, each call in the form the repository runs it, from packages/daemon/sub,
  # a directory below the root mise.toml. Each call keeps its standard output, error and status,
  # and the state of mise.lock after it; a call that rewrote mise.lock is recorded and the file
  # put back, so the next call starts from H's lock. Each store's trusted-configs entries are
  # kept before its first call (<store>.trusted-before) and after its last (<store>.trusted-after).
  set -u
  out=$2
  mkdir -p "$out"
  # The CI and trust settings this shell inherited, and those its calls hold.
  printf '%s\n' "$INHERITED_ENV" >"$out/env.inherited"
  trust_env >"$out/env.calls"
  sub=$root/packages/daemon/sub
  mkdir -p "$sub"
  call() {
    local name=$1
    shift
    (cd "$sub" && "$@") >"$out/$name.raw.out" 2>"$out/$name.raw.err" </dev/null
    echo "$?" >"$out/$name.status"
    python3 "$here/ansi.py" <"$out/$name.raw.out" >"$out/$name.out" || exit 1
    python3 "$here/ansi.py" <"$out/$name.raw.err" >"$out/$name.err" || exit 1
    git -C "$root" status --porcelain -- mise.lock >"$out/$name.lock"
    if [ -s "$out/$name.lock" ]; then
      git -C "$root" diff -- mise.lock >"$out/$name.lock.diff"
      git -C "$root" checkout -q -- mise.lock
    fi
  }
  # c-mise-calls' first call: `mise x <the .omp-pin> -- omp --version` in a store of its own,
  # before anything is installed there, and what that store then holds.
  fresh_mise "$out/mise-x-omp-first"
  trusted_entries "$MISE_STATE_DIR" >"$out/mise-x-omp-first.trusted-before"
  call x-omp-first mise x "$omp_pin" -- omp --version
  call x-omp-first-ls mise ls --installed
  trusted_entries "$MISE_STATE_DIR" >"$out/mise-x-omp-first.trusted-after"
  # The inventory, in a store of its own.
  fresh_mise "$out/mise"
  trusted_entries "$MISE_STATE_DIR" >"$out/mise.trusted-before"
  call mise-version mise --version
  call which-bun mise which bun
  call where-omp-before mise where "$omp_pin"
  call install-omp mise install "$omp_pin"
  call x-omp mise x "$omp_pin" -- omp --version
  omp_dir=$(cd "$sub" && mise where "$omp_pin")
  call x-omp-path mise x "$omp_pin" -- "$omp_dir/bin/omp" --version
  call install-jj mise install "$jj_pin"
  call x-jj mise x "$jj_pin" -- sh -c 'command -v jj'
  call ls-installed mise ls --installed
  # The line claude-backend-tmux.sh and record-casts.sh each run, read out of each file, with a
  # MISE_DATA_DIR of its own so its install branch runs.
  for script in scripts/e2e/claude-backend-tmux.sh docs/site/media/walkthroughs/legion-operator/record-casts.sh; do
    name=line-$(basename "$script" .sh)
    line=$(grep -F 'mise where "$pin" >/dev/null 2>&1 || MISE_IGNORED_CONFIG_PATHS=' "$root/$script" | sed 's/^[[:space:]]*//')
    [ -n "$line" ] || { echo "missing install line: $script" >&2; exit 1; }
    printf '%s\n' "$line" >"$out/$name.line"
    call "$name" env MISE_DATA_DIR="$out/mise/data-$name" pin="$omp_pin" root="$root" bash -c "$line"
    call "$name-ls" env MISE_DATA_DIR="$out/mise/data-$name" mise ls --installed
  done
  trusted_entries "$MISE_STATE_DIR" >"$out/mise.trusted-after"
  # A `mise x` of the jj pin in fresh directories before any install installs the pin itself.
  fresh_mise "$out/mise-x-first"
  trusted_entries "$MISE_STATE_DIR" >"$out/mise-x-first.trusted-before"
  call x-jj-first mise x "$jj_pin" -- sh -c 'command -v jj'
  call x-jj-first-ls mise ls --installed
  trusted_entries "$MISE_STATE_DIR" >"$out/mise-x-first.trusted-after"
  exit 0
fi

# shellcheck source=.github/proof-pr7766/lib.sh
. "$here/lib.sh"
proof_init worker-image-calls
[ "$(git -C "$root" rev-parse HEAD)" = "${PROOF_H:?}" ] || { echo "::error::the checkout in the container is not H"; exit 1; }
record "omp pin" "$omp_pin"
record "jj pin" "$jj_pin"
record "uid" "$(id -u)"
record "image mise" "$(command -v mise) $(mise --version)"
record "CI and trust settings the in-image driver inherited" "$(printf '%s\n' "$INHERITED_ENV" | tr '\n' ';')"
record "CI and trust settings of the driver's own mise calls" "$(trust_env | tr '\n' ';')"
image_runs=$PROOF_OUT/calls-image
old_runs=$PROOF_OUT/calls-$OLD

case_begin image-mise-version c-mise "the worker image built at H carries mise 2026.12.4"
observe -- mise --version
expect_exit 0
expect_regex '^2026\.12\.4 linux-x64'
case_end

# The calls at the image's mise, then at 2026.8.12, which `mise x aqua:jdx/mise@2026.8.12` started
# outside the checkout installs into directories of its own; the calls set their own inside.
case_begin calls-at-image-mise c-mise-calls "the inventory of mise calls at the image's mise"
observe -- bash "$here/in-image.sh" calls "$image_runs"
expect_exit 0
expect_true "the calls ran at 2026.12.4" grep -q '^2026\.12\.4 ' "$image_runs/mise-version.out"
case_end
outer=$PROOF_OUT/outer-$OLD
mkdir -p "$outer"
case_begin calls-at-old-mise c-mise-calls "the same calls at mise $OLD"
observe --cwd / -- env MISE_DATA_DIR="$outer/data" MISE_STATE_DIR="$outer/state" MISE_CACHE_DIR="$outer/cache" \
  MISE_CONFIG_DIR="$outer/config" HOME="$outer/home" mise x "aqua:jdx/mise@$OLD" -- bash "$here/in-image.sh" calls "$old_runs"
expect_exit 0
expect_true "the calls ran at $OLD" grep -q "^$OLD " "$old_runs/mise-version.out"
case_end

# Trust at each mise, from the receipts of its calls: their shell held CI and every trust setting
# unset, each store's trusted-configs held no entry before its first call, and no call printed a
# trust prompt, a trust refusal or an untrusted-config error. The entries each store holds after
# its calls are recorded, not judged: mise 2026.12.4 records the checkout it runs `mise x` or
# `mise install` in as trusted, and that entry is no failure.
for run in image old; do
  dir=$image_runs
  [ "$run" = image ] || dir=$old_runs
  case_begin "trust-$run" c-mise-calls "with CI and every trust setting unset, each store starts with no trust entry and no call meets a trust prompt, refusal or untrusted-config error, at the $run mise"
  observe -- bash -c 'cd "$1" && for f in *.status; do echo "== ${f%.status}: status $(cat "$f")"; cat "${f%.status}.out" "${f%.status}.err"; done' sh "$dir"
  expect_true "the calls' shell held CI and every trust setting unset" bash -c '[ -s "$1" ] && ! grep -v " unset\$" "$1"' sh "$dir/env.calls"
  for store in mise-x-omp-first mise mise-x-first; do
    expect_true "the $store store's trusted-configs held no entry before its first call" bash -c '[ -f "$1" ] && [ ! -s "$1" ]' sh "$dir/$store.trusted-before"
    expect_true "the $store store's trusted-configs was listed after its last call" test -f "$dir/$store.trusted-after"
  done
  expect_absent "$TRUST_REFUSAL"
  record "CI and trust settings the calls' shell inherited at the $run mise" "$(tr '\n' ';' 2>/dev/null <"$dir/env.inherited" || echo missing)"
  for store in mise-x-omp-first mise mise-x-first; do
    record "trusted-configs of the $store store after its calls at the $run mise" "$(tr '\n' ';' 2>/dev/null <"$dir/$store.trusted-after" || echo missing)"
  done
  case_end
done

# The first call of c-mise-calls in its own empty store, at each mise: omp answers, and the store
# then holds the Oh My Pi pin alone and no tool of the root mise.toml. What the call did to
# mise.lock is recorded, not judged: the lock criteria are those of the three named calls below.
for run in image old; do
  dir=$image_runs
  [ "$run" = image ] || dir=$old_runs
  case_begin "x-omp-first-$run" c-mise-calls "in an empty store, mise x of the .omp-pin runs omp, and installs that pin alone, at the $run mise"
  observe -- bash -c 'echo "status $(cat "$1/x-omp-first.status")"; cat "$1/x-omp-first.out" "$1/x-omp-first.err"; echo "--- mise ls --installed:"; cat "$1/x-omp-first-ls.out"' sh "$dir"
  expect_true "omp answered through mise x (exit 0)" test "$(cat "$dir/x-omp-first.status")" = 0
  expect_true "omp printed a version" grep -q -E '[0-9]+\.[0-9]+\.[0-9]+' "$dir/x-omp-first.out"
  expect_true "mise ls --installed lists the Oh My Pi pin alone" bash -c 'tools=$(awk "NF && \$1 != \"Tool\" {print \$1}" "$1" | sort -u); [ "$(printf "%s\n" "$tools" | wc -l)" -eq 1 ] && printf "%s\n" "$tools" | grep -q "oh-my-pi\$"' sh "$dir/x-omp-first-ls.out"
  expect_true "no tool of the root mise.toml is installed" bash -c '! grep -q -E "golangci-lint|shellcheck|actionlint|conftest" "$1"' sh "$dir/x-omp-first-ls.out"
  expect_absent '[Uu]ntrusted|are not trusted|mise trust'
  record "mise.lock after the fresh-store mise x at the $run mise" "$(if [ -s "$dir/x-omp-first.lock" ]; then echo "rewritten: $(cat "$dir/x-omp-first.lock")"; else echo unchanged; fi)"
  case_end
done

# normalized <dir> <call>: the call's standard output with its own data directory written
# as $MISE_DATA_DIR, as the two runs' outputs are compared.
normalized() {
  sed "s#$1/mise/data#\$MISE_DATA_DIR#g" "$1/$2.out"
}

for call in which-bun where-omp-before install-omp x-omp x-omp-path install-jj x-jj; do
  case_begin "same-$call" c-mise-calls "$call exits and prints at the image's mise as at $OLD"
  observe -- bash -c 'echo "image status $(cat "$1/$3.status"), '"$OLD"' status $(cat "$2/$3.status")"; echo "--- image stdout:"; cat "$1/$3.out"; echo "--- image stderr:"; cat "$1/$3.err"; echo "--- '"$OLD"' stdout:"; cat "$2/$3.out"; echo "--- '"$OLD"' stderr:"; cat "$2/$3.err"' \
    sh "$image_runs" "$old_runs" "$call"
  expect_true "the two statuses are equal" test "$(cat "$image_runs/$call.status")" = "$(cat "$old_runs/$call.status")"
  expect_true "the two standard outputs are equal, each data directory written as \$MISE_DATA_DIR" \
    test "$(normalized "$image_runs" "$call")" = "$(normalized "$old_runs" "$call")"
  expect_true "mise.lock is unchanged after the call at the image's mise" test ! -s "$image_runs/$call.lock"
  expect_absent '[Uu]ntrusted|are not trusted|mise trust'
  case_end
done

case_begin image-calls-state c-mise-calls "at the image's mise: omp answers, and mise ls --installed lists the two pins alone"
observe -- bash -c 'cat "$1/x-omp.out" "$1/x-jj.out"; echo "--- mise ls --installed:"; cat "$1/ls-installed.out"' sh "$image_runs"
expect_true "omp answered through mise x" test "$(cat "$image_runs/x-omp.status")" = 0
expect_true "jj answered through mise x" test "$(cat "$image_runs/x-jj.status")" = 0
expect_true "mise ls --installed lists exactly two tools, the Oh My Pi pin and the jj pin" bash -c '
  tools=$(awk "NF && \$1 != \"Tool\" {print \$1}" "$1" | sort -u)
  [ "$(printf "%s\n" "$tools" | wc -l)" -eq 2 ] && printf "%s\n" "$tools" | grep -q "oh-my-pi\$" && printf "%s\n" "$tools" | grep -q "jj\$"' \
  sh "$image_runs/ls-installed.out"
expect_absent 'golangci-lint|shellcheck|actionlint|conftest'
case_end

for run in image old; do
  dir=$image_runs
  [ "$run" = image ] || dir=$old_runs
  for script in claude-backend-tmux record-casts; do
    case_begin "line-$script-$run" c-mise-calls "the install line of $script.sh leaves mise.lock unchanged at the $run mise"
    observe -- bash -c 'cat "$1/$2.line"; echo "status $(cat "$1/$2.status")"; cat "$1/$2.err"; echo "--- mise ls --installed:"; cat "$1/$2-ls.out"' sh "$dir" "line-$script"
    expect_true "the line exited 0" test "$(cat "$dir/line-$script.status")" = 0
    expect_true "mise.lock is unchanged" test ! -s "$dir/line-$script.lock"
    expect_true "mise ls --installed lists the Oh My Pi pin alone" bash -c 'tools=$(awk "NF && \$1 != \"Tool\" {print \$1}" "$1" | sort -u); [ "$(printf "%s\n" "$tools" | wc -l)" -eq 1 ] && printf "%s\n" "$tools" | grep -q "oh-my-pi\$"' sh "$dir/line-$script-ls.out"
    case_end
  done
done

case_begin x-first-image c-mise-calls "a mise x of the jj pin before any install installs it and leaves mise.lock unchanged at the image's mise"
observe -- bash -c 'cat "$1/x-jj-first.out"; cat "$1/x-jj-first.err"; cat "$1/x-jj-first-ls.out"' sh "$image_runs"
expect_true "the call exited 0" test "$(cat "$image_runs/x-jj-first.status")" = 0
expect_true "mise.lock is unchanged" test ! -s "$image_runs/x-jj-first.lock"
case_end
case_begin raw-installs-old c-mise-calls "at $OLD the inventory's raw mise install rewrites mise.lock, a path no repository call takes, as recorded"
observe -- bash -c 'for f in "$1"/*.lock.diff; do echo "== $f"; head -n 20 "$f"; done' sh "$old_runs"
expect_true "the raw mise install of the Oh My Pi pin rewrote mise.lock at $OLD" test -s "$old_runs/install-omp.lock"
expect_true "the install lines of the two scripts did not" bash -c '[ ! -s "$1/line-claude-backend-tmux.lock" ] && [ ! -s "$1/line-record-casts.lock" ]' sh "$old_runs"
record "calls that rewrote mise.lock at $OLD" "$(cd "$old_runs" && for f in *.lock; do [ -s "$f" ] && printf '%s ' "${f%.lock}"; done)"
case_end

# real_bin_path, as its callers run it: `fail` and `note` defined, root and work set, rig.sh
# sourced, run from packages/daemon with no root tool installed.
rig_call() { # rig_call <rig.sh> <mise version label>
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
  expect_true "mise.lock is unchanged" bash -c '[ -z "$(git -C "$1" status --porcelain -- mise.lock)" ]' sh "$root"
  case_end
done
case_begin real-bin-path-main-rig c-mise-calls "main's rig.sh with H's root mise.toml fails real_bin_path naming the root tools mise has not installed"
observe -- rig_call "$PROOF_OUT/rig-at-M.sh"
expect_exit 1
expect_line 'mise pins tools it has not installed'
for tool in golangci-lint shellcheck actionlint conftest; do expect_line_all 'FAIL: real_bin_path' "$tool"; done
case_end

# install-plugin-profile.sh and the skill-scenario rig's calls, at the image's mise, from the
# same directory.
scratch=$(mktemp -d)
fresh_mise "$scratch/mise"
(cd "$root" && bun install --frozen-lockfile) >"$PROOF_OUT/bun-install.log" 2>&1
# The operator's Oh My Pi home, made as the installer's callers make it: a preparation, whose own
# output (jj's `config list` among it) is kept in make-omp-home.raw.log and is not the
# installer's. The variables it exports reach the installer alone, not the cases after it.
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
case_begin install-plugin-profile c-mise-calls "install-plugin-profile.sh installs pi-envoy into a profile through the Oh My Pi pin"
observe --cwd "$root/packages/daemon/sub" -- env "${omp_home_env[@]}" bash -c '
  "$1/scripts/e2e/lib/install-plugin-profile.sh" --package pi-envoy --profile pr7766 --home "$2/omp-home" --dest "$2/plugin-dest" 2>"$2/install-plugin-profile.err"' \
  sh "$root" "$scratch"
expect_exit 0
cp "$scratch/install-plugin-profile.err" "$CASE_DIR/stderr.raw.log"
strip_ansi <"$CASE_DIR/stderr.raw.log" >"$CASE_DIR/stderr.log"
cat "$CASE_DIR/stderr.log"
expect_true "its standard output is one absolute path, the installed manifest's" bash -c '[ "$(grep -c . "$1")" -eq 1 ] && grep -q "^/" "$1"' sh "$CASE_LOG"
expect_absent '[Uu]ntrusted|are not trusted|mise trust'
expect_true "its standard error holds no trust prompt or refusal" bash -c '! grep -q -E "[Uu]ntrusted|are not trusted|mise trust" "$1"' sh "$CASE_DIR/stderr.log"
expect_true "mise.lock is unchanged" bash -c '[ -z "$(git -C "$1" status --porcelain -- mise.lock)" ]' sh "$root"
case_end
case_begin skill-scenario-rig-calls c-mise-calls "the skill-scenario rig's mise where and mise x of the pin"
observe --cwd "$root/packages/daemon/sub" -- bash -c 'omp=$(mise where "$1")/bin/omp && mise x "$1" -- "$omp" --version' sh "$omp_pin"
expect_exit 0
expect_absent '[Uu]ntrusted|are not trusted|mise trust'
expect_true "mise.lock is unchanged" bash -c '[ -z "$(git -C "$1" status --porcelain -- mise.lock)" ]' sh "$root"
case_end
case_begin installed-after-calls c-mise-calls "mise ls --installed lists the Oh My Pi pin and no tool of the root mise.toml"
observe --cwd "$root/packages/daemon/sub" -- mise ls --installed
expect_exit 0
expect_line 'oh-my-pi'
expect_absent 'golangci-lint|shellcheck|actionlint|conftest'
case_end

# The [env] control: a copy of the root mise.toml with PLANTED = 'yes' in [env].
cp "$root/mise.toml" "$PROOF_OUT/mise.toml.at-H"
printf "\n[env]\nPLANTED = 'yes'\n" >>"$root/mise.toml"
case_begin env-planted c-mise-calls "with [env] PLANTED = 'yes' in the root file, mise x of the pin prints yes or stops for trust"
observe --cwd "$root/packages/daemon/sub" -- mise x "$omp_pin" -- sh -c 'echo "$PLANTED"'
expect_true "the call printed yes, or stopped for trust" bash -c 'grep -q -x yes "$1" || grep -q -E "not trusted|mise trust" "$1"' sh "$CASE_LOG"
case_end
cp "$PROOF_OUT/mise.toml.at-H" "$root/mise.toml"
[ -z "$(git -C "$root" status --porcelain -- mise.toml mise.lock)" ]
# The trust store of the calls since install-plugin-profile, as they left it: recorded, not judged.
record "trusted-configs of the driver's store after its calls" "$(trusted_entries "$MISE_STATE_DIR" | tr '\n' ';')"

proof_finish
