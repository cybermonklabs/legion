#!/usr/bin/env bash
set -euo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

check() {
  local package=$1 output status=0 kind i entries real
  if [ ! -f "$package/.changie.yaml" ]; then
    echo "${package#"$root/"}: this test was given no .changie.yaml of it: add its :changelog to changelog_fragments_test in BUILD.bazel"
    return 1
  fi
  [ -d "$package/.changes/unreleased" ] || return 0
  find "$package/.changes/unreleased/" -mindepth 1 ! -type d -print0 > "$work/entries" || return
  mapfile -d '' -t entries < "$work/entries"
  mapfile -d '' -t real < <(xargs -0 -r realpath -mz -- < "$work/entries")
  for i in "${!entries[@]}"; do
    [[ ${real[i]} == *"/${package##*/}/${entries[i]#"$package/"}" ]] && continue
    echo "${entries[i]#"$root/"}: it is a symbolic link, and the release reads the link's own text"
    status=1
  done
  [ "$status" -eq 0 ] || return 1
  rm -rf -- "$work/package" && mkdir -p "$work/package/.changes" &&
    cp -RL "$package/.changes/unreleased" "$work/package/.changes/unreleased" || return
  {
    grep -v '^changeFormat:' "$package/.changie.yaml"
    printf '%s\n' "changeFormat: '{{ if not (trim .Body) }}FAULT {{ .Filename }}: it has no body{{ end }}'"
  } > "$work/package/.changie.yaml"
  (
    cd "$work/package" || exit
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
          /^kind:/ { found = $0; sub(/^kind:[ \t]*/, "", found); sub(/[ \t]+#.*$/, "", found); gsub(/["\047]/, "", found) }
          END { tell() }' .changes/unreleased/*.yaml
      fi
    fi
  ) > "$work/faults" || return
  sed "s|^|${package#"$root/"}: |" "$work/faults"
  [ ! -s "$work/faults" ]
}

failed=0
fail() {
  printf 'FAIL: %s\n' "$1" >&2
  failed=1
}

refuses() {
  local what=$1 file=$2 want=$3 output
  rm -rf -- "$work/control"
  mkdir -p "$work/control/.changes/unreleased"
  cp "$root/packages/daemon/.changie.yaml" "$work/control/"
  printf 'kind: Added\nbody: good\n' > "$work/control/.changes/unreleased/good.yaml"
  check "$work/control" > /dev/null || fail "a good fragment beside $what is refused"
  mkdir -p "$(dirname -- "$work/control/.changes/unreleased/$file")"
  case $4 in
    '-> '*) ln -s -- "${4#-> }" "$work/control/.changes/unreleased/$file" ;;
    *) printf '%s\n' "$4" > "$work/control/.changes/unreleased/$file" ;;
  esac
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
refuses 'a kind that the package does not have, before a comment' comment.yaml 'its kind is "Improved"' \
  $'kind: Improved # note\nbody: text'
refuses 'a fragment with no kind' none.yaml 'its kind is ""' 'body: text'
refuses 'an empty body' empty.yaml 'it has no body' $'kind: Added\nbody: " "'
refuses 'a misspelled body' misspelled.yaml 'it has no body' $'kind: Added\nbdy: text'
refuses 'a file of another extension' note.md 'takes only .yaml files' 'text'
refuses 'a fragment in a directory' nested/deep.yaml 'takes only .yaml files' $'kind: Added\nbody: text'
refuses 'a link to a good fragment' link.yaml 'it is a symbolic link' '-> good.yaml'
refuses 'a link to nothing' lost.yaml 'it is a symbolic link' '-> gone.yaml'
if output=$(check "$work/absent"); then
  fail 'a package whose files this test was not given is taken'
elif [[ $output != *"$work/absent: this test was given no .changie.yaml"* ]]; then
  fail "a package whose files this test was not given is refused with: $output"
fi

packages=0
while IFS= read -r package; do
  packages=$((packages + 1))
  check "$root/$package" >&2 || fail "$package has a changelog fragment that its release cannot render"
done < "$root/.github/changelog-packages"
[ "$packages" -gt 0 ] || fail '.github/changelog-packages names no package'

exit "$failed"
