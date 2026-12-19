#!/usr/bin/env bash
# Tests for `jj-pin-attestation.sh`, the step of ci.yaml's targets job that proves a changed jj pin's
# archive with its attestation: a pin that did not change from the base reads nothing, and a
# changed one is fetched by its release download address, held to its row and verified offline
# against the bundle committed beside the pin and the trusted root the base commit holds beside it,
# with `gh attestation verify <archive> --bundle .github/ci-tools-attestations/sha256-<its
# sha256>.jsonl --custom-trusted-root <the base's root> --repo <owner>/<repo> --cert-identity
# https://github.com/<owner>/<repo>/<signer_workflow>@<source_ref> --source-ref <source_ref>
# --deny-self-hosted-runners`, the workflow and the ref its row names.
#
# Each case clones a fixture origin at the head with its whole history and no blobs
# (--filter=blob:none), as the targets job's checkout is once fetch-main-history.sh has run, with a
# base commit below the head whose .github/ci-tools.yaml holds the case's base rows, and runs the
# real script and the real .github/scripts/ci-tools.sh from that checkout with the base's sha, as
# the step does. So every case whose base rows differ from its head rows fetches the base's
# manifest blob from origin first, and run_case refuses a clone that already holds it. The rows'
# release archives are small tarballs this file builds, served over file://
# through the helper's CI_TOOLS_GITHUB_BASE seam, and a stand-in curl first on PATH records each
# address it is handed before it runs the real curl.
# A stand-in `gh` first on PATH answers `gh attestation verify --bundle --custom-trusted-root` as gh
# 2.98.0 answers it for the attestation the case gives the archives, with the captured shape that
# answer is, kept in testdata/jj-pin-attestation (its README gives the command that captured each
# one). Each case's base commits the trusted root, and each case whose head moves the pin commits
# a bundle for each of its archives, named by the archive's sha256, as a change that moves a pin
# does; the stand-in reads no bundle's content, but refuses a call whose bundle is not that file or
# whose root is not the base's:
#   - `genuine`: the attestation of cli/cli's release archive, whose identity and source ref are
#     those verified-json.out holds. gh compares the identity first, while it verifies the bundle:
#     a --cert-identity that is not that identity whole, or a --signer-workflow that is not a
#     prefix of it (gh 2.98.0 reads that flag as a prefix), is answered identity-mismatch. Then a
#     --source-ref that is not the attestation's ref is answered source-ref-mismatch, which names
#     refs/heads/other, the one other ref captured. Otherwise it verifies: verified, or
#     verified-json for --format json;
#   - `altered`: that attestation with its signature one byte changed, answered does-not-verify;
#   - `none`: no bundle committed, so gh is asked nothing.
# It records each call it gets, with the sha256 of the archive the call names, so a case reads which
# archive was verified, how, and for which repository.
#
# The ten cases, each beside the control (.github/ci-notes/ci-job-targets.md#a-jj-pin-change-proves-its-archives-provenance)
# that it fails under:
#   1. an unchanged jj pin makes no attestation read and passes: the head's rows name the workflow
#      and the ref of the release the base already pinned, as the rows did not before;
#   2. a changed pin whose archive's attestation verifies passes: both rows move to cli/cli's
#      release, held to its own workflow and ref;
#   3. a changed pin whose attestation does not verify fails and says it does not verify;
#   4. a changed pin whose attestation another workflow or a run on another ref made fails and
#      names what does not match: rows whose workflow is a shortened prefix of the attestation's
#      own, `.github/workflows/deploy` for `deployment.yml`, with its own ref, and rows with its own
#      workflow and another ref;
#   5. a changed pin whose row names no signer workflow or no source ref fails before any read;
#   6. gh's words that carry a carriage return, a planted `\r::warning::` in its last line, stay
#      on the refusal's own line, each carriage return written as a space;
#   7. a changed pin whose archive has no bundle committed fails before gh is asked and names the
#      release and the command that writes the bundle: both rows move to sjawhar/jj's release
#      v0.46.0-sami.20261128-120945, and the head commits no bundle;
#   8. an archive replaced under the same release and binary is a changed pin and is verified: the
#      head's rows hold the release's archives packed again, the same ./jj in each;
#   9. a changed pin whose base commits no trusted root fails before gh is asked and names the
#      command that writes it;
#  10. a change that moves the pin and commits a trusted root of its own is held to the base's: the
#      stand-in gh refuses any other root.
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
{
  printf '#!/usr/bin/env bash\nwork=%q\nfixtures=%q\n' "$work" "$fixtures"
  cat <<'GH'
# The stand-in gh: <work>/stage/attestation is genuine, altered or planted, and each call is
# answered as gh 2.98.0 answers it for that attestation and these flags (the harness's header says
# how); planted answers what a case wrote to <work>/stage/planted.{out,err,status}, an answer no
# capture holds. It refuses a call with no --bundle or no --custom-trusted-root, or one whose bundle
# is not the committed .github/ci-tools-attestations/sha256-<the archive's sha256>.jsonl, run from
# the checkout, or whose root is not the one the case's base commits (<work>/stage/root).
set -euo pipefail
refuse() {
  printf 'unexpected: %s\n' "$*" >> "$work/gh-calls"
  echo "the stand-in gh answers no such call: gh $*" >&2
  exit 2
}
[ "${1:-} ${2:-}" = "attestation verify" ] || refuse "$@"
call=("$@")
file=${3:-}
digest=none
[ ! -f "$file" ] || read -r digest _ < <(sha256sum -- "$file")
printf '%s | %s\n' "${call[*]}" "$digest" >> "$work/gh-calls"
shift 3
repo='' identity='' signer='' ref='' json='' bundle='' root=''
while [ "$#" -gt 0 ]; do
  case $1 in
    # Every captured attestation was made on a GitHub-hosted runner, so the flag refuses none.
    --deny-self-hosted-runners) shift; continue ;;
    --bundle) bundle=$2 ;;
    --custom-trusted-root) root=$2 ;;
    --repo) repo=$2 ;;
    --cert-identity) identity=$2 ;;
    --signer-workflow) signer=$2 ;;
    --source-ref) ref=$2 ;;
    --format) [ "$2" = json ] || refuse "${call[@]}"; json=-json ;;
    *) refuse "${call[@]}" ;;
  esac
  shift 2
