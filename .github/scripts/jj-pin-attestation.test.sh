#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)
unset GH_TOKEN GITHUB_TOKEN

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
fixtures="$script_dir/testdata/jj-pin-attestation"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

part=${1:-}
case $part in
  '' | attestations | inputs) ;;
  *)
    echo "jj-pin-attestation.test.sh: there is no part '$part'; the parts are attestations and inputs" >&2
    exit 2
    ;;
esac
in_part() { [ -z "$part" ] || [ "$part" = "$1" ]; }

git_fixture() {
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git -c user.name='CI test' \
    -c user.email=ci-test@example.com "$@"
}

real_curl=$(command -v curl)
mkdir -p "$work/bin" "$work/stage" "$work/origin"
{
  printf '#!/usr/bin/env bash\nwork=%q\nfixtures=%q\n' "$work" "$fixtures"
  cat <<'GH'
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
printf '%s\n' "\${!#}" >> "$work/curl-calls"
exec "$real_curl" "\$@"
CURL
chmod +x "$work/bin/gh" "$work/bin/curl"

release() {
  local repo=$1 version=$2 arch=$3 build asset dir sums
  asset="jj-v$version-$arch-unknown-linux-musl.tar.gz"
  dir="$work/origin/$repo/releases/download/v$version"
  build="$work/build/$repo/$version/$arch"
  if [ ! -f "$dir/$asset" ]; then
    mkdir -p "$dir" "$build"
    printf 'jj %s %s, built by %s\n' "$version" "$arch" "$repo" > "$build/jj"
    tar --mtime=@0 --owner=0 --group=0 -czf "$dir/$asset" -C "$build" ./jj
  fi
  if [ ! -f "$build/sums" ]; then
    printf '%s %s\n' "$(sha256sum < "$dir/$asset" | cut -d' ' -f1)" "$(sha256sum < "$build/jj" | cut -d' ' -f1)" > "$build/sums"
  fi
  read -r sums < "$build/sums"
  printf '%s\n' "$sums"
}

repack() {
  local repo=$1 version=$2 arch=$3
  release "$repo" "$version" "$arch" > /dev/null
  tar --mtime=@1 --owner=0 --group=0 -czf "$work/origin/$repo/releases/download/v$version/jj-v$version-$arch-unknown-linux-musl.tar.gz" \
    -C "$work/build/$repo/$version/$arch" ./jj
  rm -f -- "$work/build/$repo/$version/$arch/sums"
}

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

run_case() {
  local name=$1 attestation=$2 origin checkout base
  shift 2
  origin="$work/$name/origin.git"
  checkout="$work/$name/checkout"
  git_fixture init -q --bare "$origin"
  git_fixture -C "$origin" config uploadpack.allowFilter true
  git_fixture init -q "$work/$name/author"
  mkdir -p "$work/$name/author/.github"
  rows "$1" "$2" "$3" "$4" "$5" > "$work/$name/author/.github/ci-tools.yaml"
  mkdir -p "$work/$name/author/.github/ci-tools-attestations"
  printf '{"stand-in trusted root":true}\n' > "$work/stage/root"
  if [ "${no_root:-0}" != 1 ]; then
    cp "$work/stage/root" "$work/$name/author/.github/ci-tools-attestations/trusted-root.jsonl"
  fi
  git_fixture -C "$work/$name/author" add -A .github
  git_fixture -C "$work/$name/author" commit -q -m base
  base=$(git_fixture -C "$work/$name/author" rev-parse HEAD)
  rows "$6" "$7" "$8" "$9" "${10}" > "$work/$name/author/.github/ci-tools.yaml"
  cp "$work/$name/author/.github/ci-tools.yaml" "$work/$name/ci-tools.yaml"
  if [ -n "${edit:-}" ]; then
    sed -i "$edit" "$work/$name/author/.github/ci-tools.yaml"
  fi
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
  local base_blob
  base_blob=$(git_fixture -C "$checkout" rev-parse "$base:.github/ci-tools.yaml")
  if [ "$base_blob" != "$(git_fixture -C "$checkout" rev-parse HEAD:.github/ci-tools.yaml)" ] &&
    GIT_NO_LAZY_FETCH=1 git_fixture -C "$checkout" cat-file -e "$base_blob" 2> /dev/null; then
    echo "harness: $name: the checkout already holds the base's manifest blob, so the clone is not partial and the case reads nothing from origin" >&2
    exit 1
  fi
  mkdir -p "$checkout/.github/scripts" "$work/$name/runner-temp"
  cp "$script_dir/jj-pin-attestation.sh" "$script_dir/ci-tools.sh" "$checkout/.github/scripts/"
  printf '%s\n' "$base" > "$work/$name/base"
  printf '%s\n' "$attestation" > "$work/$name/attestation"
  run_script "$name"
}

run_script() {
  local name=$1 base
  read -r base < "$work/$name/base"
  cp "$work/$name/attestation" "$work/stage/attestation"
  : > "$work/gh-calls"
  : > "$work/curl-calls"
  set +e
  out=$(env PATH="$work/bin:$PATH" RUNNER_TEMP="$work/$name/runner-temp" \
    CI_TOOLS_GITHUB_BASE="file://$work/origin" \
    timeout 120 "$work/$name/checkout/.github/scripts/jj-pin-attestation.sh" "$base" 2>&1)
  status=$?
  set -e
  gh_calls=$(cat "$work/gh-calls")
  curl_calls=$(cat "$work/curl-calls")
  printf '%s\n' "$out" | sed 's/^/    | /'
}

rerun() {
  local name=$1 edit=$2
  sed "$edit" "$work/$name/ci-tools.yaml" > "$work/$name/checkout/.github/ci-tools.yaml"
  run_script "$name"
}

# hide <name> <how>: <name>'s head manifest with each line that differs from its base's followed
# by the base's line, so that PyYAML reads the base's pin while every line a person or a line
# reader reads shows the head's: on the same physical line behind a raw U+2028
# (line-separator), or at the end of its row as the same key (repeated) or as that key quoted
# with an escape (quoted).
hide() {
  local name=$1 how=$2 base i line key esc
  local -a old new tail=()
  read -r base < "$work/$name/base"
  mapfile -t old < <(git_fixture -C "$work/$name/author" show "$base:.github/ci-tools.yaml")
  mapfile -t new < "$work/$name/ci-tools.yaml"
  for i in "${!new[@]}"; do
    line=${new[$i]}
    if [ -z "$line" ] && [ "${#tail[@]}" -gt 0 ]; then
      printf '%s\n' "${tail[@]}"
      tail=()
    fi
    if [ "$line" != "${old[$i]}" ]; then
      key=${old[$i]#    }
      key=${key%%:*}
      printf -v esc '\\x%02x' "'${key:0:1}"
      case $how in
        line-separator) line+=" # note"$'\xe2\x80\xa8'"${old[$i]}" ;;
        repeated) tail+=("${old[$i]}") ;;
        quoted) tail+=("    \"$esc${key:1}\":${old[$i]#*:}") ;;
      esac
    fi
    printf '%s\n' "$line"
  done > "$work/$name/checkout/.github/ci-tools.yaml"
  run_script "$name"
}

