#!/usr/bin/env bash
set -euo pipefail

me=pack-skills

refuse() {
  echo "$me: $*" >&2
  exit 1
}

link_back() {
  local name
  for name in "$@"; do
    rm -rf "skills/$name"
    ln -s "../../../skills/$name" "skills/$name"
  done
}

staged_copy() {
  [ -d "$repo_skills/$1" ] || refuse "skills/$1 names no directory under $repo_skills"
  diff -r -q "$repo_skills/$1" "skills/$1" > /dev/null 2>&1
}

restore=false
if [ "${1:-}" = --restore ]; then
  restore=true
  shift
fi
[ $# -eq 0 ] || refuse "usage: $me [--restore], from the package root, as its prepack and postpack"

[ -f package.json ] && [ -d skills ] || refuse \
  "no package.json or no skills/ in $PWD; run from the package root, as npm and bun run prepack"
repo_skills=$(cd ../../skills && pwd -P)

shopt -s nullglob
entries=(skills/*)
[ ${#entries[@]} -gt 0 ] || refuse "skills/ is empty; the links in it are what this package ships"
names=("${entries[@]#skills/}")

if $restore; then
  own=()
  for name in "${names[@]}"; do
    [ -L "skills/$name" ] || staged_copy "$name" || own+=("$name")
  done
  if [ ${#own[@]} -gt 0 ]; then
    for name in "${own[@]}"; do
      echo "$me: skills/$name is neither a link nor a staged copy of $repo_skills/$name, so it holds work of its own: move it out of skills/ and then run 'ln -s ../../../skills/$name skills/$name', which writes its tracked link back" >&2
    done
    refuse \
      "--restore writes the tracked link over every entry of skills/, so it would delete the work named above and has written none of them: a name moved out of skills/ is out of the list this script reads, which is why each one above names the link to write by hand; then bash scripts/pack-skills.sh --restore puts back the entries that are left"
  fi
  link_back "${names[@]}"
  exit 0
fi

staged=()
own=()
for name in "${names[@]}"; do
  if [ ! -L "skills/$name" ]; then
    if staged_copy "$name"; then
      staged+=("$name")
    else
      own+=("$name")
    fi
    continue
  fi
  target=$(readlink "skills/$name")
  [ "$target" = "../../../skills/$name" ] || refuse \
    "skills/$name points at $target, not ../../../skills/$name: this package ships the repository's skills"
  [ -d "$repo_skills/$name" ] || refuse "skills/$name names no directory under $repo_skills"
done
if [ ${#own[@]} -gt 0 ]; then
  for name in "${own[@]}"; do
    echo "$me: skills/$name is neither a link nor a staged copy of $repo_skills/$name: it must be the link ../../../skills/$name, which is how this package names the skills it ships" >&2
  done
  exit 1
fi
if [ ${#staged[@]} -gt 0 ]; then
  for name in "${staged[@]}"; do
    echo "$me: skills/$name is a staged copy of $repo_skills/$name rather than a link: an earlier pack staged it and its postpack never put the link back" >&2
  done
  refuse "bash scripts/pack-skills.sh --restore puts those links back"
fi

command -v jq > /dev/null 2>&1 || refuse "jq is required to set the shipped files' modes"
files_list=$(jq -r '.files | if type == "array" then .[] else empty end' package.json) ||
  refuse "package.json could not be read for its files list"
[ -n "$files_list" ] || refuse "package.json has no files list, or an empty one, to set the shipped files' modes from"
shopt -s nullglob nocaseglob
shipped=(package.json README* LICENSE* LICENCE*)
shopt -u nocaseglob
while IFS= read -r entry; do
  case $entry in
    */\*\*) root=${entry%/\*\*} ;;
    *[*?[]*) refuse "files entry \"$entry\" is a pattern whose paths this prepack cannot set the modes of; list a path, or a directory as <dir>/**" ;;
    *) root=$entry ;;
  esac
  if [ -e "$root" ]; then
    shipped+=("$root")
  fi
done <<< "$files_list"

swapped=()
trap '[ ${#swapped[@]} -eq 0 ] || link_back "${swapped[@]}"' EXIT
for name in "${names[@]}"; do
  rm "skills/$name"
  swapped+=("$name")
  cp -R "$repo_skills/$name" "skills/$name"
done
chmod -R go-w,a+rX -- "${shipped[@]}"
trap - EXIT