done
# gh verifies the bundle it is handed against the trusted root it is handed and reads no API and no
# TUF repository: a call with no bundle or no trusted root, or with a bundle that is not the
# committed bundle of the archive it names, or a root that is not the committed one, is no call the
# step makes.
[ "$bundle" = ".github/ci-tools-attestations/sha256-$digest.jsonl" ] && [ -s "$bundle" ] || refuse "${call[@]}"
[ -s "$root" ] && cmp -s -- "$root" "$work/stage/root" || refuse "${call[@]}"
answer() {
  cat "$fixtures/$1.out"
  cat "$fixtures/$1.err" >&2
  exit "$(cat "$fixtures/$1.status")"
}
case $(cat "$work/stage/attestation") in
  altered) answer does-not-verify ;;
  planted)
    cat "$work/stage/planted.out"
    cat "$work/stage/planted.err" >&2
    exit "$(cat "$work/stage/planted.status")"
    ;;
esac
[ "$repo" = cli/cli ] || refuse "${call[@]}"
made_by=$(jq -r '.[0].verificationResult.signature.certificate.subjectAlternativeName' "$fixtures/verified-json.out")
made_on=$(jq -r '.[0].verificationResult.signature.certificate.sourceRepositoryRef' "$fixtures/verified-json.out")
if [ -n "$identity" ] && [ "$identity" != "$made_by" ]; then
  answer identity-mismatch
fi
if [ -n "$signer" ] && [[ $made_by != "https://github.com/$signer"* ]]; then
  answer identity-mismatch
fi
if [ -n "$ref" ] && [ "$ref" != "$made_on" ]; then
  [ "$ref" = refs/heads/other ] || refuse "${call[@]}"
  answer source-ref-mismatch
fi
answer "verified$json"
GH
} > "$work/bin/gh"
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