refused() {
  check "$1: exits 1" "$(is "$status" 1)"
  check "$1: and names what it refuses" "$(contains "$out" "^::error::ci-tools: $2$")"
  check "$1: before any read: no archive fetched" "$(is "$curl_calls" "")"
  check "$1: and gh asked nothing" "$(is "$gh_calls" "")"
}

archive_of() {
  local archive
  read -r archive _ < <(release "$@")
  printf '%s\n' "$archive"
}

jj_from=(.github/workflows/sami-build.yml refs/heads/sami)
cli_from=(.github/workflows/deployment.yml refs/heads/trunk)
cli_identity=https://github.com/cli/cli/.github/workflows/deployment.yml@refs/heads/trunk
old=(sjawhar/jj 0.45.1-sami.20260910-043938 address "${jj_from[@]}")
x86=$(archive_of cli/cli 2.98.0 x86_64)
arm=$(archive_of cli/cli 2.98.0 aarch64)

if in_part inputs; then
  echo "case: an unchanged jj pin makes no attestation read and passes"
  run_case unchanged genuine \
    sjawhar/jj 0.46.0-sami.20261128-120945 address - - \
    sjawhar/jj 0.46.0-sami.20261128-120945 address "${jj_from[@]}"
  check "exits 0" "$(is "$status" 0)"
  check "says the jj pin did not change" "$(contains "$out" '^jj-pin-attestation: the jj pin did not change from [0-9a-f]\{40\}, so no archive and no attestation is read$')"
  check "and names each row's release and archive" \
    "$(contains "$out" '^  jj-aarch64: github:sjawhar/jj@0.46.0-sami.20261128-120945, binary sha256 [0-9a-f]\{64\}, archive https://github.com/sjawhar/jj/releases/download/v0.46.0-sami.20261128-120945/jj-v0.46.0-sami.20261128-120945-aarch64-unknown-linux-musl.tar.gz sha256 [0-9a-f]\{64\}$')"
  check "and asks gh nothing" "$(is "$gh_calls" "")"
  check "and fetches no archive" "$(is "$curl_calls" "")"
