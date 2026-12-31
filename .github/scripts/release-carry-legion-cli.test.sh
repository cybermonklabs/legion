#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/../.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
repo=$work/repo
mkdir -p "$repo/.github/scripts" "$repo/packages/legion-cli"
cp .github/scripts/release-carry-legion-cli.sh .github/scripts/release-check-packed-legion-cli.sh "$repo/.github/scripts/"
cp packages/legion-cli/carry.ts packages/legion-cli/launcher.js "$repo/packages/legion-cli/"
carry_script=$repo/.github/scripts/release-carry-legion-cli.sh
check_script=$repo/.github/scripts/release-check-packed-legion-cli.sh
export GITHUB_REPOSITORY=example/legion
codex_bin='{"dispatch":"bin/dispatch"}'

fail() { echo "FAIL: $*" >&2; exit 1; }

list() {
  jq -n --argjson floating "$1" '{
    binaries: {alpha: {package: "packages/a/cmd/alpha", stamp: "main.version", plugins: ["sample"], image: true, floating: $floating}},
    targets: {"linux/amd64": "a", "linux/arm64": "b", "darwin/amd64": "c", "darwin/arm64": "d"}
  }' > "$repo/.github/legion-cli.json"
}

sums=$work/SHA256SUMS
for archive in legion-cli-darwin-amd64.tar.gz legion-cli-darwin-arm64.tar.gz legion-cli-linux-amd64.tar.gz legion-cli-linux-arm64.tar.gz; do
  printf '%s  %s\n' "$(printf '%s' "$archive" | sha256sum | cut -d' ' -f1)" "$archive"
done > "$sums"
reserved='{"legion_cli":{"state":"reserved","resolved_version":"1.2.3"}}'
skipped=$(jq -c --rawfile sums "$sums" '.legion_cli = {state: "skipped", resolved_version: "1.2.2", sums: $sums}' <<< '{}')

carry() {
  local plugin=$1 name=$2 plan=$3 sums_json=${4:-}
  rm -rf "${work:?}/$name"
  mkdir -p "$work/$name/package"
  jq -n --arg plugin "$plugin" --argjson bin "${bin:-$codex_bin}" \
    '{name: "@sjawhar/\($plugin)", version: "9.9.9", files: ["bin"], bin: $bin} | del(.bin | nulls)' > "$work/$name/package/package.json"
  status=0
  PLAN=$plan SUMS=$sums_json RUNNER_TEMP=$work/temp bash "$carry_script" "$plugin" "$work/$name/package" > "$work/out" 2>&1 || status=$?
  tar -czf "$work/$name.tgz" -C "$work/$name" package
}

check() {
  status=0
  RUNNER_TEMP=${temp:-$work/temp} bash "$check_script" "$1" "$2" > "$work/out" 2>&1 || status=$?
}

repack() {
  tar -czf "$work/$1.tgz" -C "$work/$1" package
}

refused() {
  if [[ $status != 1 ]] || ! grep -Fq -- "$1" "$work/out"; then cat "$work/out" >&2; fail "$2"; fi
}

list false
carry sample good "$reserved" "$(jq -Rsc . "$sums")"
[[ $status == 0 ]] || { cat "$work/out" >&2; fail 'carry with the build checksums'; }
check sample "$work/good.tgz"
[[ $status == 0 && $(<"$work/out") == 'sample carries the Legion CLI 1.2.3: alpha' ]] || { cat "$work/out" >&2; fail 'check of a carried package'; }
echo 'PASS a new CLI carries the build checksums and the check accepts the packed bytes'

cp -a "$work/good" "$work/sha"
jq '.assets["linux-x64"].sha256 = ("0" * 64)' "$work/good/package/bin/legion-cli.json" > "$work/sha/package/bin/legion-cli.json"
repack sha
check sample "$work/sha.tgz"
refused 'does not name legion-cli-linux-amd64.tar.gz' 'a changed checksum passed'

cp -a "$work/good" "$work/pin"
jq '.optionalDependencies["@sjawhar/legion-cli-darwin-arm64"] = "1.2.2"' "$work/good/package/package.json" > "$work/pin/package/package.json"
repack pin
check sample "$work/pin.tgz"
refused 'does not pin @sjawhar/legion-cli-darwin-arm64 at 1.2.3' 'a wrong pin passed'

cp -a "$work/good" "$work/tag"
jq 'del(.publishConfig)' "$work/good/package/package.json" > "$work/tag/package/package.json"
repack tag
check sample "$work/tag.tgz"
refused 'wrong npm dist-tag (held is true)' 'a held command without the held dist-tag passed'

cp -a "$work/good" "$work/bytes"
printf '\n' >> "$work/bytes/package/bin/alpha"
repack bytes
check sample "$work/bytes.tgz"
refused 'bin/alpha is not packages/legion-cli/launcher.js' 'a changed launcher passed'

