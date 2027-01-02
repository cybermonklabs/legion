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

unstage() {
  local name
  for name in "$@"; do
    rm -rf "skills/$name"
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

listed=$(bun ../../scripts/plugin-skills.ts claude-envoy) ||
  refuse "could not read which skills name claude-envoy in their front matter (scripts/plugin-skills.ts)"
fronted=()
[ -z "$listed" ] || mapfile -t fronted <<< "$listed"
fronted_name() {
  local name
  for name in "${fronted[@]}"; do
    [ "$name" = "$1" ] && return 0
  done
  return 1
}

shopt -s nullglob
entries=(skills/*)
[ ${#entries[@]} -gt 0 ] || refuse "skills/ is empty; the links in it are what this package ships"
names=("${entries[@]#skills/}")

if $restore; then
  own=()
  linked=()
  copies=()
  for name in "${names[@]}"; do
    if [ ! -L "skills/$name" ] && ! staged_copy "$name"; then
      own+=("$name")
    elif [ ! -L "skills/$name" ] && fronted_name "$name"; then
      copies+=("$name")
    else
      linked+=("$name")
    fi
  done
  if [ ${#own[@]} -gt 0 ]; then
    for name in "${own[@]}"; do
      if fronted_name "$name"; then
        echo "$me: skills/$name is not a staged copy of $repo_skills/$name, so it holds work of its own: move it out of skills/; its front matter ships it, so it needs no link" >&2
      else
        echo "$me: skills/$name is neither a link nor a staged copy of $repo_skills/$name, so it holds work of its own: move it out of skills/ and then run 'ln -s ../../../skills/$name skills/$name', which writes its tracked link back" >&2
      fi
    done
    refuse \
      "--restore writes the tracked link over each linked entry of skills/ and removes each copy of a skill whose front matter names claude-envoy, so it would delete the work named above and has changed none of them: a name moved out of skills/ is out of the list this script reads, which is why each one above says what to do by hand; then bash scripts/pack-skills.sh --restore puts back the entries that are left"
  fi
  [ ${#linked[@]} -eq 0 ] || link_back "${linked[@]}"
  [ ${#copies[@]} -eq 0 ] || unstage "${copies[@]}"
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
  ! fronted_name "$name" || refuse \
    "skills/$name is a link, and the front matter of $repo_skills/$name/SKILL.md names claude-envoy too: delete the link, since the front matter ships it"
done
if [ ${#own[@]} -gt 0 ]; then
  for name in "${own[@]}"; do
    if fronted_name "$name"; then
      echo "$me: skills/$name is not a staged copy of $repo_skills/$name: its front matter ships it, so skills/ holds no entry for it" >&2
    else
      echo "$me: skills/$name is neither a link nor a staged copy of $repo_skills/$name: it must be the link ../../../skills/$name, which is how this package names the skills it ships" >&2
    fi
  done
  exit 1
fi
if [ ${#staged[@]} -gt 0 ]; then
  for name in "${staged[@]}"; do
    if fronted_name "$name"; then
      echo "$me: skills/$name is a staged copy of $repo_skills/$name: an earlier pack staged it and its postpack never removed it" >&2
    else
      echo "$me: skills/$name is a staged copy of $repo_skills/$name rather than a link: an earlier pack staged it and its postpack never put the link back" >&2
    fi
  done
  refuse "bash scripts/pack-skills.sh --restore puts those links back and removes those copies"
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
copied=()
trap '[ ${#swapped[@]} -eq 0 ] || link_back "${swapped[@]}"; [ ${#copied[@]} -eq 0 ] || unstage "${copied[@]}"' EXIT
for name in "${names[@]}"; do
  rm "skills/$name"
  swapped+=("$name")
  cp -R "$repo_skills/$name" "skills/$name"
done
for name in "${fronted[@]}"; do
  copied+=("$name")
  cp -R "$repo_skills/$name" "skills/$name"
done
chmod -R go-w,a+rX -- "${shipped[@]}"
trap - EXIT