# repack <owner/repo> <version> <arch>: that release's archive packed again with the same ./jj and
# another mtime, so its sha256 changes and its binary's does not, as an asset uploaded again under
# the same release would.
repack() {
  local repo=$1 version=$2 arch=$3
  release "$repo" "$version" "$arch" > /dev/null
  tar --mtime=@1 --owner=0 --group=0 -czf "$work/origin/$repo/releases/download/v$version/jj-v$version-$arch-unknown-linux-musl.tar.gz" \
    -C "$work/build/$repo/$version/$arch" ./jj
}

# rows <owner/repo> <version> <shape> <signer workflow> <source ref>: the manifest's jj and
# jj-aarch64 rows of that release, each reading its primary at the release download address, as
# .github/actions/install-jj reads it. <shape> is `address`, or `repacked` for the same rows of the
# release's archives packed again (repack). A signer workflow or a source ref of `-` leaves that
# field out of the rows.
rows() {
  local repo=$1 version=$2 shape=$3 signer=$4 from=$5 row arch archive binary url
  printf 'registry: ghcr.io/example/ci\n\ntools:\n'
  for row in jj jj-aarch64; do
    arch=x86_64
    [ "$row" = jj ] || arch=aarch64
    [ "$shape" != repacked ] || repack "$repo" "$version" "$arch"
    read -r archive binary < <(release "$repo" "$version" "$arch")
    url="https://github.com/$repo/releases/download/v$version/jj-v$version-$arch-unknown-linux-musl.tar.gz"
    cat <<ROW
  - name: $row
    version: $version
    digest: $binary
    digest_of: the jj binary itself, the ./jj member of the release tarball
    primary_source: github-release
    primary: $url
    primary_digest: $archive
    primary_digest_of: the release tarball, whole
    primary_member: ./jj
    second_source: ghcr-mirror
    max_time: 7
    mirror_from: $url
    mirror_member: ./jj
ROW
    [ "$signer" = - ] || printf '    signer_workflow: %s\n' "$signer"
    [ "$from" = - ] || printf '    source_ref: %s\n' "$from"
    printf '\n'
  done
}