cp -a "$work/good" "$work/mode"
chmod 0644 "$work/mode/package/bin/alpha"
repack mode
check sample "$work/mode.tgz"
refused 'bin/alpha is not a regular file with mode 0755' 'a launcher without mode 0755 passed'

cp -a "$work/good" "$work/binentry"
jq 'del(.bin.alpha)' "$work/good/package/package.json" > "$work/binentry/package/package.json"
repack binentry
check sample "$work/binentry.tgz"
refused 'does not name bin/alpha as its alpha bin' 'a package bin object without the launcher passed'

cp -a "$work/good" "$work/binstring"
jq '.bin = "bin/dispatch"' "$work/good/package/package.json" > "$work/binstring/package/package.json"
repack binstring
check sample "$work/binstring.tgz"
refused 'does not name bin/alpha as its alpha bin' 'a package whose bin object became a string passed'

cp -a "$work/good" "$work/extra"
cp "$repo/packages/legion-cli/launcher.js" "$work/extra/package/bin/beta"
chmod 0755 "$work/extra/package/bin/beta"
repack extra
check sample "$work/extra.tgz"
refused 'holds packages/legion-cli/launcher.js at package/bin/beta' 'a launcher of a command the list does not name passed'

cp -a "$work/temp" "$work/temp-nobin"
rm "$work/temp-nobin/legion-cli-carry/sample/bin-type"
temp=$work/temp-nobin check sample "$work/good.tgz"
refused "the carry step did not record the package's bin" 'a check with no record of the package bin passed'

temp=$work/fresh-temp check sample "$work/good.tgz"
refused 'the carry step did not run' 'a check with no carry passed'
echo 'PASS the check refuses a changed checksum, pin, dist-tag, launcher, mode, bin entry or bin type, an extra launcher, or a missing carry'

carry sample skip "$skipped"
[[ $status == 0 ]] || { cat "$work/out" >&2; fail 'carry with the published checksums'; }
check sample "$work/skip.tgz"
[[ $status == 0 ]] || { cat "$work/out" >&2; fail 'check of a package carrying the published CLI'; }
[[ $(jq -r .version "$work/skip/package/bin/legion-cli.json") == 1.2.2 ]] || fail 'the published version'
echo 'PASS an unchanged CLI carries the checksums the plan resolved, with no token'

carry sample nosums "$reserved"
refused 'this run has no SHA256SUMS of the Legion CLI 1.2.3' 'a new CLI without build checksums was carried'
[[ ! -e $work/nosums/package/bin ]] || fail 'a refused carry changed the package'
carry sample none '{"legion_cli":{"state":"skipped","resolved_version":""}}'
[[ $status == 0 && ! -e $work/none/package/bin ]] || fail 'no resolved version should carry nothing'
echo 'PASS no checksums refuses, and no resolved version carries nothing'

list true
bin=null carry sample floating "$reserved" "$(jq -Rsc . "$sums")"
check sample "$work/floating.tgz"
if [[ $status != 0 ]] || ! jq -e 'has("publishConfig") | not' "$work/floating/package/package.json" >/dev/null; then
  cat "$work/out" >&2
  fail 'a floating command publishes under latest'
fi
check other "$work/floating.tgz"
refused 'which .github/legion-cli.json does not name for it' 'an unnamed plugin carrying the CLI passed'
carry other plain "$reserved" "$(jq -Rsc . "$sums")"
check other "$work/plain.tgz"
[[ $status == 0 ]] || { cat "$work/out" >&2; fail 'an unnamed plugin with nothing carried'; }
cp -a "$work/floating" "$work/stamponly"
rm "$work/stamponly/package/bin/alpha"
repack stamponly
check other "$work/stamponly.tgz"
refused 'the packed tarball carries the Legion CLI, which' 'an unnamed plugin carrying the stamp passed'
cp -a "$work/plain" "$work/stray"
mkdir -p "$work/stray/package/bin"
cp "$repo/packages/legion-cli/launcher.js" "$work/stray/package/bin/envoy"
chmod 0755 "$work/stray/package/bin/envoy"
repack stray
check other "$work/stray.tgz"
refused 'holds packages/legion-cli/launcher.js at package/bin/envoy' 'an unnamed plugin with a stray launcher passed'
jq '.binaries = {}' "$repo/.github/legion-cli.json" > "$work/empty-list.json"
mv "$work/empty-list.json" "$repo/.github/legion-cli.json"
check sample "$work/stray.tgz"
refused 'holds packages/legion-cli/launcher.js at package/bin/envoy' 'a stray launcher passed under an empty list'
check sample "$work/plain.tgz"
[[ $status == 0 ]] || { cat "$work/out" >&2; fail 'a clean package under an empty list'; }
echo 'PASS floating commands use latest, and an unnamed plugin or an empty list carries no stamp and no launcher'
