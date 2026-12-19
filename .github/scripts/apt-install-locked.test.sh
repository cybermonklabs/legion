#!/usr/bin/env bash
# The installer's offline mode, which a CI image recipe runs with no network: it installs the
# archives of one lock from a directory of prepared files, held to the lock's SHA-256 values, and
# then holds each installed version to the lock. dpkg, apt-get and dpkg-query are stand-ins first
# on PATH that log each call, refuse any call that would read a source, and answer from a table
# of installed packages; the installer, its library, sha256sum and every other tool are real.
# The rows are the packages of the noble capture (testdata/apt-lock) with the SHA-256 of
# stand-in archive bytes.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
export LC_ALL=C TMPDIR="$work/tmp"
mkdir -p "$TMPDIR" "$work/bin"
noble=20261218T000000Z

cat > "$work/bin/dpkg" <<'SH'
#!/usr/bin/env bash
printf 'dpkg %s\n' "$*" >> "$STANDIN_LOG"
[ "$*" = --print-architecture ] || exit 97
echo "$STANDIN_ARCH"
SH
cat > "$work/bin/apt-get" <<'SH'
#!/usr/bin/env bash
printf 'apt-get %s\n' "$*" >> "$STANDIN_LOG"
case " $* " in
  *' update '* | *' --download-only '* | *' --print-uris '*) exit 97 ;;
  *' install '*) ;;
  *) exit 97 ;;
