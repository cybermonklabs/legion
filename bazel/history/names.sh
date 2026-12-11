#!/usr/bin/env bash
# Resolve the checkout's names once, before Bazel reads the history repositories.
# Output is four NAME=value lines, for GITHUB_OUTPUT or env $(bazel/history/names.sh) bazel test.
set -euo pipefail

head_only=false
case ${1:-} in
  '') ;;
  --head-only) head_only=true; shift ;;
  *) echo 'usage: names.sh [--head-only]' >&2; exit 2 ;;
esac
[ "$#" -eq 0 ] || { echo 'usage: names.sh [--head-only]' >&2; exit 2; }

# A pod's GIT_DIR, configuration and index must not select another checkout.
for name in "${!GIT_@}"; do unset "$name"; done
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_ATTR_NOSYSTEM=1
export GIT_NO_REPLACE_OBJECTS=1 LC_ALL=C

within() { [[ $1 == "$2" || $1 == "$2/"* ]]; }
git_root='' git_dir='' jj_root=''
if git_info=$(git -c core.attributesFile=/dev/null rev-parse --show-toplevel --absolute-git-dir 2>/dev/null); then
  mapfile -t git_paths <<< "$git_info"
  [ "${#git_paths[@]}" -eq 2 ] || { echo 'names.sh: git did not name one checkout and one store' >&2; exit 1; }
  git_root=$(realpath "${git_paths[0]}")
  git_dir=${git_paths[1]}
fi
if jj_root=$(jj --color=never --no-pager root 2>/dev/null); then
  jj_root=$(realpath "$jj_root")
else
  jj_root=
fi
# Match gitx.Open: an inner git checkout wins over an enclosing jj workspace.
if [ -n "$jj_root" ] && { [ -z "$git_root" ] || within "$jj_root" "$git_root"; }; then
  head=$(jj -R "$jj_root" --color=never --no-pager log --no-graph -r @- -T 'commit_id ++ "\n"')
  if [ -z "$git_root" ] || ! within "$git_root" "$jj_root"; then
    git_dir=$(jj -R "$jj_root" --color=never --no-pager git root)
  fi
else
  [ -n "$git_dir" ] || { echo 'names.sh: this directory is in no git checkout or jj workspace' >&2; exit 1; }
  head=$(git --git-dir="$git_dir" rev-parse --verify 'HEAD^{commit}')
fi
[[ $head =~ ^[0-9a-f]{40}$ ]] || { echo 'names.sh: the checkout head must name exactly one 40-hex commit' >&2; exit 1; }
git_dir=$(realpath "$git_dir")
# Shell word splitting in env $(...) cannot represent a store path with whitespace.
[[ $git_dir != *[$' \t\r\n']* ]] || { echo 'names.sh: the git store path must contain no whitespace' >&2; exit 1; }
base=
if ! "$head_only"; then
  status=0
  git --git-dir="$git_dir" show-ref --verify --quiet refs/remotes/origin/main || status=$?
  case $status in
    0) base=$(git --git-dir="$git_dir" rev-parse --verify 'refs/remotes/origin/main^{commit}') ;;
    1) ;;
    *) echo 'names.sh: reading refs/remotes/origin/main failed' >&2; exit "$status" ;;
  esac
fi
shallow_file=$(git --git-dir="$git_dir" rev-parse --path-format=absolute --git-path shallow)
shallow=none
if [ -f "$shallow_file" ]; then
  shallow=$(sha256sum < "$shallow_file")
  shallow=${shallow%% *}
fi
printf 'LEGION_HISTORY_HEAD=%s\nLEGION_HISTORY_BASE=%s\nLEGION_HISTORY_GIT_DIR=%s\nLEGION_HISTORY_SHALLOW=%s\n' \
  "$head" "$base" "$git_dir" "$shallow"
