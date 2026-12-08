#!/usr/bin/env bash
# Ephemeral tester proof. Each call uses two caller-excluded ancestor configs and a fresh store.
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
source_root=/work/legion
if [ "${1:-}" = probe ]; then
  caller=$2 form=$3 dir=$4
  root=$dir/grand/parent/repo work=$dir/work
  mkdir -p "$root/scripts/e2e" "$root/packages/daemon" "$work" "$dir/mise"/data "$dir/mise"/state "$dir/mise"/cache "$dir/mise"/config "$dir/home"
  cp "$source_root/mise.toml" "$source_root/mise.lock" "$root/"
  cp -R "$source_root/scripts/e2e/lib" "$root/scripts/e2e/"
  if [ "$caller" = resolver ]; then
    printf '[tools]\nnode = "0.0.0"\n' >"$dir/grand/mise.toml"
    printf '[tools]\npython = "0.0.0"\n' >"$dir/grand/parent/mise.toml"
  else
    printf '[broken\n' >"$dir/grand/mise.toml"
    printf '[also-broken\n' >"$dir/grand/parent/mise.toml"
  fi
  sha256sum "$root/mise.toml" "$root/mise.lock" "$dir/grand/mise.toml" "$dir/grand/parent/mise.toml" >"$dir/before.sha256"
  export MISE_IGNORED_CONFIG_PATHS="$dir/grand/mise.toml:$dir/grand/parent/mise.toml"
  export MISE_DATA_DIR=$dir/mise/data MISE_STATE_DIR=$dir/mise/state MISE_CACHE_DIR=$dir/mise/cache MISE_CONFIG_DIR=$dir/mise/config HOME=$dir/home
  printf 'inherited CI=%s; caller=%s; form=%s; version=' "${CI-unset}" "$caller" "$form"
  unset CI MISE_YES MISE_TRUSTED_CONFIG_PATHS MISE_PARANOID
  mise --version
  printf 'caller exclusions: %s\n' "$MISE_IGNORED_CONFIG_PATHS"
  if [ "$caller" = resolver ]; then
    if [ "$form" = overwritten ]; then
      python3 - "$root/scripts/e2e/lib/rig.sh" <<'PY'
import pathlib, sys
p = pathlib.Path(sys.argv[1])
s = p.read_text()
old = '$root/mise.toml${MISE_IGNORED_CONFIG_PATHS:+:$MISE_IGNORED_CONFIG_PATHS}'
assert s.count(old) == 2
p.write_text(s.replace(old, '$root/mise.toml'))
PY
    fi
    cd "$root/packages/daemon"
    fail() { echo "FAIL: $*" >&2; exit 1; }
    note() { echo "$*" >&2; }
    # shellcheck source=/dev/null
    . "$root/scripts/e2e/lib/rig.sh"
    real_bin_path "$work/realbin" gh
    test -x "$work/realbin/gh"
    printf 'resolved gh: %s\n' "$(readlink "$work/realbin/gh")"
  else
    case "$caller" in
      profile) script=scripts/e2e/lib/install-plugin-profile.sh ;;
      backend) script=scripts/e2e/claude-backend-tmux.sh ;;
      casts) script=docs/site/media/walkthroughs/legion-operator/record-casts.sh ;;
      *) exit 2 ;;
    esac
    line=$(python3 - "$source_root/$script" "$form" <<'PY'
import pathlib, sys
lines = [s.strip() for s in pathlib.Path(sys.argv[1]).read_text().splitlines()
         if 'mise where "$pin" >/dev/null 2>&1 || MISE_IGNORED_CONFIG_PATHS=' in s]
assert len(lines) == 1
line = lines[0]
if sys.argv[2] == 'overwritten':
    old = '$root/mise.toml${MISE_IGNORED_CONFIG_PATHS:+:$MISE_IGNORED_CONFIG_PATHS}'
    assert line.count(old) == 1
    line = line.replace(old, '$root/mise.toml')
print(line)
PY
)
    printf 'actual install line: %s\n' "$line"
    pin=$(<"$source_root/.omp-pin")
    export pin root
    cd "$root/packages/daemon"
    bash -c "$line"
    mise ls --installed
    test -d "$(mise where "$pin")"
  fi
  sha256sum -c "$dir/before.sha256"
  printf 'retained caller exclusions: %s\n' "$MISE_IGNORED_CONFIG_PATHS"
  exit 0
fi
# shellcheck source=.github/proof-pr7766/lib.sh
. "$here/lib.sh"
proof_init inherited-ignore
unset CI MISE_YES MISE_TRUSTED_CONFIG_PATHS MISE_PARANOID MISE_IGNORED_CONFIG_PATHS
image_mise=$(command -v mise)
outer=$PROOF_OUT/old-mise
mkdir -p "$outer"
for version in image 2026.8.12; do
  for caller in resolver profile backend casts; do
    for form in preserved overwritten; do
      id=$version-$caller-$form
      dir=$PROOF_OUT/fixtures/$id
      mkdir -p "$dir"
      case_begin "$id" c-mise-calls "two caller-excluded ancestor configs stay excluded: $caller at $version, $form"
      if [ "$version" = image ]; then
        observe --cwd / -- bash "$here/inherited-ignore.sh" probe "$caller" "$form" "$dir"
      else
        observe --cwd / -- env MISE_DATA_DIR="$outer/data" MISE_STATE_DIR="$outer/state" MISE_CACHE_DIR="$outer/cache" MISE_CONFIG_DIR="$outer/config" HOME="$outer/home" \
          "$image_mise" x aqua:jdx/mise@2026.8.12 -- bash "$here/inherited-ignore.sh" probe "$caller" "$form" "$dir"
      fi
      if [ "$form" = preserved ]; then
        expect_exit 0
        expect_line 'retained caller exclusions:'
        expect_line 'mise.lock: OK'
        expect_absent 'not trusted|untrusted|FAIL:'
      else
        expect_true 'the overwritten exclusion list is refused' test "$OBSERVED_EXIT" -ne 0
        if [ "$caller" = resolver ]; then
          expect_line 'FAIL: real_bin_path'
          expect_line 'node'
          expect_true 'no fallback link was made' test ! -L "$dir/work/realbin/gh"
        else
          expect_line 'mise.toml'
        fi
      fi
      case_end
    done
  done
done
proof_finish
