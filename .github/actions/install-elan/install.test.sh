#!/usr/bin/env bash
# Tests for install.sh, the elan install of .github/actions/install-elan: which row a runner takes
# (elan on x86_64, elan-aarch64 on aarch64), what --row-digest prints, and what an install does to
# an elan home. A home with no elan gets the row's elan and the marker. A home whose marker names
# the row is left as it was: nothing is fetched and no elan-init runs. A home whose marker names
# the row and that holds no executable elan gets the row's elan, on aarch64 from the elan-aarch64
# row. A home whose marker names the same version with another digest, or another row, a home
# whose marker names the row and whose elan answers another release, as after
# `elan self update`, and a home with an elan and no marker, as a person's own, get the row's
# elan-init over them and the marker, and keep every other file they held, a toolchain among
# them. An install that fails writes no marker, and one whose elan-init fails leaves none. The
# output of an install that succeeds, and of a home left as it was, names the row, its version
# and its digest on one line.
#
# NO CASE REACHES THE NETWORK. The script runs from a copy of the checkout's layout: install.sh,
# .github/scripts/ci-tools.sh where the repository keeps it, and a fixture .github/ci-tools.yaml
# whose two elan rows pin tarballs this file builds. Each tarball holds a stand-in elan-init, which
# writes down its ELAN_HOME and arguments, writes bin/elan as the real one does, and changes
# nothing else in the home. ci-tools.sh's CI_TOOLS_GITHUB_BASE seam points the rows' release
# addresses at a directory curl reads through file://, and its other base seams at a port nothing
# listens on, so a fetch of a second source fails here and reaches no service.
# Each run sets CI_TOOLS_MANIFEST to a decoy manifest whose rows pin other digests. The script pins
# the manifest of its own checkout, so a case that read the decoy would fail.
#
# Two stand-ins come first on PATH. A curl writes down the address of each call and then runs the
# real curl, so a case says whether the script fetched. It appends `--retry-max-time 1`, as the
# stand-in curl of .github/scripts/ci-tools.test.sh does, which bounds the retries of a fetch that
# fails. A uname answers `-m` with the machine the case names and hands every other call to the
# real one, so the cases of both rows run on any Linux runner.
#
# Run from anywhere: .github/actions/install-elan/install.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/../../scripts/test-lib.sh"

checkout="$work/checkout"
installer="$checkout/.github/actions/install-elan/install.sh"
origin="$work/origin"
release_path=example/elan/releases/download/v1.2.3
runner_temp="$work/runner-temp"
# The stand-in curl's record: one address for each call.
fetches="$work/fetches"
# The stand-in elan-init's record: `<ELAN_HOME> <arguments>` for each call.
calls="$work/elan-init-calls"
# While this file exists, the stand-in elan-init writes its record and exits 1.
init_fails="$work/elan-init-fails"
mkdir -p "$(dirname "$installer")" "$checkout/.github/scripts" "$origin/$release_path" \
  "$work/origin-changed/$release_path" "$runner_temp" "$work/bin"
cp "$script_dir/install.sh" "$installer"
cp "$script_dir/../../scripts/ci-tools.sh" "$checkout/.github/scripts/ci-tools.sh"

real_curl=$(command -v curl)
cat > "$work/bin/curl" <<SH
#!/usr/bin/env bash
printf '%s\n' "\${!#}" >> "$fetches"
exec "$real_curl" "\$@" --retry-max-time 1
SH
chmod 0755 "$work/bin/curl"

real_uname=$(command -v uname)
for machine in x86_64 aarch64 riscv64; do
  mkdir -p "$work/machine/$machine"
  cat > "$work/machine/$machine/uname" <<SH
#!/usr/bin/env bash
if [ "\$*" = -m ]; then
  echo $machine
else
  exec "$real_uname" "\$@"
fi
SH
  chmod 0755 "$work/machine/$machine/uname"
done

for arch in x86_64 aarch64; do
  mkdir -p "$work/build/$arch"
  cat > "$work/build/$arch/elan-init" <<SH
#!/usr/bin/env bash
printf '%s %s\n' "\$ELAN_HOME" "\$*" >> "$calls"
[ ! -e "$init_fails" ] || exit 1
mkdir -p "\$ELAN_HOME/bin"
printf '#!/usr/bin/env bash\necho "elan 1.2.3 (fixture $arch)"\n' > "\$ELAN_HOME/bin/elan"
chmod 0755 "\$ELAN_HOME/bin/elan"
SH
  chmod 0755 "$work/build/$arch/elan-init"
  tar -czf "$origin/$release_path/elan-$arch-unknown-linux-gnu.tar.gz" -C "$work/build/$arch" elan-init