fi

if in_part attestations; then
  echo "case: a changed pin whose archive's attestation verifies passes"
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
  run_case other-workflow genuine "${old[@]}" cli/cli 2.98.0 address .github/workflows/deploy refs/heads/trunk
  check "another workflow: exits 1" "$(is "$status" 1)"
  check "and asked gh for the whole identity the row names" \
    "$(is "$(grep -c -- "--cert-identity https://github.com/cli/cli/.github/workflows/deploy@refs/heads/trunk --source-ref refs/heads/trunk --deny-self-hosted-runners | " <<<"$gh_calls")" 2)"
  check "and names the identity the attestation carries beside the one the row holds it to" \
    "$(contains "$out" "^::error::jj-pin-attestation: jj: the attestation of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz (sha256 $x86) verifies for cli/cli on refs/heads/trunk, but another workflow made it: its identity is $cli_identity, and this row holds it to https://github.com/cli/cli/.github/workflows/deploy@refs/heads/trunk$")"
  run_case other-ref genuine "${old[@]}" cli/cli 2.98.0 address .github/workflows/deployment.yml refs/heads/other
  check "another ref: exits 1" "$(is "$status" 1)"
  check "and every read held the archive to the row's ref" \
    "$(is "$(grep -c -v -- '--source-ref refs/heads/other\( \|$\)' <<<"$gh_calls")" 0)"
  check "after it asked gh four times, held to the row's identity and ref and then to the ref alone" \
    "$(is "$(grep -c -- '--source-ref refs/heads/other' <<<"$gh_calls")" 4)"
  check "and names the ref the attestation's run was on beside the row's" \
    "$(contains "$out" "^::error::jj-pin-attestation: jj: the attestation of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz (sha256 $x86) was made by a run on another ref than refs/heads/other, which this row holds it to: Error: expected SourceRepositoryRef to be refs/heads/other, got refs/heads/trunk$")"
fi

if in_part inputs; then
  echo "case: a changed pin whose row names no signer workflow or no source ref fails before any read"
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

  control="holds a control character (U+0000 to U+001F, or U+007F), which no"
  not_a_name="is not \[a-z\]\[a-z0-9_\]\*, the form every field name takes"
  unread="which a line reader of the manifest does not read as YAML does"

  echo "case: a row field whose name is no lower-case word fails before any read, so no field the reader does not see can stand in for one it does"
  edit='s|^    primary_digest: |    null: primary_digest\n&|' run_case field-names genuine "${old[@]}" cli/cli 2.98.0 address "${cli_from[@]}"
  refused "a null name" "jj: the field name None in .* $not_a_name"
  rerun field-names 's|^    primary_digest: |    "": primary_digest\n&|'
  refused "an empty name" "line [0-9]* of .* holds the quoted key '', $unread"
  rerun field-names 's|^    primary_digest: |    "primary_dig\\0est": "0000000000000000000000000000000000000000000000000000000000000000"\n&|'
  refused "a name holding a NUL" "line [0-9]* of .* holds the quoted key 'primary_dig\\\\x00est', $unread"
  rerun field-names 's|^    primary_digest: |    Primary_digest: primary_digest\n&|'
  refused "an upper-case name" "jj: the field name 'Primary_digest' in .* $not_a_name"

  echo "case: a control character in a row name, the registry or a field's value fails before any read, so no value can add a field to its row"
  rerun field-names 's|^    primary: \(.*\)$|    primary: "\1\\nsigner_workflow\\t.github/workflows/evil.yml\\nsource_ref\\trefs/heads/evil"|'
  refused "a line break and a tab in a value" "jj: the value of the field 'primary' in .* $control field may hold"
  rerun field-names '$s|$|\n  - name: "evil\\u0001"|'
  refused "a row name" "the row name 'evil\\\\x01' in .* $control row name may hold"
  rerun field-names 's|^registry: .*$|registry: "ghcr.io/example/ci\\u001b"|'
  refused "the registry" "jj: the value of the field 'registry' in .* $control field may hold"
  rerun field-names 's|^    max_time: 7$|    max_time: "7\\u007f"|'
  refused "a DEL in a value" "jj: the value of the field 'max_time' in .* $control field may hold"

  echo "case: a manifest that PyYAML reads otherwise than its lines fails before any read, so no line only PyYAML sees can keep the old pin"
  hide field-names line-separator
  refused "the old pin behind a U+2028 in a comment" "line [0-9]* of .* holds U+2028, which YAML reads as a line break and a line reader does not"
  hide field-names repeated
  refused "the old pin as repeated keys" "line [0-9]* of .* holds the key version a second time in its mapping, $unread"
  hide field-names quoted
  refused "the old pin as quoted keys with an escape" "line [0-9]* of .* holds the quoted key 'version', $unread"
