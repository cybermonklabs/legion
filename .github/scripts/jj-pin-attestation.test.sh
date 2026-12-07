#!/usr/bin/env bash
# Tests for `jj-pin-attestation.sh`, the step of ci.yaml's lint job that proves a changed jj pin's
# archive with its attestation: a pin that did not change from the base reads nothing, and a
# changed one is fetched by its release download address, held to its row and verified with
# `gh attestation verify <archive> --repo <owner>/<repo>`.
#
# Each case clones a fixture origin the way actions/checkout leaves the lint job's tree, one commit
# deep at the head (over file://, so git honours --depth), with a base commit below it whose
# .github/ci-tools.yaml holds the case's base rows, and runs the real script and the real
# .github/scripts/ci-tools.sh from that checkout with the base's sha, as the step does. So every
# case fetches the base from origin first. The rows' release archives are small tarballs this file
# builds, served over file:// through the helper's CI_TOOLS_GITHUB_BASE seam, and a stand-in curl
# first on PATH records each address it is handed before it runs the real curl.
# A stand-in `gh` first on PATH answers each call with one shape of GitHub's own answer kept in
# testdata/jj-pin-attestation (its README gives the command that captured each one): its standard
# output, its standard error and its exit status. It records each call it gets, with the sha256 of
# the file the call names, so a case reads which archive was verified for which repository.
#
# The cases:
#   1. an unchanged jj pin makes no attestation read and passes: the head's rows name the primary
#      of the release the base already pinned, as the rows did before install-jj fetched it by its
#      address, and the release and the binary are the base's;
#   2. a changed pin whose archive's attestation verifies passes: both rows move to a cli/cli
#      release, and gh answers `verified`;
#   3. a changed pin whose attestation does not verify fails and says it does not verify: the same
#      move, and gh answers `does-not-verify`;
#   4. a changed pin whose release has no attestation fails and names the release: both rows move
#      to the sjawhar/jj release the manifest pins, and gh answers `no-attestation`.
# Every case runs under `timeout`, so a script that waits for ever fails its case.
#
# NO CASE REACHES THE NETWORK: every case is the fixture origin, the captured files, the stand-in
# gh and the script.
#
# Run from anywhere: .github/scripts/jj-pin-attestation.test.sh
# CI runs it as //.github/scripts:jj_pin_attestation_test.
set -euo pipefail
shopt -s inherit_errexit

# The fixtures are judged on git's defaults wherever the harness runs, so every git variable the
# environment sets goes before any git runs (.github/scripts/edited-migrations-base.test.sh says
# why each matters).
while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)
# The token the step hands gh; the stand-in reads none.
unset GH_TOKEN GITHUB_TOKEN

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
fixtures="$script_dir/testdata/jj-pin-attestation"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

git_fixture() {
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git -c user.name='CI test' \
    -c user.email=ci-test@example.com "$@"
}

real_curl=$(command -v curl)
mkdir -p "$work/bin" "$work/stage" "$work/origin"
cat > "$work/bin/gh" <<GH
#!/usr/bin/env bash
# The stand-in gh: <work>/stage/shape names the captured answer it gives every call.
set -euo pipefail
file=""
[ "\${1:-} \${2:-}" != "attestation verify" ] || file=\${3:-}
digest=none
[ ! -f "\$file" ] || read -r digest _ < <(sha256sum -- "\$file")
printf '%s | %s\n' "\$*" "\$digest" >> "$work/gh-calls"
shape=\$(cat "$work/stage/shape")
cat "$fixtures/\$shape.out"
cat "$fixtures/\$shape.err" >&2
exit "\$(cat "$fixtures/\$shape.status")"
GH
cat > "$work/bin/curl" <<CURL
#!/usr/bin/env bash
# The stand-in curl: the address, the last argument the helper hands curl, recorded, and the real
# curl run with every argument.
printf '%s\n' "\${!#}" >> "$work/curl-calls"
exec "$real_curl" "\$@"
CURL
chmod +x "$work/bin/gh" "$work/bin/curl"

# release <owner/repo> <version> <arch>: a release archive of that build, as the fork's releases
# name it, holding one ./jj, at its address under the origin; prints the archive's sha256 and the
# binary's.
release() {
  local repo=$1 version=$2 arch=$3 build asset dir
  asset="jj-v$version-$arch-unknown-linux-musl.tar.gz"
  dir="$work/origin/$repo/releases/download/v$version"
  build="$work/build/$repo/$version/$arch"
  if [ ! -f "$dir/$asset" ]; then
    mkdir -p "$dir" "$build"
    printf 'jj %s %s, built by %s\n' "$version" "$arch" "$repo" > "$build/jj"
    tar --mtime=@0 --owner=0 --group=0 -czf "$dir/$asset" -C "$build" ./jj
  fi
  printf '%s %s\n' "$(sha256sum < "$dir/$asset" | cut -d' ' -f1)" "$(sha256sum < "$build/jj" | cut -d' ' -f1)"
}