done

sha_of() { local sum; sum=$(sha256sum -- "$1"); printf '%s\n' "${sum%% *}"; }
X86=$(sha_of "$origin/$release_path/elan-x86_64-unknown-linux-gnu.tar.gz")
ARM=$(sha_of "$origin/$release_path/elan-aarch64-unknown-linux-gnu.tar.gz")
printf 'another build of elan 1.2.3\n' > "$work/other-build"
OTHER=$(sha_of "$work/other-build")
printf 'the decoy row\n' > "$work/decoy-build"
DECOY=$(sha_of "$work/decoy-build")
# The changed-bytes case's origin serves another tarball at the elan row's address.
cp "$work/other-build" "$work/origin-changed/$release_path/elan-x86_64-unknown-linux-gnu.tar.gz"

# manifest <file> <elan digest> <elan-aarch64 digest>: the two elan rows, in the shape
# .github/ci-tools.yaml writes them.
manifest() {
  cat > "$1" <<YAML
registry: ghcr.io/example/fixture/ci

tools:
  - name: elan
    version: 1.2.3
    digest: $2
    digest_of: the fixture's release tarball elan-x86_64-unknown-linux-gnu.tar.gz, whole
    primary_source: github-release
    primary: https://github.com/$release_path/elan-x86_64-unknown-linux-gnu.tar.gz
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ghcr-mirror
    max_time: 7
    mirror_from: https://github.com/$release_path/elan-x86_64-unknown-linux-gnu.tar.gz
    mirror_member: ""
  - name: elan-aarch64
    version: 1.2.3
    digest: $3
    digest_of: the fixture's release tarball elan-aarch64-unknown-linux-gnu.tar.gz, whole
    primary_source: github-release
    primary: https://github.com/$release_path/elan-aarch64-unknown-linux-gnu.tar.gz
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ghcr-mirror
    max_time: 7
    mirror_from: https://github.com/$release_path/elan-aarch64-unknown-linux-gnu.tar.gz
    mirror_member: ""
YAML
}
manifest "$checkout/.github/ci-tools.yaml" "$X86" "$ARM"
manifest "$work/decoy-ci-tools.yaml" "$DECOY" "$DECOY"

# run <machine> <argument>: the copied install.sh with that argument, on a runner whose uname -m
# answers <machine>, with the release addresses read from the directory `served` names. Sets `out`
# to its standard output and `status` to its exit code, and empties both records first. It runs
# in $work, so a script that took its argument for a relative path writes nothing where this file
# was started.
served=$origin
run() {
  : > "$fetches"
  : > "$calls"
  set +e
  out=$(cd "$work" && env PATH="$work/machine/$1:$work/bin:$PATH" \
    CI_TOOLS_MANIFEST="$work/decoy-ci-tools.yaml" \
    CI_TOOLS_GITHUB_BASE="file://$served" \
    CI_TOOLS_GHCR_BASE=http://127.0.0.1:9 \
    CI_TOOLS_NPM_BASE=http://127.0.0.1:9 \
    CI_TOOLS_URL_BASE=http://127.0.0.1:9 \
    RUNNER_TEMP="$runner_temp" \
    bash "$installer" "$2")
  status=$?
  set -e
}

fails() { [ "$1" -ne 0 ] && echo true || echo false; }

fetched() { cat -- "$fetches"; }

ran_init() { cat -- "$calls"; }

# The addresses the stand-in curl is handed for the two rows' tarballs, and for the elan row's
# tarball at the changed-bytes case's origin.
X86_ADDRESS="file://$origin/$release_path/elan-x86_64-unknown-linux-gnu.tar.gz"
ARM_ADDRESS="file://$origin/$release_path/elan-aarch64-unknown-linux-gnu.tar.gz"
CHANGED_ADDRESS="file://$work/origin-changed/$release_path/elan-x86_64-unknown-linux-gnu.tar.gz"

# The record of one elan-init call over <home>, as the script must make it.
init_over() { printf '%s -y --no-modify-path --default-toolchain none\n' "$1"; }

marker_of() {
  if [ -f "$1/install-elan-row" ]; then cat -- "$1/install-elan-row"; else echo '(no marker)'; fi
}