# run_case <name> <attestation> <base rows: repo version shape workflow ref> <head rows: repo
# version shape workflow ref>: the origin's base and head commits, the base with the trusted root
# committed unless no_root=1, the head with a root of its own where head_root names one, and a bundle
# committed for each of its archives unless the attestation is `none`, the checkout of the head with their whole history and no blobs, and one
# run of the script there with the base's sha, the stand-in gh answering for the attestation given.
# Sets `out`, `status`, `gh_calls` and `curl_calls`.
run_case() {
  local name=$1 attestation=$2 origin checkout base
  shift 2
  origin="$work/$name/origin.git"
  checkout="$work/$name/checkout"
  git_fixture init -q --bare "$origin"
  # GitHub serves a blob to a partial clone's lazy fetch; a bare repository filters nothing unless
  # told.
  git_fixture -C "$origin" config uploadpack.allowFilter true
  git_fixture init -q "$work/$name/author"
  mkdir -p "$work/$name/author/.github"
  rows "$1" "$2" "$3" "$4" "$5" > "$work/$name/author/.github/ci-tools.yaml"
  # The base commits the trusted root gh holds the bundles to (a root lands in a change of its own);
  # a case that sets no_root=1 commits none. The stand-in gh compares the root it is handed with it.
  mkdir -p "$work/$name/author/.github/ci-tools-attestations"
  printf '{"stand-in trusted root":true}\n' > "$work/stage/root"
  if [ "${no_root:-0}" != 1 ]; then
    cp "$work/stage/root" "$work/$name/author/.github/ci-tools-attestations/trusted-root.jsonl"
  fi
  git_fixture -C "$work/$name/author" add -A .github
  git_fixture -C "$work/$name/author" commit -q -m base
  base=$(git_fixture -C "$work/$name/author" rev-parse HEAD)
  rows "$6" "$7" "$8" "$9" "${10}" > "$work/$name/author/.github/ci-tools.yaml"
  # A change that moves the pin commits a bundle for each new archive, named by its sha256; the
  # stand-in gh reads no bundle's content. A case whose attestation is `none` commits no bundle. A
  # case that sets head_root commits that root over the base's.
  if [ -n "${head_root:-}" ]; then
    printf '%s\n' "$head_root" > "$work/$name/author/.github/ci-tools-attestations/trusted-root.jsonl"
  fi
  if [ "$attestation" != none ]; then
    local arch digest
    for arch in x86_64 aarch64; do
      digest=$(archive_of "$6" "$7" "$arch")
      printf '{"stand-in bundle of":"sha256:%s"}\n' "$digest" > "$work/$name/author/.github/ci-tools-attestations/sha256-$digest.jsonl"
    done
  fi
  git_fixture -C "$work/$name/author" add -A .github
  git_fixture -C "$work/$name/author" commit -q -m head
  git_fixture -C "$work/$name/author" push -q "$origin" HEAD:refs/heads/main
  git_fixture clone -q --filter=blob:none --branch main "file://$origin" "$checkout"
  # A clone the origin did not filter holds the base's manifest, and no case would read it from
  # origin as CI does when a change edits the manifest: refuse the run rather than pass it.
  local base_blob
  base_blob=$(git_fixture -C "$checkout" rev-parse "$base:.github/ci-tools.yaml")
  if [ "$base_blob" != "$(git_fixture -C "$checkout" rev-parse HEAD:.github/ci-tools.yaml)" ] &&
    GIT_NO_LAZY_FETCH=1 git_fixture -C "$checkout" cat-file -e "$base_blob" 2> /dev/null; then
    echo "harness: $name: the checkout already holds the base's manifest blob, so the clone is not partial and the case reads nothing from origin" >&2
    exit 1
  fi
  mkdir -p "$checkout/.github/scripts" "$work/$name/runner-temp"
  cp "$script_dir/jj-pin-attestation.sh" "$script_dir/ci-tools.sh" "$checkout/.github/scripts/"
  printf '%s\n' "$attestation" > "$work/stage/attestation"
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

# The workflow and the ref of each release, as its rows name them.
jj_from=(.github/workflows/sami-build.yml refs/heads/sami)
cli_from=(.github/workflows/deployment.yml refs/heads/trunk)
cli_identity=https://github.com/cli/cli/.github/workflows/deployment.yml@refs/heads/trunk
old=(sjawhar/jj 0.45.1-sami.20260910-043938 address "${jj_from[@]}")
x86=$(archive_of cli/cli 2.98.0 x86_64)
arm=$(archive_of cli/cli 2.98.0 aarch64)

echo "case: an unchanged jj pin makes no attestation read and passes"
# Its control: an overlay that reads every run's attestation, compared or not, fails it.
run_case unchanged genuine \
  sjawhar/jj 0.46.0-sami.20261128-120945 address - - \
  sjawhar/jj 0.46.0-sami.20261128-120945 address "${jj_from[@]}"
check "exits 0" "$(is "$status" 0)"
check "says the jj pin did not change" "$(contains "$out" '^jj-pin-attestation: the jj pin did not change from [0-9a-f]\{40\}, so no archive and no attestation is read$')"
check "and names each row's release and archive" \
  "$(contains "$out" '^  jj-aarch64: github:sjawhar/jj@0.46.0-sami.20261128-120945, binary sha256 [0-9a-f]\{64\}, archive https://github.com/sjawhar/jj/releases/download/v0.46.0-sami.20261128-120945/jj-v0.46.0-sami.20261128-120945-aarch64-unknown-linux-musl.tar.gz sha256 [0-9a-f]\{64\}$')"
check "and asks gh nothing" "$(is "$gh_calls" "")"
check "and fetches no archive" "$(is "$curl_calls" "")"

echo "case: a changed pin whose archive's attestation verifies passes"
# Its control: an overlay that refuses every attestation fails it.
run_case verifies genuine "${old[@]}" cli/cli 2.98.0 address "${cli_from[@]}"
check "exits 0" "$(is "$status" 0)"
check "fetches each new archive by its release download address" \
  "$(is "$curl_calls" "file://$work/origin/cli/cli/releases/download/v2.98.0/jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz
file://$work/origin/cli/cli/releases/download/v2.98.0/jj-v2.98.0-aarch64-unknown-linux-musl.tar.gz")"
check "and asks gh once for each archive its row's primary_digest holds, against the bundle committed for it and the committed trusted root, for the repository, the whole identity and the ref the row names" \
  "$(is "$(sed -E 's| [^ ]*/(jj-v[^ ]*) | \1 |; s|--custom-trusted-root [^ ]*|--custom-trusted-root <the base'"'"'s root>|' <<<"$gh_calls")" "attestation verify jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz --bundle .github/ci-tools-attestations/sha256-$x86.jsonl --custom-trusted-root <the base's root> --repo cli/cli --cert-identity $cli_identity --source-ref refs/heads/trunk --deny-self-hosted-runners | $x86
attestation verify jj-v2.98.0-aarch64-unknown-linux-musl.tar.gz --bundle .github/ci-tools-attestations/sha256-$arm.jsonl --custom-trusted-root <the base's root> --repo cli/cli --cert-identity $cli_identity --source-ref refs/heads/trunk --deny-self-hosted-runners | $arm")"
check "and says each attestation verifies, made by that workflow on that ref" \
  "$(contains "$out" "^jj-pin-attestation: jj-aarch64: the attestation of jj-v2.98.0-aarch64-unknown-linux-musl.tar.gz (sha256 $arm) in .github/ci-tools-attestations/sha256-$arm.jsonl verifies for cli/cli, made by $cli_identity on refs/heads/trunk$")"
check "and refuses nothing" "$(is "$(contains "$out" '::error::')" false)"

echo "case: a changed pin whose attestation does not verify fails and says it does not verify"
# Its control: an overlay that passes every pin fails it.
run_case does-not-verify altered "${old[@]}" cli/cli 2.98.0 address "${cli_from[@]}"
check "exits 1" "$(is "$status" 1)"
check "after it asked gh to verify each archive against its bundle, held to the row's identity and ref and then to the ref alone" \
  "$(is "$(sed -E 's| [^ ]*/(jj-v[^ ]*) | <archive> |; s|--bundle [^ ]*|--bundle <bundle>|; s|--custom-trusted-root [^ ]*|--custom-trusted-root <root>|; s/ \| [0-9a-f]{64}$//' <<<"$gh_calls" | sort | uniq -c | sed 's/^ *//')" "2 attestation verify <archive> --bundle <bundle> --custom-trusted-root <root> --repo cli/cli --cert-identity $cli_identity --source-ref refs/heads/trunk --deny-self-hosted-runners
2 attestation verify <archive> --bundle <bundle> --custom-trusted-root <root> --repo cli/cli --source-ref refs/heads/trunk --deny-self-hosted-runners --format json")"
check "says the attestation does not verify, naming the row, the archive, the repository and gh's words" \
  "$(contains "$out" "^::error::jj-pin-attestation: jj: the attestation of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz (sha256 $x86) in .github/ci-tools-attestations/sha256-$x86.jsonl does not verify for cli/cli: gh attestation verify exited 1: Error: verifying with issuer \"sigstore.dev\"$")"