esac
for argument do
  case $argument in /*.deb) printf '%s\n' "$argument" >> "$STANDIN_INSTALLED_FILES" ;; esac
done
SH
cat > "$work/bin/dpkg-query" <<'SH'
#!/usr/bin/env bash
printf 'dpkg-query %s\n' "$*" >> "$STANDIN_LOG"
[ "$1" = -W ] && [ "$2" = -f ] || exit 97
if [ "$#" -eq 3 ]; then
  awk '{ print $1, $3 }' "$STANDIN_TABLE"
  exit 0
fi
[ "$#" -eq 4 ] || exit 97
row=$(awk -v target="$4" '$1 == target { print; exit }' "$STANDIN_TABLE")
[ -n "$row" ] || { echo "dpkg-query: no packages found matching $4" >&2; exit 1; }
read -r _ status version arch <<<"$row"
# shellcheck disable=SC2016 # dpkg-query's own field names.
case $3 in
  '${db:Status-Status} ${Version} ${Architecture}\n') printf '%s %s %s\n' "$status" "$version" "$arch" ;;
  '${db:Status-Status} ${Version}\n') printf '%s %s\n' "$status" "$version" ;;
  '${db:Status-Status}\n') printf '%s\n' "$status" ;;
  *) exit 97 ;;
esac
SH
chmod +x "$work/bin/dpkg" "$work/bin/apt-get" "$work/bin/dpkg-query"

# The noble rows, each with stand-in archive bytes of its own.
packages='gcc-14-base 14.2.0-4ubuntu2~24.04.2 amd64 g/gcc-14/gcc-14-base_14.2.0-4ubuntu2%7e24.04.2
jq 1.7.1-3ubuntu0.24.04.3 amd64 j/jq/jq_1.7.1-3ubuntu0.24.04.3
libc6 2.39-0ubuntu8.13 amd64 g/glibc/libc6_2.39-0ubuntu8.13
libgcc-s1 14.2.0-4ubuntu2~24.04.2 amd64 g/gcc-14/libgcc-s1_14.2.0-4ubuntu2%7e24.04.2
libjq1 1.7.1-3ubuntu0.24.04.3 amd64 j/jq/libjq1_1.7.1-3ubuntu0.24.04.3
libonig5 6.9.9-1build1 amd64 libo/libonig/libonig5_6.9.9-1build1'

# case_dir <name>: a fresh case: prepared archives, a lock directory holding the noble lock, an
# installed table after the transaction, and empty logs. Sets `case`.
case_dir() {
  case="$work/$1"
  mkdir -p "$case/inputs" "$case/locks"
  : > "$case/log"
  : > "$case/files"
  : > "$case/table"
  local name version arch pool filename sha256
  {
    printf '%s\n' '# apt-lock-v1' \
      '# base: ghcr.io/cybermonklabs/legion/ci@sha256:2f05f8a734509a7b3f26a912639488ee08f58a7b292d14d62271bcff9038768f' \
      '# distribution: ubuntu' '# suite: noble' "# snapshot: $noble" '# architectures: amd64' \
      '# packages: jq tar=1.35+dfsg-3build1' '# architecture: amd64' \
      '# index_digest: sha256:2f05f8a734509a7b3f26a912639488ee08f58a7b292d14d62271bcff9038768f' \
      '# platform_digest: sha256:ee15712262f017b8157421b212b12099146645f44b1bc5c0514cbbe6a229b1d0' \
      '# packages'
    while read -r name version arch pool; do
      filename="${name}_${version}_${arch}.deb"
      printf 'stand-in archive %s\n' "$filename" > "$case/inputs/$filename"
      sha256=$(sha256sum "$case/inputs/$filename")
      printf '%s %s %s %s %s %s\n' "$name" "$version" "$arch" "${sha256%% *}" "$filename" \
        "https://snapshot.ubuntu.com/ubuntu/$noble/pool/main/${pool}_${arch}.deb"
      printf '%s installed %s %s\n' "$name:$arch" "$version" "$arch" >> "$case/table"
    done <<<"$packages"
  } > "$case/locks/textsearch.amd64.lock"
  printf '%s\n' 'jq installed 1.7.1-3ubuntu0.24.04.3 amd64' 'tar installed 1.35+dfsg-3build1 amd64' >> "$case/table"
}

install_offline() { # install_offline [stem]: runs the installer over the current case
  status=0
  output=$(PATH="$work/bin:$PATH" STANDIN_LOG="$case/log" STANDIN_ARCH=amd64 \
    STANDIN_TABLE="$case/table" STANDIN_INSTALLED_FILES="$case/files" \
    sh "$script_dir/apt-install-locked.sh" --offline "$case/inputs" "$case/locks" "${1:-textsearch}" 2>&1) || status=$?
}

ran_install() { grep -q '^apt-get .* install ' "$case/log" && echo true || echo false; }

echo 'case: the offline install takes each locked archive from the prepared directory'
case_dir baseline
install_offline
check 'succeeds' "$(is "$status" 0)"
if [ "$status" -ne 0 ]; then printf '%s\n' "$output"; fi
check 'hands apt the six prepared archives and no other' \
  "$(is "$(sort "$case/files")" "$(find "$case/inputs" -name '*.deb' | sort)")"
check 'runs one apt-get, an install that downloads nothing' \
  "$(is "$(grep -c '^apt-get ' "$case/log")" 1)"
check 'and that apt-get names --no-download' "$(contains "$(cat "$case/log")" '^apt-get .* install --no-download ')"
check 'reads no source list' "$(contains "$(cat "$case/log")" '^apt-get .*Dir::Etc::SourceList=/dev/null')"
check 'holds each row to its installed version' "$(is "$(grep -c '^dpkg-query -W -f ${db:Status-Status} ${Version} ${Architecture}' "$case/log")" 6)"
check 'says it installed and verified the lock' "$(contains "$output" 'installed and verified .*textsearch.amd64.lock')"

echo 'case: a prepared archive whose bytes disagree with its locked SHA-256 is refused'
case_dir wrong-bytes
printf 'other bytes\n' > "$case/inputs/jq_1.7.1-3ubuntu0.24.04.3_amd64.deb"
install_offline
check 'fails' "$(is "$status" 1)"
check 'names the file that failed its SHA-256' "$(contains "$output" 'jq_1.7.1-3ubuntu0.24.04.3_amd64.deb: FAILED')"
check 'and refuses the prepared directory' "$(contains "$output" 'disagrees with its locked SHA-256')"
check 'before any install' "$(is "$(ran_install)" false)"

echo 'case: a locked archive the prepared directory does not hold is refused'
case_dir missing
rm "$case/inputs/libc6_2.39-0ubuntu8.13_amd64.deb"
install_offline
check 'fails' "$(is "$status" 1)"
check 'names the missing file' "$(contains "$output" 'holds no regular file libc6_2.39-0ubuntu8.13_amd64.deb')"
check 'before any install' "$(is "$(ran_install)" false)"

echo 'case: a link in place of a prepared archive is refused'
case_dir link
mv "$case/inputs/libc6_2.39-0ubuntu8.13_amd64.deb" "$case/libc6.deb"
ln -s "$case/libc6.deb" "$case/inputs/libc6_2.39-0ubuntu8.13_amd64.deb"
install_offline
check 'fails' "$(is "$status" 1)"
check 'names the file' "$(contains "$output" 'holds no regular file libc6_2.39-0ubuntu8.13_amd64.deb')"

echo 'case: an installed version other than the locked one is refused'
case_dir other-version
sed -i 's/^libonig5:amd64 installed 6.9.9-1build1 /libonig5:amd64 installed 6.9.9-1build2 /' "$case/table"
install_offline
check 'fails' "$(is "$status" 1)"
check 'names the package and both versions' \
  "$(contains "$output" 'libonig5: expected installed 6.9.9-1build1 amd64, got installed 6.9.9-1build2 amd64')"

echo 'case: a requested package pinned at a version the base does not hold is refused'
case_dir requested-version
sed -i 's/^tar installed 1.35+dfsg-3build1 /tar installed 1.35+dfsg-3ubuntu0.1 /' "$case/table"
install_offline
check 'fails' "$(is "$status" 1)"
check 'names the request and the installed version' \
  "$(contains "$output" 'requested package tar=1.35+dfsg-3build1 is installed at 1.35+dfsg-3ubuntu0.1')"

echo 'case: a lock for another architecture than the running one is refused'
case_dir other-architecture
mv "$case/locks/textsearch.amd64.lock" "$case/locks/textsearch.arm64.lock"
install_offline
check 'fails' "$(is "$status" 1)"
check 'names the lock it looked for' "$(contains "$output" "missing lock for running architecture amd64: $case/locks/textsearch.amd64.lock")"
check 'before any install' "$(is "$(ran_install)" false)"

summary 'apt-install-locked offline mode over prepared archives, with stand-in dpkg and apt'