# rows <owner/repo> <version> <shape>: the manifest's jj and jj-aarch64 rows of that release.
# <shape> is `address` for rows that read their primary at the release download address, as
# .github/actions/install-jj reads it, and `third-party` for the rows' shape before that: no
# `primary` or `primary_member`, and the -aarch64 row with no `primary_digest`.
rows() {
  local repo=$1 version=$2 shape=$3 row arch archive binary url primary member archive_digest of
  printf 'registry: ghcr.io/example/ci\n\ntools:\n'
  for row in jj jj-aarch64; do
    arch=x86_64
    [ "$row" = jj ] || arch=aarch64
    read -r archive binary < <(release "$repo" "$version" "$arch")
    url="https://github.com/$repo/releases/download/v$version/jj-v$version-$arch-unknown-linux-musl.tar.gz"
    primary=$url member=./jj archive_digest=$archive of="the release tarball, whole"
    if [ "$shape" = third-party ]; then
      primary='""' member='""'
      if [ "$row" = jj-aarch64 ]; then
        archive_digest='""' of='""'
      fi
    fi
    cat <<ROW
  - name: $row
    version: $version
    digest: $binary
    digest_of: the jj binary itself, the ./jj member of the release tarball
    primary_source: github-release
    primary: $primary
    primary_digest: $archive_digest
    primary_digest_of: $of
    primary_member: $member
    second_source: ghcr-mirror
    max_time: 7
    mirror_from: $url
    mirror_member: ./jj

ROW
  done
}

# run_case <name> <shape gh answers> <base rows: repo version shape> <head rows: repo version
# shape>: the origin's base and head commits, the checkout one commit deep at the head, and one run
# of the script there with the base's sha. Sets `out`, `status`, `gh_calls` and `curl_calls`.
run_case() {
  local name=$1 shape=$2 origin checkout base
  shift 2
  origin="$work/$name/origin.git"
  checkout="$work/$name/checkout"
  git_fixture init -q --bare "$origin"
  # GitHub serves any commit reachable from a ref by its sha, and a blob of it to a fetch without
  # blobs; a bare repository serves only its tips, and filters nothing, unless told.
  git_fixture -C "$origin" config uploadpack.allowReachableSHA1InWant true
  git_fixture -C "$origin" config uploadpack.allowFilter true
  git_fixture init -q "$work/$name/author"
  mkdir -p "$work/$name/author/.github"
  rows "$1" "$2" "$3" > "$work/$name/author/.github/ci-tools.yaml"
  git_fixture -C "$work/$name/author" add .github/ci-tools.yaml
  git_fixture -C "$work/$name/author" commit -q -m base
  base=$(git_fixture -C "$work/$name/author" rev-parse HEAD)
  rows "$4" "$5" "$6" > "$work/$name/author/.github/ci-tools.yaml"
  git_fixture -C "$work/$name/author" commit -q -am head
  git_fixture -C "$work/$name/author" push -q "$origin" HEAD:refs/heads/main
  git_fixture clone -q --depth 1 --branch main "file://$origin" "$checkout"
  mkdir -p "$checkout/.github/scripts" "$work/$name/runner-temp"
  cp "$script_dir/jj-pin-attestation.sh" "$script_dir/ci-tools.sh" "$checkout/.github/scripts/"
  printf '%s\n' "$shape" > "$work/stage/shape"
  : > "$work/gh-calls"
  : > "$work/curl-calls"
  set +e
  out=$(env PATH="$work/bin:$PATH" RUNNER_TEMP="$work/$name/runner-temp" \
    CI_TOOLS_GITHUB_BASE="file://$work/origin" \
    timeout 120 "$checkout/.github/scripts/jj-pin-attestation.sh" "$base" 2>&1)
  status=$?
  set -e
  gh_calls=$(cat "$work/gh-calls")
  curl_calls=$(cat "$work/curl-calls")
  printf '%s\n' "$out" | sed 's/^/    | /'
}