check "and names no other cause" \
  "$(is "$(contains "$out" 'is committed:\|another workflow\|another ref')" false)"

echo "case: a changed pin whose attestation another workflow or a run on another ref made fails and names what does not match"
# Another workflow, a prefix of the attestation's own: its control replaces --cert-identity with
# gh 2.98.0's --signer-workflow <owner>/<repo>/<that path>, which accepts the prefix, and fails it.
run_case other-workflow genuine "${old[@]}" cli/cli 2.98.0 address .github/workflows/deploy refs/heads/trunk
check "another workflow: exits 1" "$(is "$status" 1)"
check "and asked gh for the whole identity the row names" \
  "$(is "$(grep -c -- "--cert-identity https://github.com/cli/cli/.github/workflows/deploy@refs/heads/trunk --source-ref refs/heads/trunk --deny-self-hosted-runners | " <<<"$gh_calls")" 2)"
check "and names the identity the attestation carries beside the one the row holds it to" \
  "$(contains "$out" "^::error::jj-pin-attestation: jj: the attestation of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz (sha256 $x86) verifies for cli/cli on refs/heads/trunk, but another workflow made it: its identity is $cli_identity, and this row holds it to https://github.com/cli/cli/.github/workflows/deploy@refs/heads/trunk$")"
# Another ref, with the attestation's own workflow: its control takes the ref from the attestation
# instead of the row, in --cert-identity and --source-ref both, and fails it.
run_case other-ref genuine "${old[@]}" cli/cli 2.98.0 address .github/workflows/deployment.yml refs/heads/other
check "another ref: exits 1" "$(is "$status" 1)"
check "and every read held the archive to the row's ref" \
  "$(is "$(grep -c -v -- '--source-ref refs/heads/other\( \|$\)' <<<"$gh_calls")" 0)"
