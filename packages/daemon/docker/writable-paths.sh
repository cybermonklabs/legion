#!/bin/bash
# Fails when uid 1000, the image's runtime user, can write a path of the image outside its home and
# the temporary directories. Every command in a pod runs as that user, and a later command runs
# what an earlier one left: a rewritten /usr/bin/tar runs in each later command that calls tar.
# A path fails when uid 1000 owns it, when gid 1000 owns it and it has group write, or when it has
# other write. A symbolic link fails when it resolves to a path inside an allowed tree but not to
# the tree itself, since its referent is then uid 1000's to write; a link that names an allowed tree
# itself, such as /var/lock, and a link to a path outside them are judged by that path alone. A
# name that holds a backslash fails too: in the cluster's pods such a name has appeared as nested
# directories of mode 0777, so a file that is root's in the image became a directory that uid 1000
# can write. The allowed trees are /home/legion, /tmp, /var/tmp, /run/lock and /dev/shm, each
# absolute path given as an argument, and every mount point; each is compared as a literal path.
# --alias SYMLINK exempts that one link, by its literal path, from the link rule. --alias-into TREE
# exempts each link that resolves inside TREE, for an image that puts system paths into a tree the
# runtime user writes on purpose.
# worker.Dockerfile runs it as root, with bash, in its last root step, with this file bound in read-only.
#
# Run it as root, so that no directory hides a path. Before it walks the image it plants an entry of
# each kind it fails on, and entries it must not name, and checks the walk's answer for each, so a
# clean result cannot come from a blind walk; then it removes them, walks the image, and names each
# path it fails on.
# Exit: 0 none, 1 paths found, 2 usage, 3 the control failed or the walk read nothing.
set -u
export LC_ALL=C
uid=1000
gid=1000