# names_row <output> <row> <version> <digest>: true where one line of the output names the row as
# the row it holds (`<row> row`), its version and its sha256 digest: the line a job's log must
# carry. The lines that say why the script installs, and the fetch's own line, each lack one of
# the three.
names_row() {
  local line
  while IFS= read -r line; do
    if [[ $line == *" $2 row"* && $line == *" $3"* && $line == *"sha256 $4"* ]]; then
      echo true
      return
    fi
  done <<<"$1"
  echo false
}

# files_of <home> [<path>…]: each file of the home with its sha256, but those paths.
files_of() {
  local home=$1 path
  shift
  local -a leave=()
  for path in "$@"; do
    leave+=(! -path "./$path")
  done
  (cd "$home" && find . -type f ${leave[@]+"${leave[@]}"} -print0 | sort -z | xargs -0 -r sha256sum)
}

# kept <home>: what an install over the home must leave as it was, which is every file but the
# elan it installs and the marker it writes.
kept() { files_of "$1" bin/elan install-elan-row; }

TOOLCHAIN=toolchains/leanprover--lean4---v4.35.0/bin/lean

# person_home <home>: an elan home as a person's own is: an elan of another release, a toolchain,
# the settings elan keeps, and no marker.
person_home() {
  mkdir -p "$1/bin" "$(dirname "$1/$TOOLCHAIN")"
  printf '#!/usr/bin/env bash\necho "elan 0.9.0 (another release)"\n' > "$1/bin/elan"
  chmod 0755 "$1/bin/elan"
  printf 'the bytes of a toolchain\n' > "$1/$TOOLCHAIN"
  printf 'default_toolchain = "leanprover/lean4:v4.35.0"\n' > "$1/settings.toml"
}

echo "case: --row-digest prints the digest of the runner's row and nothing else"
run x86_64 --row-digest
check "exits 0 on x86_64" "$(is "$status" 0)"
check "prints the elan row's digest alone" "$(is "$out" "$X86")"
check "fetches nothing" "$(is "$(fetched)" "")"
check "runs no elan-init" "$(is "$(ran_init)" "")"
run aarch64 --row-digest
check "exits 0 on aarch64" "$(is "$status" 0)"
check "prints the elan-aarch64 row's digest alone" "$(is "$out" "$ARM")"
run riscv64 --row-digest
check "refuses a machine no row names" "$(fails "$status")"
check "and prints no digest" "$(is "$out" "")"

echo "case: a home with no elan gets the row's elan and the marker"
home="$work/homes/fresh"
run x86_64 "$home"
check "exits 0" "$(is "$status" 0)"
check "fetches the elan row's tarball once" "$(is "$(fetched)" "$X86_ADDRESS")"
check "runs its elan-init once, over the home" "$(is "$(ran_init)" "$(init_over "$home")")"
check "the home holds an executable elan" "$([ -x "$home/bin/elan" ] && echo true || echo false)"
check "the marker names the row, its version and its digest" "$(is "$(marker_of "$home")" "elan 1.2.3 $X86")"
check "the output names the row" "$(names_row "$out" elan 1.2.3 "$X86")"

echo "case: a home whose marker names the row is left as it was"
# The home the case above left, as a cache restore brings it back.
before=$(files_of "$home")
run x86_64 "$home"
check "exits 0" "$(is "$status" 0)"
check "fetches nothing" "$(is "$(fetched)" "")"
check "runs no elan-init" "$(is "$(ran_init)" "")"
check "every file of the home is as it was" "$(is "$(files_of "$home")" "$before")"
check "the output names the row" "$(names_row "$out" elan 1.2.3 "$X86")"

echo "case: a home whose marker names the row and whose elan is another release gets the row's elan-init over it"
# person_home's elan answers `elan 0.9.0`, as an elan that updated itself after the install would
# answer another version than the marker's row.
home="$work/homes/other-release"
person_home "$home"
printf 'elan 1.2.3 %s\n' "$X86" > "$home/install-elan-row"
before=$(kept "$home")
run x86_64 "$home"
check "exits 0" "$(is "$status" 0)"
check "fetches the elan row's tarball" "$(is "$(fetched)" "$X86_ADDRESS")"
check "runs its elan-init over the home" "$(is "$(ran_init)" "$(init_over "$home")")"
check "the marker names the row" "$(is "$(marker_of "$home")" "elan 1.2.3 $X86")"
check "the home's elan is now the row's release" "$(is "$("$home/bin/elan" --version)" 'elan 1.2.3 (fixture x86_64)')"
check "every other file of the home is as it was" "$(is "$(kept "$home")" "$before")"
check "the output names the row" "$(names_row "$out" elan 1.2.3 "$X86")"

