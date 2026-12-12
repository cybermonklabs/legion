package sandbox

// claudePluginSelector runs in the worker after install and setup. Its positional
// words are root, current marker, legacy marker, current argc, current argv, legacy
// argv. Only an absent current marker permits legacy selection; a damaged path or
// unreadable marker fails before the bridge. No manifest content is interpreted.
//
// The directory walk distinguishes absence from an inaccessible path, including
// dangling or looping symlinks. Regular-file checks precede opens so FIFOs cannot
// block the launch. All selection uses shell builtins, leaves stdout to the bridge,
// and ends in exec so the shim's child is the bridge, not a persistent shell.
const claudePluginSelector = `set -eu
root=$1
current=$2
legacy=$3
n=$4
shift 4

fail() {
  printf '%s\n' "legion claude-plugins: $1" >&2
  exit 1
}

if [ ! -d "$root" ]; then
  if [ -L "$root" ] && [ ! -e "$root" ]; then
    fail "$root is a dangling or looping symlink"
  fi
  fail "$root is missing or not a directory"
fi
[ -x "$root" ] || fail "$root is not searchable"

marker() {
  dir=$root
  remaining=${1#"$root"/}
  while [ "$remaining" != "${remaining#*/}" ]; do
    dir=$dir/${remaining%%/*}
    remaining=${remaining#*/}
    if [ -L "$dir" ] && [ ! -e "$dir" ]; then
      fail "$dir is a dangling or looping symlink"
    fi
    if [ ! -e "$dir" ]; then
      return 1
    fi
    [ -d "$dir" ] || fail "$dir is not a directory"
    [ -x "$dir" ] || fail "$dir is not searchable"
  done
  if [ ! -e "$1" ] && [ ! -L "$1" ]; then
    return 1
  fi
  [ -f "$1" ] || fail "$1 is not a regular file"
  if ! (: <"$1"); then
    fail "$1 cannot be opened for reading"
  fi
}

if marker "$current"; then
  i=0
  for word do
    if [ "$i" -eq 0 ]; then set --; fi
    [ "$i" -lt "$n" ] || break
    set -- "$@" "$word"
    i=$((i + 1))
  done
elif marker "$legacy"; then
  shift "$n"
else
  fail "$current and $legacy are absent"
fi
exec "$@"
`
