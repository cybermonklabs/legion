#!/usr/bin/env bash
# Every changelog fragment is one that the release can render: release-plan.sh first reads them on
# main, where one bad fragment stops the release of its package.
set -euo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

# check <package directory>: prints each fault of its fragments, and fails if there is one.
check() {
  local package=$1 output status=0 kind line
  [ -d "$package/.changes/unreleased" ] || return 0
  rm -rf -- "$work/package"
  mkdir -p "$work/package/.changes"
  cp -RP "$package/.changes/unreleased" "$work/package/.changes/unreleased"
  # changie renders a fragment with no body as an empty line, so its own template reports that one.
  {
    while IFS= read -r line || [ -n "$line" ]; do
      [[ $line == changeFormat:* ]] || printf '%s\n' "$line"
    done < "$package/.changie.yaml"
    printf '%s\n' "changeFormat: '{{ if not (trim .Body) }}FAULT {{ .Filename }}: it has no body{{ end }}'"
  } > "$work/package/.changie.yaml"
  (
    cd "$work/package"
    find .changes/unreleased -type l |
      while IFS= read -r line; do
        printf '%s: a symbolic link, which the release reads as the name it holds\n' "$line"
      done
    find .changes/unreleased -type l -delete
    find .changes/unreleased -type f \( -path '.changes/unreleased/*/*' -o ! -name '*.yaml' \) |
      while IFS= read -r line; do
        printf '%s: the release takes only .yaml files directly in .changes/unreleased\n' "$line"
      done
    output=$(changie batch v1.0.0 --dry-run 2>&1) || status=$?
    if [ "$status" -eq 0 ]; then
      while IFS= read -r line; do
        if [[ $line == 'FAULT '* ]]; then printf '%s\n' "${line#FAULT }"; fi
      done <<< "$output"
    else
      sort -u <<< "${output//Error: /}"
      if [[ $output == *"kind not found"*": '"* ]]; then
        kind=${output##*: \'}
        kind=${kind%%\'*}
        awk -v kind="$kind" '
          function tell() { if (file != "" && found == kind) print file ": its kind is \"" kind "\"" }
          FNR == 1 { tell(); file = FILENAME; found = "" }
          /^kind:/ { found = $0; sub(/^kind:[ \t]*/, "", found); gsub(/["\047]/, "", found) }
          END { tell() }' .changes/unreleased/*.yaml
      fi
    fi
  ) > "$work/faults"
  while IFS= read -r line; do
    printf '%s: %s\n' "${package#"$root/"}" "$line"
  done < "$work/faults"
  [ ! -s "$work/faults" ]
}

check_packages() (
  local tree=$1 package packages
  failed=0
  packages=$(bash "$root/.github/scripts/release-push.sh" changelog-packages "$tree") || exit 1
  while IFS= read -r package; do
    if [ ! -f "$tree/$package/.changie.yaml" ]; then
      fail "$package has no .changie.yaml here, so its fragments go unread; in Bazel, add //$package:changelog to the data"
    elif ! check "$tree/$package" >&2; then
      fail "$package has a changelog fragment that its release cannot render"
    fi
  done <<< "$packages"
  exit "$failed"
)

failed=0
fail() {
  printf 'FAIL: %s\n' "$1" >&2
  failed=1
}

check_packages "$root" || exit 1

mkdir -p "$work/good/.changes/unreleased"
cp "$root/packages/daemon/.changie.yaml" "$work/good/"
printf 'kind: Added\nbody: good\n' > "$work/good/.changes/unreleased/good.yaml"
check "$work/good" > /dev/null || fail 'a good fragment is refused'

# refuses <what> <file> <expected text> <fragment>: check names the file and says the text.
refuses() {
  local what=$1 file=$2 want=$3 output fragment=$work/control/.changes/unreleased/$2
  rm -rf -- "$work/control"
  cp -R "$work/good" "$work/control"
  [ -d "${fragment%/*}" ] || mkdir -p "${fragment%/*}"
  printf '%s\n' "$4" > "$fragment"
  if output=$(check "$work/control"); then
    fail "$what is taken"
  elif [[ $output != *"$file"* || $output != *"$want"* || $output == *good.yaml* ]]; then
    fail "$what is refused with: $output"
  fi
}

refuses 'a body that YAML reads as a mapping' colon.yaml 'line 2: mapping values are not allowed' \
  $'kind: Added\nbody: Set `scoped_nats_intake: true` with a broker entry.'
refuses 'a time that is none' time.yaml 'cannot parse "yesterday"' $'kind: Added\nbody: text\ntime: yesterday'
refuses 'a kind that the package does not have' kind.yaml 'its kind is "Improved"' $'kind: Improved\nbody: text'
refuses 'a fragment with no kind' none.yaml 'its kind is ""' 'body: text'
refuses 'an empty body' empty.yaml 'it has no body' $'kind: Added\nbody: " "'
refuses 'a misspelled body' misspelled.yaml 'it has no body' $'kind: Added\nbdy: text'
refuses 'a file of another extension' note.md 'takes only .yaml files' 'text'
refuses 'a fragment in a directory' nested/deep.yaml 'takes only .yaml files' $'kind: Added\nbody: text'

rm -rf -- "$work/control"
cp -R "$work/good" "$work/control"
ln -s good.yaml "$work/control/.changes/unreleased/link.yaml"
if output=$(check "$work/control"); then
  fail 'a symbolic link to a good fragment is taken'
elif [[ $output != *link.yaml* || $output == *good.yaml* ]]; then
  fail "a symbolic link to a good fragment is refused with: $output"
fi

list_fixture=$work/package-list
mkdir -p "$list_fixture/.github/scripts" "$list_fixture/packages/first" "$list_fixture/packages/final"
cp "$root/.github/scripts/changelog-families.jq" "$root/.github/scripts/release-version-args.jq" "$list_fixture/.github/scripts/"
printf 'packages/first\npackages/final' > "$list_fixture/.github/changelog-packages"
inventory() {
  printf '%s\n' "$@" | jq -Rn '[inputs | {
    key: (split("/") | last),
    value: {npm: [], patch_paths: [], paths: [. + "/"], changelog: {prefix: ((split("/") | last) + "-v"), package: .}}
  }] | from_entries' > "$list_fixture/.github/release-version-args.json"
}
inventory packages/final packages/first
if ! output=$(bash "$root/.github/scripts/release-push.sh" changelog-packages "$list_fixture") ||
  [ "$output" != $'packages/first\npackages/final' ]; then
  fail "expected packages in list order, got: $output"
fi
cp "$work/good/.changie.yaml" "$list_fixture/packages/first/"
if output=$(check_packages "$list_fixture" 2>&1); then
  fail 'missing configuration for the final package is taken'
elif [[ $output != *'//packages/final:changelog'* ]]; then
  fail "missing configuration for the final package is refused with: $output"
fi
cp "$work/good/.changie.yaml" "$list_fixture/packages/final/"
check_packages "$list_fixture" || fail 'the final package with its configuration is refused'

registry=$list_fixture/.github/release-version-args.json
jq '.final.paths = []' "$registry" > "$registry.tmp"
mv "$registry.tmp" "$registry"
if output=$(check_packages "$list_fixture" 2>&1); then
  fail 'a listed package with unusable release arguments is taken'
elif [[ $output != *packages/final* || $output != *'.github/scripts/release-version-args.jq'* ]]; then
  fail "a listed package with unusable release arguments is refused with: $output"
fi

inventory packages/first
if output=$(check_packages "$list_fixture" 2>&1); then
  fail 'a listed package that no release plans is taken'
elif [[ $output != *packages/final* || $output != *'.github/release-version-args.json'* || $output == *packages/first* ]]; then
  fail "a listed package that no release plans is refused with: $output"
fi
inventory packages/final packages/first packages/extra
if output=$(check_packages "$list_fixture" 2>&1); then
  fail 'a planned package that the list leaves out is taken'
elif [[ $output != *packages/extra* || $output != *'.github/changelog-packages'* || $output == *packages/f* ]]; then
  fail "a planned package that the list leaves out is refused with: $output"
fi

exit "$failed"
