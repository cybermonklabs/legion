#!/bin/sh
# Fails when uid 1000, the image's runtime user, can write a path of the image outside its home and
# the temporary directories. Every command in a pod runs as that user, and a later command runs
# what an earlier one left: a rewritten /usr/bin/tar runs in each later command that calls tar.
# A path is writable when uid 1000 owns it, when gid 1000 owns it and it has group write, or when it
# has other write. A symbolic link is not a path of its own here, since no user but root can change
# one in a directory that root owns. A name that holds a backslash fails too: the cluster's nodes
# unpack such a name from an image layer as nested directories of mode 0777, so a file that is
# root's in the image is a directory that uid 1000 can write in the pod. The allowed trees are
# /home/legion, /tmp, /var/tmp, /run/lock and /dev/shm, and each absolute path given as an
# argument. Mount points are not the image's, and the walk does not enter them.
# worker.Dockerfile runs it as root in its last root step, with this file bound in read-only.
#
# Run it as root, so that no directory hides a path. It first plants a writable entry of each kind
# in system directories, a root-owned file with a backslash in its name, and three entries it must
# not name: a root-owned file, a writable file in an allowed tree, and a symbolic link that uid 1000
# owns. It checks the walk's answer for each, so a clean result cannot come from a blind walk. It
# removes them, walks the image again, and names each path it fails on.
# Exit: 0 none, 1 paths found, 2 usage, 3 the control failed or the walk read nothing.
set -u
LC_ALL=C
export LC_ALL
uid=1000
gid=1000

if [ "$(id -u)" != 0 ]; then
  echo "writable paths: run as root, not as uid $(id -u)" >&2
  exit 2
fi
allowed="/home/legion /tmp /var/tmp /run/lock /dev/shm"
for path in "$@"; do
  case "$path" in
    /*[!/]*) ;;
    *) echo "writable paths: $path is not an absolute path below /" >&2; exit 2 ;;
  esac
  allowed="$allowed $path"
done

control_named='/usr/local/bin/writable-paths-control-owner
/opt/writable-paths-control-other
/var/lib/writable-paths-control-dir
/etc/writable-paths-control-group
/opt/writable-paths-control-back\x2dslash and space
/usr/local/bin/writable-paths-control-root\x2dbackslash'
control_quiet='/usr/local/bin/writable-paths-control-root
/tmp/writable-paths-control-allowed
/usr/local/bin/writable-paths-control-link'
while IFS= read -r path; do
  if [ -e "$path" ] || [ -L "$path" ]; then
    echo "writable paths: $path exists already, and the control plants its own entry there" >&2
    exit 2
  fi
done <<EOF
$control_named
$control_quiet
EOF
remove_controls() {
  while IFS= read -r path; do
    rm -rf "$path"
  done <<EOF
$control_named
$control_quiet
EOF
}
scratch="$(mktemp -d)"
trap 'remove_controls; rm -rf "$scratch"' EXIT

# walk OUT: writes to OUT each path outside the allowed trees and the mounts that uid 1000 can write,
# as "path (owner U:G, mode M)", or whose name holds a backslash, as "path (a backslash ...)", each
# ended by a NUL, and sets read to the number of entries the walk read. find makes each test itself,
# so no name is parsed: a name may hold a backslash, a space or a newline.
walk() {
  out="$1"
  set --
  for path in $allowed $(awk '$5 != "/" { print $5 }' /proc/self/mountinfo); do
    set -- "$@" -path "$path" -o
  done
  if ! find / -xdev \( "$@" -false \) -prune -o -fprintf "$scratch/entries" '\n' \
    \( ! -type l \( -user "$uid" -o -group "$gid" -perm -g=w -o -perm -o=w \) \
    -printf '%p (owner %U:%G, mode %m)\0' \) -o \
    \( -name '*\\*' -printf '%p (a backslash in its name, which the nodes unpack as directories of mode 0777)\0' \) \
    > "$out" 2> "$scratch/errors"; then
    echo "writable paths: find could not read the whole image:" >&2
    cat "$scratch/errors" >&2
    exit 3
  fi
  read="$(wc -l < "$scratch/entries")"
  if [ "$read" -eq 0 ]; then
    echo "writable paths: the walk read no entry, so it says nothing about the image" >&2
    exit 3
  fi
}

# named PATH FILE: prints the record of FILE that names PATH, and fails when there is none.
named() {
  tr '\0' '\n' < "$2" |
    NAMED="$1 (" awk 'index($0, ENVIRON["NAMED"]) == 1 { found = 1; print } END { exit !found }'
}

install -o "$uid" -g 0 -m 0755 /dev/null /usr/local/bin/writable-paths-control-owner
install -o 0 -g 0 -m 0666 /dev/null /opt/writable-paths-control-other
install -d -o 0 -g 0 -m 0777 /var/lib/writable-paths-control-dir
install -o 0 -g "$gid" -m 0664 /dev/null /etc/writable-paths-control-group
install -o 0 -g 0 -m 0666 /dev/null '/opt/writable-paths-control-back\x2dslash and space'
install -o 0 -g 0 -m 0644 /dev/null '/usr/local/bin/writable-paths-control-root\x2dbackslash'
install -o 0 -g 0 -m 0755 /dev/null /usr/local/bin/writable-paths-control-root
install -o 0 -g 0 -m 0666 /dev/null /tmp/writable-paths-control-allowed
ln -s /usr/bin/tar /usr/local/bin/writable-paths-control-link
chown -h "$uid:$gid" /usr/local/bin/writable-paths-control-link
walk "$scratch/control"
blind=0
while IFS= read -r path; do
  if line="$(named "$path" "$scratch/control")"; then
    echo "writable paths: control: the walk names the planted $line"
  else
    echo "writable paths: control: the walk does not name the planted $path" >&2
    blind=1
  fi
done <<EOF
$control_named
EOF
while IFS= read -r path; do
  if line="$(named "$path" "$scratch/control")"; then
    echo "writable paths: control: the walk names $line, which it must leave out" >&2
    blind=1
  else
    echo "writable paths: control: the walk leaves out the planted $path, as it must"
  fi
done <<EOF
$control_quiet
EOF
if [ "$blind" -ne 0 ]; then
  exit 3
fi
remove_controls

walk "$scratch/found"
if [ -s "$scratch/found" ]; then
  tr '\0' '\n' < "$scratch/found" | sed 's/^/writable paths: fails on /' >&2
  echo "writable paths: FAIL: $(tr -dc '\0' < "$scratch/found" | wc -c) paths outside $allowed, of $read entries read" >&2
  exit 1
fi
echo "writable paths: PASS: none of $read entries outside $allowed is writable by uid $uid or gid $gid, and no name holds a backslash"