echo "case: a marker of the same version with another digest gets the row's elan-init over the home"
home="$work/homes/other-digest"
person_home "$home"
printf 'elan 1.2.3 %s\n' "$OTHER" > "$home/install-elan-row"
before=$(kept "$home")
run x86_64 "$home"
check "exits 0" "$(is "$status" 0)"
check "fetches the elan row's tarball" "$(is "$(fetched)" "$X86_ADDRESS")"
check "runs its elan-init over the home" "$(is "$(ran_init)" "$(init_over "$home")")"
check "the marker names the row's digest" "$(is "$(marker_of "$home")" "elan 1.2.3 $X86")"
check "every other file of the home is as it was" "$(is "$(kept "$home")" "$before")"
check "the output names the row" "$(names_row "$out" elan 1.2.3 "$X86")"

echo "case: a home with an elan and no marker, as a person's own, gets the row's elan-init over it"
home="$work/homes/no-marker"
person_home "$home"
before=$(kept "$home")
run x86_64 "$home"
check "exits 0" "$(is "$status" 0)"
check "fetches the elan row's tarball" "$(is "$(fetched)" "$X86_ADDRESS")"
check "runs its elan-init over the home" "$(is "$(ran_init)" "$(init_over "$home")")"
check "the marker names the row" "$(is "$(marker_of "$home")" "elan 1.2.3 $X86")"
check "every other file of the home is as it was" "$(is "$(kept "$home")" "$before")"
check "the output names the row" "$(names_row "$out" elan 1.2.3 "$X86")"

echo "case: a home with a toolchain and the marker of another row still holds the toolchain"
home="$work/homes/toolchain"
person_home "$home"
printf 'elan-aarch64 1.2.3 %s\n' "$ARM" > "$home/install-elan-row"
before=$(kept "$home")
run x86_64 "$home"
check "exits 0" "$(is "$status" 0)"
check "runs the elan row's elan-init over the home" "$(is "$(ran_init)" "$(init_over "$home")")"
check "the marker names the elan row" "$(is "$(marker_of "$home")" "elan 1.2.3 $X86")"
check "the toolchain is still there, byte for byte" "$(is "$(cat -- "$home/$TOOLCHAIN")" 'the bytes of a toolchain')"
check "and so is every other file of the home" "$(is "$(kept "$home")" "$before")"

echo "case: on aarch64, a home whose marker names the elan-aarch64 row and holds no executable elan gets that row's elan"
home="$work/homes/marker-without-elan"
mkdir -p "$home"
printf 'elan-aarch64 1.2.3 %s\n' "$ARM" > "$home/install-elan-row"
run aarch64 "$home"
check "exits 0" "$(is "$status" 0)"
check "fetches the elan-aarch64 row's tarball" "$(is "$(fetched)" "$ARM_ADDRESS")"
check "runs its elan-init over the home" "$(is "$(ran_init)" "$(init_over "$home")")"
check "the home holds an executable elan" "$([ -x "$home/bin/elan" ] && echo true || echo false)"
check "the marker names the elan-aarch64 row" "$(is "$(marker_of "$home")" "elan-aarch64 1.2.3 $ARM")"
check "the output names the elan-aarch64 row" "$(names_row "$out" elan-aarch64 1.2.3 "$ARM")"

echo "case: an install whose tarball is not the pinned one fails and writes no marker"
home="$work/homes/changed-bytes"
served="$work/origin-changed"
run x86_64 "$home"
served=$origin
check "fails" "$(fails "$status")"
check "fetches the elan row's tarball from that origin, and no second source" "$(is "$(fetched)" "$CHANGED_ADDRESS")"
check "runs no elan-init" "$(is "$(ran_init)" "")"
check "the home holds no marker" "$(is "$(marker_of "$home")" '(no marker)')"

echo "case: an install whose elan-init fails leaves no marker, the one the home held included"
home="$work/homes/init-fails"
person_home "$home"
printf 'elan 1.2.3 %s\n' "$OTHER" > "$home/install-elan-row"
: > "$init_fails"
run x86_64 "$home"
rm -f -- "$init_fails"
check "fails" "$(fails "$status")"
check "its elan-init ran over the home" "$(is "$(ran_init)" "$(init_over "$home")")"
check "the home holds no marker" "$(is "$(marker_of "$home")" '(no marker)')"

summary "install-elan install.sh"