check "after it asked gh four times, held to the row's identity and ref and then to the ref alone" \
  "$(is "$(grep -c -- '--source-ref refs/heads/other' <<<"$gh_calls")" 4)"
check "and names the ref the attestation's run was on beside the row's" \
  "$(contains "$out" "^::error::jj-pin-attestation: jj: the attestation of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz (sha256 $x86) was made by a run on another ref than refs/heads/other, which this row holds it to: Error: expected SourceRepositoryRef to be refs/heads/other, got refs/heads/trunk$")"

echo "case: a changed pin whose row names no signer workflow or no source ref fails before any read"
# Its control: an overlay that skips the guard on those two fields fails it.
run_case no-workflow genuine "${old[@]}" cli/cli 2.98.0 address - refs/heads/trunk
check "no signer workflow: exits 1" "$(is "$status" 1)"
check "and names the field the row lacks" \
  "$(contains "$out" "^::error::jj-pin-attestation: jj: the row's signer_workflow is '', and a changed pin's row names the path of the workflow that attests its releases")"
check "before any read: no archive fetched" "$(is "$curl_calls" "")"
check "and gh asked nothing" "$(is "$gh_calls" "")"
run_case no-ref genuine "${old[@]}" cli/cli 2.98.0 address .github/workflows/deployment.yml -
check "no source ref: exits 1" "$(is "$status" 1)"
check "and names the field the row lacks" \
  "$(contains "$out" "^::error::jj-pin-attestation: jj-aarch64: the row's source_ref is '', and a changed pin's row names the ref that workflow publishes from")"
check "before any read: no archive fetched" "$(is "$curl_calls" "")"
check "and gh asked nothing" "$(is "$gh_calls" "")"

echo "case: gh's words that carry a carriage return stay on the refusal's own line"
# A server's text in gh's last line, planted: kept whole, its carriage return would end the
# ::error:: line and start one the runner reads as a command.
: > "$work/stage/planted.out"
printf 'Error: verifying\r::warning::planted\n' > "$work/stage/planted.err"
echo 1 > "$work/stage/planted.status"
run_case planted planted "${old[@]}" cli/cli 2.98.0 address "${cli_from[@]}"
check "exits 1" "$(is "$status" 1)"
check "keeps no carriage return of gh's words" "$(is "$(grep -c $'\r' <<<"$out" || true)" 0)"
check "and quotes gh's line on the refusal's own line" \
  "$(contains "$out" "^::error::jj-pin-attestation: jj: the attestation of .* does not verify for cli/cli: gh attestation verify exited 1: Error: verifying ::warning::planted$")"

echo "case: a changed pin whose archive has no bundle committed fails before gh is asked and names the release"
# Its control: an overlay that verifies without a bundle when none is committed fails it.
run_case no-attestation none "${old[@]}" sjawhar/jj 0.46.0-sami.20261128-120945 address "${jj_from[@]}"
jj_x86=$(archive_of sjawhar/jj 0.46.0-sami.20261128-120945 x86_64)
check "exits 1" "$(is "$status" 1)"
check "after it fetched each archive, held to its row" "$(is "$(wc -l <<<"$curl_calls")" 2)"
check "and asked gh nothing" "$(is "$gh_calls" "")"
check "names the archive, the release and the bundle the change must commit, with a command that writes nothing when gh fails" \
  "$(contains "$out" "^::error::jj-pin-attestation: jj: no attestation of jj-v0.46.0-sami.20261128-120945-x86_64-unknown-linux-musl.tar.gz (sha256 $jj_x86), the archive of the release v0.46.0-sami.20261128-120945 of sjawhar/jj, is committed: commit GitHub's attestations of it as .github/ci-tools-attestations/sha256-$jj_x86.jsonl with: b=\$(gh api repos/sjawhar/jj/attestations/sha256:$jj_x86 --jq '.attestations\[\]\.bundle | tojson') && printf '%s\\\\n' \"\$b\" > .github/ci-tools-attestations/sha256-$jj_x86.jsonl\. ")"