usage() {
  echo "writable paths: $1" >&2
  echo "usage: writable-paths.sh [--alias SYMLINK]... [--alias-into TREE]... [ALLOWED-TREE]..." >&2
  exit 2
}
# canonical PATH: sets REPLY to PATH without '.', '..', repeated or trailing slashes, and fails for a
# path that is not absolute or that is / itself. Links are not followed.
canonical() {
  [[ $1 == /* ]] || return 1
  REPLY=$(realpath -ms -- "$1") || return 1
  [[ $REPLY != / ]]
}
# glob_literal PATH: sets REPLY to PATH with find's pattern characters escaped, for -path.
glob_literal() {
  local s=$1
  s=${s//\\/\\\\}
  s=${s//\*/\\*}
  s=${s//\?/\\?}
  s=${s//\[/\\[}
  REPLY=$s
}
# decode_mountpoint FIELD: sets REPLY to a mount point as /proc/self/mountinfo escapes it (\040 for
# a space, \011 a tab, \012 a newline, \134 a backslash), decoded.
decode_mountpoint() {
  printf -v REPLY '%b' "${1//\\/\\0}"
}

if [[ $(id -u) != 0 ]]; then
  echo "writable paths: run as root, not as uid $(id -u)" >&2
  exit 2
fi
allowed=(/home/legion /tmp /var/tmp /run/lock /dev/shm)
aliases=()
alias_trees=()
while (($#)); do
  case $1 in
    --alias)
      (($# >= 2)) || usage "--alias needs a path"
      canonical "$2" || usage "$2 is not an absolute path below /"
      aliases+=("$REPLY")
      shift 2
      ;;
    --alias-into)
      (($# >= 2)) || usage "--alias-into needs a path"
      canonical "$2" || usage "$2 is not an absolute path below /"
      alias_trees+=("$REPLY")
      shift 2
      ;;
    *)
      canonical "$1" || usage "$1 is not an absolute path below /"
      allowed+=("$REPLY")
      shift
      ;;
  esac
done
mounts=()
while read -r _ _ _ _ field _; do
  decode_mountpoint "$field"
  [[ $REPLY == / ]] || mounts+=("$REPLY")
done < /proc/self/mountinfo

scratch="$(mktemp -d)"
planted=()
remove_controls() {
  local path
  for path in "${planted[@]}"; do rm -rf -- "$path"; done
  planted=()
}
trap 'remove_controls; rm -rf -- "$scratch"' EXIT

# link_hole LINK TARGET: whether LINK, not exempted, resolves inside an allowed tree of walk_allowed
# but not to the tree itself.
link_hole() {
  local root alias
  for alias in "${aliases[@]}"; do [[ $1 == "$alias" ]] && return 1; done
  for root in "${alias_trees[@]}"; do [[ $2 == "$root" || $2 == "$root"/* ]] && return 1; done
  for root in "${walk_allowed[@]}"; do
    [[ $2 == "$root" ]] && return 1
  done
  for root in "${walk_allowed[@]}"; do
    [[ $2 == "$root"/* ]] && return 0
  done
  return 1
}

# walk OUT: writes to OUT a record, ended by a NUL, for each path outside the trees of walk_allowed
# and the mount points that the rules above fail on, and sets read to the number of entries the walk
# read. find makes each test of an entry itself, so no name is parsed.
walk() {
  local out=$1 path args=() link target
  for path in "${walk_allowed[@]}" "${mounts[@]}"; do
    glob_literal "$path"
    args+=(-path "$REPLY" -o)
  done
  : > "$scratch/links"
  if ! find / -xdev \( "${args[@]}" -false \) -prune -o -fprintf "$scratch/entries" '\n' \( \
    -type l -fprint0 "$scratch/links" -name '*\\*' -printf '%p (a backslash in its name)\0' -o \
    ! -type l \( -user "$uid" -o -group "$gid" -perm -g=w -o -perm -o=w \) -printf '%p (owner %U:%G, mode %m)\0' -o \
    -name '*\\*' -printf '%p (a backslash in its name)\0' \) > "$out" 2> "$scratch/errors"; then
    echo "writable paths: find could not read the whole image:" >&2
    cat "$scratch/errors" >&2
    exit 3
  fi
  read="$(wc -l < "$scratch/entries")"
  if [[ $read -eq 0 ]]; then
    echo "writable paths: the walk read no entry, so it says nothing about the image" >&2
    exit 3
  fi
  : > "$scratch/targets"
  xargs -0 -r realpath -mz -- < "$scratch/links" > "$scratch/targets"
  if [[ $(tr -dc '\0' < "$scratch/links" | wc -c) != "$(tr -dc '\0' < "$scratch/targets" | wc -c)" ]]; then
    echo "writable paths: realpath did not resolve every symbolic link, so the link rule saw too little" >&2
    exit 3
  fi
  while IFS= read -r -d '' link <&3 && IFS= read -r -d '' target <&4; do
    if link_hole "$link" "$target"; then
      printf '%s (a symbolic link to %s, inside a tree uid 1000 can write)\0' "$link" "$target" >> "$out"
    fi
  done 3< "$scratch/links" 4< "$scratch/targets"
}

# named PATH FILE: prints the record of FILE that names PATH, and fails when there is none.
named() {
  tr '\0' '\n' < "$2" |
    NAMED="$1 (" awk 'index($0, ENVIRON["NAMED"]) == 1 { found = 1; print } END { exit !found }'
}

fixture='/opt/a\040b\134c\011d'
decode_mountpoint "$fixture"
if [[ $REPLY != $'/opt/a b\\c\td' ]]; then
  printf 'writable paths: control: the mountinfo decoder gives %s for %s\n' "${REPLY@Q}" "$fixture" >&2
  exit 3
fi
printf 'writable paths: control: the mountinfo decoder reads %s as %s\n' "$fixture" "${REPLY@Q}"

control_named=(
  /usr/local/bin/writable-paths-control-owner
  /opt/writable-paths-control-other
  /var/lib/writable-paths-control-dir
  /etc/writable-paths-control-group
  '/opt/writable-paths-control-back\x2dslash and space'
  '/usr/local/bin/writable-paths-control-root\x2dbackslash'
  /usr/local/bin/writable-paths-control-alias
  /opt/writable-paths-control-excla/file
)
control_quiet=(
  /usr/local/bin/writable-paths-control-root
  /tmp/writable-paths-control-allowed
  /usr/local/bin/writable-paths-control-link
  /usr/local/bin/writable-paths-control-alias-root
  '/opt/writable-paths-control-excl[ab]/file'
  '/opt/writable-paths-control-excl space/file'
)
control_trees=(
  /opt/writable-paths-control-excla
  '/opt/writable-paths-control-excl[ab]'
  '/opt/writable-paths-control-excl space'
  /tmp/writable-paths-control-alias-target
)
for path in "${control_named[@]}" "${control_quiet[@]}" "${control_trees[@]}"; do
  if [[ -e $path || -L $path ]]; then
    echo "writable paths: $path exists already, and the control plants its own entry there" >&2
    exit 2
  fi
done
planted=("${control_named[@]}" "${control_quiet[@]}" "${control_trees[@]}")
install -o "$uid" -g 0 -m 0755 /dev/null /usr/local/bin/writable-paths-control-owner
install -o 0 -g 0 -m 0666 /dev/null /opt/writable-paths-control-other
install -d -o 0 -g 0 -m 0777 /var/lib/writable-paths-control-dir
install -o 0 -g "$gid" -m 0664 /dev/null /etc/writable-paths-control-group
install -o 0 -g 0 -m 0666 /dev/null '/opt/writable-paths-control-back\x2dslash and space'
install -o 0 -g 0 -m 0644 /dev/null '/usr/local/bin/writable-paths-control-root\x2dbackslash'
install -o "$uid" -g "$gid" -m 0755 /dev/null /tmp/writable-paths-control-alias-target
ln -s /tmp/writable-paths-control-alias-target /usr/local/bin/writable-paths-control-alias
ln -s /tmp /usr/local/bin/writable-paths-control-alias-root
install -o 0 -g 0 -m 0755 /dev/null /usr/local/bin/writable-paths-control-root
install -o 0 -g 0 -m 0666 /dev/null /tmp/writable-paths-control-allowed
ln -s /usr/bin/tar /usr/local/bin/writable-paths-control-link
chown -h "$uid:$gid" /usr/local/bin/writable-paths-control-link
for path in "${control_trees[@]:0:3}"; do
  install -d -o 0 -g 0 -m 0755 "$path"
  install -o 0 -g 0 -m 0666 /dev/null "$path/file"
done
walk_allowed=("${allowed[@]}" '/opt/writable-paths-control-excl[ab]' '/opt/writable-paths-control-excl space')
walk "$scratch/control"
blind=0
for path in "${control_named[@]}"; do
  if line="$(named "$path" "$scratch/control")"; then
    echo "writable paths: control: the walk names the planted $line"
  else
    echo "writable paths: control: the walk does not name the planted $path" >&2
    blind=1
  fi
done
for path in "${control_quiet[@]}"; do
  if line="$(named "$path" "$scratch/control")"; then
    echo "writable paths: control: the walk names $line, which it must leave out" >&2
    blind=1
  else
    echo "writable paths: control: the walk leaves out the planted $path, as it must"
  fi
done
if [[ $blind -ne 0 ]]; then
  exit 3
fi
remove_controls

walk_allowed=("${allowed[@]}")
walk "$scratch/found"
if [[ -s $scratch/found ]]; then
  tr '\0' '\n' < "$scratch/found" | sed 's/^/writable paths: fails on /' >&2
  echo "writable paths: FAIL: $(tr -dc '\0' < "$scratch/found" | wc -c) paths outside ${allowed[*]}, of $read entries read" >&2
  exit 1
fi
echo "writable paths: PASS: none of $read entries outside ${allowed[*]} is writable by uid $uid or gid $gid, links into those trees, or holds a backslash"