# The archive sha256 of a release build, which is the row's primary_digest and what the stand-in
# gh must have been handed.
archive_of() {
  local archive
  read -r archive _ < <(release "$@")
  printf '%s\n' "$archive"
}

echo "case: an unchanged jj pin makes no attestation read and passes"
run_case unchanged verified \
  sjawhar/jj 0.46.0-sami.20261128-120945 third-party \
  sjawhar/jj 0.46.0-sami.20261128-120945 address
check "exits 0" "$(is "$status" 0)"
check "says the jj pin did not change" "$(contains "$out" '^jj-pin-attestation: the jj pin did not change from [0-9a-f]\{40\}, so no archive and no attestation is read$')"
check "and names each row's release" \
  "$(contains "$out" '^  jj-aarch64: github:sjawhar/jj@0.46.0-sami.20261128-120945, binary sha256 [0-9a-f]\{64\}$')"
check "and asks gh nothing" "$(is "$gh_calls" "")"
check "and fetches no archive" "$(is "$curl_calls" "")"

echo "case: a changed pin whose archive's attestation verifies passes"
run_case verifies verified \
  sjawhar/jj 0.45.1-sami.20260910-043938 address \
  cli/cli 2.98.0 address
x86=$(archive_of cli/cli 2.98.0 x86_64)
arm=$(archive_of cli/cli 2.98.0 aarch64)
check "exits 0" "$(is "$status" 0)"
check "fetches each new archive by its release download address" \
  "$(is "$curl_calls" "file://$work/origin/cli/cli/releases/download/v2.98.0/jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz
file://$work/origin/cli/cli/releases/download/v2.98.0/jj-v2.98.0-aarch64-unknown-linux-musl.tar.gz")"
check "and asks gh to verify each archive, the one its row's primary_digest holds, for the repository the pin names" \
  "$(is "$(sed -E 's| [^ ]*/(jj-v[^ ]*) | \1 |' <<<"$gh_calls")" "attestation verify jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz --repo cli/cli | $x86
attestation verify jj-v2.98.0-aarch64-unknown-linux-musl.tar.gz --repo cli/cli | $arm")"
check "and says each attestation verifies" \
  "$(contains "$out" "^jj-pin-attestation: jj-aarch64: the attestation of jj-v2.98.0-aarch64-unknown-linux-musl.tar.gz (sha256 $arm) verifies for cli/cli$")"
check "and refuses nothing" "$(is "$(contains "$out" '::error::')" false)"

echo "case: a changed pin whose attestation does not verify fails and says it does not verify"
run_case does-not-verify does-not-verify \
  sjawhar/jj 0.45.1-sami.20260910-043938 address \
  cli/cli 2.98.0 address
check "exits 1" "$(is "$status" 1)"
check "after it asked gh to verify each archive for the repository the pin names" \
  "$(is "$(grep -c -- '^attestation verify .* --repo cli/cli | ' <<<"$gh_calls")" 2)"
check "says the attestation does not verify, naming the row, the archive, the repository and gh's words" \
  "$(contains "$out" "^::error::jj-pin-attestation: jj: the attestation of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz (sha256 $x86) does not verify for cli/cli: gh attestation verify exited 1: Error: verifying with issuer \"sigstore.dev\"$")"
check "and does not say the release has none" "$(is "$(contains "$out" 'has no attestation')" false)"

echo "case: a changed pin whose release has no attestation fails and names the release"
run_case no-attestation no-attestation \
  sjawhar/jj 0.45.1-sami.20260910-043938 address \
  sjawhar/jj 0.46.0-sami.20261128-120945 address
jj_x86=$(archive_of sjawhar/jj 0.46.0-sami.20261128-120945 x86_64)
check "exits 1" "$(is "$status" 1)"
check "after it asked gh to verify each archive for the repository the pin names" \
  "$(is "$(grep -c -- '^attestation verify .* --repo sjawhar/jj | ' <<<"$gh_calls")" 2)"
check "names the release and says it has no attestation" \
  "$(contains "$out" "^::error::jj-pin-attestation: jj: the release v0.46.0-sami.20261128-120945 of sjawhar/jj has no attestation: GitHub holds none for its archive jj-v0.46.0-sami.20261128-120945-x86_64-unknown-linux-musl.tar.gz (sha256 $jj_x86), so nothing proves which build made it, and a person decides whether CI takes this release$")"
check "and does not say an attestation does not verify" "$(is "$(contains "$out" 'does not verify')" false)"

summary "jj-pin-attestation.sh reads nothing for an unchanged jj pin, passes a verified attestation, and fails apart on one that does not verify and on a release with none"