fi

if in_part attestations; then
  echo "case: gh's words that carry a carriage return stay on the refusal's own line"
  : > "$work/stage/planted.out"
  printf 'Error: verifying\r::warning::planted\n' > "$work/stage/planted.err"
  echo 1 > "$work/stage/planted.status"
  run_case planted planted "${old[@]}" cli/cli 2.98.0 address "${cli_from[@]}"
  check "exits 1" "$(is "$status" 1)"
  check "keeps no carriage return of gh's words" "$(is "$(grep -c $'\r' <<<"$out" || true)" 0)"
  check "and quotes gh's line on the refusal's own line" \
    "$(contains "$out" "^::error::jj-pin-attestation: jj: the attestation of .* does not verify for cli/cli: gh attestation verify exited 1: Error: verifying ::warning::planted$")"
fi

if in_part inputs; then
  echo "case: a changed pin whose archive has no bundle committed fails before gh is asked and names the release"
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
fi

if in_part attestations; then
  echo "case: an archive replaced under the same release and binary is a changed pin, and is verified"
  run_case repacked genuine cli/cli 2.97.0 address "${cli_from[@]}" cli/cli 2.97.0 repacked "${cli_from[@]}"
  repacked_x86=$(archive_of cli/cli 2.97.0 x86_64)
  check "exits 0" "$(is "$status" 0)"
  check "after it fetched each replaced archive" "$(is "$(wc -l <<<"$curl_calls")" 2)"
  check "and asked gh to verify each, against the bundle committed for it" \
    "$(is "$(grep -c -- "--bundle .github/ci-tools-attestations/sha256-[0-9a-f]\{64\}\.jsonl --custom-trusted-root " <<<"$gh_calls")" 2)"
  check "and says the replaced archive's attestation verifies" \
    "$(contains "$out" "^jj-pin-attestation: jj: the attestation of jj-v2.97.0-x86_64-unknown-linux-musl.tar.gz (sha256 $repacked_x86) in .github/ci-tools-attestations/sha256-$repacked_x86.jsonl verifies for cli/cli, made by $cli_identity on refs/heads/trunk$")"
fi

if in_part inputs; then
  echo "case: a changed pin whose base commits no trusted root fails before gh is asked and names the command that writes it"
  no_root=1 head_root='{"a root the change committed":true}' run_case no-root genuine "${old[@]}" cli/cli 2.98.0 address "${cli_from[@]}"
  check "exits 1" "$(is "$status" 1)"
  check "and asked gh nothing" "$(is "$gh_calls" "")"
  check "names the trusted root a change of its own must commit and the command that writes it" \
    "$(contains "$out" "^::error::jj-pin-attestation: the base commit [0-9a-f]\{40\} holds no trusted root at .github/ci-tools-attestations/trusted-root.jsonl, which gh verifies the committed attestations against with no network read: commit it in a change of its own, written by: gh attestation trusted-root > .github/ci-tools-attestations/trusted-root.jsonl$")"

  echo "case: a change that commits its own trusted root is held to the base's"
  head_root='{"a root the change committed":true}' run_case own-root genuine "${old[@]}" cli/cli 2.98.0 address "${cli_from[@]}"
  check "exits 0" "$(is "$status" 0)"
  check "and asked gh twice, each time with the base's root" "$(is "$(grep -c -- '--custom-trusted-root ' <<<"$gh_calls")" 2)"
  check "and refuses nothing" "$(is "$(contains "$out" '::error::\|^unexpected')" false)"
  check "and the stand-in gh was asked no call it refuses" "$(is "$(grep -c '^unexpected:' <<<"$gh_calls" || true)" 0)"
fi

attestations="jj-pin-attestation.sh passes an attestation its release workflow made on its ref and verifies a replaced archive of the same release, and fails apart on one that does not verify and on another workflow or ref, quoting gh's words on its own line"
inputs="jj-pin-attestation.sh reads nothing for an unchanged jj pin, holds every attestation to the base's trusted root and not a root the change commits, fails before any read on a row that names no signer workflow or source ref, on a field name that is no lower-case word, on a control character in a row name, the registry or a field's value and on a manifest whose lines PyYAML reads otherwise than a line reader, and fails before gh is asked on an archive with no bundle committed and on a base with no trusted root"
case $part in
  attestations) summary "$attestations" ;;
  inputs) summary "$inputs" ;;
  *) summary "$attestations; $inputs" ;;
esac
