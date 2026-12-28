#!/usr/bin/env bash
# Every changelog fragment is one that the release can render: release-plan.sh first reads them on
# main, where one bad fragment stops the release of its package.
set -euo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

# check <package directory>: prints each fault of its fragments, and fails if there is one.
check() {
  local package=$1 output status=0 kind
  [ -d "$package/.changes/unreleased" ] || return 0
  rm -rf -- "$work/package"
  mkdir -p "$work/package/.changes"
  cp -RL "$package/.changes/unreleased" "$work/package/.changes/unreleased"
  # changie renders a fragment with no body as an empty line, so its own template reports that one.
  {
    grep -v '^changeFormat:' "$package/.changie.yaml"
    printf '%s\n' "changeFormat: '{{ if not (trim .Body) }}FAULT {{ .Filename }}: it has no body{{ end }}'"
  } > "$work/package/.changie.yaml"
  (
    cd "$work/package"
    find .changes/unreleased -type f \( -path '.changes/unreleased/*/*' -o ! -name '*.yaml' \) |
      sed 's/$/: the release takes only .yaml files directly in .changes\/unreleased/'
    output=$(changie batch v1.0.0 --dry-run 2>&1) || status=$?
    if [ "$status" -eq 0 ]; then
      sed -n 's/^FAULT //p' <<< "$output"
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
  sed "s|^|${package#"$root/"}: |" "$work/faults"
  [ ! -s "$work/faults" ]
}

failed=0
fail() {
  printf 'FAIL: %s\n' "$1" >&2
  failed=1
}

# refuses <what> <file> <expected text> <fragment>: check names the file and says the text.
refuses() {
  local what=$1 file=$2 want=$3 output
  rm -rf -- "$work/control"
  mkdir -p "$work/control/.changes/unreleased"
  cp "$root/packages/daemon/.changie.yaml" "$work/control/"
  printf 'kind: Added\nbody: good\n' > "$work/control/.changes/unreleased/good.yaml"
  check "$work/control" > /dev/null || fail "a good fragment beside $what is refused"
  mkdir -p "$(dirname -- "$work/control/.changes/unreleased/$file")"
  printf '%s\n' "$4" > "$work/control/.changes/unreleased/$file"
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

packages=0
while IFS= read -r package; do
  packages=$((packages + 1))
  check "$root/$package" >&2 || fail "$package has a changelog fragment that its release cannot render"
done < "$root/.github/changelog-packages"
[ "$packages" -gt 0 ] || fail '.github/changelog-packages names no package'

exit "$failed"