check "and says a person decides a release with none" \
  "$(contains "$out" "Where GitHub holds none, gh exits 1 and that writes nothing: the release has no attestation, so nothing proves which build made it, and a person decides whether CI takes this release$")"
check "and names no other cause" \
  "$(is "$(contains "$out" 'does not verify\|another workflow\|another ref')" false)"

echo "case: an archive replaced under the same release and binary is a changed pin, and is verified"
# Its control: an overlay that compares the release and the binary alone, and not the row's
# primary and primary_digest, fails it: that run reads nothing.
run_case repacked genuine cli/cli 2.97.0 address "${cli_from[@]}" cli/cli 2.97.0 repacked "${cli_from[@]}"
repacked_x86=$(archive_of cli/cli 2.97.0 x86_64)
check "exits 0" "$(is "$status" 0)"
check "after it fetched each replaced archive" "$(is "$(wc -l <<<"$curl_calls")" 2)"
check "and asked gh to verify each, against the bundle committed for it" \
  "$(is "$(grep -c -- "--bundle .github/ci-tools-attestations/sha256-[0-9a-f]\{64\}\.jsonl --custom-trusted-root " <<<"$gh_calls")" 2)"
check "and says the replaced archive's attestation verifies" \
  "$(contains "$out" "^jj-pin-attestation: jj: the attestation of jj-v2.97.0-x86_64-unknown-linux-musl.tar.gz (sha256 $repacked_x86) in .github/ci-tools-attestations/sha256-$repacked_x86.jsonl verifies for cli/cli, made by $cli_identity on refs/heads/trunk$")"

echo "case: a changed pin whose base commits no trusted root fails before gh is asked and names the command that writes it"
# The head commits a root of its own, so a script that fell back to the head's root where the base
# holds none would ask gh and fail the case. Its control: an overlay that verifies without the base's
# trusted root, so gh would read the TUF repositories over the network, fails it; so does one that
# falls back to the head's root.
no_root=1 head_root='{"a root the change committed":true}' run_case no-root genuine "${old[@]}" cli/cli 2.98.0 address "${cli_from[@]}"
check "exits 1" "$(is "$status" 1)"
check "and asked gh nothing" "$(is "$gh_calls" "")"
check "names the trusted root a change of its own must commit and the command that writes it" \
  "$(contains "$out" "^::error::jj-pin-attestation: the base commit [0-9a-f]\{40\} holds no trusted root at .github/ci-tools-attestations/trusted-root.jsonl, which gh verifies the committed attestations against with no network read: commit it in a change of its own, written by: gh attestation trusted-root > .github/ci-tools-attestations/trusted-root.jsonl$")"

echo "case: a change that commits its own trusted root is held to the base's"
# A change that moves the pin and commits a root of its own, with bundles signed under it, would
# verify with no field a reviewer checks changed. Its control: an overlay that reads the head's
# root instead of the base's fails it (the stand-in gh refuses a root that is not the base's).
head_root='{"a root the change committed":true}' run_case own-root genuine "${old[@]}" cli/cli 2.98.0 address "${cli_from[@]}"
check "exits 0" "$(is "$status" 0)"
check "and asked gh twice, each time with the base's root" "$(is "$(grep -c -- '--custom-trusted-root ' <<<"$gh_calls")" 2)"
check "and refuses nothing" "$(is "$(contains "$out" '::error::\|^unexpected')" false)"
check "and the stand-in gh was asked no call it refuses" "$(is "$(grep -c '^unexpected:' <<<"$gh_calls" || true)" 0)"

summary "jj-pin-attestation.sh reads nothing for an unchanged jj pin, passes an attestation its release workflow made on its ref, verifies a replaced archive of the same release, holds every attestation to the base's trusted root and not a root the change commits, and fails apart on one that does not verify, on another workflow or ref, on a row that names neither, on an archive with no bundle committed and on a base with no trusted root, quoting gh's words on its own line"
